package gitstore

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"

	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/idxfile"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/storer"
	gitStorage "github.com/go-git/go-git/v5/storage"
	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"

	"github.com/e6qu/bleephub/gitstore/objstore"
)

// repository is go-git's storage.Storer implemented directly against the object
// store, with no filesystem in between: packs and their sidecars (sidecar.go),
// and a manifest that says which packs are live and what every reference holds
// (manifest.go). Every object is in a pack; what this replica has written and
// not yet packed is pending (pending.go).
//
// It is one handle shared by every goroutine that touches the repository for
// the life of the process, and it needs no lock to be so. What it knows of the
// repository — the manifest — it holds as an immutable value swapped whole
// (state.go), so a reader takes a pointer and is
// done. Each call reads a pack through its own handle over an immutable shared
// index. A go-git decoder is created when a call needs to resolve deltas.
// Writers are arbitrated by the
// store itself: every change is a conditional write of the manifest (commit.go).
type repository struct {
	shared *storeShared
	// name is the repository's full name, owner/repo; prefix is its key prefix,
	// ending in "/".
	name   string
	prefix string

	manifests *manifestStore
	commits   *committer
	// pending holds the objects written and not yet packed, and flushing keeps
	// this process to one pack of them at a time.
	pending  pendingObjects
	flushing sync.Mutex
	// objectCache holds recently decoded objects, delta bases among them. It
	// locks for itself, and what it hands out is shared read-only.
	objectCache cache.Object
	// Parallel fetches share public object decoding on a cold replica.
	objectReads singleflight.Group

	// compacting keeps this process to one compaction of the repository at a
	// time. Between replicas nothing does, and nothing needs to: see compact.go.
	compacting *semaphore.Weighted

	modulesMu sync.Mutex
	modules   map[string]*repository
}

var (
	_ gitStorage.Storer     = (*repository)(nil)
	_ storer.PackfileWriter = (*repository)(nil)
	_ Compactor             = (*repository)(nil)
	_ PackSource            = (*repository)(nil)
	_ Addressable           = (*repository)(nil)
	_ PushTransactor        = (*repository)(nil)
)

func newRepository(shared *storeShared, name, prefix string) *repository {
	manifests := &manifestStore{shared: shared, prefix: prefix}
	return &repository{
		shared:      shared,
		name:        name,
		prefix:      prefix,
		manifests:   manifests,
		commits:     &committer{manifests: manifests},
		objectCache: shared.decoded.scope(),
		compacting:  semaphore.NewWeighted(1),
	}
}

// Objects.

// NewEncodedObject returns an empty object held in memory, for the caller to
// fill and hand to SetEncodedObject.
func (r *repository) NewEncodedObject() plumbing.EncodedObject { //nolint:ireturn
	return &plumbing.MemoryObject{}
}

// SetEncodedObject writes one object: it is pending, readable here at once, until
// it lands in a pack (pending.go). A write that leaves more pending than
// pendingFlushBytes packs it all then.
func (r *repository) SetEncodedObject(object plumbing.EncodedObject) (plumbing.Hash, error) {
	if object.Type() == plumbing.OFSDeltaObject || object.Type() == plumbing.REFDeltaObject {
		return plumbing.ZeroHash, plumbing.ErrInvalidType
	}
	// A copy the caller cannot change: what is pending is read by others, and
	// hashed once, here.
	held := &plumbing.MemoryObject{}
	held.SetType(object.Type())
	held.SetSize(object.Size())
	writer, err := held.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	content, err := object.Reader()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	_, err = io.Copy(writer, content)
	if err = errors.Join(err, content.Close(), writer.Close()); err != nil {
		return plumbing.ZeroHash, err
	}
	if r.pending.add(held) > pendingFlushBytes {
		if err := r.FlushObjects(); err != nil {
			return plumbing.ZeroHash, err
		}
	}
	return held.Hash(), nil
}

