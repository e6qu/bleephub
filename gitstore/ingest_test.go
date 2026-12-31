package gitstore

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/hash"
	gitStorage "github.com/go-git/go-git/v5/storage"
	"github.com/go-git/go-git/v5/storage/memory"
)

// pushPack builds n objects in a client-side repository and returns them as the
// packfile a push would send.
func pushPack(t *testing.T, n int) ([]byte, []plumbing.Hash) {
	t.Helper()
	client := memory.NewStorage()
	hashes := seedObjects(t, client, n)
	var pack bytes.Buffer
	if _, err := packfile.NewEncoder(&pack, client, false).Encode(hashes, gitPackWindow); err != nil {
		t.Fatalf("encode push: %v", err)
	}
	return pack.Bytes(), hashes
}

func TestPushRejectsBytesOutsideDeclaredPackEntries(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	valid, _ := pushPack(t, 3)
	body := append(bytes.Clone(valid[:len(valid)-hashSize]), "unexpected padding"...)
	digest := hash.New(hash.CryptoType)
	_, _ = digest.Write(body)
	padded := digest.Sum(body)
	fake.Reset()
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(padded)); !errors.Is(err, errMalformedPack) {
		t.Fatalf("push of a pack padded before its checksum: %v", err)
	}
	if counts := fake.Snapshot(); counts.Put != 0 || counts.Multipart != 0 {
		t.Fatalf("invalid pack reached the bucket: %s", counts)
	}
}

func TestPushRejectsAnUnrecognizedObjectType(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	valid, _ := pushPack(t, 3)
	body := bytes.Clone(valid[:len(valid)-hashSize])
	const packHeaderBytes = 12
	// Change the first entry's type to a value Git reserves.
	body[packHeaderBytes] &^= 0x70
	digest := hash.New(hash.CryptoType)
	_, _ = digest.Write(body)
	fake.Reset()
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(digest.Sum(body))); !errors.Is(err, plumbing.ErrInvalidType) {
		t.Fatalf("push with an unrecognized object type: %v", err)
	}
	if counts := fake.Snapshot(); counts.Put != 0 || counts.Multipart != 0 {
		t.Fatalf("invalid pack reached the bucket: %s", counts)
	}
}

func TestPackIngestDoesNotPublishAfterAWriteFailure(t *testing.T) {
	spool, built, err := stagePackIn(t.TempDir(), "ingest-*.pack")
	if err != nil {
		t.Fatal(err)
	}
	ingest := startPackIngest(spool, built, func(*packIngest, packLayout) error {
		t.Error("pack was published after its spool failed")
		return nil
	})
	t.Cleanup(func() { _ = ingest.Close() })
	valid, _ := pushPack(t, 3)
	if _, err := ingest.Write(valid); err != nil {
		t.Fatal(err)
	}
	if err := spool.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.Write([]byte("next write")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("write after spool failure: %v", err)
	}
	if err := ingest.Close(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("close after spool failure: %v", err)
	}
}

