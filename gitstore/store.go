package gitstore

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"path"
	"sync"
	"time"

	gitStorage "github.com/go-git/go-git/v5/storage"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/e6qu/bleephub/gitstore/objstore"
)

// Store is a bucket prefix holding many repositories, each under
// <prefix>/<owner>/<repo>/: a manifest, and the packs and sidecars it names. It is the one value an
// application builds at startup; every repository handle, and every sibling
// prefix made with Sub, shares its connection, its tunables, its circuit
// breaker and its pack cache.
type Store struct {
	shared *storeShared
	prefix string
}

// storeShared is what a Store and every Sub of it hold in common.
type storeShared struct {
	bucket  objstore.Bucket
	opts    Options
	breaker *s3Breaker
	// now is the clock every freshness bound is measured on. It is a field so a
	// test can move time rather than wait for it.
	now func() time.Time

	mu sync.Mutex
	// baseCtx is the server-lifetime context every store call derives from, so
	// in-flight I/O is cancelled on shutdown instead of detaching.
	baseCtx context.Context
	// repositories holds the one handle per repository, by key prefix. A handle
	// owns the snapshots of what its repository holds, so two handles on one
	// repository would each pay to learn what the other already knew.
	repositories map[string]*repository

	// chunkFetch coalesces concurrent fetches of one pack extent. A replica that
	// starts cold under load has every clone ask for the same extents at once;
	// without this each of them pays for its own copy of identical bytes.
	chunkFetch          singleflight.Group
	decoded             decodedCache
	memoryOnlyPackCache *packDiskCache
}

// Open returns the store of repositories kept under prefix in bucket. Of opts,
// the connection fields (Region, Credentials, Transport) and MultipartBytes
// belong to whoever built the bucket, and are not consulted here.
func Open(bucket objstore.Bucket, prefix string, opts Options) *Store {
	opts = opts.resolved()
	var memoryOnlyPackCache *packDiskCache
	if opts.CacheBytes == 0 && opts.MemoryCacheBytes > 0 {
		memoryOnlyPackCache = newPackDiskCache("", 0)
		memoryOnlyPackCache.memoryLimit = opts.MemoryCacheBytes
	}
	return &Store{
		prefix: prefix,
		shared: &storeShared{
			bucket:              bucket,
			opts:                opts,
			breaker:             newS3Breaker(opts.BreakerThreshold, opts.BreakerCooldown),
			now:                 time.Now,
			baseCtx:             context.Background(),
			repositories:        map[string]*repository{},
			decoded:             decodedCache{limit: opts.DecodedCacheBytes},
			memoryOnlyPackCache: memoryOnlyPackCache,
		},
	}
}

// OpenS3 opens a store on an S3-compatible bucket. An empty endpoint targets
// AWS S3 in opts.Region; anything else is addressed path-style. The pack size
// above which an upload goes in parts, opts.MultipartBytes, is also the size of
// those parts.
func OpenS3(_ context.Context, endpoint, bucket, prefix string, opts Options) (*Store, error) {
	region := opts.resolved().Region
	driver, err := objstore.NewS3(bucket, objstore.S3Options{
		Endpoint:    endpoint,
		Region:      region,
		Credentials: opts.Credentials,
		Transport:   opts.Transport,
		PartBytes:   opts.UploadPieceBytes(),
	})
	if err != nil {
		return nil, err
	}
	return Open(driver, prefix, opts), nil
}

// Bucket returns the bucket the store keeps its repositories in.
func (s *Store) Bucket() objstore.Bucket { return s.shared.bucket }

// Prefix reports the key prefix all of this store's objects live under.
func (s *Store) Prefix() string { return s.prefix }

// Sub returns the store of a sibling prefix on the same bucket, sharing this
// one's connection, tunables, base context and circuit breaker.
func (s *Store) Sub(prefix string) *Store {
	return &Store{shared: s.shared, prefix: prefix}
}

// SetBaseContext installs the server-lifetime context (cancelled on shutdown) so
// in-flight object-store I/O aborts when the process is draining. It applies to
// every Sub and every repository handle.
func (s *Store) SetBaseContext(ctx context.Context) {
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	s.shared.baseCtx = ctx
}

