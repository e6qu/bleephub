package gitstore

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultPackChunkSize is the granularity the pack read path fetches and caches
// at. Too small and a sequential pack walk pays a round trip every few objects;
// too large and one blob lookup drags megabytes across the wire. Tunable per
// endpoint; the size in force is folded into every cache entry's name, so a
// reconfigured replica never mistakes a 4 MiB extent for a 1 MiB one.
const defaultPackChunkSize = 4 << 20

// packDiskCache is a byte-budgeted LRU of pack and index extents on local disk,
// shared by every repository in the process and read back after a restart. It
// caches immutable object keys. A length and checksum check detects damaged
// disk entries before they enter the memory tier.
type packDiskCache struct {
	root  string
	limit int64

	memoryLimit int64

	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
	// hot holds recently read chunks in memory; without it, each object decoded
	// re-reads its whole extent from disk. Chunks are immutable and shared
	// read-only.
	hot      map[string]*list.Element
	hotOrder list.List
	hotBytes int64
	bytes    int64
	// inited records that on-disk contents have been enumerated, done once on
	// first use so a process that never touches a pack never scans the directory.
	inited bool
}

type packCacheEntry struct {
	name string
	path string
	size int64
}

type hotPackEntry struct {
	name string
	data []byte
}

// packCaches memoizes one cache per configured directory, so a reconfigured
// process gets the cache it was reconfigured to use.
var packCaches sync.Map

const (
	defaultPackCacheBytes  = 8 << 30
	defaultPackMemoryBytes = 256 << 20
	packCacheChecksumBytes = 4
	packCacheTempGrace     = time.Hour
)

// packCache returns the cache for this store's configured directory, creating
// it on first reference. Stores naming one directory share one cache, sized by
// whichever referenced it first.
func (s *storeShared) packCache() *packDiskCache {
	opts := s.opts
	if opts.CacheBytes == 0 {
		return s.memoryOnlyPackCache
	}
	if cached, ok := packCaches.Load(opts.CacheDir); ok {
		return cached.(*packDiskCache)
	}
	cache := newPackDiskCache(opts.CacheDir, opts.CacheBytes)
	cache.memoryLimit = opts.MemoryCacheBytes
	cached, _ := packCaches.LoadOrStore(opts.CacheDir, cache)
	return cached.(*packDiskCache)
}

func newPackDiskCache(root string, limit int64) *packDiskCache {
	return &packDiskCache{
		root:        root,
		limit:       limit,
		memoryLimit: defaultPackMemoryBytes,
		entries:     map[string]*list.Element{},
		hot:         map[string]*list.Element{},
	}
}

// hotLoad returns a chunk held in memory. The slice is shared read-only with
// every other reader and must not be written to.
func (c *packDiskCache) hotLoad(name string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.hot[name]
	if entry == nil {
		return nil
	}
	c.hotOrder.MoveToFront(entry)
	return entry.Value.(hotPackEntry).data
}