// lookup answers a question about one object. It looks through the packs of the
// manifest held — and of quarantine, the packs of a push not yet committed. An
// object that is found is returned whatever the age of the manifest that found
// it, because packs never change. An object that is not found is believed
// absent only of a manifest inside the freshness bound: otherwise the manifest
// is read again and the object looked for once more, because another replica may
// have published the pack that holds it. Evidence that the manifest held is out
// of date — a pack it names is gone — reads it again whatever its age.
func lookup[T any](r *repository, quarantine *quarantine, hash plumbing.Hash, probing bool, inPack func(*packHandle, int64) (T, error)) (T, error) {
	var none T
	// No object hashes to zero, and that question is not worth a request.
	if hash.IsZero() {
		return none, plumbing.ErrObjectNotFound
	}
	state, err := r.manifests.held()
	if err != nil {
		return none, err
	}
	for attempt := 0; ; attempt++ {
		answer, err := find(r, quarantine, state, hash, probing, inPack)
		stale := errors.Is(err, errStaleSnapshot)
		if err == nil || (!stale && !errors.Is(err, plumbing.ErrObjectNotFound)) {
			return answer, err
		}
		if attempt > 0 || (!stale && r.manifests.fresh(state.at)) {
			// The sentinel goes back bare, as go-git's callers compare it.
			if stale {
				return none, err
			}
			return none, plumbing.ErrObjectNotFound
		}
		if state, err = r.manifests.revalidate(); err != nil {
			return none, err
		}
	}
}

// find is one pass of lookup over one manifest.
func find[T any](r *repository, quarantine *quarantine, state *repoState, hash plumbing.Hash, probing bool, inPack func(*packHandle, int64) (T, error)) (T, error) {
	var none T
	// Quarantined packs are decoded into a cache of the quarantine's own: what
	// the repository's cache holds, every reader of the repository is served.
	for _, tier := range []struct {
		packs   []*storedPack
		decoded cache.Object
	}{{quarantine.packs, quarantine.cache}, {state.packs, r.objectCache}} {
		for pack := range packsForLookup(tier.packs, hash, probing) {
			index, offset, err := pack.find(hash, probing)
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				continue
			}
			if errors.Is(err, objstore.ErrNotFound) {
				return none, fmt.Errorf("%w: %w", errStaleSnapshot, err)
			}
			if err != nil {
				return none, err
			}
			if probing {
				return none, nil
			}
			handle := openPack(pack, index, tier.decoded)
			answer, err := inPack(handle, offset)
			_ = handle.file.Close()
			if err != nil {
				err = handle.failure(err)
				// A pack the manifest names that the store no longer holds,
				// however it was read — through the decoder or streamed — is
				// proof that the manifest held is out of date.
				if errors.Is(err, objstore.ErrNotFound) && !errors.Is(err, errStaleSnapshot) {
					err = fmt.Errorf("%w: %w", errStaleSnapshot, err)
				}
				return none, err
			}
			return answer, nil
		}
	}
	return none, plumbing.ErrObjectNotFound
}

// packHandle is a decoder over one pack for the length of one call.
type packHandle struct {
	file    *packFile
	index   *idxfile.MemoryIndex
	decoded cache.Object
	decoder *packfile.Packfile
}

// openPack makes the per-call handle. go-git's decoder keeps a read position
// and scratch state, so it cannot be shared; the parsed index it is given can,
// and is. With no filesystem the decoder returns objects held in memory, which
// is why object reads large objects for themselves: see streamedObject.
func openPack(pack *storedPack, index *idxfile.MemoryIndex, decoded cache.Object) *packHandle {
	file := newPackFile(pack.pack, pack.name+".pack")
	return &packHandle{file: file, index: index, decoded: decoded}
}

func (h *packHandle) packfile() *packfile.Packfile {
	if h.decoder == nil {
		h.decoder = packfile.NewPackfileWithCache(h.index, nil, h.file, h.decoded, 0)
	}
	return h.decoder
}

