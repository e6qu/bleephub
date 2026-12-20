package gitstore

import (
	"bytes"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"

	"github.com/e6qu/bleephub/gitstore/objstore"
	"github.com/go-git/go-git/v5/plumbing"
	gitStorage "github.com/go-git/go-git/v5/storage"
)

const oldWiki = "octocat/source.wiki.git"
const newWiki = "octocat/target.wiki.git"

func TestRenameConfirmsLostManifestAcknowledgement(t *testing.T) {
	const target = "octocat/renamed"
	for _, key := range []string{manifestKey, "prefix/" + target + "/" + manifestName} {
		t.Run(key, func(t *testing.T) {
			fake := newFakeS3(t)
			store := fake.store("prefix")
			writer, err := store.OpenOrInitRepository(testRepo)
			if err != nil {
				t.Fatal(err)
			}
			hash := smallPush(t, writer, "a pack that must survive a lost rename acknowledgement")
			if err := writer.SetReference(plumbing.NewHashReference(testBranch, hash)); err != nil {
				t.Fatal(err)
			}
			bucket := &recoveryBucket{Bucket: store.Bucket(), loseManifestResponse: key}
			store.shared.bucket = bucket
			if err := store.RenameRepository(testRepo, target); err != nil || bucket.loseManifestResponse != "" {
				t.Fatalf("rename after the bucket applied the write at %s: %v", key, err)
			}
			moved, err := fake.store("prefix").ExistingRepository(target)
			if err != nil {
				t.Fatal(err)
			}
			resolvesTo(t, "after the failed acknowledgement", moved, testBranch, hash)
			if err := moved.HasEncodedObject(hash); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRenameRejectsDifferentDestinationAfterConditionalConflict(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	if _, err := store.OpenOrInitRepository(testRepo); err != nil {
		t.Fatal(err)
	}
	const target = "octocat/renamed"
	const targetKey = "prefix/" + target + "/" + manifestName
	other := storedManifest(t, fake)
	other.Generation = "competing-generation"
	data, err := other.encode()
	if err != nil {
		t.Fatal(err)
	}
	fake.SetOnRequest(func(method, key string) {
		if method == "PUT" && key == targetKey {
			fake.Put(targetKey, data)
		}
	})
	err = store.RenameRepository(testRepo, target)
	fake.SetOnRequest(nil)
	if !errors.Is(err, objstore.ErrConditionNotMet) {
		t.Fatalf("rename accepted a manifest from another publisher: %v", err)
	}
	if current, _ := fake.Get(targetKey); !bytes.Equal(current, data) {
		t.Fatal("rename changed the competing manifest")
	}
	if _, err := store.ExistingRepository(testRepo); err != nil {
		t.Fatalf("source was lost after the conflict: %v", err)
	}
}

func TestOptionalRenameConfirmsAbsentWikiFenceAfterLostAcknowledgement(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	bucket := &recoveryBucket{Bucket: store.Bucket(), loseManifestResponse: "prefix/" + oldWiki + "/" + manifestName}
	store.shared.bucket = bucket
	if err := store.PrepareOptionalRename(oldWiki, newWiki); err != nil || bucket.loseManifestResponse != "" {
		t.Fatalf("prepare absent wiki after losing fence acknowledgement: %v", err)
	}
	if _, err := store.ExistingRepository(newWiki); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("lost acknowledgement created a destination wiki: %v", err)
	}
	if _, err := store.OpenOrInitRepository(oldWiki); !errors.Is(err, ErrRepositoryRenaming) {
		t.Fatalf("source wiki initialization bypassed the applied fence: %v", err)
	}
}

func TestRenameSequenceBoundaryAllowsRecovery(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	writer, err := store.OpenOrInitRepository(testRepo)
	if err != nil {
		t.Fatal(err)
	}
	refs := make([]*plumbing.Reference, 0, refChangeBound+1)
	for i := range refChangeBound + 1 {
		hash := hashOf(i)
		refs = append(refs, plumbing.NewHashReference(plumbing.NewTagReferenceName(hash.String()), hash))
	}
	if err := writer.(*repository).SetReferences(refs); err != nil {
		t.Fatal(err)
	}
	const target = "octocat/renamed"
	source := storedManifest(t, fake)
	source.Sequence = math.MaxUint64 - 1
	data, err := source.encode()
	if err != nil {
		t.Fatal(err)
	}
	fake.Put(manifestKey, data)
	if err := store.PrepareRename(testRepo, target); !errors.Is(err, errManifestCounterExhausted) {
		t.Fatalf("rename using the last sequence: %v", err)
	}
	if current, _ := fake.Get(manifestKey); !bytes.Equal(current, data) {
		t.Fatal("rename used the last sequence and left a fence")
	}

	// An older mover could consume the last sequence by installing its fence.
	source.Sequence++
	source.RenameTarget = target
	data, err = source.encode()
	if err != nil {
		t.Fatal(err)
	}
	fake.Put(manifestKey, data)
	if err := store.CancelRename(testRepo, target); err != nil {
		t.Fatal(err)
	}
	thawed := storedManifest(t, fake)
	if thawed.Sequence != math.MaxUint64 || thawed.RenameTarget != "" {
		t.Fatalf("unexpected legacy manifest after cancellation: %+v", thawed)
	}
	if err := store.CopyRepository(testRepo, target); err != nil {
		t.Fatal(err)
	}
	destination, err := store.ExistingRepository(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := destination.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, testBranch)); err != nil {
		t.Fatalf("new destination generation inherited the exhausted counter: %v", err)
	}
	resolvesTo(t, "from the copied snapshot", destination, refs[0].Name(), refs[0].Hash())
	held, err := destination.(*repository).manifests.held()
	if err != nil {
		t.Fatal(err)
	}
	if sequence, ok := refSnapshotSequence(held.manifest.Refs.Snapshot); !ok || sequence != 1 {
		t.Fatalf("copied snapshot did not start at the new generation's sequence: %q", held.manifest.Refs.Snapshot)
	}
}

func TestCancelRenameThawsRootWhenChildCannotBeRead(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	const target = "octocat/renamed"
	parent, err := store.OpenOrInitRepository(testRepo)
	if err != nil {
		t.Fatal(err)
	}
	ref := plumbing.NewSymbolicReference(plumbing.HEAD, testBranch)
	child, err := parent.Module("child")
	if err != nil {
		t.Fatal(err)
	}
	if err := child.SetReference(ref); err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareRename(testRepo, target); err != nil {
		t.Fatal(err)
	}
	fake.SetFailOn(func(method, key string) bool {
		return method == "GET" && key == "prefix/"+testRepo+"/modules/child/"+manifestName
	})
	err = store.CancelRename(testRepo, target)
	fake.SetFailOn(nil)
	if err == nil {
		t.Fatal("cancel succeeded while a child remains fenced")
	}
	if err := parent.SetReference(ref); err != nil {
		t.Fatalf("child error prevented clearing the root fence: %v", err)
	}
	if err := child.SetReference(ref); !errors.Is(err, ErrRepositoryRenaming) {
		t.Fatalf("child write before retry cleared its fence: %v", err)
	}
	if err := store.CancelRename(testRepo, target); err != nil {
		t.Fatal(err)
	}
	if err := child.SetReference(ref); err != nil {
		t.Fatalf("child write after retry: %v", err)
	}
}

func TestOptionalRenameFencesAnUninitializedWiki(t *testing.T) {
	fake := newFakeS3(t)
	mover := fake.store("prefix")
	peer := fake.store("prefix")
	unopened, err := peer.Repository(oldWiki)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unopened.Reference(plumbing.HEAD); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("read before first creation: %v", err)
	}

	if err := mover.PrepareOptionalRename(oldWiki, newWiki); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.OpenOrInitRepository(oldWiki); !errors.Is(err, ErrRepositoryRenaming) {
		t.Fatalf("first open during rename = %v, want rename error", err)
	}
	ref := plumbing.NewSymbolicReference(plumbing.HEAD, testBranch)
	if err := unopened.SetReference(ref); !errors.Is(err, ErrRepositoryRenaming) {
		t.Fatalf("first write using cached absence = %v, want rename error", err)
	}
	if _, err := mover.ExistingRepository(newWiki); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("destination for an absent wiki = %v, want no manifest", err)
	}

	if err := mover.CancelRename(oldWiki, newWiki); err != nil {
		t.Fatal(err)
	}
	if err := unopened.SetReference(ref); err != nil {
		t.Fatalf("first write after cancellation: %v", err)
	}
}

