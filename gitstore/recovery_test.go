package gitstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e6qu/bleephub/gitstore/objstore"
	"github.com/go-git/go-git/v5/plumbing"
)

var errInterruptedDelete = errors.New("delete interrupted before reaching the bucket")

type durableEvent struct {
	Operation string          `json:"operation"`
	Key       string          `json:"key"`
	Manifest  json.RawMessage `json:"manifest,omitempty"`
}

// recoveryBucket records actual successful writes and deletes through the
// Bucket interface. The injected lost response happens after publication.
type recoveryBucket struct {
	objstore.Bucket
	mu                   sync.Mutex
	events               []durableEvent
	loseManifestResponse string
	manifestResponseErr  error
	failDelete           string
}

func (b *recoveryBucket) record(operation, key string, manifest json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, durableEvent{operation, strings.TrimPrefix(key, "prefix/"+testRepo+"/"), manifest})
}

func (b *recoveryBucket) Put(ctx context.Context, key string, body io.Reader, size int64, condition objstore.Condition, metadata objstore.Metadata) (objstore.Version, error) {
	var manifest bytes.Buffer
	if key == manifestKey {
		body = io.TeeReader(body, &manifest)
	}
	version, err := b.Bucket.Put(ctx, key, body, size, condition, metadata)
	if err != nil {
		return version, err
	}
	b.record("put", key, manifest.Bytes())
	if key == b.loseManifestResponse {
		b.loseManifestResponse = ""
		if b.manifestResponseErr != nil {
			return "", b.manifestResponseErr
		}
		return "", objstore.ErrConditionNotMet
	}
	return version, nil
}

func TestManifestCommitConfirmsLostResponse(t *testing.T) {
	for name, putErr := range map[string]error{"conditional retry": objstore.ErrConditionNotMet, "disconnected": io.ErrUnexpectedEOF} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeS3(t)
			store := fake.store("prefix")
			bucket := &recoveryBucket{Bucket: store.Bucket(), manifestResponseErr: putErr}
			store.shared.bucket = bucket
			writer, err := store.Repository(testRepo)
			if err != nil {
				t.Fatal(err)
			}
			oldRef := plumbing.NewHashReference(testBranch, hashOf(0))
			if err := writer.SetReference(oldRef); err != nil {
				t.Fatal(err)
			}
			bucket.loseManifestResponse = manifestKey
			writes := countManifestWrites(fake)
			if err := writer.CheckAndSetReference(plumbing.NewHashReference(testBranch, hashOf(1)), oldRef); err != nil {
				t.Fatalf("confirm conditional reference update: %v", err)
			}
			if got := writes(); got != 1 || bucket.loseManifestResponse != "" {
				t.Fatalf("confirmed update made %d manifest writes, want one with its response lost", got)
			}
			resolvesTo(t, "from a fresh replica", testPackedStorage(t, fake), testBranch, hashOf(1))
		})
	}
}

func (b *recoveryBucket) Delete(ctx context.Context, key string) error {
	if key == b.failDelete {
		b.failDelete = ""
		return errInterruptedDelete
	}
	if err := b.Bucket.Delete(ctx, key); err != nil {
		return err
	}
	b.record("delete", key, nil)
	return nil
}

func (b *recoveryBucket) DeleteMany(ctx context.Context, keys []string) error {
	successful := make([]string, 0, len(keys))
	var partial error
	for _, key := range keys {
		if key == b.failDelete {
			b.failDelete = ""
			partial = errInterruptedDelete
		} else {
			successful = append(successful, key)
		}
	}
	if err := b.Bucket.DeleteMany(ctx, successful); err != nil {
		return err
	}
	for _, key := range successful {
		b.record("delete", key, nil)
	}
	return partial
}

