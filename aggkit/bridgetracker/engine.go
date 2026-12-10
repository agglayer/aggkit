package bridgetracker

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
)

const (
	// DefaultEnginePollInterval is the default period between engine resolution rounds
	DefaultEnginePollInterval = 10 * time.Second
	// DefaultEngineResolveTimeout is the default per-bridge budget for one resolution
	DefaultEngineResolveTimeout = 30 * time.Second
	// DefaultEngineUnresolvedTimeout is the default time a supervised tx is given to resolve
	// (FindBridge succeeding) before it is marked as terminally failed, regardless of why it
	// hasn't resolved (the tx may not be mined yet, or a source keeps failing transiently)
	DefaultEngineUnresolvedTimeout = 30 * time.Second
	// DefaultEngineRetentionPeriod is the default time a terminal bridge (Finished, or failed
	// to ever resolve) stays queryable before being forgotten. Clients polling or subscribed
	// observe the terminal TrackingStatus during this window; once forgotten, a new request
	// for the same tx re-registers it and tracking restarts from scratch — the retry path for
	// a tx the tracker gave up on
	DefaultEngineRetentionPeriod = 10 * time.Minute
	// DefaultEngineIdleTimeout is the default time a bridge — terminal or still active — is
	// kept once nobody has read it (no Get/GetAndAwait) and it has no active WebSocket
	// subscriber. It bounds the memory an abandoned tracker holds onto regardless of whether it
	// ever resolves, on top of RetentionPeriod's grace period for the ones that do. Set well
	// above PollInterval and a plausible client poll cadence so a caller polling at a normal
	// pace never sees its bridge evicted between two of its own requests
	DefaultEngineIdleTimeout = 30 * time.Minute
	// DefaultEnginePendingClaimCheckTimeout is the default EngineConfig.PendingClaimCheckTimeout:
	// how long the opportunistic isClaimed() check of a pending step may take (see
	// domain.ResolveSteps). Short on purpose: it only shortcuts a step the tracker would otherwise
	// reach anyway, and a destination whose RPC hangs must not hold the resolution round
	DefaultEnginePendingClaimCheckTimeout = 5 * time.Second
	// DefaultEngineBackfillTimeout is the default EngineConfig.BackfillTimeout: how long one
	// attempt to backfill a bridge's skipped steps may take (see domain.BackfillSkippedSteps).
	// Short on purpose: the backfill is optional, it is tried again on every tick, and a hanging
	// source must not hold the resolution round
	DefaultEngineBackfillTimeout = 5 * time.Second
	// DefaultEngineMaxConcurrentResolutions is the default EngineConfig.MaxConcurrentResolutions:
	// how many active bridges tick resolves at once
	DefaultEngineMaxConcurrentResolutions = 50
)

// EngineConfig holds the tracking engine tunables. Zero values take the defaults above
type EngineConfig struct {
	// PollInterval is the period between resolution rounds over the supervised list
	PollInterval time.Duration
	// ResolveTimeout bounds the source calls of a single bridge resolution
	ResolveTimeout time.Duration
	// UnresolvedTimeout is how long a supervised tx is given, since first seen unresolved, to
	// have FindBridge succeed before it is marked terminally failed (TrackingStatus becomes
	// Error, with an exhausted ErrorStep explaining why)
	UnresolvedTimeout time.Duration
	// RetentionPeriod is how long a terminal bridge stays queryable before being forgotten
	// (see DefaultEngineRetentionPeriod)
	RetentionPeriod time.Duration
	// IdleTimeout is how long an unaccessed, unsubscribed bridge — terminal or still active —
	// is kept before being forgotten (see DefaultEngineIdleTimeout)
	IdleTimeout time.Duration
	// MaxConcurrentResolutions bounds how many active bridges tick resolves at once: the
	// supervised list can hold as many entries as Config.MaxTrackedBridges allows (registration
	// is externally driven), so resolving it with one goroutine per entry and no cap could spawn
	// as many outbound source calls at once, exhausting memory/sockets/RPC capacity well before
	// that many bridges are ever actually active. A value <= 0 falls back to
	// DefaultEngineMaxConcurrentResolutions
	MaxConcurrentResolutions int
	// PendingClaimCheckTimeout bounds the opportunistic isClaimed() check of a bridge whose
	// current step is pending (see domain.ResolveSteps); not reaching an answer in time only means
	// "try again next tick". Not configurable from TOML. A value <= 0 falls back to
	// DefaultEnginePendingClaimCheckTimeout
	PendingClaimCheckTimeout time.Duration
	// BackfillTimeout bounds one attempt to backfill the steps the claimed-bridge fallback skipped
	// (see Engine.backfill); it runs outside, and does not consume, ResolveTimeout. Not
	// configurable from TOML. A value <= 0 falls back to DefaultEngineBackfillTimeout
	BackfillTimeout time.Duration
}

