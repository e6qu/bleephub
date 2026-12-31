package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e6qu/bleephub/gitstore/objstore"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// TestAStoreHandsOutOneHandlePerRepository pins what makes one request's read of
// the manifest answer the next: a repository's state belongs to its handle, so the store
// gives every caller the same one. A second handle would pay again to learn what
// the first already knew.
func TestAStoreHandsOutOneHandlePerRepository(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	first, err := store.Repository(testRepo)
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	if err := packfile.UpdateObjectStorage(first, bytes.NewReader(firstOf(pushPack(t, 20)))); err != nil {
		t.Fatalf("push: %v", err)
	}
	again, err := store.Repository(testRepo)
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	if again != first {
		t.Fatal("the store handed out a second handle on one repository")
	}
	other, err := store.Repository("octocat/other")
	if err != nil || other == first {
		t.Fatalf("another repository shares the handle: %v", err)
	}
	if store.Prefix() != "prefix" || store.Bucket().Name() != "bucket" {
		t.Fatalf("store reports %q in %q", store.Prefix(), store.Bucket().Name())
	}

	for _, name := range []string{"", "octocat", "octocat/repo/extra", "../octocat/repo", "/octocat/repo", `octocat\repo`, "octocat/.."} {
		if _, err := store.Repository(name); err == nil {
			t.Errorf("a repository was opened under the unsafe name %q", name)
		}
	}
}

func firstOf(pack []byte, _ []plumbing.Hash) []byte { return pack }

// TestASubStoreSharesTheConnectionAndNotTheKeys covers the sibling prefix an
// application keeps its other bytes under: same bucket, same breaker, same base
// context, and a key space of its own.
func TestASubStoreSharesTheConnectionAndNotTheKeys(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.BreakerThreshold = 1
	store := fake.store("git")
	sibling := store.Sub("bytes")
	if sibling.Prefix() != "bytes" || sibling.Bucket() != store.Bucket() {
		t.Fatalf("the sibling is %q on %v", sibling.Prefix(), sibling.Bucket())
	}
	for _, each := range []*Store{store, sibling} {
		stor, err := each.Repository(testRepo)
		if err != nil {
			t.Fatalf("repository: %v", err)
		}
		if err := stor.SetReference(plumbing.NewHashReference(testBranch, hashOf(1))); err != nil {
			t.Fatalf("set: %v", err)
		}
	}
	if keys := strings.Join(fake.KeysWithPrefix(""), ","); keys != "bytes/"+testRepo+"/manifest,git/"+testRepo+"/manifest" {
		t.Fatalf("the two stores wrote %s", keys)
	}

	// One failure through the sibling opens the breaker both share.
	fake.SetFailOn(func(string, string) bool { return true })
	stor, _ := sibling.Repository(testRepo)
	if err := stor.SetReference(plumbing.NewHashReference(testBranch, hashOf(2))); err == nil {
		t.Fatal("a write succeeded during an outage")
	}
	fake.SetFailOn(nil)
	stor, _ = store.Repository(testRepo)
	if err := stor.SetReference(plumbing.NewHashReference(testBranch, hashOf(2))); !errors.Is(err, ErrS3Unavailable) {
		t.Fatalf("the sibling's outage did not open this store's breaker: %v", err)
	}
}

