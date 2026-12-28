package bleephub

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/e6qu/bleephub/gitstore"
	"github.com/e6qu/bleephub/internal/gitbackend"
	"github.com/e6qu/bleephub/internal/store"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/idxfile"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	gitStorage "github.com/go-git/go-git/v5/storage"
	"github.com/go-git/go-git/v5/storage/memory"
)

// packReuseCommits keeps the fixture history deep enough that the stored pack holds delta chains rather than whole objects.
const packReuseCommits = 24

// packReuseSignature fixes identity and instant so the fixture's object ids, and the stored pack, stay stable across runs.
func packReuseSignature(index int) *object.Signature {
	return &object.Signature{
		Name:  "Pack Reuse Fixture",
		Email: "packs@bleephub.invalid",
		When:  time.Date(2021, time.January, 1, 0, 0, index, 0, time.UTC),
	}
}

// seedPackedGitRepo packs with the real git binary before registering the repo, so the reuse path copies a genuine packfile it did not itself write — the state compaction leaves behind.
func seedPackedGitRepo(t *testing.T, srv *isolatedServer, name string) (gitStorage.Storer, string) {
	t.Helper()
	fullName := "admin/" + name
	stor, err := gitbackend.OpenOrInitGitStorage(context.Background(), fullName)
	if err != nil {
		t.Fatalf("open git storage for %s: %v", fullName, err)
	}
	files := map[string]string{"f.txt": "line 0\n", "README.md": "# fixture\n"}
	if _, err := initRepoWithFiles(stor, "main", "root", files, packReuseSignature(0)); err != nil {
		t.Fatalf("seed root commit: %v", err)
	}
	content := "line 0\n"
	for i := 1; i < packReuseCommits; i++ {
		content += "line " + strconv.Itoa(i) + "\n"
		if _, err := createFileCommit(stor, "main", "f.txt", content, "c"+strconv.Itoa(i), packReuseSignature(i)); err != nil {
			t.Fatalf("seed commit c%d: %v", i, err)
		}
	}
	if err := store.SetGitHeadBranch(stor, "main"); err != nil {
		t.Fatalf("point git HEAD at main: %v", err)
	}

	repoDir, err := gitstore.RepoGitDirPath(gitbackend.GitDataDir(), fullName)
	if err != nil {
		t.Fatalf("resolve the repository directory: %v", err)
	}
	git := requireGitCLI(t)
	git.run(repoDir, "--git-dir", repoDir, "repack", "-a", "-d", "-q")

	admin := srv.store.LookupUserByLogin("admin")
	if admin == nil {
		t.Fatal("admin user is missing")
	}
	// CreateRepo opens the storage itself, so the served storer is one opened after the pack was published.
	if srv.store.CreateRepo(admin, name, "pack reuse fixture", false) == nil {
		t.Fatalf("create repo %s", name)
	}
	served := srv.store.GetGitStorage("admin", name)
	if served == nil {
		t.Fatalf("repo %s has no git storage", fullName)
	}
	return served, repoDir
}

func storedPackNames(t *testing.T, repoDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repoDir, "objects", "pack"))
	if err != nil {
		t.Fatalf("read the pack directory: %v", err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pack") {
			names = append(names, strings.TrimSuffix(entry.Name(), ".pack"))
		}
	}
	return names
}

// gitStorerWithoutStoredPacks hides a storer's stored packs, leaving what the
// memory backend offers: objects and references, and so the encoder path.
type gitStorerWithoutStoredPacks struct{ storer.Storer }

func fullClonePack(t *testing.T, stor storer.Storer, branch string) []byte {
	t.Helper()
	ref, err := stor.Reference(plumbing.NewBranchReferenceName(branch))
	if err != nil {
		t.Fatalf("resolve %s: %v", branch, err)
	}
	request := &gitUploadRequest{wants: []plumbing.Hash{ref.Hash()}, done: true, noProgress: true}
	boundary, err := gitFetchBoundaryFor(stor, request)
	if err != nil {
		t.Fatalf("build the fetch boundary: %v", err)
	}
	var pack bytes.Buffer
	if err := sendGitPackfile(context.Background(), stor, &pack, request, boundary, gitSidebandNone); err != nil {
		t.Fatalf("send the packfile: %v", err)
	}
	return pack.Bytes()
}

