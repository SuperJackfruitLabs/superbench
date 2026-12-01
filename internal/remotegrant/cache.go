package remotegrant

import (
	"cmp"
	"slices"
	"strings"
	"sync"
)

// Cache is benchd's in-memory copy of the active grants, written after the
// database so the sweep never opens a transaction per connection.
type Cache struct {
	mu     sync.RWMutex
	grants map[string]Grant
}

func NewCache(gs []Grant) *Cache {
	c := &Cache{grants: make(map[string]Grant, len(gs))}
	for _, g := range gs {
		c.grants[g.ID] = g
	}
	return c
}

func (c *Cache) Put(g Grant) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.grants[g.ID] = g
}

func (c *Cache) Drop(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.grants, id)
}

func (c *Cache) Get(id string) (Grant, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	g, ok := c.grants[id]
	return g, ok
}

// All returns every cached grant, oldest first (ties by ID).
func (c *Cache) All() []Grant {
	c.mu.RLock()
	out := make([]Grant, 0, len(c.grants))
	for _, g := range c.grants {
		out = append(out, g)
	}
	c.mu.RUnlock()
	slices.SortFunc(out, func(a, b Grant) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	return out
}

// ReplaceKeyList swaps the key-list grants for gs in one step: every cached
// FromKeyList grant goes, gs comes in, and every other grant stays.
func (c *Cache) ReplaceKeyList(gs []Grant) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, g := range c.grants {
		if g.FromKeyList() {
			delete(c.grants, id)
		}
	}
	for _, g := range gs {
		c.grants[g.ID] = g
	}
}