// TestCancellingTheBaseContextStopsStoreCalls pins that every request derives
// from the context the server installs, so a process that is shutting down does
// not leave object-store I/O running behind it.
func TestCancellingTheBaseContextStopsStoreCalls(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	stor, err := store.Repository(testRepo)
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	if err := stor.SetReference(plumbing.NewHashReference(testBranch, hashOf(1))); err != nil {
		t.Fatalf("premise: a write before shutdown: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	store.SetBaseContext(ctx)
	cancel()
	before := fake.Snapshot()
	if err := stor.SetReference(plumbing.NewHashReference(testBranch, hashOf(2))); !errors.Is(err, context.Canceled) {
		t.Fatalf("a write after shutdown: %v, want the cancellation", err)
	}
	// A handle that holds nothing has to ask the store, and cannot.
	unread, err := store.Repository("octocat/unread")
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	if _, err := unread.Reference(testBranch); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read after shutdown: %v, want the cancellation", err)
	}
	if spent := fake.Snapshot().Sub(before); spent.Put != 0 {
		t.Fatalf("a write after shutdown reached the store: %s", spent)
	}
}

// TestARepositoryIsCopiedRenamedAndDeletedWhole covers the repository lifecycle
// an application drives: a copy or rename carries all live keys, the source survives
// a copy and not a rename, and a handle opened afterwards sees what is there now
// rather than what its predecessor remembered.
func TestARepositoryIsCopiedRenamedAndDeletedWhole(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CompactAfterPacks = -1
	store := fake.store("prefix")
	source, err := store.Repository("octocat/source")
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	pack, hashes := pushPack(t, 40)
	if err := packfile.UpdateObjectStorage(source, bytes.NewReader(pack)); err != nil {
		t.Fatalf("push: %v", err)
	}
	// An object written through the API rides along, in the pack the reference
	// commit below carries.
	loose := storeBlob(t, source, "a written object rides along")
	tip := hashes[len(hashes)-1]
	if err := source.SetReference(plumbing.NewHashReference(testBranch, tip)); err != nil {
		t.Fatalf("set: %v", err)
	}
	// More references than a manifest carries inline, so that the manifest names
	// a snapshot and the copy has one to carry.
	tags := make([]ReferenceUpdate, 0, refChangeBound+1)
	for i := range refChangeBound + 1 {
		tags = append(tags, ReferenceUpdate{Name: plumbing.NewTagReferenceName(fmt.Sprintf("v%d", i)), New: tip})
	}
	push, err := source.(PushTransactor).BeginPush()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := push.Commit(tags, true); err != nil {
		t.Fatalf("tag: %v", err)
	}
	if len(fake.KeysWithPrefix("prefix/octocat/source/"+refSnapshotDirectory)) != 1 {
		t.Fatal("premise: the source's references were not folded into a snapshot")
	}
	sourceKeys := len(fake.KeysWithPrefix("prefix/octocat/source/"))
	fake.Put("prefix/octocat/source/objects/pack/unpublished.pack", []byte("unpublished"))

	holds := func(name string) error {
		stor, err := store.Repository(name)
		if err != nil {
			return err
		}
		ref, err := stor.Reference(testBranch)
		if err != nil {
			return err
		}
		if ref.Hash() != tip {
			t.Fatalf("%s: branch is %s, want %s", name, ref.Hash(), tip)
		}
		if _, err := store.ExistingRepository(name); err != nil {
			return err
		}
		if tagged, err := stor.Reference(plumbing.NewTagReferenceName("v7")); err != nil || tagged.Hash() != tip {
			t.Fatalf("%s: a reference of the snapshot is %v (%v), want %s", name, tagged, err, tip)
		}
		for _, hash := range append([]plumbing.Hash{loose}, hashes...) {
			if _, err := stor.EncodedObject(plumbing.AnyObject, hash); err != nil {
				return err
			}
		}
		return nil
	}

	// A handle on the destination from before the copy has seen it empty.
	stale, _ := store.Repository("octocat/copy")
	if err := stale.HasEncodedObject(tip); !errors.Is(err, plumbing.ErrObjectNotFound) {
		t.Fatalf("premise: %v", err)
	}
	before := fake.Snapshot()
	if err := store.CopyRepository("octocat/source", "octocat/copy"); err != nil {
		t.Fatalf("copy: %v", err)
	}
	// Copy the manifest's pack and snapshot keys and attempt the three optional
	// metadata keys. The client reads the manifest and the module listing.
	spent := fake.Snapshot().Sub(before)
	if spent.Get != 1 || spent.Head != 1 || spent.Put != 1 || spent.GetRanged != 0 || spent.List != 1 || spent.Copy != int64(sourceKeys-1+3) {
		t.Fatalf("copy request budget: %s", spent)
	}
	// A second copy must leave the published destination intact.
	before = fake.Snapshot()
	if err := store.CopyRepository("octocat/source", "octocat/copy"); !errors.Is(err, objstore.ErrConditionNotMet) {
		t.Fatalf("copy over an existing repository: %v", err)
	}
	if spent := fake.Snapshot().Sub(before); spent.Copy != 0 || spent.Put != 0 {
		t.Fatalf("copy attempted to overwrite the destination: %s", spent)
	}
	for _, name := range []string{"octocat/source", "octocat/copy"} {
		if err := holds(name); err != nil {
			t.Fatalf("after the copy, %s: %v", name, err)
		}
	}
	if got := len(fake.KeysWithPrefix("prefix/octocat/copy/")); got != sourceKeys {
		t.Fatalf("the copy has %d keys, the source %d", got, sourceKeys)
	}

	if err := store.RenameRepository("octocat/copy", "octocat/renamed"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := holds("octocat/renamed"); err != nil {
		t.Fatalf("after the rename: %v", err)
	}
	if err := store.RenameRepository("octocat/renamed", "octocat/renamed"); err != nil {
		t.Fatalf("rename to existing name: %v", err)
	}
	if err := holds("octocat/renamed"); err != nil {
		t.Fatalf("renaming to the same name lost data: %v", err)
	}
	if keys := fake.KeysWithPrefix("prefix/octocat/copy/"); len(keys) != 0 {
		t.Fatalf("the rename left %v behind", keys)
	}
	gone, _ := store.Repository("octocat/copy")
	if _, err := gone.Reference(testBranch); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("the renamed-away repository still resolves its branch: %v", err)
	}
	if _, err := store.ExistingRepository("octocat/copy"); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("the renamed-away repository still exists: %v", err)
	}
	if err := store.CopyRepository("octocat/copy", "octocat/from-nothing"); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("copying a repository that does not exist answered %v, want ErrNoManifest", err)
	}

	if err := store.DeleteRepository("octocat/source"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if keys := fake.KeysWithPrefix("prefix/octocat/source/"); len(keys) != 0 {
		t.Fatalf("the delete left %v behind", keys)
	}
	if err := holds("octocat/renamed"); err != nil {
		t.Fatalf("deleting the source damaged the renamed copy: %v", err)
	}
	for _, unsafe := range []string{"../escape", "octocat"} {
		if store.DeleteRepository(unsafe) == nil || store.CopyRepository(unsafe, "octocat/x") == nil || store.CopyRepository("octocat/renamed", unsafe) == nil {
			t.Fatalf("a lifecycle operation accepted the unsafe name %q", unsafe)
		}
	}
}