func TestOptionalRenameCopiesWikiInitializedBeforeTheFence(t *testing.T) {
	fake := newFakeS3(t)
	mover := fake.store("prefix")
	peer := fake.store("prefix")
	fencing, resume := make(chan struct{}), make(chan struct{})
	fake.SetOnRequest(func(method, key string) {
		if method == "PUT" && key == "prefix/"+oldWiki+"/"+manifestName {
			fake.SetOnRequest(nil)
			close(fencing)
			<-resume
		}
	})
	defer fake.SetOnRequest(nil)
	finished := make(chan error, 1)
	go func() { finished <- mover.PrepareOptionalRename(oldWiki, newWiki) }()
	select {
	case <-fencing:
	case err := <-finished:
		t.Fatalf("move returned before its first fence attempt: %v", err)
	}
	release := sync.OnceFunc(func() { close(resume) })
	defer release()

	wiki, err := peer.OpenOrInitRepository(oldWiki)
	if err != nil {
		t.Fatal(err)
	}
	hash := smallPush(t, wiki, "first wiki edit")
	if err := wiki.SetReference(plumbing.NewHashReference(testBranch, hash)); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	copied, err := mover.ExistingRepository(newWiki)
	if err != nil {
		t.Fatal(err)
	}
	resolvesTo(t, "wiki opened before the fence", copied, testBranch, hash)
	if err := copied.HasEncodedObject(hash); err != nil {
		t.Fatalf("first acknowledged wiki object missing in the copy: %v", err)
	}
}