// withDefaults returns cfg with every zero-value tunable replaced by its default
func (cfg EngineConfig) withDefaults() EngineConfig {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultEnginePollInterval
	}
	if cfg.ResolveTimeout <= 0 {
		cfg.ResolveTimeout = DefaultEngineResolveTimeout
	}
	if cfg.UnresolvedTimeout <= 0 {
		cfg.UnresolvedTimeout = DefaultEngineUnresolvedTimeout
	}
	if cfg.RetentionPeriod <= 0 {
		cfg.RetentionPeriod = DefaultEngineRetentionPeriod
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultEngineIdleTimeout
	}
	if cfg.MaxConcurrentResolutions <= 0 {
		cfg.MaxConcurrentResolutions = DefaultEngineMaxConcurrentResolutions
	}
	if cfg.PendingClaimCheckTimeout <= 0 {
		cfg.PendingClaimCheckTimeout = DefaultEnginePendingClaimCheckTimeout
	}
	if cfg.BackfillTimeout <= 0 {
		cfg.BackfillTimeout = DefaultEngineBackfillTimeout
	}
	return cfg
}

// EngineSources groups the driven ports the engine resolves bridge facts through. Each is
// handed directly to the one or two step resolvers that need it (see createResolvers) rather
// than adapted into one do-everything port
type EngineSources struct {
	Bridges                BridgeEventSource
	Certificates           CertificateSource
	GERs                   GERSource
	WaitingGERUpdateSource domain.WaitingGERUpdateSource
	LERs                   LERSource
	ClaimChecker           ClaimChecker
	Claims                 ClaimSource
	Settlement             SettlementSource
	// SettlementHistory backs WaitL1SettledGERResolver's exact-settlement search (see issue
	// #1817): in practice the same concrete instance as Certificates, which also implements
	// domain.SettlementHistorySource
	SettlementHistory domain.SettlementHistorySource
	// OriginBlocks re-checks that the origin block of a resolved bridge is still canonical while
	// it is not final (see domain.CheckOrigin, agglayer/aggkit#1970)
	OriginBlocks domain.OriginBlockSource
	// Finality decides whether the origin bridge and the claim are final (see
	// finality.Resolver). A tracking is only closed once its claim is final
	Finality domain.FinalityResolver
	// InjectedGERs re-checks a completed StepWaitingGERInjection without scanning the L2, and
	// tells whether an L1 info leaf is final where there is no injection (see
	// domain.ReverifySteps). In practice the same instance as GERs
	InjectedGERs domain.InjectedGERChecker
	// ClaimStateChanges, optional, tells the engine when the activity endpoint has seen a
	// bridge's claim state change, so the bridges it concerns are re-evaluated right away instead
	// of at the next tick (see ClaimStateCache, agglayer/aggkit#2020). In practice the same
	// ClaimStateCache ClaimChecker reads through
	ClaimStateChanges ClaimStateSubscriber
}

// Engine is the tracking engine: it watches the supervised list, resolves the status of
// every active bridge through the fact sources and stores each change (which the registry
// fans out to REST polls and WebSocket subscribers). All engine-private resolution state
// (resolved bridge facts, not-found counter, last published status/steps) lives in the store
// itself, as part of each bridge's TrackingData
type Engine struct {
	logger  aggkitcommon.Logger
	cfg     EngineConfig
	store   SupervisedStore
	sources EngineSources
	// now is the clock, injectable for tests
	now       func() time.Time
	resolvers map[types.BridgeStep]domain.StepResolver
	// checkers are the ports re-evaluating a tracking that is not final yet (see
	// resolveBridgeStep and domain.ReverifySteps)
	checkers domain.ReorgCheckers
}