// TestCopyingARepositoryCopiesItsObjectsAtOnce pins that a rename's copies are
// in flight together rather than one after another: each is a round trip, and
// a repository of many packs made a rename wait out every one of them in turn.
// The hook holds the first copies until enough of them have arrived, so a
// serial copy fails here however fast the store answers.
func TestCopyingARepositoryCopiesItsObjectsAtOnce(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CompactAfterPacks = -1
	store := fake.store("prefix")
	handle, err := store.Repository("octocat/source")
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	source := handle.(*repository)
	for pack := range 8 {
		flushedBlobs(t, source, fmt.Sprintf("pack %d", pack), 2)
	}

	// A request is held inside the hook until enough others are held with it,
	// so what the hook counts is copies in flight at one moment, not copies
	// made. Only the first few are ever held, so a serial copy fails within a
	// few of the timeouts below rather than waiting one out per object.
	const together = 4
	var mu sync.Mutex
	holding, holds := 0, 0
	reached := make(chan struct{})
	var once sync.Once
	fake.SetOnRequest(func(method, key string) {
		if method != "PUT" || !strings.Contains(key, "octocat/destination/") {
			return
		}
		mu.Lock()
		hold := holds < together
		if hold {
			holds++
			holding++
			if holding >= together {
				once.Do(func() { close(reached) })
			}
		}
		mu.Unlock()
		if !hold {
			return
		}
		select {
		case <-reached:
		case <-time.After(2 * time.Second):
		}
		mu.Lock()
		holding--
		mu.Unlock()
	})
	t.Cleanup(func() { fake.SetOnRequest(nil) })

	if err := store.CopyRepository("octocat/source", "octocat/destination"); err != nil {
		t.Fatalf("copy: %v", err)
	}
	select {
	case <-reached:
	default:
		t.Fatalf("no %d of the copies were ever in flight together", together)
	}

	replica, err := fake.store("prefix").Repository("octocat/destination")
	if err != nil {
		t.Fatalf("destination: %v", err)
	}
	if _, err := replica.Reference(plumbing.HEAD); err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("the copy is not a repository: %v", err)
	}
}