// TestFullCloneOfAPackedRepositoryCopiesTheStoredPack asserts the reuse path's central claim: a clone receives the bytes storage holds, not a re-encoding.
func TestFullCloneOfAPackedRepositoryCopiesTheStoredPack(t *testing.T) {
	t.Setenv("BLEEPHUB_GIT_DIR", t.TempDir())
	srv := newIsolatedServer(t)
	stor, repoDir := seedPackedGitRepo(t, srv, "packed-reuse")

	names := storedPackNames(t, repoDir)
	if len(names) != 1 {
		t.Fatalf("the fixture has %d packs, want exactly 1: %v", len(names), names)
	}
	storedPack, err := os.ReadFile(filepath.Join(repoDir, "objects", "pack", names[0]+".pack"))
	if err != nil {
		t.Fatalf("read the stored pack: %v", err)
	}
	served := fullClonePack(t, stor, "main")
	if !bytes.Equal(served, storedPack) {
		t.Fatal("the full clone did not forward the verified stored pack verbatim")
	}

	// A storer that offers no stored packs sends the same request to the encoder, the path every non-reusable request takes.
	encoded := fullClonePack(t, gitStorerWithoutStoredPacks{stor}, "main")
	if bytes.Equal(encoded, served) {
		t.Fatal("the encoder produced the reused pack byte for byte, so this test cannot tell the two paths apart")
	}
}

// TestReusedPackIsAValidPackfile hands the served bytes to git itself, because byte-validity and completeness are git's judgement to make.
func TestReusedPackIsAValidPackfile(t *testing.T) {
	t.Setenv("BLEEPHUB_GIT_DIR", t.TempDir())
	srv := newIsolatedServer(t)
	stor, _ := seedPackedGitRepo(t, srv, "packed-valid")
	served := fullClonePack(t, stor, "main")

	git := requireGitCLI(t)
	target := t.TempDir()
	git.run(target, "init", "--bare", "--quiet")
	packPath := filepath.Join(target, "incoming.pack")
	if err := os.WriteFile(packPath, served, 0o600); err != nil {
		t.Fatal(err)
	}
	// index-pack --strict verifies the checksum, every entry header, every
	// delta chain and that the pack is self-contained.
	git.run(target, "--git-dir", target, "index-pack", "--strict", packPath)
	git.run(target, "--git-dir", target, "fsck", "--no-progress", "--strict")
}

type gitPackFixture struct {
	packs   []gitstore.StoredPack
	indexes map[string]*idxfile.MemoryIndex
	reads   []string
	data    []byte
}

func (f *gitPackFixture) StoredPacks(context.Context) ([]gitstore.StoredPack, error) {
	return f.packs, nil
}

func (f *gitPackFixture) PackIndex(_ context.Context, name string) (idxfile.Index, error) {
	f.reads = append(f.reads, name)
	return f.indexes[name], nil
}

type gitFixturePackReader struct{ *bytes.Reader }

func (gitFixturePackReader) Close() error { return nil }

func (f *gitPackFixture) OpenPack(context.Context, string) (gitstore.PackReader, error) {
	return gitFixturePackReader{bytes.NewReader(f.data)}, nil
}

