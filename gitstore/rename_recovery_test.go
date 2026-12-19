package gitstore

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	gitStorage "github.com/go-git/go-git/v5/storage"
)

const oldWiki = "octocat/source.wiki.git"
const newWiki = "octocat/target.wiki.git"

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
