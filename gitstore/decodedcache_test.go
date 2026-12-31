package gitstore

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
)

func TestDecodedCacheLimitsAllRepositoryHandlesTogether(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.DecodedCacheBytes = decodedEntryBytes + 1024
	store := fake.store("shared-decoded-budget")
	open := func(name string) *repository {
		t.Helper()
		stor, err := store.Repository(name)
		if err != nil {
			t.Fatal(err)
		}
		return stor.(*repository)
	}
	first := open("octocat/first")
	second := open("octocat/second")
	firstID := writeBlob(t, first, strings.Repeat("a", 1024))
	if err := first.FlushObjects(); err != nil {
		t.Fatal(err)
	}
	if _, err := first.EncodedObject(plumbing.BlobObject, firstID); err != nil {
		t.Fatal(err)
	}
	if _, ok := first.objectCache.Get(firstID); !ok {
		t.Fatal("first repository did not cache its object")
	}
	if err := second.HasEncodedObject(firstID); !errors.Is(err, plumbing.ErrObjectNotFound) {
		t.Fatalf("second repository lookup for the first repository's object: %v", err)
	}

	secondID := writeBlob(t, second, strings.Repeat("b", 1024))
	if err := second.FlushObjects(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.EncodedObject(plumbing.BlobObject, secondID); err != nil {
		t.Fatal(err)
	}
	if _, ok := second.objectCache.Get(secondID); !ok {
		t.Fatal("second repository did not cache its object")
	}
	if _, ok := first.objectCache.Get(firstID); ok {
		t.Fatal("the first cached object survived the shared budget eviction")
	}
	if got := readObjects(t, first, []plumbing.Hash{firstID})[firstID]; got != strings.Repeat("a", 1024)+"\x00blob" {
		t.Fatal("the evicted object could not be decoded again")
	}
}

func TestAbortedPushDiscardsDecodedObjectsAndRefusesAnotherPack(t *testing.T) {
	fake := newFakeS3(t)
	stor := testPackedStorage(t, fake)
	pack, hashes := pushPack(t, 3)
	push := pushThrough(t, stor, pack)
	t.Cleanup(push.Abort)
	tip := hashes[len(hashes)-1]
	object, err := push.EncodedObject(plumbing.CommitObject, tip)
	if err != nil {
		t.Fatal(err)
	}
	scope := push.(*pushTransaction).decoded
	push.Abort()
	// A decoder that acquired the quarantine before abort may finish late.
	scope.Put(object)
	if _, held := scope.Get(tip); held {
		t.Fatal("an ended quarantine admitted a late decoded object")
	}
	if err := push.HasEncodedObject(tip); !errors.Is(err, plumbing.ErrObjectNotFound) {
		t.Fatalf("the aborted transaction can still see the pushed object: %v", err)
	}
	if _, err := push.PackfileWriter(); !errors.Is(err, errPushEnded) {
		t.Fatalf("the aborted transaction accepted another pack: %v", err)
	}
}