func TestStorageRecoveryTrace(t *testing.T) {
	fake := newFakeS3(t)
	fake.clock = newTestClock()
	fake.opts.CacheBytes = -1
	fake.opts.MemoryCacheBytes = -1
	fake.opts.CompactAfterPacks = -1
	bucket := &recoveryBucket{Bucket: fake.store("prefix").Bucket()}
	replica := func() *repository {
		store := fake.store("prefix")
		store.shared.bucket = bucket
		handle, err := store.Repository(testRepo)
		if err != nil {
			t.Fatal(err)
		}
		return handle.(*repository)
	}

	writer := replica()
	var hashes []plumbing.Hash
	want := make(map[plumbing.Hash]string)
	for i := range 4 {
		body := strings.Repeat("x", i+2)
		hash := smallPush(t, writer, body)
		hashes = append(hashes, hash)
		want[hash] = body + "\x00blob"
	}
	refs := make([]*plumbing.Reference, 0, refChangeBound+1)
	for i := range refChangeBound + 1 {
		refs = append(refs, plumbing.NewHashReference(plumbing.NewTagReferenceName(hashOf(i).String()), hashes[0]))
	}
	if err := writer.SetReferences(refs); err != nil {
		t.Fatal(err)
	}

	bucket.loseManifestResponse = manifestKey
	if _, err := writer.Compact(t.Context()); err != nil || bucket.loseManifestResponse != "" {
		t.Fatalf("compact with an accepted manifest and a lost response: %v", err)
	}
	committed := storedManifest(t, fake)
	if len(committed.Packs) != 1 || len(committed.Retired) < 2 || committed.Refs.Snapshot == "" {
		t.Fatalf("expected one merged pack, retired inputs and a folded snapshot: %+v", committed)
	}

	reader := replica()
	if got := readObjects(t, reader, hashes); !maps.Equal(got, want) {
		t.Fatalf("pack contents after the lost response: %v, want %v", got, want)
	}
	resolvesTo(t, "after the lost response", reader, refs[0].Name(), hashes[0])

	fake.clock.Advance(retiredPackGrace + time.Minute)
	retired := committed.Retired[0].Name
	packKey := "prefix/" + testRepo + "/objects/pack/" + retired
	bucket.failDelete = packKey + sidecarSuffix
	if _, err := reader.Compact(t.Context()); !errors.Is(err, errInterruptedDelete) {
		t.Fatalf("compaction with a partial deletion: %v", err)
	}
	if _, found := fake.Get(packKey + ".pack"); found {
		t.Fatal("the first half of the delete did not reach the bucket")
	}
	if _, found := fake.Get(packKey + sidecarSuffix); !found {
		t.Fatal("the second half of the delete should have been interrupted")
	}
	if len(storedManifest(t, fake).Retired) != len(committed.Retired) {
		t.Fatal("the interrupted sweep discarded its recovery record")
	}

	reader = replica()
	beforeRecovery := fake.Snapshot()
	if _, err := reader.Compact(t.Context()); err != nil {
		t.Fatalf("retry interrupted cleanup from a new replica: %v", err)
	}
	if spent := fake.Snapshot().Sub(beforeRecovery); spent.Delete != 2 {
		t.Fatalf("reclaiming %d retired packs used %d delete requests, want one batch per artifact type", len(committed.Retired), spent.Delete)
	}
	if len(storedManifest(t, fake).Retired) != 0 {
		t.Fatal("recovered sweep did not clear the retirement records")
	}
	if _, found := fake.Get(packKey + sidecarSuffix); found {
		t.Fatal("recovered sweep left the sidecar")
	}
	if got := readObjects(t, reader, hashes); !maps.Equal(got, want) {
		t.Fatalf("pack contents after resumed reclamation: %v, want %v", got, want)
	}
	resolvesTo(t, "after interrupted reclamation", reader, refs[0].Name(), hashes[0])

	if path := os.Getenv("BLEEPHUB_STORAGE_TRACE"); path != "" {
		trace, err := json.MarshalIndent(bucket.events, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, trace, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManifestSequenceCannotWrap(t *testing.T) {
	fake := newFakeS3(t)
	source := testPackedStorage(t, fake)
	if err := Init(source); err != nil {
		t.Fatal(err)
	}
	exhausted := storedManifest(t, fake)
	exhausted.Sequence = math.MaxUint64
	data, err := exhausted.encode()
	if err != nil {
		t.Fatal(err)
	}
	fake.Put(manifestKey, data)

	store := fake.store("prefix")
	replica, err := store.ExistingRepository(testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if err := replica.SetReference(plumbing.NewHashReference(testBranch, hashOf(0))); !errors.Is(err, errManifestCounterExhausted) {
		t.Fatalf("reference write at the last sequence: %v", err)
	}
	if err := store.PrepareRename(testRepo, "octocat/renamed"); !errors.Is(err, errManifestCounterExhausted) {
		t.Fatalf("rename at the last sequence: %v", err)
	}
	if current, _ := fake.Get(manifestKey); !bytes.Equal(current, data) {
		t.Fatal("an exhausted sequence allowed a manifest change")
	}
}

func TestPackEpochCannotWrapDuringReclamation(t *testing.T) {
	fake := newFakeS3(t)
	fake.clock = newTestClock()
	if err := Init(testPackedStorage(t, fake)); err != nil {
		t.Fatal(err)
	}
	exhausted := storedManifest(t, fake)
	exhausted.PackEpoch = math.MaxUint64
	data, err := exhausted.encode()
	if err != nil {
		t.Fatal(err)
	}
	fake.Put(manifestKey, data)
	replica := testPackedStorage(t, fake)
	pack, _ := pushPack(t, 2)
	pushThrough(t, replica, pack).Abort()
	fake.clock.Advance(retiredPackGrace + time.Minute)
	if _, err := replica.Compact(t.Context()); !errors.Is(err, errManifestCounterExhausted) {
		t.Fatalf("sweep with an exhausted epoch: %v", err)
	}
	if current, _ := fake.Get(manifestKey); !bytes.Equal(current, data) {
		t.Fatal("an exhausted epoch allowed a manifest change")
	}
	if keys := packKeys(fake, ".pack"); len(keys) != 1 {
		t.Fatalf("reclamation deleted the upload without a fence: %v", keys)
	}
}
