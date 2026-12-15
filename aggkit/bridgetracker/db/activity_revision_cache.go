package db

import (
	"sync"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
)

// activityRevisionCache keeps the revision GetActivityRevision last computed for each owner (see
// domain.ActivityOwner: the same address under the two lookup kinds is two entries), so a request
// does not read every activity_bridge row of the owner again while none of them changed (the
// revision is read on every GET, 304s included). Every write to an owner's rows invalidates its
// entry (see invalidate); an entry is only stored if no write to that owner happened while it was
// being computed, which a per-owner generation tells: a computation records the generation it
// started at (begin) and store drops its result if the generation moved meanwhile. Generations
// come from one counter, so an owner forgotten and seen again never reuses one
type activityRevisionCache struct {
	mu        sync.Mutex
	next      uint64
	gens      map[domain.ActivityOwner]uint64
	revisions map[domain.ActivityOwner]string
}

func newActivityRevisionCache() *activityRevisionCache {
	return &activityRevisionCache{
		gens: make(map[domain.ActivityOwner]uint64), revisions: make(map[domain.ActivityOwner]string),
	}
}

// get returns owner's cached revision, if any
func (c *activityRevisionCache) get(owner domain.ActivityOwner) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	revision, ok := c.revisions[owner]
	return revision, ok
}

// begin returns the generation a computation of owner's revision starts at
func (c *activityRevisionCache) begin(owner domain.ActivityOwner) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	gen, ok := c.gens[owner]
	if !ok {
		c.next++
		gen = c.next
		c.gens[owner] = gen
	}
	return gen
}

// store caches revision for owner, computed from generation gen, unless owner was written since
func (c *activityRevisionCache) store(owner domain.ActivityOwner, gen uint64, revision string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if current, ok := c.gens[owner]; ok && current == gen {
		c.revisions[owner] = revision
	}
}

// invalidate drops owner's cached revision and moves its generation, so a computation that read
// the rows before the write cannot store its result. Callers invalidate both before and after
// writing owner's rows
func (c *activityRevisionCache) invalidate(owner domain.ActivityOwner) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	c.gens[owner] = c.next
	delete(c.revisions, owner)
}

// forget drops owner altogether (its rows are gone), and so does reset for every owner
func (c *activityRevisionCache) forget(owner domain.ActivityOwner) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.gens, owner)
	delete(c.revisions, owner)
}

func (c *activityRevisionCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gens = make(map[domain.ActivityOwner]uint64)
	c.revisions = make(map[domain.ActivityOwner]string)
}