func TestRenameDoesNotPublishAfterPartialCopy(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	const source, target = "octocat/source", "octocat/target"
	const targetPacks = "prefix/" + target + "/objects/pack/"
	parent, err := store.OpenOrInitRepository(source)
	if err != nil {
		t.Fatal(err)
	}
	smallPush(t, parent, "an object whose sidecar copy will fail")
	fake.SetFailOn(func(method, key string) bool {
		return method == "PUT" && strings.HasPrefix(key, targetPacks) && strings.HasSuffix(key, sidecarSuffix)
	})
	err = store.PrepareRename(source, target)
	fake.SetFailOn(nil)
	if err == nil {
		t.Fatal("move succeeded with a failed sidecar copy")
	}
	if keys := fake.KeysWithPrefix(targetPacks); len(keys) != 1 || !strings.HasSuffix(keys[0], ".pack") {
		t.Fatalf("expected the pack copy to survive independently of the failed sidecar: %v", keys)
	}
	if _, err := fake.store("prefix").ExistingRepository(target); !errors.Is(err, ErrNoManifest) {
		t.Fatalf("partial copy was published: %v", err)
	}
	if err := store.CancelRename(source, target); err != nil {
		t.Fatal(err)
	}
	if err := parent.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, testBranch)); err != nil {
		t.Fatalf("source write after cancelling a partial copy: %v", err)
	}
}

func TestRepositoryMovePreservesModuleTree(t *testing.T) {
	fake := newFakeS3(t)
	store := fake.store("prefix")
	const source, target = "octocat/source", "octocat/target"
	parent, err := store.OpenOrInitRepository(source)
	if err != nil {
		t.Fatal(err)
	}
	module, err := parent.Module("vendor/lib")
	if err != nil {
		t.Fatal(err)
	}
	child, err := module.Module("deps/deeper")
	if err != nil {
		t.Fatal(err)
	}
	var hashes []plumbing.Hash
	for _, entry := range []gitStorage.Storer{module, child} {
		hash := smallPush(t, entry, "pack for "+strings.Repeat("x", len(hashes)+1))
		hashes = append(hashes, hash)
		if err := entry.SetReference(plumbing.NewHashReference(testBranch, hash)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PrepareRename(source, target); err != nil {
		t.Fatal(err)
	}
	if err := child.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, testBranch)); !errors.Is(err, ErrRepositoryRenaming) {
		t.Fatalf("child write during prepared move = %v, want rename error", err)
	}
	if err := store.CancelRename(source, target); err != nil {
		t.Fatal(err)
	}
	if err := child.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, testBranch)); err != nil {
		t.Fatalf("child write after cancelled move: %v", err)
	}
	if err := store.DeleteRepository(target); err != nil {
		t.Fatal(err)
	}

	if err := store.RenameRepository(source, target); err != nil {
		t.Fatal(err)
	}
	if keys := fake.KeysWithPrefix("prefix/" + source + "/"); len(keys) != 0 {
		t.Fatalf("source keys survived move: %v", keys)
	}
	moved, err := fake.store("prefix").ExistingRepository(target)
	if err != nil {
		t.Fatal(err)
	}
	movedModule, err := moved.Module("vendor/lib")
	if err != nil {
		t.Fatal(err)
	}
	movedChild, err := movedModule.Module("deps/deeper")
	if err != nil {
		t.Fatal(err)
	}
	for i, entry := range []gitStorage.Storer{movedModule, movedChild} {
		resolvesTo(t, "after moving a module", entry, testBranch, hashes[i])
		if err := entry.HasEncodedObject(hashes[i]); err != nil {
			t.Fatalf("module %d lost its pack: %v", i, err)
		}
	}
}
