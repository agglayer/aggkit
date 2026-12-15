package bridgetracker

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/ethereum/go-ethereum/common"
)

const (
	// DefaultActivityEnginePollInterval is the default period between activity refresh rounds
	DefaultActivityEnginePollInterval = 30 * time.Second
	// DefaultActivityEngineMaxConcurrentRefreshes is the default
	// ActivityEngineConfig.MaxConcurrentRefreshes: how many owners tick refreshes at once
	DefaultActivityEngineMaxConcurrentRefreshes = 10
	// DefaultActivityEngineIdleTimeout is the default ActivityEngineConfig.IdleTimeout
	DefaultActivityEngineIdleTimeout = 30 * time.Minute
	// DefaultActivityEngineRefreshTimeout is the default ActivityEngineConfig.RefreshTimeout
	DefaultActivityEngineRefreshTimeout = 2 * time.Minute
)

// ActivityEngineConfig holds the activity engine tunables. Zero values take the defaults above
type ActivityEngineConfig struct {
	// PollInterval is the period between refresh rounds over the supervised owners
	PollInterval time.Duration
	// MaxConcurrentRefreshes bounds how many owners are refreshed at once in total — both
	// tick's regular sweep and the trigger fast-path share this same bound (see refreshOne) —
	// since each refresh is a full multi-network scan (see domain.ActivitySupervisedStore.
	// RefreshAddress), so, unlike the tracker's per-step resolutions, running every supervised
	// owner at once could spawn far more outbound bridge-service/RPC calls than the configured
	// concurrency limits on the scanner side expect. A value <= 0 falls back to
	// DefaultActivityEngineMaxConcurrentRefreshes
	MaxConcurrentRefreshes int
	// IdleTimeout is how long an unaccessed owner is kept supervised before being forgotten
	// (see domain.ActivitySupervisedStore.PruneIdle). A value <= 0 falls back to
	// DefaultActivityEngineIdleTimeout
	IdleTimeout time.Duration
	// RefreshTimeout bounds a single RefreshAddress call (see refreshOne), mirroring
	// EngineConfig.ResolveTimeout's reasoning for the tracker's own per-step resolutions: without
	// it, one hung network scan or RPC client can occupy a concurrency slot indefinitely, and —
	// because tick waits for every refresh it started before returning — wedge the whole loop
	// behind it (see tick's own doc). A value <= 0 falls back to
	// DefaultActivityEngineRefreshTimeout
	RefreshTimeout time.Duration
	// ClaimStateChanges, optional, tells the engine when the tracker has seen a bridge's claim
	// state change, so the activity owners of that bridge are refreshed right away instead of at
	// the next poll tick (see ClaimStateCache, agglayer/aggkit#2020)
	ClaimStateChanges ClaimStateSubscriber
}

// withDefaults returns cfg with every zero-value tunable replaced by its default
func (cfg ActivityEngineConfig) withDefaults() ActivityEngineConfig {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultActivityEnginePollInterval
	}
	if cfg.MaxConcurrentRefreshes <= 0 {
		cfg.MaxConcurrentRefreshes = DefaultActivityEngineMaxConcurrentRefreshes
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultActivityEngineIdleTimeout
	}
	if cfg.RefreshTimeout <= 0 {
		cfg.RefreshTimeout = DefaultActivityEngineRefreshTimeout
	}
	return cfg
}

// ActivityEngine is the background counterpart of the activity endpoints: it watches the
// supervised owners (see domain.ActivitySupervisedStore, domain.ActivityOwner: a from_address or a
// txn_sender lookup) and periodically refreshes each one's cache through the store itself (which
// owns the scanner/claims/tracker driven ports) — mirroring Engine's role for tracked tx IDs, but
// over activity owners instead of (network, tx hash) pairs and with no per-step resolution: one
// refresh is one full scan
type ActivityEngine struct {
	logger aggkitcommon.Logger
	cfg    ActivityEngineConfig
	store  domain.ActivitySupervisedStore
	// now is the clock PruneIdle's cutoff is computed from, injectable for tests
	now func() time.Time

	// sem bounds the number of concurrent RefreshAddress calls in flight at once, shared by
	// both tick's regular sweep and the trigger fast-path (see refreshOne) — sized
	// cfg.MaxConcurrentRefreshes, so a flood of freshly registered owners cannot run more
	// concurrent refreshes in total than a tick on its own would
	sem chan struct{}
	// ticking is true while a tick is in flight; guards against Start's loop stacking overlapping
	// ticks (see startTick)
	ticking atomic.Bool

	// addrLocksMu guards addrLocks, the per-owner locks that serialize RefreshAddress calls of
	// one owner (see lockAddress). Keyed by owner, not address: the from_address and txn_sender
	// lookups of one address are independent caches, so their refreshes never wait for each other
	addrLocksMu sync.Mutex
	addrLocks   map[domain.ActivityOwner]*addressLock

	// nudgedMu guards nudged, the owners with a claim-change refresh queued and not started yet
	// (see nudge): at most one per owner, so a burst of changes never piles up goroutines
	nudgedMu sync.Mutex
	nudged   map[domain.ActivityOwner]struct{}
}

