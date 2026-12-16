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
	mu      sync.Mutex
	limit   int64
	bytes   int64
	entries map[decodedKey]*list.Element
	order   list.List
}

// decodedScope belongs to one repository handle or one push quarantine.
// Each namespace gets independent membership even when object IDs coincide.
type decodedScope struct {
	shared *decodedCache
}

type decodedKey struct {
	scope *decodedScope
	hash  plumbing.Hash
}

type decodedEntry struct {
	key    decodedKey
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
	key := decodedKey{scope: s, hash: object.Hash()}

	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[key]; entry != nil {
		c.order.MoveToFront(entry)
		return
	}
	if c.entries == nil {
		c.entries = make(map[decodedKey]*list.Element)
	}
	for c.bytes > c.limit-size {
		c.remove(c.order.Back())
	}
	c.entries[key] = c.order.PushFront(decodedEntry{key: key, object: object, bytes: size})
	c.bytes += size
}

func (s *decodedScope) Get(hash plumbing.Hash) (plumbing.EncodedObject, bool) { //nolint:ireturn
	c := s.shared
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[decodedKey{scope: s, hash: hash}]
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
	for key, element := range c.entries {
		if key.scope == s {
			c.remove(element)
		}
	}
}

func (c *decodedCache) remove(element *list.Element) {
	entry := element.Value.(decodedEntry)
	delete(c.entries, entry.key)
	c.order.Remove(element)
	c.bytes -= entry.bytes
}
