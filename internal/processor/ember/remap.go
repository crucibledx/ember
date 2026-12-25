package ember

import (
	"container/list"
	"sync"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/crucibledx/ember/internal/extension/registry"
)

type spanKey struct {
	trace pcommon.TraceID
	span  pcommon.SpanID
}

type remap struct {
	moved    bool
	run      registry.Key
	toolID   string
	newTrace pcommon.TraceID
	newSpan  pcommon.SpanID
}

type cacheItem[V any] struct {
	key     spanKey
	value   V
	expires time.Time
}

// spanCache maps original span ids to V, bounded by entry count (least recently used first out) and by a TTL from
// the last write. Evicted entries are dropped silently.
type spanCache[V any] struct {
	mu    sync.Mutex
	now   func() time.Time
	ttl   time.Duration
	limit int
	items map[spanKey]*list.Element
	lru   *list.List
}

func newSpanCache[V any](limit int, ttl time.Duration) *spanCache[V] {
	return &spanCache[V]{now: time.Now, ttl: ttl, limit: limit, items: map[spanKey]*list.Element{}, lru: list.New()}
}

func (c *spanCache[V]) get(key spanKey) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lookup(key)
}

func (c *spanCache[V]) put(key spanKey, value V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store(key, value)
}

// update stores change applied to key's current value, the zero value when it has none.
func (c *spanCache[V]) update(key spanKey, change func(V) V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	current, _ := c.lookup(key)
	c.store(key, change(current))
}

// take returns key's value and removes it.
func (c *spanCache[V]) take(key spanKey) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.lookup(key)
	if ok {
		c.remove(c.items[key])
	}
	return value, ok
}

func (c *spanCache[V]) lookup(key spanKey) (V, bool) {
	var zero V
	element := c.items[key]
	if element == nil {
		return zero, false
	}
	item := element.Value.(cacheItem[V])
	if !c.now().Before(item.expires) {
		c.remove(element)
		return zero, false
	}
	c.lru.MoveToFront(element)
	return item.value, true
}

func (c *spanCache[V]) store(key spanKey, value V) {
	if c.limit == 0 {
		return
	}
	item := cacheItem[V]{key: key, value: value, expires: c.now().Add(c.ttl)}
	if element := c.items[key]; element != nil {
		element.Value = item
		c.lru.MoveToFront(element)
		return
	}
	c.items[key] = c.lru.PushFront(item)
	for c.lru.Len() > c.limit {
		c.remove(c.lru.Back())
	}
}

func (c *spanCache[V]) remove(element *list.Element) {
	item := element.Value.(cacheItem[V])
	delete(c.items, item.key)
	c.lru.Remove(element)
}