// TestAPushedPackIsStoredAsAPack pins what a push costs. Before the pack was
// kept, each pushed object became a loose key at several requests apiece, and a
// push of a few hundred objects cost thousands of round trips.
func TestAPushedPackIsStoredAsAPack(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	pack, hashes := pushPack(t, 300)

	before := fake.Snapshot()
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(pack)); err != nil {
		t.Fatalf("ingest push: %v", err)
	}
	spent := fake.Snapshot().Sub(before)

	if loose := looseLayoutKeys(fake); len(loose) != 0 {
		t.Fatalf("a pushed pack left loose objects: %v", loose)
	}
	if keys := fake.KeysWithPrefix("prefix/" + testRepo + "/objects/"); len(keys) != 2 ||
		len(packKeys(fake, ".pack")) != 1 || len(packKeys(fake, sidecarSuffix)) != 1 {
		t.Fatalf("push published %v, want one pack and its sidecar and nothing else", keys)
	}
	// The pack is content-named: what is stored is what the client sent.
	stored, ok := fake.Get(packKeys(fake, ".pack")[0])
	if !ok || !bytes.Equal(stored, pack) {
		t.Fatal("the stored pack is not the pack that was pushed")
	}
	// Three writes: the pack, its sidecar (index and filter in one object), and
	// the conditional write of the manifest that makes them the repository's.
	if spent.Put != 3 || spent.Copy != 0 || spent.Delete != 0 {
		t.Fatalf("a push should cost three writes (pack, sidecar, and the manifest that makes them the repository's) and no staging: %s", spent)
	}
	if spent.Total() > 12 {
		t.Fatalf("a push of %d objects cost %d requests; it must not scale with the object count: %s", len(hashes), spent.Total(), spent)
	}

	// The pushing handle sees its own pack at once, as the ref update that
	// follows a push requires.
	for _, hash := range hashes {
		if err := stor.HasEncodedObject(hash); err != nil {
			t.Fatalf("pushing handle cannot see %s: %v", hash, err)
		}
	}
	fresh := testPackedStorage(t, fake)
	if got, want := readObjects(t, fresh, hashes), readObjects(t, stor, hashes); len(got) != len(want) {
		t.Fatalf("a fresh replica read %d of %d objects", len(got), len(want))
	}
	if err := fresh.HasEncodedObject(absentHash(1)); err == nil {
		t.Fatal("an object that was never pushed was reported present")
	}
}

// TestAnInterruptedPushPublishesNothing pins the ordering: the .pack key is the
// commit point and is written last, so a push that dies on it leaves no pack a
// reader could list.
func TestAnInterruptedPushPublishesNothing(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	pack, hashes := pushPack(t, 100)

	fake.SetFailOn(func(method, key string) bool {
		return method == "PUT" && strings.HasSuffix(key, ".pack")
	})
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(pack)); err == nil {
		t.Fatal("a push whose pack upload failed reported success")
	}
	fake.SetFailOn(nil)

	if keys := packKeys(fake, ".pack"); len(keys) != 0 {
		t.Fatalf("a failed push published %v", keys)
	}
	if err := testPackedStorage(t, fake).HasEncodedObject(hashes[0]); err == nil {
		t.Fatal("an object of a failed push is visible")
	}

	// The retry is the same content, so the same names: it completes the push.
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(pack)); err != nil {
		t.Fatalf("retry: %v", err)
	}
	fresh := testPackedStorage(t, fake)
	for _, hash := range hashes {
		if err := fresh.HasEncodedObject(hash); err != nil {
			t.Fatalf("object %s missing after the retried push: %v", hash, err)
		}
	}
}

// TestOtherBackendsStillIngestAPush covers the memory and directory backends.
func TestOtherBackendsStillIngestAPush(t *testing.T) {
	memStor, err := OpenMemory(testRepo)
	if err != nil {
		t.Fatalf("memory storage: %v", err)
	}
	dirStor, err := OpenDir(t.TempDir(), testRepo)
	if err != nil {
		t.Fatalf("directory storage: %v", err)
	}
	pack, hashes := pushPack(t, 50)
	for name, stor := range map[string]gitStorage.Storer{"memory": memStor, "directory": dirStor} {
		if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(pack)); err != nil {
			t.Fatalf("%s: ingest push: %v", name, err)
		}
		for _, hash := range hashes {
			if err := stor.HasEncodedObject(hash); err != nil {
				t.Fatalf("%s: object %s missing: %v", name, hash, err)
			}
		}
		if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(pack[:len(pack)/2])); err == nil {
			t.Fatalf("%s: a truncated pack was accepted", name)
		}
	}
	packs, err := dirStor.(PackSource).StoredPacks(context.Background())
	if err != nil || len(packs) != 1 || packs[0].Objects != len(hashes) {
		t.Fatalf("local directory push stored packs %+v, want one pack with %d objects (error %v)", packs, len(hashes), err)
	}
}

// gitClient runs the real git in a scratch repository. The thin-pack test needs
// it because a thin pack is something a stock client produces, and a pack
// hand-built to look like one would only prove the test agrees with itself.
type gitClient struct {
	t   *testing.T
	dir string
}

func newGitClient(t *testing.T) *gitClient {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	client := &gitClient{t: t, dir: t.TempDir()}
	client.run(nil, "init", "--quiet", "--initial-branch=main")
	return client
}