func TestReusedPackChecksSourceChecksum(t *testing.T) {
	t.Parallel()
	encode := func(body string) ([]byte, plumbing.Hash, plumbing.Hash) {
		t.Helper()
		storage := memory.NewStorage()
		blob := &plumbing.MemoryObject{}
		blob.SetType(plumbing.BlobObject)
		blob.SetSize(int64(len(body)))
		if _, err := blob.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		id, err := storage.SetEncodedObject(blob)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		checksum, err := packfile.NewEncoder(&buf, storage, false).Encode([]plumbing.Hash{id}, 0)
		if err != nil {
			t.Fatal(err)
		}
		return buf.Bytes(), checksum, id
	}
	valid, checksum, id := encode("stored bytes")
	corrupt := bytes.Clone(valid)
	corrupt[gitPackHeaderSize] ^= 1
	different, _, _ := encode("other bytes")
	for name, data := range map[string][]byte{"changed body": corrupt, "different valid pack": different} {
		t.Run(name, func(t *testing.T) {
			pack := &gitStoredPack{name: "pack-" + checksum.String(), objects: map[plumbing.Hash]bool{id: true}, size: int64(len(data))}
			for _, whole := range []bool{false, true} {
				var out bytes.Buffer
				err := copyGitPackEntries(t.Context(), &out, &gitPackFixture{data: data}, pack, whole)
				if err == nil || !strings.Contains(err.Error(), "failed checksum verification") {
					t.Fatalf("copy mismatched pack (whole=%v): %v", whole, err)
				}
			}
		})
	}
}

// TestPackReuseRefusesPacksTheAnswerDoesNotOwe pins the safety condition: a pack holding anything outside the plan is never reused.
func TestPackReuseRefusesPacksTheAnswerDoesNotOwe(t *testing.T) {
	t.Parallel()
	objectID := func(b byte) plumbing.Hash {
		var h plumbing.Hash
		h[0] = b
		return h
	}
	planOf := func(ids ...plumbing.Hash) *gitPackPlan {
		plan := &gitPackPlan{packed: map[plumbing.Hash]bool{}}
		for _, id := range ids {
			plan.objects = append(plan.objects, id)
			plan.packed[id] = true
		}
		return plan
	}
	packOf := func(t *testing.T, fixture *gitPackFixture, name string, ids ...plumbing.Hash) {
		t.Helper()
		var writer idxfile.Writer
		for i, id := range ids {
			writer.Add(id, uint64(i+gitPackHeaderSize), 0)
		}
		if err := writer.OnFooter(plumbing.ZeroHash); err != nil {
			t.Fatal(err)
		}
		index, err := writer.Index()
		if err != nil {
			t.Fatal(err)
		}
		if fixture.indexes == nil {
			fixture.indexes = map[string]*idxfile.MemoryIndex{}
		}
		fixture.indexes[name] = index
		fixture.packs = append(fixture.packs, gitstore.StoredPack{Name: name, Objects: len(ids)})
	}
	selectPacks := func(t *testing.T, fixture *gitPackFixture, plan *gitPackPlan) []*gitStoredPack {
		t.Helper()
		packs, err := gitReusablePacks(t.Context(), fixture, plan)
		if err != nil {
			t.Fatal(err)
		}
		return packs
	}
	a, b, c, d := objectID(1), objectID(2), objectID(3), objectID(4)

	t.Run("a pack holding an object the plan does not is refused", func(t *testing.T) {
		t.Parallel()
		fixture := &gitPackFixture{}
		packOf(t, fixture, "pack-wide", a, b, d)
		if got := selectPacks(t, fixture, planOf(a, b, c)); got != nil {
			t.Fatalf("a pack carrying an unwanted object was reused: %v", got[0].name)
		}
	})

	t.Run("a pack the plan wholly owes is reused", func(t *testing.T) {
		t.Parallel()
		fixture := &gitPackFixture{}
		packOf(t, fixture, "pack-overlap", a, b)
		packOf(t, fixture, "pack-exact", a, b, c)
		got := selectPacks(t, fixture, planOf(a, b, c))
		if len(got) != 1 || got[0].name != "pack-exact" {
			t.Fatalf("the pack the plan owes in full was not reused: %v", got)
		}
		if len(fixture.reads) != 1 || fixture.reads[0] != "pack-exact" {
			t.Fatalf("complete match loaded extra indexes: %v", fixture.reads)
		}
	})

	t.Run("overlapping packs never both contribute", func(t *testing.T) {
		t.Parallel()
		fixture := &gitPackFixture{}
		packOf(t, fixture, "pack-small", a, b)
		packOf(t, fixture, "pack-large", a, b, c)
		got := selectPacks(t, fixture, planOf(a, b, c, d))
		if len(got) != 1 || got[0].name != "pack-large" {
			t.Fatalf("overlapping packs were not resolved to the largest: %v", got)
		}
	})

	t.Run("packs too small to be worth the uncompressed remainder are refused", func(t *testing.T) {
		t.Parallel()
		plan := planOf(a, b, c, d, objectID(5), objectID(6), objectID(7), objectID(8))
		fixture := &gitPackFixture{}
		packOf(t, fixture, "pack-tiny", a)
		if got := selectPacks(t, fixture, plan); got != nil {
			t.Fatalf("a pack covering an eighth of the answer was reused: %v", got[0].name)
		}
	})
}

