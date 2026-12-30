package repo

import (
	"container/list"
	"context"
	"sync"
)

// cacheBytes bounds the encoded size of the objects kept in memory.
const cacheBytes = 128 << 20

// cache keeps recently used immutable objects. Entries never go stale, because
// a key always holds the same content.
type cache struct {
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

func newCache(maxBytes int) *cache {
	return &cache{max: maxBytes, order: list.New(), items: map[string]*list.Element{}}
}

func (c *cache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(e)
	return e.Value.(cacheItem).content, true
}

func (c *cache) add(key string, content []byte) {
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

// keyedLock makes callers with the same key take turns. It keeps the lands of
// one server on one ref from racing each other. Correctness does not depend on
// it, because other servers don't share it.
type keyedLock struct {
	mu    sync.Mutex
	locks map[string]*lockEntry
}

type lockEntry struct {
	held  chan struct{}
	users int
}

// lock waits its turn and returns the function that ends it.
func (l *keyedLock) lock(ctx context.Context, key string) (unlock func(), err error) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*lockEntry{}
	}
	e, ok := l.locks[key]
	if !ok {
		e = &lockEntry{held: make(chan struct{}, 1)}
		l.locks[key] = e
	}
	e.users++
	l.mu.Unlock()

	leave := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if e.users--; e.users == 0 {
			delete(l.locks, key)
		}
	}
	select {
	case e.held <- struct{}{}:
		return func() { <-e.held; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