// object reads whole objects through one scanner and delegates deltas to go-git.
func (h *packHandle) object(hash plumbing.Hash, offset int64) (plumbing.EncodedObject, error) { //nolint:ireturn
	scanner := packObjectScanners.Get().(*packfile.Scanner)
	scanner.Reset(h.file)
	defer func() {
		scanner.Reset(nil) // Release the file without draining its pack.
		packObjectScanners.Put(scanner)
	}()
	header, err := scanner.SeekObjectHeader(offset)
	if err != nil {
		return nil, err
	}
	switch header.Type {
	case plumbing.OFSDeltaObject, plumbing.REFDeltaObject:
		object, err := h.packfile().Get(hash)
		if err != nil {
			return nil, err
		}
		if object.Hash() != hash {
			return nil, fmt.Errorf("delta object %s does not match the stored pack index", hash)
		}
		return object, nil
	case plumbing.CommitObject, plumbing.TreeObject, plumbing.BlobObject, plumbing.TagObject:
	default:
		return nil, fmt.Errorf("read object %s: %w", hash, plumbing.ErrInvalidType)
	}
	if header.Length > streamedObjectBytes {
		return &streamedObject{extents: h.file.extents, name: h.file.Name(), offset: offset, hash: hash, kind: header.Type, size: header.Length}, nil
	}
	// Continue through the same scanner. It bounds inflation by the length
	// in the header and already holds the start of the compressed data.
	object := &plumbing.MemoryObject{}
	object.SetType(header.Type)
	object.SetSize(header.Length)
	size, _, err := scanner.NextObject(object)
	if err != nil {
		return nil, err
	}
	if size != header.Length || object.Hash() != hash {
		return nil, fmt.Errorf("object %s does not match the stored pack index", hash)
	}
	h.decoded.Put(object)
	return object, nil
}

// failure reports what reading the pack came to. The decoder reports a failed
// read in its own terms, and may report it as the object being absent; what the
// store said is what the caller has to hear — above all that an outage is an
// outage, and that a pack which is gone means the manifest held is out of date.
func (h *packHandle) failure(err error) error {
	stored := h.file.failure()
	switch {
	case stored == nil:
		return err
	case errors.Is(stored, objstore.ErrNotFound):
		return fmt.Errorf("%w: %w", errStaleSnapshot, stored)
	default:
		return stored
	}
}

// EncodedObject reads one object: from the cache, else from what is pending,
// else from the pack that holds it.
func (r *repository) EncodedObject(kind plumbing.ObjectType, hash plumbing.Hash) (plumbing.EncodedObject, error) { //nolint:ireturn
	return r.encodedObject(noQuarantine, kind, hash, false)
}

func (r *repository) encodedObject(quarantine *quarantine, kind plumbing.ObjectType, hash plumbing.Hash, readAhead bool) (plumbing.EncodedObject, error) { //nolint:ireturn
	object, cached := r.objectCache.Get(hash)
	if !cached {
		object, cached = quarantine.cache.Get(hash)
	}
	if !cached {
		object, cached = r.pending.get(hash)
	}
	if !cached {
		var err error
		object, err = r.readPackedObject(quarantine, hash, readAhead)
		if err != nil {
			return nil, err
		}
	}
	if kind != plumbing.AnyObject && object.Type() != kind {
		return nil, plumbing.ErrObjectNotFound
	}
	return object, nil
}

func (r *repository) readPackedObject(quarantine *quarantine, hash plumbing.Hash, readAhead bool) (plumbing.EncodedObject, error) { //nolint:ireturn
	read := func() (plumbing.EncodedObject, error) {
		return lookup(r, quarantine, hash, false,
			func(handle *packHandle, offset int64) (plumbing.EncodedObject, error) {
				if !readAhead {
					handle.file.extents.lastDemand = nil
				}
				return handle.object(hash, offset)
			})
	}
	if quarantine != noQuarantine {
		return read()
	}
	key := string(hash[:])
	if readAhead {
		// A streamed object inherits the range policy of its reader.
		key += "+"
	}
	result, err, _ := r.objectReads.Do(key, func() (any, error) {
		if object, held := r.objectCache.Get(hash); held {
			return object, nil
		}
		return read()
	})
	if err != nil {
		return nil, err
	}
	return result.(plumbing.EncodedObject), nil
}

// HasEncodedObject answers a fetch negotiation's question — do you have this? —
// which for most of what it is asked about is no. The filters answer that from
// memory: a pack's index is loaded, and the store asked, only for an object the
// filters cannot rule out.
func (r *repository) HasEncodedObject(hash plumbing.Hash) error {
	return r.hasEncodedObject(noQuarantine, hash)
}

func (r *repository) hasEncodedObject(quarantine *quarantine, hash plumbing.Hash) error {
	if _, cached := r.objectCache.Get(hash); cached {
		return nil
	}
	if _, held := r.pending.get(hash); held {
		return nil
	}
	_, err := lookup(r, quarantine, hash, true, func(*packHandle, int64) (struct{}, error) { return struct{}{}, nil })
	return err
}

// EncodedObjectSize reports an object's inflated size. From a pack it reads the
// object's header, and for a delta the head of the delta, not the object.
func (r *repository) EncodedObjectSize(hash plumbing.Hash) (int64, error) {
	return r.encodedObjectSize(noQuarantine, hash, false)
}