// NewEngine returns a tracking engine over the given store and fact sources
func NewEngine(
	cfg EngineConfig,
	logger aggkitcommon.Logger,
	store SupervisedStore,
	sources EngineSources,
) (*Engine, error) {
	switch {
	case store == nil:
		return nil, errors.New("engine requires a SupervisedStore")
	case sources.Bridges == nil:
		return nil, errors.New("engine requires a BridgeEventSource")
	case sources.Certificates == nil:
		return nil, errors.New("engine requires a CertificateSource")
	case sources.GERs == nil:
		return nil, errors.New("engine requires a GERSource")
	case sources.LERs == nil:
		return nil, errors.New("engine requires a LERSource")
	case sources.ClaimChecker == nil:
		return nil, errors.New("engine requires a ClaimChecker")
	case sources.Claims == nil:
		return nil, errors.New("engine requires a ClaimSource")
	case sources.SettlementHistory == nil:
		return nil, errors.New("engine requires a SettlementHistorySource")
	case sources.Settlement == nil:
		return nil, errors.New("engine requires a SettlementSource")
	case sources.OriginBlocks == nil:
		return nil, errors.New("engine requires an OriginBlockSource")
	case sources.Finality == nil:
		return nil, errors.New("engine requires a FinalityResolver")
	case sources.InjectedGERs == nil:
		return nil, errors.New("engine requires an InjectedGERChecker")
	}
	resolvers := createResolvers(logger, sources)

	return &Engine{
		logger:    logger,
		cfg:       cfg.withDefaults(),
		store:     store,
		sources:   sources,
		now:       time.Now,
		resolvers: resolvers,
		checkers: domain.ReorgCheckers{
			OriginBlocks: sources.OriginBlocks,
			Finality:     sources.Finality,
			ClaimChecker: sources.ClaimChecker,
			Claims:       sources.Claims,
			InjectedGERs: sources.InjectedGERs,
			Leaves:       sources.GERs,
		},
	}, nil
}

func createResolvers(logger aggkitcommon.Logger, sources EngineSources) map[types.BridgeStep]domain.StepResolver {
	return map[types.BridgeStep]domain.StepResolver{
		types.StepWaitingGERUpdate:   domain.NewWaitingGERUpdateResolver(logger, sources.WaitingGERUpdateSource),
		types.StepWaitingLERUpdate:   domain.NewWaitingLERUpdateResolver(sources.LERs),
		types.StepPendingInclusion:   domain.NewPendingInclusionResolver(sources.Certificates),
		types.StepCertificatePending: domain.NewCertificatePendingResolver(sources.Certificates),
		types.StepWaitL1SettledGER: domain.NewWaitL1SettledGERResolver(
			sources.Settlement, sources.GERs, sources.SettlementHistory),
		types.StepWaitingL1InfoLeafAvailable: domain.NewWaitingL1InfoLeafAvailableResolver(sources.GERs),
		types.StepWaitingGERInjection:        domain.NewWaitingGERInjectionResolver(sources.GERs),
		types.StepWaitingClaim:               domain.NewWaitingClaimResolver(sources.ClaimChecker),
		types.StepClaimed:                    domain.NewClaimedResolver(sources.Claims),
	}
}

// Start launches the resolution loop; it stops when ctx is cancelled. Besides the regular
// poll cadence, it also watches the store's Triggerable channel (if implemented) to resolve a
// freshly registered bridge right away instead of leaving it for the next tick — see
// resolveTriggered and SupervisedStore.GetAndAwait, which is what a caller actually waits on —
// and EngineSources.ClaimStateChanges (if set) to re-evaluate the bridges whose claim state the
// activity endpoint has just seen change (see resolveClaimChange). Both run inline in this loop,
// like a tick, so a bridge is never resolved by two of them at once
func (e *Engine) Start(ctx context.Context) {
	var triggers <-chan domain.TrackingID
	if triggerable, ok := e.store.(domain.Triggerable); ok {
		triggers = triggerable.Triggers()
	}
	var claimChanges <-chan ClaimStateChange
	if e.sources.ClaimStateChanges != nil {
		claimChanges = e.sources.ClaimStateChanges.Subscribe(ClaimStateOriginTracker)
	}

	go func() {
		ticker := time.NewTicker(e.cfg.PollInterval)
		defer ticker.Stop()

		e.tick(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.tick(ctx)
			case id := <-triggers:
				e.resolveTriggered(ctx, id)
			case change := <-claimChanges:
				e.resolveClaimChange(ctx, change)
			}
		}
	}()
}

// resolveTriggered resolves a single freshly registered bridge immediately, outside of the
// regular poll cadence, so a caller blocked in GetAndAwait does not have to wait out a full
// PollInterval for its first real update. Errors are handled the same way as tick's per-bridge
// resolution: logged/persisted inside resolveBridgeStep, never fatal to the loop. A miss (the
// bridge was pruned, or the signal is stale) is silently ignored: the regular tick already
// covers anything still worth tracking
func (e *Engine) resolveTriggered(ctx context.Context, id domain.TrackingID) {
	tracking, err := e.store.Get(id, false)
	if err != nil {
		return
	}
	_ = e.resolveBridgeStep(ctx, tracking)
}