// addressLock is the lock of one owner (a 1-slot channel, so waiting on it can be cancelled),
// with the number of refreshes holding or waiting for it: the entry is dropped when it reaches 0
type addressLock struct {
	slot chan struct{}
	refs int
}

// NewActivityEngine returns an activity engine over the given store
func NewActivityEngine(
	cfg ActivityEngineConfig, logger aggkitcommon.Logger, store domain.ActivitySupervisedStore,
) (*ActivityEngine, error) {
	if store == nil {
		return nil, errors.New("activity engine requires an ActivitySupervisedStore")
	}
	cfg = cfg.withDefaults()
	return &ActivityEngine{
		logger: logger, cfg: cfg, store: store, now: time.Now,
		sem:       make(chan struct{}, cfg.MaxConcurrentRefreshes),
		addrLocks: make(map[domain.ActivityOwner]*addressLock),
		nudged:    make(map[domain.ActivityOwner]struct{}),
	}, nil
}

// Start launches the refresh loop; it stops when ctx is cancelled. Besides the regular poll
// cadence, it also watches the store's ActivityTriggerable channel (if implemented) to refresh
// a freshly registered owner right away instead of leaving it for the next tick — see
// refreshOne and domain.ActivitySupervisedStore.RegisterAndAwait, which is what a caller
// actually waits on.
//
// Both ticks and triggered refreshes run in their own goroutine (see startTick, refreshOne)
// rather than inline in this select loop: tick alone can take far longer than one PollInterval
// once enough owners are supervised (each refresh is a full multi-network scan), and running
// it inline here would stop this loop from reading triggers for that whole time — starving every
// freshly registered owner's fast path behind whatever tick happened to be running, so
// RegisterAndAwait always times out and Execute always 503s for as long as that lasts
func (e *ActivityEngine) Start(ctx context.Context) {
	var triggers <-chan domain.ActivityOwner
	if triggerable, ok := e.store.(domain.ActivityTriggerable); ok {
		triggers = triggerable.Triggers()
	}
	var claimChanges <-chan ClaimStateChange
	if e.cfg.ClaimStateChanges != nil {
		claimChanges = e.cfg.ClaimStateChanges.Subscribe(ClaimStateOriginActivity)
	}

	go func() {
		ticker := time.NewTicker(e.cfg.PollInterval)
		defer ticker.Stop()

		e.startTick(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.startTick(ctx)
			case owner := <-triggers:
				go e.refreshOne(ctx, owner)
			case change := <-claimChanges:
				e.nudge(ctx, change)
			}
		}
	}()
}

// startTick launches tick in its own goroutine, skipping this poll instead of stacking an
// overlapping tick if the previous one is still running (see tick's own doc for why one can run
// long) — this is what lets Start's select loop keep reading triggers while a tick is in
// progress instead of blocking on it inline
func (e *ActivityEngine) startTick(ctx context.Context) {
	if !e.ticking.CompareAndSwap(false, true) {
		e.logger.Warnf("activity engine: skipping poll tick, the previous one is still refreshing")
		return
	}
	go func() {
		defer e.ticking.Store(false)
		e.tick(ctx)
	}()
}

// refreshOne acquires a slot in the shared refresh concurrency bound (see
// ActivityEngineConfig.MaxConcurrentRefreshes) and runs one refresh for owner, bounded by
// ActivityEngineConfig.RefreshTimeout so one hung network scan or RPC client cannot occupy that
// slot indefinitely. Shared by both tick's regular sweep and the trigger fast-path. Errors are
// logged, never fatal to the loop.
//
// Refreshes of the same owner never overlap: a trigger can arrive while a tick is refreshing
// that owner, and a refresh applies a plan computed from the entries it read before scanning
// (see domain.PlanActivityRefresh), so an older plan applied after a newer one could overwrite or
// remove what the newer one just settled. The second refresh waits for the first (before taking a
// concurrency slot) and then reads the entries afresh
func (e *ActivityEngine) refreshOne(ctx context.Context, owner domain.ActivityOwner) {
	e.refreshLocked(ctx, owner, nil)
}

