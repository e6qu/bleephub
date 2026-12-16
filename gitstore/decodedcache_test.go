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
