package gitstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/e6qu/bleephub/gitstore/objstore"
	"github.com/go-git/go-git/v5/plumbing"
	gitStorage "github.com/go-git/go-git/v5/storage"
)

func TestSmallMemoryOnlyPackCacheKeepsNonadjacentRanges(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CacheBytes = -1
	fake.opts.MemoryCacheBytes = 1 << 20
	stor := testPackedStorage(t, fake)
	body := bytes.Repeat([]byte("git data"), 1<<18)
	extents := stor.manifests.extents("sample.pack", int64(len(body)))
	fake.Put(extents.key, body)
	fake.Reset()
	for range 3 {
		for _, offset := range []int64{0, 1 << 20} {
			got, err := extents.readRange(offset, 8)
			if err != nil || !bytes.Equal(got, body[offset:offset+8]) {
				t.Fatalf("read at %d: %q, %v", offset, got, err)
			}
		}
	}
	counts := fake.Snapshot()
	if counts.GetRanged != 2 || counts.BytesDown > fake.opts.MemoryCacheBytes/2 {
		t.Fatalf("six sparse reads should fetch only two small ranges: %s", counts)
	}
}

func TestObjectReadAheadIsScopedToTheFetchView(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CacheBytes, fake.opts.MemoryCacheBytes, fake.opts.ChunkBytes = -1, 1024, 256
	fake.opts.DecodedCacheBytes = -1
	writer := testPackedStorage(t, fake)
	hashes := seedObjects(t, writer, 16)
	reader := testPackedStorage(t, fake)
	state, err := reader.manifests.held()
	if err != nil || len(state.packs) != 1 || state.packs[0].pack.lastDemand == nil {
		t.Fatalf("expected one pack eligible for read-ahead: %v", err)
	}
	lastDemand := state.packs[0].pack.lastDemand
	if _, err := reader.EncodedObject(plumbing.AnyObject, hashes[0]); err != nil {
		t.Fatal(err)
	}
	if lastDemand.Load() != 0 {
		t.Fatal("a point lookup advanced the fetch's read-ahead cursor")
	}
	fetch := WithPackReadAhead(reader)
	if _, err := fetch.EncodedObject(plumbing.AnyObject, hashes[0]); err != nil {
		t.Fatal(err)
	}
	if lastDemand.Load() == 0 {
		t.Fatal("the fetch view did not enable pack read-ahead")
	}
	if _, ok := fetch.(PackSource); !ok {
		t.Fatal("the fetch view dropped stored-pack reuse support")
	}
}

func TestMemoryOnlyPackReadsCoalesceAdjacentExtents(t *testing.T) {
	const chunk = 256
	for _, direction := range []int{1, -1} {
		t.Run(fmt.Sprint(direction), func(t *testing.T) {
			fake := newFakeS3(t)
			fake.opts.CacheBytes, fake.opts.MemoryCacheBytes, fake.opts.ChunkBytes = -1, 4*chunk, chunk
			stor := testPackedStorage(t, fake)
			body := make([]byte, 8*chunk-7)
			for i := range body {
				body[i] = byte(i / chunk)
			}
			extents := stor.manifests.extents("sample.pack", int64(len(body)))
			fake.Put(extents.key, body)
			fake.Reset()
			for i := range 8 {
				index := i
				if direction < 0 {
					index = 7 - i
				}
				data, err := extents.extent(int64(index))
				if err != nil || !bytes.Equal(data, body[index*chunk:min((index+1)*chunk, len(body))]) {
					t.Fatalf("extent %d: %d bytes, %v", index, len(data), err)
				}
			}
			if counts := fake.Snapshot(); counts.GetRanged != 5 || counts.BytesDown != int64(len(body)) {
				t.Fatalf("eight adjacent extents should take five range requests: %s", counts)
			}
			if cache := stor.shared.packCache(); cache.hotBytes > fake.opts.MemoryCacheBytes || len(cache.hot) > 4 {
				t.Fatalf("read-ahead exceeded the cache budget: %d bytes across %d extents", cache.hotBytes, len(cache.hot))
			}
		})
	}
}

type shortReadAheadBucket struct {
	objstore.Bucket
	chunk int64
	short int
}