// resolveClaimChange re-evaluates right away every active tracking of the bridge whose claim state
// changed (a claim the activity endpoint saw first, or a claim removed by a reorg): its checks read
// the new value from the shared ClaimStateCache, without another on-chain call, so the tracking
// skips to StepClaimed, or goes back to the steps it skipped, without waiting for the next tick.
// Like resolveTriggered, errors are handled inside resolveBridgeStep
func (e *Engine) resolveClaimChange(ctx context.Context, change ClaimStateChange) {
	source := change.Key.SourceNetwork
	active, err := e.store.GetTrackerActives(&source)
	if err != nil {
		e.logger.Warnf("failed to list active bridges of network %d: %v", source, err)
		return
	}
	for _, tracking := range active {
		info := tracking.Info()
		if info == nil || info.DestinationNetwork != change.Key.DestinationNetwork ||
			info.DepositCount != change.Key.DepositCount || info.NetworkID != change.Key.SourceNetwork {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		e.logger.Debugf("%s: claim state changed to claimed=%v, re-evaluating", tracking.ID(), change.Claimed)
		_ = e.resolveBridgeStep(ctx, tracking)
	}
}

// tick runs one resolution round over the supervised list — every active bridge resolved
// concurrently, since each is independent and may hit a different network/service, up to
// EngineConfig.MaxConcurrentResolutions at once so the list's size (not itself bounded, see
// Config.MaxTrackedBridges) never dictates how many outbound source calls run simultaneously —
// then forgets the terminal entries whose retention has elapsed (see
// EngineConfig.RetentionPeriod) and the unaccessed, unsubscribed entries whose idle timeout has
// elapsed (see EngineConfig.IdleTimeout). SupervisedStore's own methods are safe for concurrent
// use (see memoryRegistry.mu), which is what makes resolving the active list in parallel safe here
func (e *Engine) tick(ctx context.Context) {
	active, err := e.store.GetTrackerActives(nil)
	if err != nil {
		e.logger.Warnf("failed to list active bridges: %v", err)
		return
	}

	sem := make(chan struct{}, e.cfg.MaxConcurrentResolutions)
	var wg sync.WaitGroup
	wg.Add(len(active))
	for _, tracking := range active {
		sem <- struct{}{}
		go func(tracking *domain.TrackingData) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			// errors are already logged/persisted inside resolveBridgeStep; one bridge failing to
			// resolve must not stop the rest of the active list
			_ = e.resolveBridgeStep(ctx, tracking)
		}(tracking)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}

	pruned, err := e.store.PruneTerminal(e.now().Add(-e.cfg.RetentionPeriod))
	if err != nil {
		e.logger.Warnf("failed to prune terminal bridges: %v", err)
		return
	}
	if pruned > 0 {
		e.logger.Infof("forgot %d terminal bridges past the %s retention", pruned, e.cfg.RetentionPeriod)
	}

	prunedIdle, err := e.store.PruneIdle(e.now().Add(-e.cfg.IdleTimeout))
	if err != nil {
		e.logger.Warnf("failed to prune idle bridges: %v", err)
		return
	}
	if prunedIdle > 0 {
		e.logger.Infof("forgot %d idle bridges past the %s idle timeout", prunedIdle, e.cfg.IdleTimeout)
	}
}