func (s *storeShared) baseContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseCtx
}

// repositoryPrefix is the key prefix, ending in "/", under which a repository's
// objects live.
func (s *Store) repositoryPrefix(fullName string) string {
	return path.Join(s.prefix, fullName) + "/"
}

// Repository returns the handle on the repository fullName. There is one handle
// per repository for the life of the store, safe for concurrent use: it owns the
// snapshots of what the repository holds, and sharing it is what lets one
// request's listing answer the next.
func (s *Store) Repository(fullName string) (gitStorage.Storer, error) { //nolint:ireturn
	if err := ValidateRepoStorageFullName(fullName); err != nil {
		return nil, err
	}
	prefix := s.repositoryPrefix(fullName)
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	handle, ok := s.shared.repositories[prefix]
	if !ok {
		handle = newRepository(s.shared, fullName, prefix)
		s.shared.repositories[prefix] = handle
	}
	return handle, nil
}

// ExistingRepository returns the handle on a repository the caller knows to
// exist, and ErrNoManifest if the store holds no manifest for it. It is how an
// application opens what it created earlier: a repository without a manifest is
// then either lost or — in a deployment that predates the manifest — one that
// has not been through Adopt, and in neither case is it an empty repository to
// be initialized over.
func (s *Store) ExistingRepository(fullName string) (gitStorage.Storer, error) { //nolint:ireturn
	handle, state, err := s.reopen(fullName)
	if err != nil {
		return nil, err
	}
	if !state.exists() {
		return nil, fmt.Errorf("%s: %w", fullName, ErrNoManifest)
	}
	return handle, nil
}

// OpenOrInitRepository opens the current repository of this name or creates it
// if the manifest is absent. A cached handle from an earlier use of the name
// cannot initialize over its replacement.
func (s *Store) OpenOrInitRepository(fullName string) (gitStorage.Storer, error) { //nolint:ireturn
	handle, _, err := s.reopen(fullName)
	if err != nil {
		return nil, err
	}
	if err := handle.create(); err != nil {
		return nil, err
	}
	return handle, nil
}

func (s *Store) reopen(fullName string) (*repository, *repoState, error) {
	handle, err := s.Repository(fullName)
	if err != nil {
		return nil, nil, err
	}
	current := handle.(*repository)
	state, err := current.manifests.revalidate()
	if errors.Is(err, errRepositoryReplaced) {
		// A peer may have removed and recreated this name. Keep old handles
		// bound to the generation they opened, and share a new handle with
		// callers reopening the name.
		s.shared.mu.Lock()
		replacement := s.shared.repositories[current.prefix]
		if replacement == current || replacement == nil {
			replacement = newRepository(s.shared, fullName, current.prefix)
			s.shared.repositories[current.prefix] = replacement
		}
		s.shared.mu.Unlock()
		current = replacement
		state, err = replacement.manifests.revalidate()
	}
	return current, state, err
}

// forget drops the handles of repositories whose objects have just been moved
// or removed underneath them, so the next Repository call learns the prefix
// afresh rather than serve a snapshot of what is no longer there.
func (s *Store) forget(fullNames ...string) {
	s.shared.mu.Lock()
	defer s.shared.mu.Unlock()
	for _, fullName := range fullNames {
		delete(s.shared.repositories, s.repositoryPrefix(fullName))
	}
}

// CopyRepository copies the live repository at oldFull to newFull, leaving the source
// intact. A rename of a live repository runs it outside the application's store
// lock so both names coexist and readers at the old one keep working; the caller
// deletes the old repository after swapping its metadata.
//
// The manifest names the live packs and reference snapshot to copy. Submodule
// manifests are discovered by listing only modules/. The destination root
// manifest is published after all copies succeed. The caller must reserve
// newFull against concurrent creation, deletion and rename.
func (s *Store) CopyRepository(oldFull, newFull string) error {
	if err := validateMoveNames(oldFull, newFull); err != nil {
		return err
	}
	return s.copyRepositoryTree(oldFull, newFull, false)
}