func (b *shortReadAheadBucket) GetRange(ctx context.Context, key string, offset, length int64) (io.ReadCloser, objstore.Info, error) {
	if length > b.chunk {
		b.short++
		length = b.chunk
	}
	return b.Bucket.GetRange(ctx, key, offset, length)
}

func TestShortReadAheadFallsBackToDemand(t *testing.T) {
	const chunk = 256
	fake := newFakeS3(t)
	fake.opts.CacheBytes, fake.opts.MemoryCacheBytes, fake.opts.ChunkBytes = -1, 4*chunk, chunk
	fake.opts.BreakerThreshold = 1
	stor := testPackedStorage(t, fake)
	bucket := &shortReadAheadBucket{Bucket: stor.shared.bucket, chunk: chunk}
	stor.shared.bucket = bucket
	body := make([]byte, 5*chunk)
	body[chunk], body[2*chunk] = 1, 2
	extents := stor.manifests.extents("sample.pack", int64(len(body)))
	fake.Put(extents.key, body)
	for index := range 3 {
		if got, err := extents.readRange(int64(index*chunk), 1); err != nil || len(got) != 1 || got[0] != byte(index) {
			t.Fatalf("read %d after a short speculative response: %v, %v", index, got, err)
		}
	}
	if bucket.short == 0 {
		t.Fatal("the test did not interrupt a read-ahead request")
	}
}

func TestOversizedPackPublicationKeepsCachedExtents(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CacheBytes = 512
	fake.opts.MemoryCacheBytes = 512
	fake.opts.ChunkBytes = 256
	stor := testPackedStorage(t, fake)
	cache := stor.shared.packCache()
	bucket := stor.shared.bucket.Name()
	keep := bytes.Repeat([]byte("k"), int(fake.opts.ChunkBytes))
	name := cacheKey(bucket, "existing.pack", fake.opts.ChunkBytes, 0)
	cache.store(name, keep)

	body := bytes.Repeat([]byte("p"), 4096)
	built := &builtPack{stagingDir: t.TempDir(), packFile: "staged.pack", packSize: int64(len(body))}
	if err := os.WriteFile(filepath.Join(built.stagingDir, built.packFile), body, 0o600); err != nil {
		t.Fatal(err)
	}
	stor.seedPackCache(stor.manifests.extents("new.pack", built.packSize), built)
	if got := cache.load(name, int64(len(keep))); !bytes.Equal(got, keep) {
		t.Fatalf("oversized publication evicted an existing extent (%d bytes)", len(got))
	}
}