func (r *repository) encodedObjectSize(quarantine *quarantine, hash plumbing.Hash, readAhead bool) (int64, error) {
	if object, cached := r.objectCache.Get(hash); cached {
		return object.Size(), nil
	}
	if object, held := r.pending.get(hash); held {
		return object.Size(), nil
	}
	return lookup(r, quarantine, hash, false,
		func(handle *packHandle, offset int64) (int64, error) {
			if !readAhead {
				handle.file.extents.lastDemand = nil
			}
			return handle.packfile().GetSizeByOffset(offset)
		})
}

// IterEncodedObjects walks every object of a type, what is pending and then
// pack by pack, each object once however many places hold it. It starts from a
// manifest the store has just vouched for, and reads the packs lazily, so
// walking a large repository never holds it in memory.
func (r *repository) IterEncodedObjects(kind plumbing.ObjectType) (storer.EncodedObjectIter, error) { //nolint:ireturn
	state, err := r.manifests.revalidate()
	if err != nil {
		return nil, err
	}
	return &objectWalk{repository: r, kind: kind, pending: r.pending.snapshot(), packs: state.packs, seen: map[plumbing.Hash]struct{}{}}, nil
}

// objectWalk is the iterator IterEncodedObjects returns. Like every go-git
// iterator it belongs to the goroutine that asked for it.
type objectWalk struct {
	repository *repository
	kind       plumbing.ObjectType
	pending    []plumbing.EncodedObject
	packs      []*storedPack
	seen       map[plumbing.Hash]struct{}

	handle  *packHandle
	current storer.EncodedObjectIter
}

func (w *objectWalk) Next() (plumbing.EncodedObject, error) { //nolint:ireturn
	for {
		object, err := w.next()
		if err != nil {
			return nil, err
		}
		if _, duplicate := w.seen[object.Hash()]; duplicate {
			continue
		}
		w.seen[object.Hash()] = struct{}{}
		return object, nil
	}
}

func (w *objectWalk) next() (plumbing.EncodedObject, error) { //nolint:ireturn
	for len(w.pending) > 0 {
		object := w.pending[0]
		w.pending = w.pending[1:]
		if w.kind == plumbing.AnyObject || object.Type() == w.kind {
			return object, nil
		}
	}
	for {
		if w.current != nil {
			object, err := w.current.Next()
			if err == nil {
				return object, nil
			}
			if !errors.Is(err, io.EOF) {
				return nil, w.handle.failure(err)
			}
			w.closePack()
		}
		if len(w.packs) > 0 {
			pack := w.packs[0]
			w.packs = w.packs[1:]
			index, err := pack.loadIndex()
			if err != nil {
				return nil, err
			}
			w.handle = openPack(pack, index, w.repository.objectCache)
			w.current, err = w.handle.packfile().GetByType(w.kind)
			if err != nil {
				w.closePack()
				return nil, err
			}
			continue
		}
		return nil, io.EOF
	}
}

func (w *objectWalk) closePack() {
	if w.current != nil {
		w.current.Close()
	}
	if w.handle != nil {
		_ = w.handle.file.Close()
	}
	w.current, w.handle = nil, nil
}

// ForEach mirrors go-git's storer.ForEachIterator contract.
func (w *objectWalk) ForEach(visit func(plumbing.EncodedObject) error) error {
	defer w.Close()
	for {
		object, err := w.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := visit(object); err != nil {
			if errors.Is(err, storer.ErrStop) {
				return nil
			}
			return err
		}
	}
}

func (w *objectWalk) Close() {
	w.closePack()
	w.pending, w.packs = nil, nil
}

// AddAlternate is not offered: an alternate is a path to another object
// directory on the same disk, and there is no disk.
func (r *repository) AddAlternate(string) error {
	return errors.New("gitstore: an object-store repository cannot have alternates")
}

// References. They are read from the manifest and written by committing to it:
// see manifest.go and commit.go. Nothing here takes a lock. A reference update
// that expects an old value is a mutation that refuses when the draft holds
// another, and the conditional write of the manifest is what makes the
// comparison and the write one step, between goroutines and replicas alike.