func (s *Store) copyRepositoryTree(oldFull, newFull string, freezeModules bool) error {
	oldPrefix := s.repositoryPrefix(oldFull)
	newPrefix := s.repositoryPrefix(newFull)
	ctx := s.shared.baseContext()
	source, err := s.readCopySource(ctx, oldPrefix, newPrefix)
	if err != nil || oldPrefix == newPrefix {
		return err
	}

	modules, err := s.modulePaths(ctx, oldPrefix)
	if err != nil {
		return err
	}
	if freezeModules {
		for _, module := range modules {
			if _, err := s.setRenameTarget(oldPrefix+module, newFull+"/"+module, fenceExisting); err != nil {
				return err
			}
		}
	}
	// Copy descendants first. The destination's root manifest remains absent
	// if a module copy fails, so the caller can roll back the whole tree.
	for i := len(modules) - 1; i >= 0; i-- {
		module := modules[i]
		oldModule, newModule := oldPrefix+module, newPrefix+module
		held, err := s.readCopySource(ctx, oldModule, newModule)
		if err != nil {
			return err
		}
		if err := s.copyManifest(ctx, oldModule, newModule, held); err != nil {
			return err
		}
	}
	if err := s.copyManifest(ctx, oldPrefix, newPrefix, source); err != nil {
		return err
	}
	s.forget(newFull)
	return nil
}

func (s *Store) readCopySource(ctx context.Context, oldPrefix, newPrefix string) (*manifest, error) {
	data, _, err := s.shared.getAll(ctx, oldPrefix+manifestName)
	if errors.Is(err, objstore.ErrNotFound) {
		return nil, fmt.Errorf("copy %s: %w", oldPrefix, ErrNoManifest)
	}
	if err != nil {
		return nil, err
	}
	if oldPrefix != newPrefix {
		if _, err := s.shared.head(ctx, newPrefix+manifestName); err == nil {
			return nil, fmt.Errorf("copy %s: destination %s exists: %w", oldPrefix, newPrefix, objstore.ErrConditionNotMet)
		} else if !errors.Is(err, objstore.ErrNotFound) {
			return nil, err
		}
	}
	return decodeManifest(data)
}

func (s *Store) copyManifest(ctx context.Context, oldPrefix, newPrefix string, source *manifest) error {
	// The destination has a fresh generation and fresh physical keys. Its
	// counter starts at the destination's first publication.
	source.Sequence = 1
	snapshot := source.Refs.Snapshot
	if snapshot != "" {
		copiedKey, err := newRefSnapshotKey(source.Sequence)
		if err != nil {
			return err
		}
		source.Refs.Snapshot = copiedKey
	}
	// Server-side copies, as many at once as a fork's are: a repository of many
	// packs is a round trip each, and a rename waited out every one of them.
	var copies errgroup.Group
	copies.SetLimit(copyPackParallelism)
	for i, pack := range source.Packs {
		name := newStoredPackName(pack.Name, 0)
		for _, suffix := range packKeySuffixes {
			from := oldPrefix + path.Join("objects", "pack", pack.Name+suffix)
			to := newPrefix + path.Join("objects", "pack", name+suffix)
			copies.Go(func() error {
				return s.shared.copyObject(ctx, from, to)
			})
		}
		source.Packs[i].Name = name
	}
	if snapshot != "" {
		copies.Go(func() error {
			return s.shared.copyObject(ctx, oldPrefix+snapshot, newPrefix+source.Refs.Snapshot)
		})
	}
	for _, key := range []string{"config", "index", "shallow"} {
		copies.Go(func() error {
			err := s.shared.copyObject(ctx, oldPrefix+key, newPrefix+key)
			if errors.Is(err, objstore.ErrNotFound) {
				return nil
			}
			return err
		})
	}
	if err := copies.Wait(); err != nil {
		return err
	}
	source.Retired = nil
	source.RenameTarget = ""
	source.Generation = rand.Text()
	source.Format = manifestFormat
	source.PackEpoch = 0
	held, err := source.encode()
	if err != nil {
		return err
	}
	return s.shared.putRenameManifest(ctx, newPrefix+manifestName, held, objstore.IfAbsent())
}