func TestPreparedRenameFencesOldHandlesOnEveryReplica(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	source, err := store.Repository("octocat/source")
	if err != nil {
		t.Fatal(err)
	}
	initial := plumbing.NewSymbolicReference(plumbing.HEAD, testBranch)
	if err := source.SetReference(initial); err != nil {
		t.Fatal(err)
	}
	peer, err := fake.store("prefix").ExistingRepository("octocat/source")
	if err != nil {
		t.Fatal(err)
	}
	next := plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/changed")
	for _, cancel := range []bool{true, false} {
		if err := store.PrepareRename("octocat/source", "octocat/target"); err != nil {
			t.Fatal(err)
		}
		if err := peer.SetReference(next); !errors.Is(err, ErrRepositoryRenaming) {
			t.Fatalf("peer write during copy = %v, want rename error", err)
		}
		if ref, err := peer.Reference(plumbing.HEAD); err != nil || ref.Target() != initial.Target() {
			t.Fatalf("fenced source HEAD = %v, %v", ref, err)
		}
		if cancel {
			if err := store.CancelRename("octocat/source", "octocat/target"); err != nil {
				t.Fatal(err)
			}
			if err := peer.SetReference(initial); err != nil {
				t.Fatalf("peer write after cancelled move: %v", err)
			}
			if err := store.DeleteRepository("octocat/target"); err != nil {
				t.Fatal(err)
			}
		}
	}
	target, err := store.ExistingRepository("octocat/target")
	if err != nil {
		t.Fatal(err)
	}
	if err := target.SetReference(next); err != nil {
		t.Fatalf("write to destination: %v", err)
	}
	if err := store.DeleteRepository("octocat/source"); err != nil {
		t.Fatal(err)
	}
	replacement, err := store.Repository("octocat/source")
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.SetReference(initial); err != nil {
		t.Fatal(err)
	}
	if err := peer.SetReference(next); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("peer write to a replacement repository = %v, want missing manifest", err)
	}
	if ref, err := replacement.Reference(plumbing.HEAD); err != nil || ref.Target() != initial.Target() {
		t.Fatalf("replacement HEAD = %v, %v", ref, err)
	}
}

func TestOpenRepositoryAfterPeerReusesName(t *testing.T) {
	fake := newFakeS3(t)
	fake.clock = newTestClock()
	writer, reader := fake.store("prefix"), fake.store("prefix")
	first, err := writer.OpenOrInitRepository(testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.SetReference(plumbing.NewHashReference(testBranch, hashOf(1))); err != nil {
		t.Fatal(err)
	}
	stale, err := reader.ExistingRepository(testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.DeleteRepository(testRepo); err != nil {
		t.Fatal(err)
	}
	recreated, err := writer.OpenOrInitRepository(testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if err := recreated.SetReference(plumbing.NewHashReference(testBranch, hashOf(2))); err != nil {
		t.Fatal(err)
	}

	// An explicit open must see the replacement even when the previous
	// generation was checked inside the freshness window.
	opened, err := reader.ExistingRepository(testRepo)
	if err != nil || opened == stale {
		t.Fatalf("open after reuse: same handle = %t, error = %v", opened == stale, err)
	}
	if ref, err := opened.Reference(testBranch); err != nil || ref.Hash() != hashOf(2) {
		t.Fatalf("replacement branch = %v, %v", ref, err)
	}
	fake.clock.Advance(2 * reader.shared.opts.IndexFreshness)
	if _, err := stale.Reference(testBranch); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("previous handle read a replacement ref: %v", err)
	}
	if err := stale.SetReference(plumbing.NewHashReference(testBranch, hashOf(3))); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("previous handle could write a replacement ref: %v", err)
	}
	if err := opened.SetReference(plumbing.NewHashReference(testBranch, hashOf(4))); err != nil {
		t.Fatalf("new handle is not writable: %v", err)
	}
	if err := writer.DeleteRepository(testRepo); err != nil {
		t.Fatal(err)
	}
	reinitialized, err := reader.OpenOrInitRepository(testRepo)
	if err != nil || reinitialized == opened {
		t.Fatalf("initialize after peer deletion: same handle = %t, error = %v", reinitialized == opened, err)
	}
	if _, err := reinitialized.Reference(testBranch); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("reinitialized repository inherited the old branch: %v", err)
	}
}