// Reference resolves one reference from a manifest inside the freshness bound.
func (r *repository) Reference(name plumbing.ReferenceName) (*plumbing.Reference, error) {
	if err := checkSafeRefName(name); err != nil {
		return nil, err
	}
	state, err := r.manifests.recent()
	if err != nil {
		return nil, err
	}
	return state.reference(name)
}

// IterReferences lists every reference, as each fetch and push begins by doing:
// from the manifest and the snapshot it names, which a handle that has read
// them holds, and never from a listing. The references are gathered before the
// iterator is returned, so the walk holds nothing and the caller may read and
// write the repository from inside it.
func (r *repository) IterReferences() (storer.ReferenceIter, error) { //nolint:ireturn
	state, err := r.manifests.recent()
	if err != nil {
		return nil, err
	}
	return storer.NewReferenceSliceIter(state.references()), nil
}

// SetReference writes a reference whatever it held before.
func (r *repository) SetReference(ref *plumbing.Reference) error {
	_, err := r.commit(func(d *draft) error { return d.set(ref) })
	return err
}

// CheckAndSetReference moves a reference only if it still holds old: the
// compare-and-set, compared as go-git compares it.
func (r *repository) CheckAndSetReference(next, old *plumbing.Reference) error {
	if err := checkSafeRefName(next.Name()); err != nil {
		return err
	}
	_, err := r.commit(func(d *draft) error {
		if old != nil {
			current := d.reference(old.Name())
			if current == nil {
				return plumbing.ErrReferenceNotFound
			}
			if current.Hash() != old.Hash() {
				return gitStorage.ErrReferenceHasChanged
			}
		}
		return d.set(next)
	})
	return err
}

// CreateReference writes a reference only if there is none of that name.
func (r *repository) CreateReference(ref *plumbing.Reference) error {
	if err := checkSafeRefName(ref.Name()); err != nil {
		return err
	}
	_, err := r.commit(func(d *draft) error {
		if d.reference(ref.Name()) != nil {
			return ErrReferenceAlreadyExists
		}
		return d.set(ref)
	})
	return err
}

// RemoveReference removes a reference whatever it held. Removing one that is
// not there is not an error.
func (r *repository) RemoveReference(name plumbing.ReferenceName) error {
	if err := checkSafeRefName(name); err != nil {
		return err
	}
	_, err := r.commit(func(d *draft) error {
		d.remove(name)
		return nil
	})
	return err
}

// RemoveReferenceCAS removes a reference only if it still holds old.
func (r *repository) RemoveReferenceCAS(old *plumbing.Reference) error {
	if err := checkSafeRefName(old.Name()); err != nil {
		return err
	}
	_, err := r.commit(func(d *draft) error {
		current := d.reference(old.Name())
		if current == nil {
			return plumbing.ErrReferenceNotFound
		}
		if current.Type() != old.Type() || current.String() != old.String() {
			return gitStorage.ErrReferenceHasChanged
		}
		d.remove(old.Name())
		return nil
	})
	return err
}

// InitializeRepositoryReferences creates a repository's first branch and points
// HEAD at it, in one commit: no reader finds the branch without HEAD or HEAD
// without the branch, and no other initialization can interleave with it.
func (r *repository) InitializeRepositoryReferences(branch *plumbing.Reference, requireEmpty bool) error {
	if err := checkSafeRefName(branch.Name()); err != nil {
		return err
	}
	_, err := r.commit(func(d *draft) error {
		alreadyInitialized := false
		for name := range d.references() {
			if name.IsBranch() {
				if name == branch.Name() {
					return ErrReferenceAlreadyExists
				}
				alreadyInitialized = true
			}
		}
		if requireEmpty && alreadyInitialized {
			return ErrReferenceAlreadyExists
		}
		if !alreadyInitialized {
			if err := d.set(plumbing.NewSymbolicReference(plumbing.HEAD, branch.Name())); err != nil {
				return err
			}
		}
		return d.set(branch)
	})
	return err
}

// defaultBranch is the branch HEAD names in a repository that has just been
// created, which is go-git's own choice for one.
const defaultBranch = plumbing.Master

// create makes the repository exist: it commits a manifest whose HEAD names a
// branch yet to be born, which is what an empty git repository is. A repository
// that exists already is left exactly as it is — and one the handle holds a
// manifest of exists, however old the manifest, so nothing is asked about it.
func (r *repository) create() error {
	state, err := r.manifests.held()
	if err != nil {
		return err
	}
	if _, err := state.reference(plumbing.HEAD); err == nil {
		return nil
	}
	_, err = r.commit(func(d *draft) error {
		if d.reference(plumbing.HEAD) != nil {
			return nil
		}
		return d.set(plumbing.NewSymbolicReference(plumbing.HEAD, defaultBranch))
	})
	return err
}