// resolveBridgeStep resolves one step of progress for a bridge, incrementally: FindBridge
// only if its facts are not yet known (once resolved they are persisted and skipped on later
// ticks), then domain.ResolveSteps for whichever step is currently unmet — milestones already
// persisted as done are not re-queried by it, only the pending ones are (it naturally stops at
// the first unmet one). A source failure is persisted as a step-level error instead of
// only being logged — see persistStepError. On success, all mutations for the tick — including
// the bridge's tx-level facts (Info) the first time FindBridge resolves it — are merged into a
// single tx, committed together with the steps through exactly one atomic UpdateTracking call
// (see persist) so subscribers only ever see one consistent, fully-merged snapshot:
// never one where BridgeStatus is already populated but AllSteps still reflects the bare,
// just-seeded pending path instead of what ResolveSteps actually computed for it.
//
// Until the tracking is final (its claim's block is final, see domain.TrackingData.IsFinal —
// a final tracking is no longer in the active list at all) every tick also re-evaluates what a
// reorg can undo (agglayer/aggkit#1970), before the forward resolution:
//   - domain.CheckOrigin, while the origin block is not final: an origin block reorged out
//     discards the resolved facts (domain.ResetBridgeTx) and FindBridge resolves the tx again
//     in the same tick, wherever it was re-included (a bridge FindBridge just resolved only gets
//     its finality checked, domain.OriginFinality);
//   - domain.ReverifySteps: the claim, and at readyToClaim the GER injection and the L1 info
//     leaf, moving the tracking back when one is gone.
//
// A claim found by the forward resolution is checked for finality right away
// (domain.FinalizeClaim). The steps the claimed-bridge fallback skipped are backfilled
// (domain.BackfillSkippedSteps) before each point where the claim can be found final. A backward
// move is persisted and published like any other change
func (e *Engine) resolveBridgeStep(parent context.Context, tracking *domain.TrackingData) error {
	budget := newResolveBudget(parent, e.cfg.ResolveTimeout)
	defer func() { budget.cancel() }()
	ctx := budget.ctx

	id := tracking.ID()
	originalTx := tracking.BridgeTx()
	originalSteps := tracking.AllSteps()

	wasResolved := originalTx.IsDone()
	tracking, reorged := domain.CheckOrigin(ctx, e.logger, e.checkers, tracking)
	if reorged {
		tracking = domain.ResetBridgeTx(tracking)
	}

	resolved, err := e.resolveBridgeTx(ctx, tracking)
	if err != nil {
		e.logger.Debugf("resolving bridge %s fails", id)
		return err
	}
	if !wasResolved || reorged {
		// just (re)resolved by FindBridge: its block hash is fresh, only its finality is unknown
		resolved = domain.OriginFinality(ctx, e.logger, e.checkers, resolved)
	}

	// the steps the claimed-bridge fallback skipped are filled in as the sources catch up, before
	// anything can decide the claim is final (ReverifySteps re-checks a Done claim's finality):
	// once final, whatever is still skipped stays so
	resolved = e.backfill(parent, budget, resolved)
	ctx = budget.ctx
	checked := domain.ReverifySteps(ctx, e.logger, e.checkers, resolved, e.now())
	claimedBefore := checked.ClaimDone()

	stepped, err := e.computeAllSteps(ctx, checked)
	if err != nil {
		e.persistStepError(id, err, stepped)
		return err
	}
	if !claimedBefore && stepped.ClaimDone() {
		// the claim was found this tick, possibly right after skipping steps: one more backfill
		// attempt before FinalizeClaim, which may close the tracking for good
		stepped = e.backfill(parent, budget, stepped)
		stepped = domain.FinalizeClaim(budget.ctx, e.logger, e.checkers, stepped)
	}

	txChanged := originalTx.String() != stepped.BridgeTx().String()
	if txChanged || !reflect.DeepEqual(originalSteps, stepped.AllSteps()) {
		return e.persist(id, stepped.BridgeTx(), stepped.AllSteps())
	}
	return nil
}

// backfill runs domain.BackfillSkippedSteps for tracking under its own deadline
// (EngineConfig.BackfillTimeout, from parent), never under the resolution budget: it is optional,
// and a skipped step's source that hangs must not starve the mandatory claim work after it
// (ReverifySteps, FinalizeClaim). The time it took is given back to budget, so that work keeps the
// whole ResolveTimeout it would have without backfilling
func (e *Engine) backfill(
	parent context.Context, budget *resolveBudget, tracking *domain.TrackingData,
) *domain.TrackingData {
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, e.cfg.BackfillTimeout)
	defer cancel()
	backfilled := domain.BackfillSkippedSteps(ctx, e.logger, e.resolvers, tracking)
	budget.extend(time.Since(start))
	return backfilled
}

// resolveBudget is the deadline of one bridge's resolution (EngineConfig.ResolveTimeout), which
// can be pushed back by the time spent on optional work run outside it (see Engine.backfill)
type resolveBudget struct {
	parent   context.Context
	deadline time.Time
	ctx      context.Context
	cancel   context.CancelFunc
}

func newResolveBudget(parent context.Context, timeout time.Duration) *resolveBudget {
	b := &resolveBudget{parent: parent, deadline: time.Now().Add(timeout)}
	b.ctx, b.cancel = context.WithDeadline(parent, b.deadline)
	return b
}