func TestStoredPackStreamsFromBucketAfterScratchLoss(t *testing.T) {
	fake := newFakeS3(t)
	scratch := t.TempDir()
	fake.opts.CacheDir = filepath.Join(scratch, "cache")
	fake.opts.StagingDir = filepath.Join(scratch, "staging")
	fake.opts.CacheBytes = -1
	fake.opts.MemoryCacheBytes = 512
	fake.opts.ChunkBytes = 256
	stor := testPackedStorage(t, fake)
	hashes := seedObjects(t, stor, 40)
	if _, err := os.Stat(fake.opts.StagingDir); err != nil {
		t.Fatalf("staging directory: %v", err)
	}
	if err := os.RemoveAll(scratch); err != nil {
		t.Fatal(err)
	}

	fresh := testPackedStorage(t, fake)
	ref, err := fresh.Reference("refs/heads/main")
	if err != nil || ref.Hash() != hashes[len(hashes)-1] {
		t.Fatalf("cold reference = %v, %v", ref, err)
	}
	packs, err := fresh.StoredPacks(t.Context())
	if err != nil || len(packs) != 1 {
		t.Fatalf("published packs = %v, %v", packs, err)
	}
	pack := packs[0]
	if pack.Size <= fake.opts.MemoryCacheBytes || pack.Size <= fake.opts.ChunkBytes {
		t.Fatalf("fixture pack is too small to exercise streaming: %d bytes", pack.Size)
	}
	key := packKeys(fake, ".pack")[0]
	want := mustGet(t, fake, key)
	fake.Reset()
	var got bytes.Buffer
	if err := ReadStoredPack(t.Context(), fresh, pack, func(reader io.Reader) error {
		_, err := io.Copy(&got, reader)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatal("pack from cold replica differs from the committed pack")
	}
	if counts := fake.Snapshot(); counts.GetRanged != 1 || counts.Get != 0 {
		t.Fatalf("streaming a pack should take one ranged request: %s", counts)
	}
	if _, err := fresh.EncodedObject(plumbing.AnyObject, hashes[0]); err != nil {
		t.Fatalf("read a random object with disk cache disabled: %v", err)
	}
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read recreated disposable scratch: %v", err)
	}

	fake.Put(key, want[:len(want)-1])
	err = ReadStoredPack(t.Context(), fresh, pack, func(io.Reader) error {
		t.Fatal("started copying a pack with a size that disagrees with the manifest")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "manifest lists") {
		t.Fatalf("stream of truncated pack: %v", err)
	}
}

func TestStoredPackStreamsWhenBothCacheTiersAreTooSmall(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CacheBytes, fake.opts.MemoryCacheBytes, fake.opts.ChunkBytes = 512, 512, 256
	stor := testPackedStorage(t, fake)
	seedObjects(t, stor, 40)
	packs, err := stor.StoredPacks(t.Context())
	if err != nil || len(packs) != 1 || packs[0].Size <= 512 {
		t.Fatalf("expected one pack bigger than either cache: %v, %v", packs, err)
	}
	before := fake.Snapshot()
	err = ReadStoredPack(t.Context(), stor, packs[0], func(reader io.Reader) error {
		_, err := io.Copy(io.Discard, reader)
		return err
	})
	if spent := fake.Snapshot().Sub(before); err != nil || spent.GetRanged != 1 {
		t.Fatalf("stream a pack that exceeds the cache budgets: %s, %v", spent, err)
	}
}

func TestStoredPackCancellationReleasesRangeWaiter(t *testing.T) {
	fake := newFakeS3(t)
	writer := testPackedStorage(t, fake)
	seedObjects(t, writer, 5)
	fake.opts.CacheDir = t.TempDir()
	reader := testPackedStorage(t, fake)
	packs, err := reader.StoredPacks(t.Context())
	if err != nil || len(packs) != 1 {
		t.Fatalf("expected one cold pack: %v, %v", packs, err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	releaseFetch := sync.OnceFunc(func() { close(release) })
	defer releaseFetch()
	onEnter := sync.OnceFunc(func() { close(entered) })
	fake.SetOnRequest(func(method, key string) {
		if method == "GET" && strings.HasSuffix(key, ".pack") {
			onEnter()
			<-release
		}
	})
	t.Cleanup(func() { fake.SetOnRequest(nil) })
	cancelled, cancel := context.WithCancel(t.Context())
	defer cancel()
	ranged, err := reader.OpenPack(cancelled, packs[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		releaseFetch()
		_ = ranged.Close()
	}()
	done := make(chan error, 1)
	go func() {
		done <- ReadStoredPack(cancelled, reader, packs[0], func(stream io.Reader) error {
			var buffer [1]byte
			_, err := io.ReadFull(stream, buffer[:])
			return err
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("pack reader never started its range request")
	}
	cancel()
	rangedDone := make(chan error, 1)
	go func() {
		var buffer [1]byte
		_, err := ranged.ReadAt(buffer[:], 0)
		rangedDone <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled reader returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled pack read kept waiting for a shared range fetch")
	}
	select {
	case err := <-rangedDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled ranged reader returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled ranged reader kept waiting for a shared range fetch")
	}
	releaseFetch()
	if err := ReadStoredPack(t.Context(), reader, packs[0], func(stream io.Reader) error {
		_, err := io.Copy(io.Discard, stream)
		return err
	}); err != nil {
		t.Fatalf("another reader could not finish the pack: %v", err)
	}
}

// TestRangedReadsTransferOnlyTheExtentTouched is the read-amplification claim:
// reading one object from a packed repo must cost the extent that holds it, not
// the whole pack, or every blob would drag the whole monorepo across the wire.
// The extent size is turned down so the pack is many extents long; the pinned ratio holds at any scale.
func TestRangedReadsTransferOnlyTheExtentTouched(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.ChunkBytes = 4096
	stor := testPackedStorage(t, fake)
	hashes := seedObjects(t, stor, 4000)
	packBytes := 0
	for _, key := range packKeys(fake, ".pack") {
		body, _ := fake.Get(key)
		packBytes = len(body)
	}
	if packBytes == 0 {
		t.Fatal("no packfile was published")
	}

	clearPackCache(t, fake.opts.CacheDir)
	fresh := testPackedStorage(t, fake)
	fake.Reset()
	if _, err := fresh.EncodedObject(plumbing.AnyObject, hashes[3]); err != nil {
		t.Fatalf("read one object: %v", err)
	}
	counts := fake.Snapshot()
	if counts.Get != 1 {
		t.Fatalf("reading one object issued %d whole-object GETs, want the manifest and ranged reads only", counts.Get)
	}
	if counts.GetRanged == 0 {
		t.Fatal("reading one object issued no ranged read")
	}
	// The sidecar is bounded by its own size — the read goes to the index, in
	// extents — and only the packfile traffic must not scale with the pack.
	packTraffic := counts.BytesDown - sidecarBytesStored(fake)
	if packTraffic >= int64(packBytes)/4 {
		t.Fatalf("reading one object pulled %d bytes of a %d byte pack; a ranged read must cost the extent, not the pack",
			packTraffic, packBytes)
	}
	t.Logf("one object out of a %d byte pack transferred %d bytes of packfile (%s)", packBytes, packTraffic, counts)
}

// sidecarBytesStored is the most opening the packs can cost: their sidecars,
// the index, filter and footer of each, read in full.
func sidecarBytesStored(fake *fakeS3) int64 {
	total := int64(0)
	for _, key := range packKeys(fake, sidecarSuffix) {
		body, _ := fake.Get(key)
		total += int64(len(body))
	}
	return total
}

// TestPackCacheSurvivesARestart pins that the local tier is durable. A replica
// that restarts must not have to fetch back the packs it already holds, which
// is what makes the object store the cold tier rather than the only tier.
func TestPackCacheSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	fake := newFakeS3(t)
	fake.opts.CacheDir = dir
	stor := testPackedStorage(t, fake)
	hashes := seedObjects(t, stor, 300)

	warm := testPackedStorage(t, fake)
	clonePack(t, warm, hashes)

	// A restart drops every in-process structure — the storer, the filesystem,
	// the size memo and the cache's own recency index — but leaves the cache
	// directory on disk. Dropping the memoized cache reproduces that.
	packCaches.Delete(dir)
	restarted := testPackedStorage(t, fake)
	fake.Reset()
	clonePack(t, restarted, hashes)
	counts := fake.Snapshot()
	if counts.GetRanged != 0 || counts.Get != 1 {
		t.Fatalf("a clone after a restart should read the manifest and no pack bytes: %s", counts)
	}
	t.Logf("clone after restart cost %s", counts)
}

// TestPackCacheEvictsToItsBudget pins that the local tier is bounded. A cache
// that grew without limit would fill the replica's disk with the packs of every
// repository it has ever served.
func TestPackCacheEvictsToItsBudget(t *testing.T) {
	dir := t.TempDir()
	cache := newPackDiskCache(dir, 4096)
	chunk := make([]byte, 1024)
	for i := range 16 {
		name := cacheKey("bucket", "objects/pack/pack-"+strings.Repeat("a", i+1)+".pack", defaultPackChunkSize, 0)
		cache.store(name, chunk)
	}
	cache.mu.Lock()
	resident := cache.bytes
	entries := len(cache.entries)
	cache.mu.Unlock()
	if resident > 4096 {
		t.Fatalf("cache holds %d bytes against a 4096 byte budget", resident)
	}
	if entries == 0 {
		t.Fatal("the cache evicted everything")
	}

	files := 0
	_ = filepath.WalkDir(dir, func(_ string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files++
		}
		return nil
	})
	if files != entries {
		t.Fatalf("%d files on disk against %d cache entries: eviction did not remove the bytes", files, entries)
	}
}

func TestPackCacheLeavesStagingAndSmallExtentsAlone(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, "staging")
	if err := os.Mkdir(staging, 0o750); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(staging, "ingest-pack")
	if err := os.WriteFile(staged, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newPackDiskCache(dir, 1024)
	cache.memoryLimit = 0
	small := cacheKey("bucket", "small", 1024, 0)
	cache.store(small, make([]byte, 512))
	cache.store(cacheKey("bucket", "large", 2048, 0), make([]byte, 2048))
	if data := cache.load(small, 512); len(data) != 512 {
		t.Fatalf("small extent has %d bytes after oversized admission, want 512", len(data))
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("the cache removed a pack in staging: %v", err)
	}
}

func TestPackCacheKeepsItsMemoryTierWhenDiskIsUnavailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newPackDiskCache(path, 1024)
	name := cacheKey("bucket", "pack", 1024, 0)
	cache.store(name, []byte("resident"))
	if data := cache.load(name, 8); string(data) != "resident" {
		t.Fatalf("cached %q with disk unavailable, want resident", data)
	}
}

func TestPackCacheConfinesDiskWritesToItsRoot(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	name := cacheKey("bucket", "pack", 1024, 0)
	if err := os.Symlink(outside, filepath.Join(dir, name[:2])); err != nil {
		t.Fatal(err)
	}
	cache := newPackDiskCache(dir, 1024)
	cache.store(name, []byte("resident"))
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("cache write changed a directory outside its root: %v, %v", entries, err)
	}
	if data := cache.load(name, 8); string(data) != "resident" {
		t.Fatalf("memory tier after refused disk write = %q", data)
	}
}

// TestPackCacheDiscardsUnfinishedWrites also preserves a recent temp file
// another process may still be writing.
func TestPackCacheDiscardsUnfinishedWrites(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ab"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	stray := filepath.Join(dir, "ab", "tmp-half-written")
	if err := os.WriteFile(stray, []byte("truncated"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	old := time.Unix(1, 0)
	if err := os.Chtimes(stray, old, old); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(dir, "ab", "tmp-active")
	if err := os.WriteFile(active, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newPackDiskCache(dir, 1<<20)
	cache.mu.Lock()
	err := cache.initLocked()
	entries := len(cache.entries)
	cache.mu.Unlock()
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if entries != 0 {
		t.Fatalf("an unfinished write was adopted as a cache entry")
	}
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatal("an unfinished write was left behind")
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatalf("an active write was removed: %v", err)
	}
}

func TestPackExtentRefetchesDamagedDiskCache(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.MemoryCacheBytes = -1
	writer := testPackedStorage(t, fake)
	seedObjects(t, writer, 5)
	pack := storedManifest(t, fake).Packs[0]
	extents := writer.manifests.extents(pack.Name+".pack", pack.Bytes)
	chunkSize := writer.shared.opts.ChunkBytes
	name := cacheKey(writer.shared.bucket.Name(), extents.key, chunkSize, 0)
	cacheDir := writer.shared.packCache().root
	path := filepath.Join(cacheDir, cacheExtentPath(name))
	want, found := fake.Get(extents.key)
	if !found || int64(len(want)) > chunkSize {
		t.Fatal("expected the entire pack in one cache extent")
	}
	for _, damage := range []string{"length", "checksum"} {
		t.Run(damage, func(t *testing.T) {
			disk, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if damage == "length" {
				disk = disk[:len(disk)-1]
			} else {
				disk[0] ^= 0xff
			}
			if err := os.WriteFile(path, disk, 0o600); err != nil {
				t.Fatal(err)
			}
			before := fake.Snapshot()
			got, err := extents.extent(0)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("load extent after %s damage: got %d bytes, err %v", damage, len(got), err)
			}
			if spent := fake.Snapshot().Sub(before); spent.GetRanged != 1 {
				t.Fatalf("refetch should cost one ranged GET: %s", spent)
			}
			if got := readCachedExtent(cacheDir, name, pack.Bytes); !bytes.Equal(got, want) {
				t.Fatal("refetch did not replace the damaged cache entry")
			}
		})
	}
}

// cachedFiles counts the extents in a pack cache directory.
func cachedFiles(t *testing.T, dir string) int {
	t.Helper()
	files := 0
	if err := filepath.WalkDir(dir, func(_ string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files++
		}
		return err
	}); err != nil {
		t.Fatalf("walk the cache: %v", err)
	}
	return files
}

// TestOnlyContentAddressedKeysAreCached pins the property that makes the cache
// safe with no invalidation at all: a mutable key — the manifest, the config —
// must never be read through the cached ranged path. Only a pack and its
// sidecar are, because only their names are the hash of what they hold.
func TestOnlyContentAddressedKeysAreCached(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CompactAfterPacks = -1
	stor := testPackedStorage(t, fake)
	hashes := seedObjects(t, stor, 80)
	if err := Init(stor); err != nil {
		t.Fatalf("init: %v", err)
	}
	// The writer seeded the cache with what it uploaded; start from nothing.
	clearPackCache(t, fake.opts.CacheDir)

	reader := testPackedStorage(t, fake)
	before := fake.Snapshot()
	if _, err := reader.Reference("refs/heads/main"); err != nil {
		t.Fatalf("reference: %v", err)
	}
	if _, err := reader.Config(); err != nil {
		t.Fatalf("config: %v", err)
	}
	spent := fake.Snapshot().Sub(before)
	if spent.Get < 2 {
		t.Fatalf("premise: the manifest and the config were not read from the store: %s", spent)
	}
	if spent.GetRanged != 0 || cachedFiles(t, fake.opts.CacheDir) != 0 {
		t.Fatalf("mutable keys were read through the pack cache: %s, %d cached files", spent, cachedFiles(t, fake.opts.CacheDir))
	}

	if err := reader.HasEncodedObject(absentHash(1)); err == nil {
		t.Fatal("an absent object was reported present")
	}
	readObjects(t, reader, hashes)
	// The sidecar the probe read the filter from and the reads the index, and
	// the pack the reads decoded: one extent each at this size.
	if got := cachedFiles(t, fake.opts.CacheDir); got != 2 {
		t.Fatalf("probing and reading a packed repository cached %d extents, want the pack and its sidecar", got)
	}
}

// TestWritesRequestCompactionWhenPacksAccumulate pins that the write path
// decides WHEN a compaction is due (only it knows how many packs its writes
// have left) while the caller decides who runs it. Objects also arrive through
// the REST git-database endpoints, which never push and land as a pack per
// flush, so an API-built repo depends on this signal rather than post-receive
// scheduling.
func TestWritesRequestCompactionWhenPacksAccumulate(t *testing.T) {
	fake := newFakeS3(t)
	fake.opts.CompactAfterPacks = 2
	stor := testPackedStorage(t, fake)

	// The write path only signals; capture the signal and verify it names this
	// repo.
	var requestMu sync.Mutex
	var requested []string
	SetCompactionRequestHandler(func(repo string, _ gitStorage.Storer) {
		requestMu.Lock()
		defer requestMu.Unlock()
		requested = append(requested, repo)
	})
	t.Cleanup(func() { SetCompactionRequestHandler(nil) })

	var hashes []plumbing.Hash
	for round := range 3 {
		hashes = append(hashes, flushedBlobs(t, stor, fmt.Sprintf("round %d", round), 50)...)
		requestMu.Lock()
		got := len(requested)
		requestMu.Unlock()
		if round < 2 && got != 0 {
			t.Fatalf("compaction requested with only %d packs", round+1)
		}
	}
	requestMu.Lock()
	defer requestMu.Unlock()

	if len(requested) != 1 {
		t.Fatalf("writing past the pack count requested %d compactions, want 1", len(requested))
	}
	for _, name := range requested {
		if name != stor.name {
			t.Fatalf("compaction requested for %q, want %q", name, stor.name)
		}
	}
	// Run the handler inline and assert the merge; inline also avoids racing a
	// background goroutine against cleanup.
	result, err := CompactRepository(context.Background(), stor)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if result.PackName == "" || len(storedManifest(t, fake).Packs) != 1 {
		t.Fatalf("the requested compaction merged nothing: %+v", result)
	}

	fresh := testPackedStorage(t, fake)
	for _, hash := range hashes {
		if err := fresh.HasEncodedObject(hash); err != nil {
			t.Fatalf("object %s lost to an automatic compaction: %v", hash, err)
		}
	}
}