// CountLooseRefs reports no loose references: a reference here is an entry in
// the manifest, not an object of its own, and there is nothing to pack.
func (r *repository) CountLooseRefs() (int, error) { return 0, nil }

// PackRefs does nothing, as go-git's in-memory storage does nothing: folding
// the manifest's reference changes into a snapshot is a commit's business.
func (r *repository) PackRefs() error { return nil }

// The small files: config, index, shallow.

// small reads one of the repository's small files, reporting whether it exists.
func (r *repository) small(name string) (data []byte, exists bool, err error) {
	data, _, err = r.shared.getAll(r.shared.baseContext(), r.prefix+name)
	if errors.Is(err, objstore.ErrNotFound) {
		return nil, false, nil
	}
	return data, err == nil, err
}

func (r *repository) setSmall(name string, data []byte) error {
	_, err := r.shared.put(r.shared.baseContext(), storeWriteTimeout, r.prefix+name, bytes.NewReader(data), int64(len(data)), objstore.Always)
	return err
}

// Config reads the repository's config. A repository without one has the
// default for a bare repository, which is the only kind a bucket can hold:
// there is nowhere in it for a work tree.
func (r *repository) Config() (*config.Config, error) {
	data, exists, err := r.small("config")
	if err != nil {
		return nil, err
	}
	if !exists {
		bare := config.NewConfig()
		bare.Core.IsBare = true
		return bare, nil
	}
	return config.ReadConfig(bytes.NewReader(data))
}

// SetConfig validates and writes the repository's config.
func (r *repository) SetConfig(cfg *config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := cfg.Marshal()
	if err != nil {
		return err
	}
	return r.setSmall("config", data)
}

// Index reads the staging index; a bare repository has an empty one.
func (r *repository) Index() (*index.Index, error) {
	decoded := &index.Index{Version: 2}
	data, exists, err := r.small("index")
	if err != nil || !exists {
		return decoded, err
	}
	if err := index.NewDecoder(bufio.NewReader(bytes.NewReader(data))).Decode(decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

// SetIndex writes the staging index.
func (r *repository) SetIndex(idx *index.Index) error {
	var encoded bytes.Buffer
	if err := index.NewEncoder(&encoded).Encode(idx); err != nil {
		return err
	}
	return r.setSmall("index", encoded.Bytes())
}

// Shallow reads the commits at which the repository's history was cut short.
func (r *repository) Shallow() ([]plumbing.Hash, error) {
	data, exists, err := r.small("shallow")
	if err != nil || !exists {
		return nil, err
	}
	var commits []plumbing.Hash
	for _, line := range strings.Fields(string(data)) {
		commits = append(commits, plumbing.NewHash(line))
	}
	return commits, nil
}

// SetShallow writes the commits at which the repository's history is cut short.
func (r *repository) SetShallow(commits []plumbing.Hash) error {
	var encoded strings.Builder
	for _, commit := range commits {
		encoded.WriteString(commit.String() + "\n")
	}
	return r.setSmall("shallow", []byte(encoded.String()))
}

// Module returns a submodule's repository, kept under modules/<name>/ as git
// keeps it. It is memoized for the reason Store.Repository is: a handle owns
// its snapshots.
func (r *repository) Module(name string) (gitStorage.Storer, error) { //nolint:ireturn
	if !validModuleName(name) {
		return nil, fmt.Errorf("invalid submodule name %q", name)
	}
	r.modulesMu.Lock()
	defer r.modulesMu.Unlock()
	if module, ok := r.modules[name]; ok {
		return module, nil
	}
	if r.modules == nil {
		r.modules = map[string]*repository{}
	}
	module := newRepository(r.shared, r.name+"/"+name, r.prefix+path.Join("modules", name)+"/")
	r.modules[name] = module
	return module, nil
}

func validModuleName(name string) bool {
	return name != "" && name != "." && name != ".." && !path.IsAbs(name) &&
		path.Clean(name) == name && !strings.HasPrefix(name, "../") && !strings.ContainsAny(name, "\\\x00")
}
