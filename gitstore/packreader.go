package gitstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-git/go-billy/v5"
)

// packExtents reads one pack artefact — a pack, its index or its membership
// filter — through fixed-size extents, fetching each with a ranged GET on first
// touch and serving it from the local cache after. This is the
// read-amplification fix: an object at a byte offset inside a multi-gigabyte
// pack must cost its own bytes, not the pack's.
//
// The instance key names immutable bytes. The cached extents remain valid
// across a restart. The manifest supplies the size for range requests.
type packExtents struct {
	shared *storeShared
	key    string
	size   int64
	// staged is optional and is cleared when the push releases the spool.
	staged *atomic.Pointer[os.File]
	// lastDemand records the last requested chunk plus one. Only packs
	// eligible for memory-only read-ahead allocate a counter.
	lastDemand *atomic.Int64
}

// stream reads an artefact sequentially without displacing cache entries.
func (e packExtents) stream(ctx context.Context, timeout time.Duration, consume func(io.Reader) error) error {
	var consumeErr error
	err := e.shared.call(ctx, timeout, func(ctx context.Context) error {
		body, info, err := e.shared.bucket.GetRange(ctx, e.key, 0, e.size)
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		if info.Size != e.size {
			return fmt.Errorf("bucket reported %d bytes, manifest lists %d", info.Size, e.size)
		}
		stream := &packStreamReader{body: io.LimitedReader{R: body, N: e.size}}
		consumeErr = consume(stream)
		// Errors in the consumer do not indicate that the bucket is down.
		return stream.err
	})
	if err != nil {
		return fmt.Errorf("stream %s: %w", e.key, err)
	}
	return consumeErr
}

type packStreamReader struct {
	body io.LimitedReader
	err  error
}

func (r *packStreamReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if errors.Is(err, io.EOF) && r.body.N > 0 {
		err = io.ErrUnexpectedEOF
	}
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}

// extent returns one extent, from the shared cache or the object store.
// Concurrent fetches of one extent are one request.
func (e packExtents) extent(index int64) ([]byte, error) {
	return e.extentContext(context.Background(), index)
}

func (e packExtents) extentContext(ctx context.Context, index int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	chunkSize := e.shared.opts.ChunkBytes
	if index < 0 || e.size <= 0 || index > (e.size-1)/chunkSize {
		return nil, io.EOF
	}
	start := index * chunkSize
	length := min(chunkSize, e.size-start)
	name := cacheKey(e.shared.bucket.Name(), e.key, chunkSize, index)
	cache := e.shared.packCache()
	next := int64(-1)
	if e.lastDemand != nil {
		previous := e.lastDemand.Swap(index + 1)
		stride := index + 1 - previous
		if previous != 0 && (stride == -1 || stride == 1) {
			next = index + stride
		}
	}
	if data := cache.load(name, length); data != nil {
		return data, nil
	}
	fetch := func() (any, error) {
		if data := cache.load(name, length); data != nil {
			return data, nil
		}
		// The base context, not a caller's: the fetch is shared, and one
		// reader going away must not fail the others waiting on it.
		data, err := e.fetchExtent(cache, start, length, next)
		if err != nil {
			return nil, err
		}
		cache.store(name, data)
		return data, nil
	}
	if ctx.Done() != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case result := <-e.shared.chunkFetch.DoChan(name, fetch):
			if result.Err != nil {
				return nil, result.Err
			}
			return result.Val.([]byte), nil
		}
	}
	fetched, err, _ := e.shared.chunkFetch.Do(name, fetch)
	if err != nil {
		return nil, err
	}
	// The bytes are shared read-only between every reader the fetch served.
	return fetched.([]byte), nil
}

// fetchExtent can combine a demand miss and one adjacent miss in one GET.
// Both chunks retain separate allocations and fit the existing cache budget.
func (e packExtents) fetchExtent(cache *packDiskCache, start, length, next int64) ([]byte, error) {
	chunk := e.shared.opts.ChunkBytes
	var aheadName string
	if next >= 0 && next <= (e.size-1)/chunk {
		aheadName = cacheKey(e.shared.bucket.Name(), e.key, chunk, next)
		if cache.hotLoad(aheadName) != nil {
			aheadName = ""
		}
	}
	var data, ahead []byte
	err := e.shared.call(e.shared.baseContext(), storeExtentTimeout, func(ctx context.Context) error {
		data = make([]byte, length)
		if aheadName != "" {
			nextStart := next * chunk
			extra := make([]byte, min(chunk, e.size-nextStart))
			first, second := data, extra
			if nextStart < start {
				first, second = extra, data
			}
			if err := e.shared.readRange(ctx, e.key, min(start, nextStart), first, second); err == nil {
				ahead = extra
				return nil
			}
			// A refused or short speculative range cannot fail a valid
			// demand read or count as a separate circuit-breaker failure.
		}
		return e.shared.readRange(ctx, e.key, start, data)
	})
	if err != nil {
		return nil, err
	}
	if ahead != nil {
		cache.store(aheadName, ahead)
	}
	return data, nil
}