func TestDeleteRepositoryUsesBoundedBatches(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	prefix := "prefix/" + testRepo + "/"
	for i := range 2030 {
		fake.Put(prefix+"objects/pack/"+hashOf(i).String(), []byte("x"))
	}
	fake.Put("prefix/octocat/other/config", []byte("keep"))
	before := fake.Snapshot()
	if err := store.DeleteRepository(testRepo); err != nil {
		t.Fatal(err)
	}
	if keys := fake.KeysWithPrefix("prefix/"); len(keys) != 1 || keys[0] != "prefix/octocat/other/config" {
		t.Fatalf("unexpected remaining keys: %d", len(keys))
	}
	if spent := fake.Snapshot().Sub(before); spent.List < 4 || spent.Delete != 4 {
		t.Fatalf("expected bounded batches with a fresh listing for each deletion: %s", spent)
	}
}

// TestAListingFollowsEveryPage proves the engine reads a listing to its end:
// the one a compaction takes of objects/, which must see every upload in the
// pack directory for the sweep to find the orphans among them. The fake pages at
// a thousand keys as the real service does, which is also what makes a
// listing's request count comparable to it.
func TestAListingFollowsEveryPage(t *testing.T) {
	fake := newFakeS3(t)
	const keys = 2500
	for i := range keys {
		fake.Put("prefix/"+testRepo+"/objects/pack/pack-"+hashOf(i).String()+".pack", []byte("x"))
	}
	stor := testPackedStorage(t, fake)
	before := fake.Snapshot()
	listed, err := stor.listObjects(t.Context())
	if err != nil || len(listed.packDirectory) != keys {
		t.Fatalf("listed %d keys of the pack directory (err %v), want %d", len(listed.packDirectory), err, keys)
	}
	if spent := fake.Snapshot().Sub(before); spent.List != 3 || spent.Total() != 3 {
		t.Fatalf("listing %d keys cost %s, want 3 pages of 1000", keys, spent)
	}
}

// TestOpenS3ReachesAnEndpointByURL covers the constructor an application uses:
// an endpoint URL, a region and credentials, which is all the fake needs too.
func TestOpenS3ReachesAnEndpointByURL(t *testing.T) {
	fake := newFakeS3(t)
	store, err := OpenS3(context.Background(), fake.URL(), "bucket", "prefix", Options{
		Credentials:       credentials.NewStaticV4("fake", "fake", ""),
		CacheDir:          t.TempDir(),
		CacheBytes:        -1,
		MemoryCacheBytes:  -1,
		DecodedCacheBytes: -1,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if opts := store.shared.opts; opts.CacheBytes != 0 || opts.MemoryCacheBytes != 0 || opts.DecodedCacheBytes != 0 {
		t.Fatalf("OpenS3 re-enabled disabled caches: %+v", opts)
	}
	stor, err := store.Repository(testRepo)
	if err != nil {
		t.Fatalf("repository: %v", err)
	}
	if err := stor.SetReference(plumbing.NewHashReference(testBranch, hashOf(1))); err != nil {
		t.Fatalf("set: %v", err)
	}
	if stored := storedManifest(t, fake); len(stored.Refs.Changes) != 1 || stored.Refs.Changes[0].Value != hashOf(1).String() {
		t.Fatalf("the manifest in the bucket holds %+v", stored.Refs)
	}
	if _, err := OpenS3(context.Background(), "http://bad host/", "bucket", "prefix", Options{}); err == nil {
		t.Fatal("an endpoint that is not a URL was accepted")
	}
}
