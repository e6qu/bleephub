package gitstore

import (
	"container/list"
	"sync"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
)

const (
	defaultDecodedCacheBytes = 96 << 20
	// Charge for the cache entry as well as the object so very small objects
	// cannot dominate the budget with list nodes and map entries.
	decodedEntryBytes = 128
)

// decodedCache is the store's shared budget for inflated Git objects.
type decodedCache struct {
	mu    sync.Mutex
	limit int64
	bytes int64
	order list.List
}

// decodedScope belongs to one repository handle or one push quarantine.
// Each namespace gets independent membership even when object IDs coincide.
type decodedScope struct {
	shared  *decodedCache
	entries map[plumbing.Hash]*list.Element // guarded by shared.mu
	closed  bool
}

type decodedEntry struct {
	scope  *decodedScope
	hash   plumbing.Hash
	object plumbing.EncodedObject
	bytes  int64
}

func (c *decodedCache) scope() cache.Object { //nolint:ireturn
	if c.limit == 0 {
		return noCache{}
	}
	return &decodedScope{shared: c}
}

func (s *decodedScope) Put(object plumbing.EncodedObject) {
	c := s.shared
	size := object.Size()
	if size < 0 || size > c.limit-decodedEntryBytes {
		return
	}
	size += decodedEntryBytes
	hash := object.Hash()

	c.mu.Lock()
	defer c.mu.Unlock()
	if s.closed {
		return
	}
	if entry := s.entries[hash]; entry != nil {
		c.order.MoveToFront(entry)
		return
	}
	if s.entries == nil {
		s.entries = make(map[plumbing.Hash]*list.Element)
	}
	for c.bytes > c.limit-size {
		c.remove(c.order.Back())
	}
	s.entries[hash] = c.order.PushFront(decodedEntry{scope: s, hash: hash, object: object, bytes: size})
	c.bytes += size
}

func (s *decodedScope) Get(hash plumbing.Hash) (plumbing.EncodedObject, bool) { //nolint:ireturn
	c := s.shared
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := s.entries[hash]
	if entry == nil {
		return nil, false
	}
	c.order.MoveToFront(entry)
	return entry.Value.(decodedEntry).object, true
}

func (s *decodedScope) Clear() {
	c := s.shared
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, element := range s.entries {
		c.remove(element)
	}
	s.entries = nil
}

// finishDecoded ends a push scope. After a successful manifest commit,
// transfer its entries to the repository without charging them twice or
// changing their recency. A failed or aborted push discards its entries.
func finishDecoded(source, destination cache.Object) {
	s, ok := source.(*decodedScope)
	if !ok {
		return
	}
	target, _ := destination.(*decodedScope)
	c := s.shared
	c.mu.Lock()
	defer c.mu.Unlock()
	s.closed = true
	for hash, element := range s.entries {
		if target == nil || target.entries[hash] != nil {
			c.remove(element)
			continue
		}
		entry := element.Value.(decodedEntry)
		entry.scope = target
		element.Value = entry
		if target.entries == nil {
			target.entries = make(map[plumbing.Hash]*list.Element)
		}
		target.entries[hash] = element
	}
	s.entries = nil
}

func (c *decodedCache) remove(element *list.Element) {
	entry := element.Value.(decodedEntry)
	delete(entry.scope.entries, entry.hash)
	c.order.Remove(element)
	c.bytes -= entry.bytes
}
