package bridgetracker

import (
	"context"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

const (
	// DefaultClaimStateTTL is the default Config.ClaimStateTTL: how long a claim state read by
	// the tracker is reused without asking the destination bridge contract again. Same as the
	// tracker's poll interval (DefaultEnginePollInterval), so a tracked bridge costs at most about
	// one isClaimed() call per tick, however many of its checks ask for it
	DefaultClaimStateTTL = DefaultEnginePollInterval

	// claimStateEvictAfter is how long an entry nobody has read or written is kept. It only
	// bounds memory: an evicted entry is simply checked on-chain again the next time it is needed
	claimStateEvictAfter = 30 * time.Minute
	// claimStateSweepInterval is the minimum time between two sweeps of idle entries
	claimStateSweepInterval = time.Minute
	// DefaultClaimStateFetchTimeout bounds one on-chain isClaimed() call of the cache. The call
	// runs under its own context, not the one of the caller that started it (several callers may
	// share it, and each one stops waiting when its own context ends, see ClaimStateCache)
	DefaultClaimStateFetchTimeout = 30 * time.Second
	// claimStateChangesBuffer is the capacity of each subscriber's change channel. A change that
	// does not fit is dropped: the subscriber's own regular cycle still picks it up
	claimStateChangesBuffer = 256
)

// ClaimStateKey identifies one bridge's claim on its destination network, exactly as isClaimed()
// takes it: the destination network whose bridge contract is asked, the network whose local exit
// tree holds the bridge (the network the bridge tx was sent to) and its deposit count there
type ClaimStateKey struct {
	DestinationNetwork uint32
	SourceNetwork      uint32
	DepositCount       uint32
}

// ClaimStateOrigin tells which engine made the isClaimed() call behind a ClaimStateChange
type ClaimStateOrigin int

const (
	// ClaimStateOriginTracker is the tracker engine: cached reads (ClaimStateCache.IsClaimed)
	ClaimStateOriginTracker ClaimStateOrigin = iota
	// ClaimStateOriginActivity is the activity engine: fresh reads (ClaimStateCache.CheckFresh)
	ClaimStateOriginActivity
)

// ClaimStateChange reports that the known claim state of Key changed: unclaimed -> claimed, or
// claimed -> unclaimed (a claim removed by a reorg)
type ClaimStateChange struct {
	Key     ClaimStateKey
	Claimed bool
	// FromAddress is the from_address of the bridge when the activity engine has checked it (its
	// from_address lookup is an activity owner to refresh), the zero address otherwise
	FromAddress common.Address
	// TxnSender is the txn_sender (tx.from) of the bridge when the activity engine has checked it
	// (its txn_sender lookup is an activity owner to refresh), the zero address otherwise
	TxnSender common.Address
	// Origin is the engine whose call observed the change
	Origin ClaimStateOrigin
}

// ClaimStateSubscriber is the port the engines use to be told about ClaimStateChanges
type ClaimStateSubscriber interface {
	// Subscribe returns a channel receiving every change observed by a call of another origin
	// than origin (an engine is not told about what it observed itself). The channel is buffered
	// and never closed; a change that does not fit is dropped
	Subscribe(origin ClaimStateOrigin) <-chan ClaimStateChange
}

// ClaimStateFetcher makes the actual on-chain isClaimed() call for key
type ClaimStateFetcher func(ctx context.Context, key ClaimStateKey) (bool, error)

// ClaimStateCache is the claim state shared by the tracker and the activity engines, so both
// endpoints agree on whether a bridge is claimed and each engine notices a claim (or a reorged-out
// claim) the other one saw first. Every isClaimed() call of both engines goes through it:
//   - the tracker reads through it (IsClaimed): an entry checked less than ttl ago is served
//     without any call; past that, one call is made, shared by every tracker caller asking for the
//     same key meanwhile (single-flight);
//   - the activity engine always makes its own call (CheckFresh, never served from the cache nor
//     from a call that started before it), and writes the result into the cache.
//
// Results are written in the order the calls started, not finished: an older, slower result never
// overwrites a newer one, and its callers get the newer stored value instead of it. A failed call
// writes nothing (the last known value stays and the error goes back to the caller). When a written
// value differs from the previous one, a ClaimStateChange is sent to the subscribers of the other
// origin. The cache knows nothing about finality: a final
// claim is simply not asked about any more by each engine's own logic, and any other entry
// expires after ttl like the rest. Safe for concurrent use
type ClaimStateCache struct {
	ttl   time.Duration
	fetch ClaimStateFetcher
	// fetchTimeout bounds each call of fetch (DefaultClaimStateFetchTimeout), injectable for tests
	fetchTimeout time.Duration
	// now is the clock, injectable for tests
	now func() time.Time

	mu        sync.Mutex
	entries   map[ClaimStateKey]*claimStateEntry
	seq       uint64
	lastSweep time.Time

	subsMu sync.Mutex
	subs   []claimStateSubscription
}

// claimStateEntry is the known state of one key
type claimStateEntry struct {
	// known is whether a call has ever succeeded for this key (claimed is meaningless otherwise)
	known   bool
	claimed bool
	// checkedAt is when the call that produced claimed started, and checkedSeq its order: a
	// result is only written if it started after the one already stored
	checkedAt  time.Time
	checkedSeq uint64
	// invalidated is set by InvalidateBridge and cleared by the next stored result: while set,
	// checkedSeq was advanced by the invalidation, not by a newer observation, so claimed is not
	// newer than the answer of a call that started before it
	invalidated bool
	// fromAddress and txnSender are the from_address and txn_sender of the bridge, when the
	// activity engine has told them
	fromAddress common.Address
	txnSender   common.Address
	// inflight is the latest call started for this key that has not finished, nil if none
	inflight *claimStateFlight
	// running counts the calls in progress for this key (the entry is never evicted meanwhile)
	running  int
	lastUsed time.Time
}

// claimStateFlight is one isClaimed() call in progress; done is closed once claimed/err are set
type claimStateFlight struct {
	done    chan struct{}
	claimed bool
	err     error
}

type claimStateSubscription struct {
	origin ClaimStateOrigin
	ch     chan ClaimStateChange
}

// NewClaimStateCache returns a cache making its calls through fetch. ttl is how long the tracker's
// reads reuse a checked value; ttl <= 0 falls back to DefaultClaimStateTTL
func NewClaimStateCache(ttl time.Duration, fetch ClaimStateFetcher) *ClaimStateCache {
	if ttl <= 0 {
		ttl = DefaultClaimStateTTL
	}
	return &ClaimStateCache{
		ttl:          ttl,
		fetch:        fetch,
		fetchTimeout: DefaultClaimStateFetchTimeout,
		now:          time.Now,
		entries:      make(map[ClaimStateKey]*claimStateEntry),
	}
}

// IsClaimed is the tracker's read: the cached value if it was checked less than ttl ago,
// otherwise the result of one on-chain call, shared with any call already in progress for key
func (c *ClaimStateCache) IsClaimed(ctx context.Context, key ClaimStateKey) (bool, error) {
	c.mu.Lock()
	now := c.now()
	entry := c.entryLocked(key, now)
	if entry.known && now.Sub(entry.checkedAt) < c.ttl {
		claimed := entry.claimed
		c.mu.Unlock()
		return claimed, nil
	}
	if flight := entry.inflight; flight != nil {
		c.mu.Unlock()
		return waitClaimStateFlight(ctx, flight)
	}
	flight := c.startLocked(key, entry, now, ClaimStateOriginTracker)
	c.mu.Unlock()

	return waitClaimStateFlight(ctx, flight)
}

// CheckFresh is the activity engine's read: it always makes its own on-chain call, whatever the
// cache holds or is already asking, and writes the result into the cache (see ClaimStateCache).
// fromAddress and txnSender, the from_address and the txn_sender of the bridge, are remembered so
// a change seen by the tracker can be pointed at the activity owners to refresh (its from_address
// and txn_sender lookups); the zero address leaves either one unknown
func (c *ClaimStateCache) CheckFresh(
	ctx context.Context, key ClaimStateKey, fromAddress, txnSender common.Address,
) (bool, error) {
	c.mu.Lock()
	now := c.now()
	entry := c.entryLocked(key, now)
	if fromAddress != (common.Address{}) {
		entry.fromAddress = fromAddress
	}
	if txnSender != (common.Address{}) {
		entry.txnSender = txnSender
	}
	flight := c.startLocked(key, entry, now, ClaimStateOriginActivity)
	c.mu.Unlock()

	return waitClaimStateFlight(ctx, flight)
}

// InvalidateBridge forgets how fresh the known claim state of bridge is, so the next tracker read
// asks on-chain again instead of reusing it within the TTL, and does not join a call that started
// before. A call that started before is not allowed to write its result any more either (it would
// bring back a pre-flush value and timestamp). The value itself is kept, so the next check still
// notifies a change. Used by the tracker
// endpoints' flush_cache (developer mode), which must force a fresh isClaimed() check
func (c *ClaimStateCache) InvalidateBridge(bridge *BridgeInfo) {
	if bridge == nil {
		return
	}
	key := ClaimStateKey{
		DestinationNetwork: bridge.DestinationNetwork, SourceNetwork: bridge.NetworkID,
		DepositCount: bridge.DepositCount,
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[key]; ok {
		entry.checkedAt = time.Time{}
		entry.inflight = nil
		// every call started so far has seq <= c.seq: none of them can write any more
		entry.checkedSeq = c.seq
		entry.invalidated = true
	}
}

// Subscribe implements ClaimStateSubscriber
func (c *ClaimStateCache) Subscribe(origin ClaimStateOrigin) <-chan ClaimStateChange {
	ch := make(chan ClaimStateChange, claimStateChangesBuffer)
	c.subsMu.Lock()
	c.subs = append(c.subs, claimStateSubscription{origin: origin, ch: ch})
	c.subsMu.Unlock()
	return ch
}

// entryLocked returns key's entry, creating it if needed, marked as used now. c.mu must be held
func (c *ClaimStateCache) entryLocked(key ClaimStateKey, now time.Time) *claimStateEntry {
	c.sweepLocked(now)
	entry, ok := c.entries[key]
	if !ok {
		entry = &claimStateEntry{}
		c.entries[key] = entry
	}
	entry.lastUsed = now
	return entry
}

// startLocked starts a new call for key as entry's latest in-flight one and returns it. The call
// runs in its own goroutine under its own context, bounded by fetchTimeout: it is shared by every
// caller that joins it, so no caller's context (cancelled when its own work ends) may cut it short
// for the others. c.mu must be held
func (c *ClaimStateCache) startLocked(
	key ClaimStateKey, entry *claimStateEntry, started time.Time, origin ClaimStateOrigin,
) *claimStateFlight {
	c.seq++
	flight := &claimStateFlight{done: make(chan struct{})}
	entry.inflight = flight
	entry.running++
	go c.run(key, entry, flight, c.seq, started, origin)
	return flight
}

// run makes the call of flight, writes its result if no newer one is stored and notifies a
// change. started/seq are when and in which order the call started
func (c *ClaimStateCache) run(
	key ClaimStateKey, entry *claimStateEntry, flight *claimStateFlight,
	seq uint64, started time.Time, origin ClaimStateOrigin,
) {
	ctx, cancel := context.WithTimeout(context.Background(), c.fetchTimeout)
	claimed, err := c.fetch(ctx, key)
	cancel()

	var change *ClaimStateChange
	c.mu.Lock()
	entry.running--
	if entry.inflight == flight {
		entry.inflight = nil
	}
	switch {
	case err != nil:
		// nothing written: the last known value stays, the error goes back to the callers
	case seq > entry.checkedSeq:
		if entry.known && entry.claimed != claimed {
			change = &ClaimStateChange{
				Key: key, Claimed: claimed, FromAddress: entry.fromAddress, TxnSender: entry.txnSender,
				Origin: origin,
			}
		}
		entry.known, entry.claimed = true, claimed
		entry.checkedAt, entry.checkedSeq = started, seq
		entry.invalidated = false
	case entry.known && !entry.invalidated:
		// a call that started after this one has already stored its answer: this older one is
		// discarded, and its callers get the newer stored value instead, so a stale answer never
		// drives either engine (it would be neither notified nor corrected until the next cycle)
		claimed = entry.claimed
	default:
		// the entry was invalidated after this call started, and nothing newer has been stored:
		// the answer is not written (it may predate the flush), but it is still the latest one
		// known, so its callers get it rather than the value the invalidation kept
	}
	flight.claimed, flight.err = claimed, err
	close(flight.done)
	c.mu.Unlock()

	if change != nil {
		c.notify(*change)
	}
}

// notify sends change, without blocking, to every subscriber of another origin
func (c *ClaimStateCache) notify(change ClaimStateChange) {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	for _, sub := range c.subs {
		if sub.origin == change.Origin {
			continue
		}
		select {
		case sub.ch <- change:
		default: // full: the subscriber's regular cycle picks the change up
		}
	}
}

// sweepLocked forgets, at most once per claimStateSweepInterval, the entries nobody has used for
// claimStateEvictAfter and that have no call in progress. c.mu must be held
func (c *ClaimStateCache) sweepLocked(now time.Time) {
	if now.Sub(c.lastSweep) < claimStateSweepInterval {
		return
	}
	c.lastSweep = now
	for key, entry := range c.entries {
		if entry.running == 0 && now.Sub(entry.lastUsed) >= claimStateEvictAfter {
			delete(c.entries, key)
		}
	}
}

// waitClaimStateFlight waits for flight's result, or for ctx to end first
func waitClaimStateFlight(ctx context.Context, flight *claimStateFlight) (bool, error) {
	select {
	case <-flight.done:
		return flight.claimed, flight.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