// TestPackedRepositoryServesEveryFetchShape drives the real git client over every fetch shape whose plan is not the whole repository, proving reuse either applied correctly or correctly stood aside.
func TestPackedRepositoryServesEveryFetchShape(t *testing.T) {
	t.Setenv("BLEEPHUB_GIT_DIR", t.TempDir())
	srv := newIsolatedServer(t)
	_, repoDir := seedPackedGitRepo(t, srv, "packed-matrix")
	cloneURL := strings.Replace(srv.baseURL, "://", "://admin:"+defaultToken+"@", 1) + "/admin/packed-matrix.git"
	git := requireGitCLI(t)
	root := t.TempDir()

	full := filepath.Join(root, "full")
	git.run(root, "clone", cloneURL, full)
	requireCommitCount(t, git, full, "HEAD", packReuseCommits)
	// The smart-HTTP transport reaches the reuse path too: the client's packfile carries the server's stored entries byte for byte.
	requireStoredEntriesReached(t, repoDir, full)
	git.run(full, "fsck", "--no-progress", "--strict")
	if got, want := len(strings.Split(strings.TrimSpace(readFixtureFile(t, full, "f.txt")), "\n")), packReuseCommits; got != want {
		t.Fatalf("the cloned working tree has %d lines, want %d", got, want)
	}

	shallow := filepath.Join(root, "shallow")
	git.run(root, "clone", "--depth", "1", cloneURL, shallow)
	requireCommitCount(t, git, shallow, "HEAD", 1)
	git.run(shallow, "fsck", "--no-progress", "--strict")

	partial := filepath.Join(root, "partial")
	git.run(root, "clone", "--filter=blob:none", "--no-checkout", cloneURL, partial)
	requireCommitCount(t, git, partial, "HEAD", packReuseCommits)
	git.run(partial, "fsck", "--no-progress")
	// A blob:none clone that wrongly received the whole pack would hold blobs here rather than none.
	if blobs := strings.TrimSpace(git.run(partial, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype)")); strings.Contains(blobs, "blob") {
		t.Fatal("a --filter=blob:none clone received blobs: the filtered plan was answered with a whole pack")
	}

	// After a push the client already holds the stored pack, so an incremental fetch answers with the new objects alone.
	git.run(full, "config", "user.name", "Pack Reuse")
	git.run(full, "config", "user.email", "packs@bleephub.invalid")
	if err := os.WriteFile(filepath.Join(full, "f.txt"), []byte("after the push\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.run(full, "add", "f.txt")
	git.run(full, "commit", "-m", "after the push")
	git.run(full, "push", "origin", "HEAD:main")

	incremental := filepath.Join(root, "shallow")
	git.run(incremental, "fetch", "--unshallow")
	requireCommitCount(t, git, incremental, "origin/main", packReuseCommits+1)
	git.run(incremental, "fsck", "--no-progress", "--strict")

	behind := filepath.Join(root, "behind")
	git.run(root, "clone", cloneURL, behind)
	requireCommitCount(t, git, behind, "HEAD", packReuseCommits+1)
	git.run(behind, "fsck", "--no-progress", "--strict")
}

func requireStoredEntriesReached(t *testing.T, repoDir, cloneDir string) {
	t.Helper()
	names := storedPackNames(t, repoDir)
	if len(names) != 1 {
		t.Fatalf("the fixture has %d packs, want exactly 1: %v", len(names), names)
	}
	stored, err := os.ReadFile(filepath.Join(repoDir, "objects", "pack", names[0]+".pack"))
	if err != nil {
		t.Fatalf("read the stored pack: %v", err)
	}
	entries := stored[gitPackHeaderSize : len(stored)-gitPackTrailerSize]
	received := storedPackNames(t, filepath.Join(cloneDir, ".git"))
	for _, name := range received {
		raw, err := os.ReadFile(filepath.Join(cloneDir, ".git", "objects", "pack", name+".pack"))
		if err != nil {
			t.Fatalf("read the received pack: %v", err)
		}
		if bytes.Contains(raw, entries) {
			return
		}
	}
	t.Fatalf("no pack in the clone carries the stored entries: the HTTP fetch re-encoded them (%v)", received)
}

func readFixtureFile(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

// benchmarkPackedHistory builds history straight from plumbing objects (a worktree per commit would dominate the benchmark) and rewrites one file of a wide tree per revision, the near-identical shape a delta window exploits and re-encoding pays for.
func benchmarkPackedHistory(b *testing.B, stor gitStorage.Storer, commits, files int) {
	b.Helper()
	write := func(encode func(plumbing.EncodedObject) error) plumbing.Hash {
		obj := stor.NewEncodedObject()
		if err := encode(obj); err != nil {
			b.Fatal(err)
		}
		hash, err := stor.SetEncodedObject(obj)
		if err != nil {
			b.Fatal(err)
		}
		return hash
	}
	blob := func(content string) plumbing.Hash {
		return write(func(obj plumbing.EncodedObject) error {
			obj.SetType(plumbing.BlobObject)
			obj.SetSize(int64(len(content)))
			writer, err := obj.Writer()
			if err != nil {
				return err
			}
			if _, err := io.WriteString(writer, content); err != nil {
				return err
			}
			return writer.Close()
		})
	}

	entries := make([]object.TreeEntry, files)
	revisions := make([]int, files)
	body := func(file, revision int) string {
		var text strings.Builder
		for line := 0; line < 40; line++ {
			text.WriteString("file " + strconv.Itoa(file) + " line " + strconv.Itoa(line) +
				" revision " + strconv.Itoa(revision) + "\n")
		}
		return text.String()
	}
	for i := range entries {
		entries[i] = object.TreeEntry{
			Name: "f" + strconv.Itoa(100000+i) + ".txt",
			Mode: filemode.Regular,
			Hash: blob(body(i, 0)),
		}
	}

	var parents []plumbing.Hash
	for revision := 1; revision <= commits; revision++ {
		changed := revision % files
		revisions[changed]++
		entries[changed].Hash = blob(body(changed, revisions[changed]))
		treeEntries := append([]object.TreeEntry(nil), entries...)
		treeHash := write((&object.Tree{Entries: treeEntries}).Encode)
		commit := &object.Commit{
			Author:       *packReuseSignature(revision),
			Committer:    *packReuseSignature(revision),
			Message:      "revision " + strconv.Itoa(revision) + "\n",
			TreeHash:     treeHash,
			ParentHashes: parents,
		}
		parents = []plumbing.Hash{write(commit.Encode)}
	}
	if err := stor.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("main"), parents[0])); err != nil {
		b.Fatal(err)
	}
}

// benchmarkPackedRepository returns a freshly opened storer that sees the git-packed repo the way a server restarted after compaction would.
func benchmarkPackedRepository(b *testing.B, commits, files int) gitStorage.Storer {
	b.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		b.Skip("git is not installed")
	}
	b.Setenv("BLEEPHUB_GIT_DIR", b.TempDir())
	const fullName = "bench/packs"
	stor, err := gitbackend.OpenOrInitGitStorage(context.Background(), fullName)
	if err != nil {
		b.Fatal(err)
	}
	benchmarkPackedHistory(b, stor, commits, files)

	repoDir, err := gitstore.RepoGitDirPath(gitbackend.GitDataDir(), fullName)
	if err != nil {
		b.Fatal(err)
	}
	repack := exec.Command("git", "--git-dir", repoDir, "repack", "-a", "-d", "-q")
	repack.Env = append(os.Environ(), hermeticGitTestEnv(b.TempDir())...)
	if output, err := repack.CombinedOutput(); err != nil {
		b.Fatalf("git repack: %v\n%s", err, output)
	}
	reopened, err := gitbackend.OpenOrInitGitStorage(context.Background(), fullName)
	if err != nil {
		b.Fatal(err)
	}
	return reopened
}

