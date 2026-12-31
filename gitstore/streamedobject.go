package gitstore

import (
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
)

// streamedObjectBytes is the size above which a whole object stored in a pack is
// handed out as a stream rather than as bytes in memory. A repository may hold a
// blob of any size, a server reads on behalf of anyone who asks, and an object
// returned in memory costs its whole size in heap for every reader of it at
// once. Below this, holding the bytes is cheaper than reading them twice, and
// the object cache can keep them.
const streamedObjectBytes = 8 << 20

// streamedObject is a large object that is stored whole in a pack: not as a
// delta, so its content is one zlib stream at a known offset, which can be
// inflated as it is read. It holds no content. Every Reader opens the pack for
// itself, through the extent cache all readers share, so a streamed object may
// be read by many goroutines at once and any number of times.
//
// A large object stored as a delta is still rebuilt in memory, as it is by
// every git implementation: applying a delta needs its base to hand.
type streamedObject struct {
	extents packExtents
	name    string
	offset  int64
	hash    plumbing.Hash
	kind    plumbing.ObjectType
	size    int64
}

var _ plumbing.EncodedObject = (*streamedObject)(nil)

func (o *streamedObject) Hash() plumbing.Hash       { return o.hash }
func (o *streamedObject) Type() plumbing.ObjectType { return o.kind }
func (o *streamedObject) Size() int64               { return o.size }

// SetType and SetSize do nothing: the object is what the pack says it is.
func (o *streamedObject) SetType(plumbing.ObjectType) {}
func (o *streamedObject) SetSize(int64)               {}

// Writer refuses: a stored object is not written to.
func (o *streamedObject) Writer() (io.WriteCloser, error) {
	return nil, fmt.Errorf("object %s is stored and cannot be written", o.hash)
}

// Reader inflates the object from the pack as it is read.
func (o *streamedObject) Reader() (io.ReadCloser, error) {
	file := newPackFile(o.extents, o.name)
	scanner := packfile.NewScanner(file)
	header, err := scanner.SeekObjectHeader(o.offset)
	if err != nil {
		return nil, streamFailure(file, fmt.Errorf("object %s: %w", o.hash, err))
	}
	if header.Type != o.kind || header.Length != o.size {
		return nil, fmt.Errorf("object %s does not match the stored pack index", o.hash)
	}
	content, err := scanner.ReadObject()
	if err != nil {
		return nil, streamFailure(file, fmt.Errorf("object %s: %w", o.hash, err))
	}
	return &streamedContent{content: content, file: file, hasher: plumbing.NewHasher(o.kind, o.size), want: o.hash, remaining: o.size}, nil
}

// streamedContent is one reading of a streamed object. The scanner that found
// the object is deliberately left open: go-git's
// Scanner.Close drains its reader to the end, which is right for a pipe and,
// over a pack in an object store, downloads the rest of the pack. It holds
// nothing else to release.
type streamedContent struct {
	content   io.ReadCloser
	file      *packFile
	hasher    plumbing.Hasher
	want      plumbing.Hash
	remaining int64
	end       error
}

func (c *streamedContent) Read(p []byte) (int, error) {
	if c.end != nil {
		return 0, c.end
	}
	n, err := c.content.Read(p)
	_, _ = c.hasher.Write(p[:n])
	c.remaining -= int64(n)
	if c.remaining == 0 && err == nil {
		// Finish the zlib stream before delivering the last bytes, even if
		// the caller uses ReadFull or CopyN and never asks for EOF.
		var tail [1]byte
		if _, err = io.ReadFull(c.content, tail[:]); err == nil {
			err = fmt.Errorf("object %s exceeds its declared size", c.want)
		}
	}
	if err != nil {
		c.end = streamFailure(c.file, err)
		if errors.Is(c.end, io.EOF) && (c.remaining != 0 || c.hasher.Sum() != c.want) {
			c.end = fmt.Errorf("object %s does not match the stored pack index", c.want)
		}
		if c.remaining == 0 && !errors.Is(c.end, io.EOF) {
			return 0, c.end
		}
	}
	return n, c.end
}

func (c *streamedContent) Close() error {
	return errors.Join(c.content.Close(), c.file.Close())
}

// streamFailure reports what the store said in place of what the decoder made
// of it, for the reason packHandle.failure gives: an outage must be heard as an
// outage, never as a corrupt or missing object.
func streamFailure(file *packFile, err error) error {
	if stored := file.failure(); stored != nil {
		return stored
	}
	return err
}

var packObjectScanners = sync.Pool{
	New: func() any { return packfile.NewScanner(nil) },
}