// refreshLocked is refreshOne, calling started (if not nil) once the owner lock is held, right
// before the refresh reads anything — or once giving up because ctx ended
func (e *ActivityEngine) refreshLocked(ctx context.Context, owner domain.ActivityOwner, started func()) {
	unlock, ok := e.lockAddress(ctx, owner)
	if started != nil {
		started()
	}
	if !ok {
		return
	}
	defer unlock()

	select {
	case e.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-e.sem }()

	if ctx.Err() != nil {
		return
	}
	refreshCtx, cancel := context.WithTimeout(ctx, e.cfg.RefreshTimeout)
	defer cancel()
	if err := e.store.RefreshAddress(refreshCtx, owner); err != nil {
		e.logger.Warnf("failed to refresh activity owner %s: %v", owner, err)
	}
}

// nudge refreshes right away the activity owners of the bridge whose claim state the tracker has
// just seen change: the from_address lookup of its from_address (ClaimStateChange.FromAddress)
// and the txn_sender lookup of its txn_sender (ClaimStateChange.TxnSender) — each skipped when
// unknown, i.e. the activity engine has never checked that bridge. Refreshing an owner nobody
// supervises is a no-op of the store (see domain.ActivitySupervisedStore.RefreshAddress). The
// refresh asks isClaimed() on-chain again for every bridge of the owner that is not final, so
// the entry moves to claimed, or back to readyToClaim/pending after a reorg
func (e *ActivityEngine) nudge(ctx context.Context, change ClaimStateChange) {
	if change.FromAddress != (common.Address{}) {
		e.nudgeOwner(ctx, domain.FromOwner(change.FromAddress))
	}
	if change.TxnSender != (common.Address{}) {
		e.nudgeOwner(ctx, domain.TxnSenderOwner(change.TxnSender))
	}
}

// nudgeOwner queues one refresh of owner (see nudge). A refresh already queued for the owner and
// not started yet covers this change too, so at most one queued refresh per owner exists; one
// queued after a refresh has started runs once that one finishes (see refreshOne)
func (e *ActivityEngine) nudgeOwner(ctx context.Context, owner domain.ActivityOwner) {
	e.nudgedMu.Lock()
	if _, queued := e.nudged[owner]; queued {
		e.nudgedMu.Unlock()
		return
	}
	e.nudged[owner] = struct{}{}
	e.nudgedMu.Unlock()

	go e.refreshLocked(ctx, owner, func() {
		e.nudgedMu.Lock()
		delete(e.nudged, owner)
		e.nudgedMu.Unlock()
	})
}

// lockAddress waits until no other refresh of owner is running and returns the function
// that releases it; ok is false when ctx ends first
func (e *ActivityEngine) lockAddress(ctx context.Context, owner domain.ActivityOwner) (unlock func(), ok bool) {
	e.addrLocksMu.Lock()
	lock, exists := e.addrLocks[owner]
	if !exists {
		lock = &addressLock{slot: make(chan struct{}, 1)}
		e.addrLocks[owner] = lock
	}
	lock.refs++
	e.addrLocksMu.Unlock()

	release := func() {
		e.addrLocksMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(e.addrLocks, owner)
		}
		e.addrLocksMu.Unlock()
	}
	select {
	case lock.slot <- struct{}{}:
		return func() {
			<-lock.slot
			release()
		}, true
	case <-ctx.Done():
		release()
		return nil, false
	}
}

// tick forgets the owners whose idle timeout has elapsed (see ActivityEngineConfig.
// IdleTimeout) before enumerating who's left, then refreshes every remaining supervised owner
// concurrently, since each is independent and may hit a different set of networks — bounded by
// the same shared semaphore refreshOne uses for the trigger fast-path (see
// ActivityEngineConfig.MaxConcurrentRefreshes). Pruning first matters most right after an
// upgrade from a store whose idle sweep used to be a no-op (see #1822): without it, every
// long-idle owner accumulated under the old behavior would trigger a full multi-network scan
// on this first tick before being deleted anyway.
//
// Called from its own goroutine (see startTick): the owners supervised at the moment tick
// started can take arbitrarily long to all finish refreshing (again, see RefreshTimeout), so
// nothing about running this inline may ever assume it completes within one PollInterval
func (e *ActivityEngine) tick(ctx context.Context) {
	pruned, err := e.store.PruneIdle(e.now().Add(-e.cfg.IdleTimeout))
	if err != nil {
		e.logger.Warnf("failed to prune idle activity owners: %v", err)
	} else if pruned > 0 {
		e.logger.Infof("forgot %d idle activity owners past the %s idle timeout", pruned, e.cfg.IdleTimeout)
	}
	if ctx.Err() != nil {
		return
	}

	owners, err := e.store.GetActiveAddresses()
	if err != nil {
		e.logger.Warnf("failed to list active activity owners: %v", err)
		return
	}

	var wg sync.WaitGroup
	wg.Add(len(owners))
	for _, owner := range owners {
		go func(owner domain.ActivityOwner) {
			defer wg.Done()
			e.refreshOne(ctx, owner)
		}(owner)
	}
	wg.Wait()
}