// RenameRepository moves a repository (copy, then delete). It is the single-shot
// form for a move fast enough to make under the application's store lock; a
// live repository is moved with PrepareRename and DeleteRepository around the
// metadata swap.
func (s *Store) RenameRepository(oldFull, newFull string) error {
	if err := s.PrepareRename(oldFull, newFull); err != nil {
		return errors.Join(err, s.CancelRename(oldFull, newFull))
	}
	if oldFull == newFull {
		return nil
	}
	return s.DeleteRepository(oldFull)
}

// RequireEmptyRepository checks the whole prefix, including objects without a
// manifest. Callers hold the namespace reservation from here through cleanup.
func (s *Store) RequireEmptyRepository(fullName string) error {
	if err := ValidateRepoStorageFullName(fullName); err != nil {
		return err
	}
	prefix := s.repositoryPrefix(fullName)
	return s.shared.call(s.shared.baseContext(), storeListTimeout, func(ctx context.Context) error {
		return s.shared.bucket.List(ctx, prefix, func(objstore.Entry) error {
			return fmt.Errorf("destination %s contains objects: %w", fullName, objstore.ErrConditionNotMet)
		})
	})
}

// DeleteRepository removes every object of a repository, the manifest first:
// with it gone the repository is gone, in one step, and what is left is keys
// nothing names.
func (s *Store) DeleteRepository(fullName string) error {
	if err := ValidateRepoStorageFullName(fullName); err != nil {
		return err
	}
	prefix := s.repositoryPrefix(fullName)
	ctx := s.shared.baseContext()
	defer s.forget(fullName)
	if err := s.shared.deleteObject(ctx, prefix+manifestName); err != nil {
		return err
	}
	// Start a new listing after each batch, so the memory and request time for
	// one batch stay bounded and writers racing the deletion are swept too.
	const batchSize = 1000
	keys := make([]string, 0, batchSize)
	batchFull := errors.New("repository deletion batch is full")
	for {
		keys = keys[:0]
		if err := s.shared.call(ctx, storeListTimeout, func(ctx context.Context) error {
			err := s.shared.bucket.List(ctx, prefix, func(entry objstore.Entry) error {
				keys = append(keys, entry.Key)
				if len(keys) == cap(keys) {
					return batchFull
				}
				return nil
			})
			if errors.Is(err, batchFull) {
				return nil
			}
			return err
		}); err != nil {
			return err
		}
		if len(keys) == 0 {
			return nil
		}
		if err := s.shared.deleteMany(ctx, keys); err != nil {
			return err
		}
	}
}

// The timeouts of one store call, by what the call moves. They are ceilings on
// a wedged request, not paces: a healthy store answers in milliseconds.
const (
	storeReadTimeout   = 30 * time.Second
	storeHeadTimeout   = 15 * time.Second
	storeWriteTimeout  = 60 * time.Second
	storeCopyTimeout   = 10 * time.Minute
	storeListTimeout   = 60 * time.Second
	storeDeleteTimeout = 60 * time.Second
	storeExtentTimeout = 120 * time.Second
)

