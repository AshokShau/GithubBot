package cache

import (
	"sync"
	"time"
)

type item[V any] struct {
	value      V
	expiration time.Time
}

type Cache[K comparable, V any] struct {
	mu    sync.Mutex
	items sync.Map
}

// New creates a new Cache instance
func New[K comparable, V any]() *Cache[K, V] {
	return &Cache[K, V]{}
}

// Set adds an item to the cache with a specific TTL
func (c *Cache[K, V]) Set(key K, value V, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items.Store(key, item[V]{
		value:      value,
		expiration: time.Now().Add(ttl),
	})
}

// Get retrieves an item from the cache. Returns false if not found or expired.
func (c *Cache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.get(key)
}

func (c *Cache[K, V]) get(key K) (V, bool) {
	val, ok := c.items.Load(key)
	if !ok {
		var zero V
		return zero, false
	}

	itm := val.(item[V])
	if time.Now().After(itm.expiration) {
		c.items.Delete(key)
		var zero V
		return zero, false
	}

	return itm.value, true
}

func (c *Cache[K, V]) GetOrLoad(key K, ttl time.Duration, load func() (V, error)) (V, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if value, ok := c.get(key); ok {
		return value, nil
	}
	value, err := load()
	if err != nil {
		var zero V
		return zero, err
	}
	c.items.Store(key, item[V]{value: value, expiration: time.Now().Add(ttl)})
	return value, nil
}

func (c *Cache[K, V]) Refresh(key K, ttl time.Duration, load func() (V, error)) (V, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, err := load()
	if err != nil {
		c.items.Delete(key)
		var zero V
		return zero, err
	}
	c.items.Store(key, item[V]{value: value, expiration: time.Now().Add(ttl)})
	return value, nil
}

func (c *Cache[K, V]) UpdateIfPresent(key K, update func(V) V) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	val, ok := c.items.Load(key)
	if !ok {
		return false
	}
	itm := val.(item[V])
	if time.Now().After(itm.expiration) {
		c.items.Delete(key)
		return false
	}
	itm.value = update(itm.value)
	c.items.Store(key, itm)
	return true
}

// Delete removes an item from the cache
func (c *Cache[K, V]) Delete(key K) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items.Delete(key)
}

// Cleanup removes expired items
func (c *Cache[K, V]) Cleanup() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items.Range(func(key, value any) bool {
		itm := value.(item[V])
		if time.Now().After(itm.expiration) {
			c.items.Delete(key)
		}
		return true
	})
}