// extend pushes the deadline back by d; ctx is replaced by a context with the new deadline
func (b *resolveBudget) extend(d time.Duration) {
	if d <= 0 {
		return
	}
	b.cancel()
	b.deadline = b.deadline.Add(d)
	b.ctx, b.cancel = context.WithDeadline(b.parent, b.deadline)
}

// resolveBridgeTx returns the bridge's resolved facts and its current expected path. Unlike a
// transient/permanent failure (persisted immediately via persistResolveFailure, since there is
// nothing further to compute for it this tick), a success is deliberately left unpersisted: the
// caller (resolveBridgeStep) still has to run computeAllSteps over it, and commits both together
// in one call so subscribers never observe Info populated ahead of the steps it unlocked.
// domain.ResolveBridgeTx owns the FindBridge call and its outcome (see its doc); this method's
// own job is only logging and persisting the failure case — the IsDone guard is duplicated here
// so the FindBridge debug log below is skipped, too, once the bridge no longer needs it
func (e *Engine) resolveBridgeTx(
	ctx context.Context, tracking *domain.TrackingData,
) (*domain.TrackingData, error) {
	if tracking == nil {
		return nil, errors.New("nil tracking data")
	}
	if tracking.BridgeTx().IsDone() {
		return tracking, nil
	}
	id := tracking.ID()

	e.logger.Debugf("resolving bridge %s through FindBridge", id)
	resolved, err := domain.ResolveBridgeTx(
		ctx, e.sources.Bridges, e.resolvers, tracking, e.cfg.UnresolvedTimeout, e.now(),
	)
	if err != nil {
		e.persistResolveFailure(id, resolved.BridgeTx(), err)
		return nil, err
	}

	return resolved, nil
}

// persistStepError logs and persists a step-level failure: stepped already carries it (see
// domain.UpdateStep's stepErr, applied by ResolveSteps on error) — the accumulated retry count
// and description, and the failed step's Status turned Error. A later successful resolution
// clears it automatically: UpdateStep never carries a step's Error forward
func (e *Engine) persistStepError(id TrackingID, causeErr error, stepped *domain.TrackingData) {
	e.logger.Warnf("failed to resolve a step of bridge %s: %v", id, causeErr)
	_ = e.persist(id, stepped.BridgeTx(), stepped.AllSteps())
}

// persist writes allSteps and tx through one atomic UpdateTracking call, so neither
// subscribers nor concurrent readers (Get) ever see a partially written snapshot — with one
// write per step, a reader landing between them would see a step done while the next one is
// still pending. Failures are logged here; the returned error lets callers abort the tick for
// this bridge
func (e *Engine) persist(id TrackingID, tx domain.TrackingBridgeTx, allSteps []BridgeStepPath) error {
	if err := e.store.UpdateTracking(id, tx, allSteps); err != nil {
		e.logger.Warnf("failed to persist bridge %s: %v", id, err)
		return err
	}
	return nil
}

// persistResolveFailure persists a domain.ResolveBridgeTx failure outcome (tx already carries
// the resulting Error — permanent, or transient possibly turned Exhausted) and logs the two
// cases that mark a bridge as terminally failed: a permanent cause, or a transient one that
// just ran out of its give-up grace period (Exhausted). TrackingStatus derives Error from tx
// (see TrackingData.TrackingStatus)
func (e *Engine) persistResolveFailure(id TrackingID, tx domain.TrackingBridgeTx, causeErr error) {
	if tx.Error != nil {
		switch tx.Error.ErrorType {
		case types.StepErrorPermanent:
			e.logger.Infof("%s failed permanently, marking as failed: %v", id, causeErr)
		case types.StepErrorExhausted:
			e.logger.Infof("%s not resolved after %s, marking as failed", id, tx.Timeout)
		}
	}

	if err := e.store.UpdateTrackingBridgeTx(id, tx); err != nil {
		e.logger.Warnf("failed to persist bridge %s: %v", id, err)
	}
}

// computeAllSteps advances a resolved bridge (tracking.BridgeTx().IsDone(), AllSteps already
// seeded) through as much of its expected path as its current facts allow — see
// domain.ResolveSteps. TrackingStatus and step index are not computed here, TrackingData
// derives them from the returned steps. The bridge's public BridgeStatus is derived separately,
// from info alone (see api.BridgeStatus)
func (e *Engine) computeAllSteps(
	ctx context.Context, tracking *domain.TrackingData,
) (*domain.TrackingData, error) {
	return domain.ResolveSteps(
		ctx, e.logger, e.resolvers, e.sources.ClaimChecker, e.cfg.PendingClaimCheckTimeout, tracking, e.now())
}
