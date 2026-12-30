package objectstore

import (
	"container/list"
	"sync"
)

// cacheBytes bounds the encoded size of the objects kept in memory.
const cacheBytes = 128 << 20

// Cache keeps recently used immutable objects. Entries never go stale, because
// a key always holds the same content.
type Cache struct {
	mu    sync.Mutex
	max   int
	size  int
	order *list.List // most recently used first
	items map[string]*list.Element
}

type cacheItem struct {
	key     string
	content []byte
}

// NewCache returns an empty Cache.
func NewCache() *Cache {
	return &Cache{max: cacheBytes, order: list.New(), items: map[string]*list.Element{}}
}

// Get returns what is kept under a key.
func (c *Cache) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(e)
	return e.Value.(cacheItem).content, true
}

// Add keeps content, which must not be changed after that.
func (c *Cache) Add(key string, content []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.items[key]; ok || len(content) > c.max/8 {
		return
	}
	c.items[key] = c.order.PushFront(cacheItem{key, content})
	c.size += len(content) + len(key)
	for c.size > c.max {
		e := c.order.Back()
		item := c.order.Remove(e).(cacheItem)
		delete(c.items, item.key)
		c.size -= len(item.content) + len(item.key)
	}
}