func (c *gitClient) run(stdin []byte, args ...string) []byte {
	c.t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // fixed arguments, scratch directory
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@gitstore.invalid",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@gitstore.invalid",
		"GIT_AUTHOR_DATE=2020-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2020-01-01T00:00:00Z",
	)
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		c.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return out
}

func (c *gitClient) commit(name, body, message string) plumbing.Hash {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, name), []byte(body), 0o600); err != nil {
		c.t.Fatalf("write %s: %v", name, err)
	}
	c.run(nil, "add", name)
	c.run(nil, "commit", "--quiet", "-m", message)
	return plumbing.NewHash(strings.TrimSpace(string(c.run(nil, "rev-parse", "HEAD"))))
}

// sourceFile is large and repetitive enough that git stores a one-line change to
// it as a delta rather than whole.
func sourceFile(revision string) string {
	var body strings.Builder
	for line := range 400 {
		fmt.Fprintf(&body, "func handler%d() string { return \"value %d\" }\n", line, line)
	}
	body.WriteString("// " + revision + "\n")
	return body.String()
}

// TestAThinPackFromAStockGitClientIsCompleted pins the case every ordinary
// `git push` after the first hits: the client sends a thin pack, whose deltas
// lean on objects it knows the server has. It cannot be stored as it stands, so
// it must be completed — and must still cost no per-object request.
func TestAThinPackFromAStockGitClientIsCompleted(t *testing.T) {
	client := newGitClient(t)
	first := client.commit("main.go", sourceFile("first"), "first")
	second := client.commit("main.go", sourceFile("second"), "second")

	fullPack := client.run([]byte(first.String()+"\n"), "pack-objects", "--stdout", "--revs", "-q")
	thinPack := client.run([]byte(second.String()+"\n^"+first.String()+"\n"), "pack-objects", "--stdout", "--revs", "--thin", "-q")

	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)

	// Premise: the second pack really is thin. If git ever stops deltifying
	// this fixture, the test must fail here rather than pass without having
	// exercised the completion path.
	spool, probe, err := stor.stagePack("premise-*.pack")
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if _, err := spool.Write(thinPack); err != nil {
		t.Fatalf("spool: %v", err)
	}
	describeErr := probe.describe(spool, layoutOf(spool), nil)
	_ = spool.Close()
	probe.cleanup()
	if describeErr == nil {
		t.Fatal("premise broken: git produced a self-contained pack, so the thin-pack path is not exercised")
	}

	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(fullPack)); err != nil {
		t.Fatalf("first push: %v", err)
	}
	before := fake.Snapshot()
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(thinPack)); err != nil {
		t.Fatalf("thin push: %v", err)
	}
	spent := fake.Snapshot().Sub(before)

	if loose := looseLayoutKeys(fake); len(loose) != 0 {
		t.Fatalf("a thin push left loose objects: %v", loose)
	}
	if packs := packKeys(fake, ".pack"); len(packs) != 2 {
		t.Fatalf("two pushes published %d packs, want 2", len(packs))
	}
	// Completing the pack is local work: still the pack, its sidecar and the
	// manifest, and nothing per object.
	if spent.Put != 3 || spent.Copy != 0 {
		t.Fatalf("a thin push should still cost three writes: %s", spent)
	}

	// The pushed bytes are kept, as git keeps them: the first pack is stored
	// exactly as sent, and the thin one is what was sent with the bases it left
	// out appended after it.
	thinCount := binary.BigEndian.Uint32(thinPack[8:12])
	for _, key := range packKeys(fake, ".pack") {
		body, _ := fake.Get(key)
		if bytes.Equal(body, fullPack) {
			continue
		}
		pushed := thinPack[12 : len(thinPack)-20]
		if len(body) <= len(thinPack) || !bytes.Equal(body[12:12+len(pushed)], pushed) {
			t.Fatalf("the stored thin push (%d bytes) does not begin with the %d objects pushed", len(body), thinCount)
		}
		if count := binary.BigEndian.Uint32(body[8:12]); count <= thinCount {
			t.Fatalf("the stored thin push holds %d objects, want the %d pushed and the bases they need", count, thinCount)
		}
	}

	// Every stored pack must be readable on its own: a fresh replica resolves
	// the pushed file without the client's help.
	fresh := testPackedStorage(t, fake)
	blobHash := plumbing.NewHash(strings.TrimSpace(string(client.run(nil, "rev-parse", second.String()+":main.go"))))
	got := readObjects(t, fresh, []plumbing.Hash{blobHash})[blobHash]
	if want := sourceFile("second") + "\x00blob"; got != want {
		t.Fatalf("the file pushed thin read back wrong (%d bytes, want %d)", len(got), len(want))
	}
	dir := t.TempDir()
	local, err := OpenDir(dir, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	for _, pack := range [][]byte{fullPack, thinPack} {
		if err := packfile.UpdateObjectStorage(local, bytes.NewReader(pack)); err != nil {
			t.Fatalf("publish stock Git pack on disk: %v", err)
		}
	}
	reopened, err := OpenDir(dir, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := reopened.(PackSource).StoredPacks(context.Background())
	if err != nil || len(packs) != 2 {
		t.Fatalf("local pushes published %+v, want two packs (error %v)", packs, err)
	}
	gotObject, err := reopened.EncodedObject(plumbing.BlobObject, blobHash)
	if err != nil || gotObject.Hash() != blobHash {
		t.Fatalf("read thin-pushed blob %s after reopening: %v", blobHash, err)
	}
	for _, key := range packKeys(fake, ".pack") {
		body, _ := fake.Get(key)
		spool, probe, err := stor.stagePack("verify-*.pack")
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		if _, err := spool.Write(body); err != nil {
			t.Fatalf("spool: %v", err)
		}
		err = probe.describe(spool, layoutOf(spool), nil)
		_ = spool.Close()
		probe.cleanup()
		if err != nil {
			t.Fatalf("stored pack %s is not self-contained: %v", key, err)
		}
	}
}

// refDeltaBases lists the bases a pack's deltas name by id.
func refDeltaBases(t *testing.T, pack []byte) []plumbing.Hash {
	t.Helper()
	scanner := packfile.NewScanner(bytes.NewReader(pack))
	_, count, err := scanner.Header()
	if err != nil {
		t.Fatalf("read pack: %v", err)
	}
	var bases []plumbing.Hash
	for range count {
		header, err := scanner.NextObjectHeader()
		if err != nil {
			t.Fatalf("read pack: %v", err)
		}
		if header.Type == plumbing.REFDeltaObject {
			bases = append(bases, header.Reference)
		}
	}
	return bases
}

// TestABasePushedWholeIsNotAppendedAgain pins that completing a thin pack adds
// only what the pack lacks. A client without ofs-delta names even the bases it
// sends by id, so a named base is not by itself a missing one. Pushing the same
// pack twice is the case where a careless completion goes wrong: by the second
// push the repository holds every base the pack names, and appending them would
// store them twice.
func TestABasePushedWholeIsNotAppendedAgain(t *testing.T) {
	client := newGitClient(t)
	client.commit("main.go", sourceFile("first"), "first")
	second := client.commit("main.go", sourceFile("second"), "second")
	pack := client.run([]byte(second.String()+"\n"), "pack-objects", "--stdout", "--revs", "-q")
	bases := refDeltaBases(t, pack)
	if len(bases) == 0 {
		t.Fatal("premise broken: git named no delta base by id, so a base pushed whole is not exercised")
	}

	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	for push := range 2 {
		if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(pack)); err != nil {
			t.Fatalf("push %d: %v", push, err)
		}
	}
	for _, base := range bases {
		if err := stor.HasEncodedObject(base); err != nil {
			t.Fatalf("premise broken: the repository does not hold the base %s: %v", base, err)
		}
	}
	for _, key := range packKeys(fake, ".pack") {
		if body, _ := fake.Get(key); !bytes.Equal(body, pack) {
			t.Fatalf("a pack that carries every base it names was stored as %d bytes, want the %d pushed", len(body), len(pack))
		}
	}
}