// call makes one object-store call: refused at once while the circuit breaker
// is open, bounded by timeout, and cancelled with the base context as well as
// with parent. Every request this package makes goes through it, which is what
// makes a dead store fail in microseconds everywhere rather than wherever
// someone remembered to check.
func (s *storeShared) call(parent context.Context, timeout time.Duration, do func(ctx context.Context) error) error {
	if err := s.breaker.check(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	stop := context.AfterFunc(s.baseContext(), cancel)
	defer stop()
	err := do(ctx)
	s.breaker.record(err)
	return err
}

// getAll reads a whole object. It is for the small ones — the manifest, a
// reference snapshot, the config — and reads the body inside the call so that the
// timeout and the breaker cover the transfer and not only the headers.
func (s *storeShared) getAll(parent context.Context, key string) ([]byte, objstore.Info, error) {
	var data []byte
	var info objstore.Info
	err := s.call(parent, storeReadTimeout, func(ctx context.Context) error {
		body, described, err := s.bucket.Get(ctx, key)
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		info = described
		data, err = io.ReadAll(body)
		if err != nil {
			return fmt.Errorf("read %s: %w", key, err)
		}
		return nil
	})
	return data, info, err
}

// getAllIfChanged is getAll for a reader that holds the object at a version: it
// answers objstore.ErrNotModified, having moved no body, while the object is
// still at it.
func (s *storeShared) getAllIfChanged(parent context.Context, key string, held objstore.Version) ([]byte, objstore.Info, error) {
	var data []byte
	var info objstore.Info
	err := s.call(parent, storeReadTimeout, func(ctx context.Context) error {
		body, described, err := s.bucket.GetIfChanged(ctx, key, held)
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		info = described
		data, err = io.ReadAll(body)
		if err != nil {
			return fmt.Errorf("read %s: %w", key, err)
		}
		return nil
	})
	return data, info, err
}

// readRange fills adjacent buffers from one bucket response. Its caller owns
// the timeout and circuit breaker for the demand read.
func (s *storeShared) readRange(ctx context.Context, key string, offset int64, parts ...[]byte) error {
	var length int64
	for _, part := range parts {
		length += int64(len(part))
	}
	body, _, err := s.bucket.GetRange(ctx, key, offset, length)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	for _, part := range parts {
		if _, err := io.ReadFull(body, part); err != nil {
			return fmt.Errorf("read %s: %w", key, err)
		}
	}
	var extra [1]byte
	if _, err := io.ReadFull(body, extra[:]); !errors.Is(err, io.EOF) {
		if err != nil {
			return fmt.Errorf("read %s: %w", key, err)
		}
		return fmt.Errorf("read %s: range %d+%d returned too many bytes", key, offset, length)
	}
	return nil
}

func (s *storeShared) head(parent context.Context, key string) (objstore.Info, error) {
	var info objstore.Info
	err := s.call(parent, storeHeadTimeout, func(ctx context.Context) error {
		var err error
		info, err = s.bucket.Head(ctx, key)
		return err
	})
	return info, err
}

// put writes an object. timeout is the caller's because it is the one argument
// that depends on what is being written: a reference, or a pack of gigabytes.
func (s *storeShared) put(parent context.Context, timeout time.Duration, key string, body io.Reader, size int64, condition objstore.Condition) (objstore.Version, error) {
	return s.putWithMetadata(parent, timeout, key, body, size, condition, nil)
}

func (s *storeShared) putWithMetadata(parent context.Context, timeout time.Duration, key string, body io.Reader, size int64, condition objstore.Condition, metadata objstore.Metadata) (objstore.Version, error) {
	var version objstore.Version
	err := s.call(parent, timeout, func(ctx context.Context) error {
		var err error
		version, err = s.bucket.Put(ctx, key, body, size, condition, metadata)
		return err
	})
	return version, err
}

func (s *storeShared) deleteObject(parent context.Context, key string) error {
	return s.call(parent, storeDeleteTimeout, func(ctx context.Context) error {
		return s.bucket.Delete(ctx, key)
	})
}

func (s *storeShared) deleteMany(parent context.Context, keys []string) error {
	return s.call(parent, storeDeleteTimeout, func(ctx context.Context) error {
		if err := s.bucket.DeleteMany(ctx, keys); err != nil {
			return err
		}
		return ctx.Err()
	})
}

// list visits every object under prefix. visit cannot fail, so an error from
// here is always the store's and the breaker may count it.
func (s *storeShared) list(parent context.Context, prefix string, visit func(objstore.Entry)) error {
	return s.call(parent, storeListTimeout, func(ctx context.Context) error {
		return s.bucket.List(ctx, prefix, func(entry objstore.Entry) error {
			visit(entry)
			return nil
		})
	})
}

func (s *storeShared) copyObject(parent context.Context, sourceKey, destinationKey string) error {
	return s.call(parent, storeCopyTimeout, func(ctx context.Context) error {
		return s.bucket.Copy(ctx, sourceKey, destinationKey)
	})
}