// readRange returns n read-only bytes of the artefact from off.
func (e packExtents) readRange(off, n int64) ([]byte, error) {
	if off < 0 || n < 0 || off > e.size || n > e.size-off {
		return nil, fmt.Errorf("read %s: range %d+%d is outside its %d bytes", e.key, off, n, e.size)
	}
	chunkSize := e.shared.opts.ChunkBytes
	if n == 0 {
		return nil, nil
	}
	if first := off / chunkSize; first == (off+n-1)/chunkSize {
		extent, err := e.extent(first)
		if err != nil {
			return nil, err
		}
		start := off % chunkSize
		if start+n > int64(len(extent)) {
			return nil, io.ErrUnexpectedEOF
		}
		return extent[start : start+n : start+n], nil
	}
	data := make([]byte, 0, n)
	for position := off; position < off+n; {
		index := position / chunkSize
		extent, err := e.extent(index)
		if err != nil {
			return nil, err
		}
		within := position - index*chunkSize
		if within >= int64(len(extent)) {
			return nil, fmt.Errorf("read %s: extent %d holds %d bytes, short of offset %d", e.key, index, len(extent), within)
		}
		part := extent[within : within+min(int64(len(extent))-within, off+n-position)]
		data = append(data, part...)
		position += int64(len(part))
	}
	return data, nil
}

// packFile is a positioned reader over one pack: the billy.File go-git's
// packfile decoder wants, and the PackReader a caller copying stored pack bytes
// wants. It is an adapter around the extents, not a file in any filesystem.
// One is made for each call that reads a pack, because a decoder is not safe to
// share between goroutines; what they share is the extent cache underneath.
type packFile struct {
	extents packExtents
	name    string
	ctx     context.Context

	mu  sync.Mutex
	pos int64
	// lastIndex and last memoize the extent most recently touched, so decoding
	// many objects out of one extent does not go back to the shared cache, and
	// its lock, for each of them.
	lastIndex int64
	last      []byte
	// failed is the first error the store gave this handle. See failure.
	failed error
}

func newPackFile(extents packExtents, name string) *packFile {
	return &packFile{extents: extents, name: name, ctx: context.Background(), lastIndex: -1}
}

func (f *packFile) Name() string { return f.name }

func (f *packFile) extentLocked(index int64) ([]byte, error) {
	if index == f.lastIndex {
		return f.last, nil
	}
	data, err := f.extents.extentContext(f.ctx, index)
	if err != nil {
		if f.failed == nil && !errors.Is(err, io.EOF) {
			f.failed = err
		}
		return nil, err
	}
	f.lastIndex, f.last = index, data
	return data, nil
}

func (f *packFile) readAtLocked(p []byte, off int64) (int, error) {
	if err := f.ctx.Err(); err != nil {
		return 0, err
	}
	size := f.extents.size
	if off < 0 {
		return 0, errors.New("negative read offset")
	}
	if off >= size {
		return 0, io.EOF
	}
	if f.extents.staged != nil {
		if staged := f.extents.staged.Load(); staged != nil {
			// A read can race with the end of the push. The bytes were
			// uploaded before the spool was offered to readers.
			if n, err := staged.ReadAt(p, off); !errors.Is(err, os.ErrClosed) {
				return n, err
			}
		}
	}
	chunkSize := f.extents.shared.opts.ChunkBytes
	read := 0
	for read < len(p) && off+int64(read) < size {
		position := off + int64(read)
		index := position / chunkSize
		extent, err := f.extentLocked(index)
		if err != nil {
			return read, err
		}
		within := position - index*chunkSize
		if within >= int64(len(extent)) {
			// A cached extent shorter than the listing says it must be would
			// otherwise read as a truncated pack.
			return read, fmt.Errorf("read %s: extent %d holds %d bytes, short of offset %d", f.extents.key, index, len(extent), within)
		}
		read += copy(p[read:], extent[within:])
	}
	if read < len(p) {
		return read, io.EOF
	}
	return read, nil
}

func (f *packFile) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.readAtLocked(p, f.pos)
	f.pos += int64(n)
	if n > 0 && errors.Is(err, io.EOF) {
		return n, nil
	}
	return n, err
}

func (f *packFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readAtLocked(p, off)
}

func (f *packFile) Seek(offset int64, whence int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var pos int64
	switch whence {
	case io.SeekStart:
		pos = offset
	case io.SeekCurrent:
		pos = f.pos + offset
	case io.SeekEnd:
		pos = f.extents.size + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if pos < 0 {
		return 0, errors.New("negative seek position")
	}
	f.pos = pos
	return pos, nil
}

// failure returns the first error the object store gave this handle, or nil. A
// decoder reading through the handle reports a failed read in terms of its own,
// which need not say whether the store was down or the pack was gone; this does.
func (f *packFile) failure() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}

// Close releases this handle's memoized extent; the bytes stay in the shared cache.
func (f *packFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastIndex, f.last = -1, nil
	return nil
}

func (f *packFile) Write([]byte) (int, error) {
	return 0, &os.PathError{Op: "write", Path: f.name, Err: os.ErrPermission}
}

func (f *packFile) Truncate(int64) error {
	return &os.PathError{Op: "truncate", Path: f.name, Err: os.ErrPermission}
}

// Lock and Unlock are no-ops: a pack is immutable, so there is no writer to exclude.
func (f *packFile) Lock() error   { return nil }
func (f *packFile) Unlock() error { return nil }

var _ billy.File = (*packFile)(nil)
var _ PackReader = (*packFile)(nil)