// BenchmarkFullCloneOfAPackedRepository compares the packfile copied out of storage against the one the encoder re-derives by decoding every delta.
func BenchmarkFullCloneOfAPackedRepository(b *testing.B) {
	const (
		commits = 4000
		files   = 64
	)
	stor := benchmarkPackedRepository(b, commits, files)
	reference, err := stor.Reference(plumbing.NewBranchReferenceName("main"))
	if err != nil {
		b.Fatal(err)
	}
	clone := func(b *testing.B, from storer.Storer) {
		b.Helper()
		request := &gitUploadRequest{wants: []plumbing.Hash{reference.Hash()}, done: true, noProgress: true}
		var served, objects int
		b.ResetTimer()
		before := processCPUNanoseconds(b)
		for i := 0; i < b.N; i++ {
			boundary, err := gitFetchBoundaryFor(from, request)
			if err != nil {
				b.Fatal(err)
			}
			var pack countingWriter
			if err := sendGitPackfile(context.Background(), from, &pack, request, boundary, gitSidebandNone); err != nil {
				b.Fatal(err)
			}
			served, objects = pack.bytes, pack.objects()
		}
		spent := processCPUNanoseconds(b) - before
		b.StopTimer()
		b.ReportMetric(float64(served), "pack-bytes")
		b.ReportMetric(float64(objects), "objects")
		b.ReportMetric(float64(spent)/float64(b.N), "cpu-ns/op")
	}
	b.Run("reused", func(b *testing.B) {
		clone(b, stor)
	})
	b.Run("encoded", func(b *testing.B) {
		clone(b, gitStorerWithoutStoredPacks{stor})
	})
}

