package gitstore

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/idxfile"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/storer"
	gitFilesystem "github.com/go-git/go-git/v5/storage/filesystem"
)

// A push arrives as a packfile, and on object storage it must stay one.
//
// go-git hands an incoming pack to storage through storer.PackfileWriter when
// the storage offers it, and otherwise parses the pack and stores each object
// separately. On an object store that would be a request per object, and an
// object store keeps nothing that is not a pack.
//
// So the pack is kept: spooled to local disk as it arrives, uploaded as the pack
// and its sidecar (sidecar.go), and then made part of the repository by a
// commit of the manifest that names it (commit.go). Until that commit the two
// objects are an upload nothing refers to. The spool is what makes two things
// possible. The pack's name is the hash of its contents, unknown until the last
// byte; and whether the pack can be stored as it stands is unknown until it has
// been parsed.
//
// THIN PACKS. A stock git client pushes a thin pack: its deltas may name bases
// the client knows the server already has and therefore left out. Such a pack
// cannot be stored as it arrived, because a pack in the repository must be
// readable on its own. It is completed as git completes one, while it is
// indexed (indexpack.go): the bases it left out are read from the repository
// and appended to it. The pushed bytes are kept, nothing is re-encoded, and
// there is still no per-object request.

var _ storer.PackfileWriter = (*atomicRefStorer)(nil)

// PackfileWriter parses objects into memory as the pack arrives.
func (s *atomicRefStorer) PackfileWriter() (io.WriteCloser, error) {
	return s.newStreamingIngest(), nil
}

// PackfileWriter keeps a validated, self-contained pack on local disk so the
// next clone can reuse it. Thin packs use the same completion as a bucket.
func (d *dirStorer) PackfileWriter() (io.WriteCloser, error) {
	if err := os.MkdirAll(d.packDirectory, 0o750); err != nil {
		return nil, fmt.Errorf("create directory for packs: %w", err)
	}
	spool, built, err := stagePackIn(d.packDirectory, "ingest-*.tmp")
	if err != nil {
		return nil, err
	}
	return startPackIngest(spool, built, func(_ *packIngest, layout packLayout) error {
		index, checksum, err := indexPack(spool, layout, d)
		if err != nil {
			return fmt.Errorf("index local push: %w", err)
		}
		if len(layout.entries) == 0 {
			return nil
		}
		if err := spool.Close(); err != nil {
			return err
		}
		return d.installPack(built, "pack-"+checksum.String(), index)
	}), nil
}

func (d *dirStorer) installPack(built *builtPack, name string, index *idxfile.MemoryIndex) error {
	root, err := d.openPackDirectory()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	tempName := built.packFile + ".idx"
	temp, err := root.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tempName) }()
	_, err = idxfile.NewEncoder(temp).Encode(index)
	if err = errors.Join(err, temp.Close()); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	// Publish the index first. Filesystem readers discover packs by their
	// .pack names and must be able to open the corresponding index.
	if err := root.Rename(tempName, name+".idx"); err != nil {
		return err
	}
	if err := root.Rename(built.packFile, name+".pack"); err != nil {
		return err
	}
	if filesystem, ok := d.storer.(*gitFilesystem.Storage); ok {
		filesystem.Reindex()
		// Prime the new index map under the same lock as its replacement.
		// The zero object itself is never present.
		if err := filesystem.HasEncodedObject(plumbing.ZeroHash); err != nil && !errors.Is(err, plumbing.ErrObjectNotFound) {
			return err
		}
	}
	return nil
}

// PackfileWriter receives a packfile and makes it part of the repository when it
// is closed: a commit of its own, for the callers that write objects and
// references one call at a time — imports, the API, the wiki. A push goes
// through BeginPush instead, so that its pack and its references are one commit.
func (r *repository) PackfileWriter() (io.WriteCloser, error) {
	return r.newPackIngest(r, false, func(uploaded *uploadedPack, _ *packIngest) error {
		return r.commitPack(uploaded, packSourceWrite)
	})
}