// TestAThinPackWhoseBaseNobodyHasIsRefused pins the other side: a delta whose
// base is neither in the pack nor in the repository cannot be stored, and the
// push publishes nothing.
func TestAThinPackWhoseBaseNobodyHasIsRefused(t *testing.T) {
	client := newGitClient(t)
	first := client.commit("main.go", sourceFile("first"), "first")
	second := client.commit("main.go", sourceFile("second"), "second")
	thinPack := client.run([]byte(second.String()+"\n^"+first.String()+"\n"), "pack-objects", "--stdout", "--revs", "--thin", "-q")
	if len(refDeltaBases(t, thinPack)) == 0 {
		t.Fatal("premise broken: git produced a pack that names no base outside it")
	}

	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(thinPack)); err == nil {
		t.Fatal("a pack whose delta base exists nowhere was accepted")
	}
	if packs := packKeys(fake, ".pack"); len(packs) != 0 {
		t.Fatalf("a refused pack published %d packs", len(packs))
	}
}

func TestPacksToMergeKeepsTheSizesGeometric(t *testing.T) {
	pack := func(name string, size int64) livePack { return livePack{name: name, size: size} }
	cases := []struct {
		name  string
		packs []livePack
		want  string
	}{
		{"equal packs all merge", []livePack{pack("a", 10), pack("b", 10), pack("c", 10)}, "a,b,c"},
		{"a geometric run is left alone", []livePack{pack("a", 1), pack("b", 2), pack("c", 6), pack("d", 18)}, ""},
		{"small pushes merge and the big pack is not rewritten",
			[]livePack{pack("big", 1000), pack("p1", 3), pack("p2", 3), pack("p3", 3), pack("p4", 3)}, "p1,p2,p3,p4"},
		{"a pack too small for what is below it is rolled up",
			[]livePack{pack("big", 1000), pack("mid", 12), pack("p1", 5), pack("p2", 5)}, "mid,p1,p2"},
		{"one pack is never merged into itself", []livePack{pack("a", 10)}, ""},
		{"nothing to merge", nil, ""},
	}
	for _, tc := range cases {
		if got := strings.Join(packsToMerge(tc.packs), ","); got != tc.want {
			t.Errorf("%s: merged %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestSmallPushesMergeWithoutRewritingTheRepository drives the policy end to
// end: a large first push, then enough small ones to make a compaction due.
// The merge must fold the small packs together and leave the large one alone,
// and a second compaction straight after must find nothing to do — before
// retired packs were excluded, it re-merged everything on every run until
// their grace period closed.
func TestSmallPushesMergeWithoutRewritingTheRepository(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CompactAfterPacks = -1
	stor := testPackedStorage(t, fake)

	big, bigHashes := pushPack(t, 600)
	if err := packfile.UpdateObjectStorage(stor, bytes.NewReader(big)); err != nil {
		t.Fatalf("big push: %v", err)
	}
	bigKey := packKeys(fake, ".pack")[0]

	all := append([]plumbing.Hash(nil), bigHashes...)
	const smallPushes = defaultCompactAfterPacks + 1
	for push := range smallPushes {
		client := memory.NewStorage()
		var hashes []plumbing.Hash
		for i := range 3 {
			hashes = append(hashes, storeBlob(t, client, fmt.Sprintf("push %d object %d", push, i)))
		}
		var pack bytes.Buffer
		if _, err := packfile.NewEncoder(&pack, client, false).Encode(hashes, gitPackWindow); err != nil {
			t.Fatalf("encode push %d: %v", push, err)
		}
		if err := packfile.UpdateObjectStorage(stor, &pack); err != nil {
			t.Fatalf("push %d: %v", push, err)
		}
		all = append(all, hashes...)
	}

	result, err := CompactRepository(context.Background(), stor)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if result.Merged != 3*smallPushes {
		t.Fatalf("merged %d objects, want only the %d from the small pushes", result.Merged, 3*smallPushes)
	}
	retired := storedManifest(t, fake).Retired
	if len(retired) != smallPushes {
		t.Fatalf("premise: the merge retired %d packs, want the %d small ones", len(retired), smallPushes)
	}
	for _, pack := range retired {
		if strings.HasSuffix(bigKey, "/"+pack.Name+".pack") {
			t.Fatal("the large pack was rewritten by a merge of small pushes")
		}
	}

	again, err := CompactRepository(context.Background(), stor)
	if err != nil {
		t.Fatalf("second compact: %v", err)
	}
	if again.Merged != 0 || again.PackName != "" {
		t.Fatalf("a compaction straight after a merge rewrote %d objects into %q", again.Merged, again.PackName)
	}

	fresh := testPackedStorage(t, fake)
	for _, hash := range all {
		if err := fresh.HasEncodedObject(hash); err != nil {
			t.Fatalf("object %s lost: %v", hash, err)
		}
	}
}

func storeBlob(t *testing.T, stor gitStorage.Storer, body string) plumbing.Hash {
	t.Helper()
	obj := stor.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	obj.SetSize(int64(len(body)))
	writer, err := obj.Writer()
	if err != nil {
		t.Fatalf("blob writer: %v", err)
	}
	if _, err := writer.Write([]byte(body)); err != nil {
		t.Fatalf("blob write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("blob close: %v", err)
	}
	hash, err := stor.SetEncodedObject(obj)
	if err != nil {
		t.Fatalf("store blob: %v", err)
	}
	return hash
}

// TestARunOfSmallPushesRequestsCompaction pins the trigger. Each push leaves a
// pack, and it is the pack count that every lookup that misses pays for: the
// push that takes the repository past defaultCompactAfterPacks asks for a
// compaction, and none before it does.
func TestARunOfSmallPushesRequestsCompaction(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)

	var requestMu sync.Mutex
	requested := 0
	SetCompactionRequestHandler(func(string, gitStorage.Storer) {
		requestMu.Lock()
		defer requestMu.Unlock()
		requested++
	})
	t.Cleanup(func() { SetCompactionRequestHandler(nil) })

	for push := range defaultCompactAfterPacks + 1 {
		client := memory.NewStorage()
		hash := storeBlob(t, client, fmt.Sprintf("small push %d", push))
		var pack bytes.Buffer
		if _, err := packfile.NewEncoder(&pack, client, false).Encode([]plumbing.Hash{hash}, gitPackWindow); err != nil {
			t.Fatalf("encode: %v", err)
		}
		if err := packfile.UpdateObjectStorage(stor, &pack); err != nil {
			t.Fatalf("push %d: %v", push, err)
		}
		requestMu.Lock()
		got := requested
		requestMu.Unlock()
		if want := 0; push < defaultCompactAfterPacks && got != want {
			t.Fatalf("compaction requested after only %d pushes", push+1)
		}
	}
	requestMu.Lock()
	defer requestMu.Unlock()
	if requested != 1 {
		t.Fatalf("%d pushes requested %d compactions, want 1", defaultCompactAfterPacks+1, requested)
	}
}

// smallPush publishes one single-blob pack, as a small push does.
func smallPush(t *testing.T, stor gitStorage.Storer, body string) plumbing.Hash {
	t.Helper()
	client := memory.NewStorage()
	hash := storeBlob(t, client, body)
	var pack bytes.Buffer
	if _, err := packfile.NewEncoder(&pack, client, false).Encode([]plumbing.Hash{hash}, gitPackWindow); err != nil {
		t.Fatalf("encode: %v", err)
	}
	if err := packfile.UpdateObjectStorage(stor, &pack); err != nil {
		t.Fatalf("push %q: %v", body, err)
	}
	return hash
}

// countCompactionRequests installs a handler that counts.
func countCompactionRequests(t *testing.T) func() int {
	t.Helper()
	var mu sync.Mutex
	requested := 0
	SetCompactionRequestHandler(func(string, gitStorage.Storer) {
		mu.Lock()
		defer mu.Unlock()
		requested++
	})
	t.Cleanup(func() { SetCompactionRequestHandler(nil) })
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return requested
	}
}

// TestAPushToAWarmReplicaCostsItsUploadsAndNothingElse pins what a push spends
// on the object store: the pack, its sidecar (its index and its filter), and
// the conditional write of the manifest that makes them part of the
// repository. The handle holds the manifest, so it reads nothing before it
// writes. It used to spend a listing of the pack directory to adopt the pack, before that
// a listing of the loose tier and a second of the pack directory rebuilding a
// membership index it had thrown away, and a read of the index it had just
// uploaded — and the object pushed must still be readable without any of them.
func TestAPushToAWarmReplicaCostsItsUploadsAndNothingElse(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	smallPush(t, stor, "the push that warms the replica")

	before := fake.Snapshot()
	hash := smallPush(t, stor, "the push that is measured")
	spent := fake.Snapshot().Sub(before)
	if spent.Put != 3 || spent.Total() != 3 {
		t.Fatalf("a push spent %s, want its two uploads, the commit of the manifest, and nothing else", spent)
	}

	before = fake.Snapshot()
	if got := readObjects(t, stor, []plumbing.Hash{hash})[hash]; !strings.HasPrefix(got, "the push that is measured") {
		t.Fatalf("read back %q", got)
	}
	if err := stor.HasEncodedObject(plumbing.NewHash("1111111111111111111111111111111111111111")); err == nil {
		t.Fatal("an object nobody pushed was reported present")
	}
	if spent := fake.Snapshot().Sub(before); spent.Get+spent.GetRanged != 0 {
		t.Fatalf("reading the pushed object back downloaded what was just uploaded: %s", spent)
	}
}

// TestPacksLeftByAnEarlierProcessCountTowardCompaction pins that the pack count
// a compaction is due at is the repository's, not this process's. A server that
// restarted every few pushes never reached the threshold by its own tally, and
// its repositories gathered packs without limit.
func TestPacksLeftByAnEarlierProcessCountTowardCompaction(t *testing.T) {
	fake := newFakeS3(t)
	earlier := testPackedStorage(t, fake)
	requested := countCompactionRequests(t)
	for push := range defaultCompactAfterPacks {
		smallPush(t, earlier, fmt.Sprintf("before the restart %d", push))
	}
	if got := requested(); got != 0 {
		t.Fatalf("premise: %d compactions requested below the threshold", got)
	}

	restarted := testPackedStorage(t, fake)
	smallPush(t, restarted, "the first push after the restart")
	if got := requested(); got != 1 {
		t.Fatalf("the push that crossed the threshold requested %d compactions, want 1", got)
	}
}

// TestEveryWriteThatAddsAPackCountsTowardCompaction pins that it is not only
// a push that asks. Objects written through the API land as a pack too — with
// the reference commit that names them, or with a flush — and a repository
// built through the API, which is never pushed to, would otherwise gather
// packs without limit.
func TestEveryWriteThatAddsAPackCountsTowardCompaction(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	requested := countCompactionRequests(t)
	for push := range defaultCompactAfterPacks {
		smallPush(t, stor, fmt.Sprintf("push %d", push))
	}
	if got := requested(); got != 0 {
		t.Fatalf("premise: %d compactions requested at the threshold", got)
	}

	written := storeBlob(t, stor, "written through the API, named by a branch")
	if err := stor.SetReference(plumbing.NewHashReference(testBranch, written)); err != nil {
		t.Fatalf("set reference: %v", err)
	}
	if live := len(storedManifest(t, fake).Packs); live != defaultCompactAfterPacks+1 {
		t.Fatalf("premise: the reference commit left %d live packs, want it to have added one", live)
	}
	if got := requested(); got != 1 {
		t.Fatalf("a reference commit that carried a pack past the threshold requested %d compactions, want 1", got)
	}

	storeBlob(t, stor, "written through the API and flushed")
	if err := stor.FlushObjects(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if got := requested(); got != 2 {
		t.Fatalf("a flush that added a pack past the threshold requested %d compactions in all, want 2", got)
	}

	// A reference commit that carries nothing adds no pack, and asks nothing.
	if err := stor.SetReference(plumbing.NewHashReference("refs/heads/other", written)); err != nil {
		t.Fatalf("set reference: %v", err)
	}
	if got := requested(); got != 2 {
		t.Fatalf("a reference commit with nothing pending requested a compaction (%d in all)", got)
	}
}