// countingWriter measures a packfile without keeping it, so the benchmark's allocation profile is the pack path's; it retains the header for the entry count.
type countingWriter struct {
	bytes  int
	header []byte
}

func (w *countingWriter) Write(p []byte) (int, error) {
	if len(w.header) < gitPackHeaderSize {
		w.header = append(w.header, p[:min(len(p), gitPackHeaderSize-len(w.header))]...)
	}
	w.bytes += len(p)
	return len(p), nil
}

func (w *countingWriter) objects() int {
	if len(w.header) < gitPackHeaderSize {
		return 0
	}
	return int(binary.BigEndian.Uint32(w.header[8:12]))
}

// processCPUNanoseconds sums user and system CPU, because the pack path's multi-goroutine delta search makes wall clock understate a clone's cost.
func processCPUNanoseconds(b *testing.B) int64 {
	b.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		b.Fatal(err)
	}
	nanoseconds := func(t syscall.Timeval) int64 {
		return t.Sec*int64(time.Second) + int64(t.Usec)*int64(time.Microsecond)
	}
	return nanoseconds(usage.Utime) + nanoseconds(usage.Stime)
}

// TestReuseConcatenatesSeveralStoredPacks covers the between-compactions multi-pack case: two stored entry regions laid end to end, whose offset deltas still resolve because each keeps its own order and spacing.
func TestReuseConcatenatesSeveralStoredPacks(t *testing.T) {
	t.Setenv("BLEEPHUB_GIT_DIR", t.TempDir())
	srv := newIsolatedServer(t)
	const name = "packed-pair"
	stor, repoDir := seedPackedGitRepo(t, srv, name)

	// Pack a second batch on its own: `git repack` without -a packs only objects no existing pack holds, keeping the two disjoint.
	content := ""
	for i := packReuseCommits; i < packReuseCommits*2; i++ {
		content += "second batch line " + strconv.Itoa(i) + "\n"
		if _, err := createFileCommit(stor, "main", "f.txt", content, "s"+strconv.Itoa(i), packReuseSignature(i)); err != nil {
			t.Fatalf("seed commit s%d: %v", i, err)
		}
	}
	git := requireGitCLI(t)
	git.run(repoDir, "--git-dir", repoDir, "repack", "-d", "-q")
	names := storedPackNames(t, repoDir)
	if len(names) != 2 {
		t.Fatalf("the fixture has %d packs, want exactly 2: %v", len(names), names)
	}

	// Reopen the storer because the pack it must serve was published after the held one was opened.
	reopened, err := gitbackend.OpenOrInitGitStorage(context.Background(), "admin/"+name)
	if err != nil {
		t.Fatalf("reopen git storage: %v", err)
	}
	served := fullClonePack(t, reopened, "main")

	stored := 0
	for _, packName := range names {
		raw, err := os.ReadFile(filepath.Join(repoDir, "objects", "pack", packName+".pack"))
		if err != nil {
			t.Fatalf("read the stored pack: %v", err)
		}
		entries := raw[gitPackHeaderSize : len(raw)-gitPackTrailerSize]
		if !bytes.Contains(served, entries) {
			t.Fatalf("the served pack does not contain %s: only one of two packs was reused", packName)
		}
		stored += len(entries)
	}
	if got, want := len(served), gitPackHeaderSize+stored+gitPackTrailerSize; got != want {
		t.Fatalf("the served pack is %d bytes, want %d — it is not exactly the two stored regions", got, want)
	}

	target := t.TempDir()
	git.run(target, "init", "--bare", "--quiet")
	packPath := filepath.Join(target, "incoming.pack")
	if err := os.WriteFile(packPath, served, 0o600); err != nil {
		t.Fatal(err)
	}
	git.run(target, "--git-dir", target, "index-pack", "--strict", packPath)
	git.run(target, "--git-dir", target, "fsck", "--no-progress", "--strict")
}

// TestStoredPackCountMatchesItsIndex: the count a stored pack reports gates the expensive building of its object set, so it must equal the size of that set.
func TestStoredPackCountMatchesItsIndex(t *testing.T) {
	t.Setenv("BLEEPHUB_GIT_DIR", t.TempDir())
	srv := newIsolatedServer(t)
	stor, _ := seedPackedGitRepo(t, srv, "packed-count")
	source, stored := stor.(gitstore.PackSource)
	if !stored {
		t.Fatalf("the directory backend's storer %T offers no stored packs", stor)
	}
	packs, err := source.StoredPacks(context.Background())
	if err != nil {
		t.Fatalf("list the stored packs: %v", err)
	}
	if len(packs) == 0 {
		t.Fatal("the fixture has no stored pack")
	}
	for _, pack := range packs {
		objects, err := gitPackIndexObjects(context.Background(), source, pack, nil, nil)
		if err != nil {
			t.Fatalf("read the index of %s: %v", pack.Name, err)
		}
		if pack.Objects != len(objects) {
			t.Fatalf("%s: the listing says %d objects, the index lists %d", pack.Name, pack.Objects, len(objects))
		}
		if pack.Objects == 0 {
			t.Fatalf("%s holds no objects", pack.Name)
		}
	}
}
