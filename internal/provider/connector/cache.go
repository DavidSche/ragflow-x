package connector

import "sync"

// renderedCache keeps the rendered document of the objects one scan just saw,
// and keeps it under a byte budget.
//
// Providers that materialize a record while they enumerate it (a database row,
// a REST collection item) can hand Download the bytes they already built
// instead of re-reading the source: the runtime always downloads the entries of
// the page it just listed, so the cache hit is the ordinary path, not a lucky
// one. The miss path stays an explicit error — guessing a primary key from a
// sanitized document key would fetch the wrong row.
type renderedCache struct {
	mu    sync.Mutex
	items map[string][]byte
	order []string
	bytes int
	max   int
}

func (c *renderedCache) remember(key string, content []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string][]byte{}
	}
	if _, ok := c.items[key]; ok {
		return
	}
	c.items[key] = content
	c.order = append(c.order, key)
	c.bytes += len(content)
	for c.bytes > c.max && len(c.order) > 1 {
		oldest := c.order[0]
		c.order = c.order[1:]
		c.bytes -= len(c.items[oldest])
		delete(c.items, oldest)
	}
}

func (c *renderedCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.items[key]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), v...), true
}