// newPackIngest starts receiving a pack. uploaded is called once the pack is in
// the store, and not at all for a packfile that held no objects.
func (r *repository) newPackIngest(bases storer.EncodedObjectStorer, quarantine bool, uploaded func(*uploadedPack, *packIngest) error) (*packIngest, error) {
	spool, built, err := r.stagePack("ingest-*.pack")
	if err != nil {
		return nil, err
	}
	if quarantine {
		built.stagedReader = new(atomic.Pointer[os.File])
		built.stagedReader.Store(spool)
	}
	return startPackIngest(spool, built, func(ingest *packIngest, layout packLayout) error {
		if err := built.describe(spool, layout, bases); err != nil {
			return fmt.Errorf("store pushed pack: %w", err)
		}
		if built.objects == 0 {
			return nil
		}
		published, err := r.uploadPack(r.shared.baseContext(), built)
		if err != nil {
			return err
		}
		return uploaded(published, ingest)
	}), nil
}

func startPackIngest(spool *os.File, built *builtPack, publish func(*packIngest, packLayout) error) *packIngest {
	reader, writer := io.Pipe()
	ingest := &packIngest{spool: spool, built: built, publish: publish, scan: writer, layout: make(chan packLayout, 1)}
	go func() {
		layout := readPackLayout(reader)
		// Unblock a writer that is still sending once the read has failed.
		_ = reader.CloseWithError(layout.err)
		ingest.layout <- layout
	}()
	return ingest
}

// commitPack makes an uploaded pack live, and asks for a compaction if that
// leaves the repository due one.
func (r *repository) commitPack(uploaded *uploadedPack, source string) error {
	defer r.manifests.withdraw(uploaded.stored.name)
	state, err := r.commits.commit(func(d *draft) error { return d.addPack(uploaded.entry(source)) })
	if err != nil {
		return err
	}
	r.notePackWritten(len(state.packs))
	return nil
}

// streamingIngest parses a pack into the storage while it is still arriving, so
// nothing is spooled and memory stays bounded by the parser's own window.
type streamingIngest struct {
	writer *io.PipeWriter
	done   chan error
	closed atomic.Bool
}

func (s *atomicRefStorer) newStreamingIngest() *streamingIngest {
	reader, writer := io.Pipe()
	ingest := &streamingIngest{writer: writer, done: make(chan error, 1)}
	go func() {
		err := parsePackInto(reader, s)
		// Unblock a writer that is still sending once the parse has failed.
		_ = reader.CloseWithError(err)
		ingest.done <- err
	}()
	return ingest
}

func (i *streamingIngest) Write(p []byte) (int, error) { return i.writer.Write(p) }

func (i *streamingIngest) Close() error {
	if i.closed.Swap(true) {
		return os.ErrClosed
	}
	_ = i.writer.Close()
	return <-i.done
}

func parsePackInto(pack io.Reader, into storer.EncodedObjectStorer) error {
	parser, err := packfile.NewParserWithStorage(packfile.NewScanner(pack), into)
	if err != nil {
		return err
	}
	_, err = parser.Parse()
	return err
}

// packIngest spools a pushed pack and runs the first indexing pass as it arrives.
type packIngest struct {
	spool   *os.File
	built   *builtPack
	publish func(*packIngest, packLayout) error
	wrote   int64
	closed  bool
	failed  error
	scan    *io.PipeWriter
	layout  chan packLayout
}

func (i *packIngest) Write(p []byte) (int, error) {
	if i.closed {
		return 0, os.ErrClosed
	}
	if i.failed != nil {
		return 0, i.failed
	}
	n, err := i.spool.Write(p)
	i.wrote += int64(n)
	if err != nil {
		i.failed = err
		return n, err
	}
	if _, err := i.scan.Write(p[:n]); err != nil {
		i.failed = fmt.Errorf("read pushed pack: %w", err)
		return n, i.failed
	}
	return n, nil
}

func (i *packIngest) Close() error {
	if i.closed {
		return os.ErrClosed
	}
	i.closed = true
	defer func() {
		// Once published, a push transaction can take ownership of the spool.
		if i.spool != nil {
			if i.built.stagedReader != nil {
				i.built.stagedReader.Store(nil)
			}
			_ = i.spool.Close()
			i.built.cleanup()
		}
	}()
	_ = i.scan.Close()
	layout := <-i.layout
	if i.failed != nil {
		return i.failed
	}
	if i.wrote == 0 {
		// The caller reports an empty packfile; there is nothing to publish.
		return nil
	}
	return i.publish(i, layout)
}