func (c *packDiskCache) hotStore(name string, data []byte) {
	if c.memoryLimit <= 0 || int64(len(data)) > c.memoryLimit {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing := c.hot[name]; existing != nil {
		c.hotBytes -= int64(len(c.hotOrder.Remove(existing).(hotPackEntry).data))
	}
	c.hot[name] = c.hotOrder.PushFront(hotPackEntry{name: name, data: data})
	c.hotBytes += int64(len(data))
	for c.hotBytes > c.memoryLimit {
		oldest := c.hotOrder.Remove(c.hotOrder.Back()).(hotPackEntry)
		c.hotBytes -= int64(len(oldest.data))
		delete(c.hot, oldest.name)
	}
}

// cacheKey names one chunk of one bucket-absolute object key. The object key is
// hashed so a key with a path separator, or longer than a file name, still maps
// to exactly one cache file.
func cacheKey(bucket, key string, chunkSize, chunk int64) string {
	digest := sha256.Sum256([]byte(bucket + "\x00" + key + "\x00" + strconv.FormatInt(chunkSize, 10)))
	return hex.EncodeToString(digest[:]) + "." + strconv.FormatInt(chunk, 10)
}

func (c *packDiskCache) pathFor(name string) string {
	return filepath.Join(c.root, name[:2], name)
}

func (c *packDiskCache) canWarm(size, chunkSize int64) bool {
	if c == nil || size <= 0 {
		return false
	}
	chunks := (size-1)/chunkSize + 1
	return size <= c.memoryLimit || size <= c.limit && chunks <= (c.limit-size)/packCacheChecksumBytes
}

// load returns a cached chunk, or nil when not resident.
func (c *packDiskCache) load(name string, length int64) []byte {
	if c == nil {
		return nil
	}
	if data := c.hotLoad(name); int64(len(data)) == length {
		return data
	}
	if c.limit == 0 {
		return nil
	}
	c.mu.Lock()
	if err := c.initLocked(); err != nil {
		c.mu.Unlock()
		return nil
	}
	entry := c.entries[name]
	if entry != nil {
		c.order.MoveToFront(entry)
	}
	c.mu.Unlock()
	if entry == nil {
		return nil
	}
	data := readCachedExtent(entry.Value.(packCacheEntry).path, length)
	if data == nil {
		c.forget(name, entry)
		return nil
	}
	c.hotStore(name, data)
	return data
}

func readCachedExtent(path string, length int64) []byte {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != length+packCacheChecksumBytes {
		return nil
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(file, data); err != nil {
		return nil
	}
	var trailer [packCacheChecksumBytes]byte
	if _, err := io.ReadFull(file, trailer[:]); err != nil || crc32.ChecksumIEEE(data) != binary.LittleEndian.Uint32(trailer[:]) {
		return nil
	}
	return data
}

// store admits a chunk to each tier that has room for it. A disk write
// failure leaves the memory copy available to later readers.
func (c *packDiskCache) store(name string, data []byte) {
	if c == nil || len(data) == 0 {
		return
	}
	c.hotStore(name, data)
	size := int64(len(data)) + packCacheChecksumBytes
	if size > c.limit {
		return
	}
	path := c.pathFor(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return
	}
	// Write to a temp name and rename in: a half-written file would decode as a
	// truncated packfile extent, and rename is atomic within a directory.
	temp, err := os.CreateTemp(filepath.Dir(path), "tmp-")
	if err != nil {
		return
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
		return
	}
	var trailer [packCacheChecksumBytes]byte
	binary.LittleEndian.PutUint32(trailer[:], crc32.ChecksumIEEE(data))
	_, err = temp.Write(trailer[:])
	if err = errors.Join(err, temp.Close()); err != nil {
		_ = os.Remove(temp.Name())
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.initLocked(); err != nil {
		_ = os.Remove(temp.Name())
		return
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		_ = os.Remove(temp.Name())
		return
	}
	c.admitLocked(name, path, size)
	c.evictLocked()
}

func (c *packDiskCache) admitLocked(name, path string, size int64) {
	if existing, ok := c.entries[name]; ok {
		c.bytes -= c.order.Remove(existing).(packCacheEntry).size
	}
	c.entries[name] = c.order.PushFront(packCacheEntry{name: name, path: path, size: size})
	c.bytes += size
}

func (c *packDiskCache) evictLocked() {
	for elem := c.order.Back(); elem != nil && c.bytes > c.limit; {
		previous := elem.Prev()
		entry := elem.Value.(packCacheEntry)
		if err := os.Remove(entry.path); err == nil || errors.Is(err, fs.ErrNotExist) {
			c.order.Remove(elem)
			c.bytes -= entry.size
			delete(c.entries, entry.name)
		}
		elem = previous
	}
}

func (c *packDiskCache) forget(name string, expected *list.Element) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[name]
	if !ok || entry != expected {
		return
	}
	chunk := entry.Value.(packCacheEntry)
	if err := os.Remove(chunk.path); err == nil || errors.Is(err, fs.ErrNotExist) {
		c.order.Remove(entry)
		c.bytes -= chunk.size
		delete(c.entries, name)
	}
}

func lowerHex(name string) bool {
	for _, c := range name {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// initLocked enumerates what a previous run left behind: the chunk files are
// the cache, and the in-memory map is a recency index rebuilt from them.
func (c *packDiskCache) initLocked() error {
	if c.inited {
		return nil
	}
	if err := os.MkdirAll(c.root, 0o750); err != nil {
		return fmt.Errorf("pack cache %s: %w", c.root, err)
	}
	// Walk inside an os.Root so names resolve under the cache directory; a
	// symlink that appears mid-walk cannot name anything outside the cache.
	root, err := os.OpenRoot(c.root)
	if err == nil {
		defer func() { _ = root.Close() }()
		err = fs.WalkDir(root.FS(), ".", func(walked string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				if walked != "." && (len(walked) != 2 || !lowerHex(walked)) {
					return fs.SkipDir
				}
				return nil
			}
			dir, _, nested := strings.Cut(walked, "/")
			if !nested || !entry.Type().IsRegular() {
				return nil
			}
			name := entry.Name()
			if strings.HasPrefix(name, "tmp-") {
				// Ignore active writes, including writes by another process
				// using this cache directory. Only stale temp files are swept.
				if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > packCacheTempGrace {
					_ = root.Remove(walked)
				}
				return nil
			}
			digest, suffix, ok := strings.Cut(name, ".")
			chunk, err := strconv.ParseInt(suffix, 10, 64)
			if !ok || len(digest) != sha256.Size*2 || !strings.HasPrefix(digest, dir) || !lowerHex(digest) ||
				err != nil || chunk < 0 || strconv.FormatInt(chunk, 10) != suffix {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return nil
			}
			c.admitLocked(name, filepath.Join(c.root, filepath.FromSlash(walked)), info.Size())
			return nil
		})
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("pack cache %s: %w", c.root, err)
	}
	c.inited = true
	c.evictLocked()
	return nil
}
