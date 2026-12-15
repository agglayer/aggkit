package bridgetracker

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// cacheClaimChecker is the tracker's ClaimChecker over a ClaimStateCache, as
// sources.ClaimChecker wires it
type cacheClaimChecker struct{ states *ClaimStateCache }

func (c cacheClaimChecker) IsClaimed(ctx context.Context, bridge *BridgeInfo) (bool, error) {
	return c.states.IsClaimed(ctx, ClaimStateKey{
		DestinationNetwork: bridge.DestinationNetwork, SourceNetwork: bridge.NetworkID,
		DepositCount: bridge.DepositCount,
	})
}

// cacheActivityClaims is the activity engine's ActivityClaimChecker over a ClaimStateCache, as
// sources.ActivitySource wires it: always a fresh call, with the sender
type cacheActivityClaims struct {
	states *ClaimStateCache
	from   common.Address
}

func (c cacheActivityClaims) IsClaimed(ctx context.Context, bridge *domain.ScannedBridge) (bool, error) {
	return c.states.CheckFresh(ctx, ClaimStateKey{
		DestinationNetwork: bridge.Bridge.DestinationNetwork, SourceNetwork: bridge.NetworkID,
		DepositCount: bridge.Bridge.DepositCount,
	}, c.from, common.Address{})
}

func (cacheActivityClaims) ClaimInfo(context.Context, *domain.ScannedBridge) (*bridgeservicetypes.ClaimResponse, error) {
	return nil, nil // the destination's bridge service has not indexed the claim
}

func (cacheActivityClaims) IsReadyToClaim(context.Context, *domain.ScannedBridge) (bool, error) {
	return true, nil
}

// claimStateEnginesFixture is a tracker engine and an activity engine sharing one ClaimStateCache
// over a settable on-chain claim, both with poll intervals far longer than any test: whatever
// either engine does within a test is driven by a trigger or a claim state change
type claimStateEnginesFixture struct {
	onChain  atomic.Bool
	rpcCalls atomic.Int32
	states   *ClaimStateCache
	clock    atomic.Pointer[time.Time]

	sources *fakeSources
	tracker *Engine
	store   *memoryRegistry
	id      TrackingID

	activityEngine *ActivityEngine
	activity       *ActivityCache
}

// claimStateBridge is the bridge both engines follow: tracked by the tracker as id, and found by
// the activity scan as testScannedBridge(5) (network 1, deposit 5, to network 2)
func claimStateBridge() *BridgeInfo {
	return &BridgeInfo{
		NetworkID: testScannedNetworkID, LeafType: types.BridgeLeafTypeAsset,
		DestinationNetwork: 2, DepositCount: 5, BlockNumber: 500, LogIndex: 1,
	}
}

func newClaimStateEnginesFixture(t *testing.T) *claimStateEnginesFixture {
	t.Helper()
	f := &claimStateEnginesFixture{id: TrackingID{NetworkID: testScannedNetworkID, TxHash: testHash}}
	now := time.Now()
	f.clock.Store(&now)
	f.states = NewClaimStateCache(DefaultClaimStateTTL, func(context.Context, ClaimStateKey) (bool, error) {
		f.rpcCalls.Add(1)
		return f.onChain.Load(), nil
	})
	f.states.now = func() time.Time { return *f.clock.Load() }

	// the tracker: an L2 -> L2 bridge whose LER update is still pending
	f.sources = &fakeSources{bridge: claimStateBridge()}
	sources := f.sources.engineSources()
	sources.ClaimChecker = cacheClaimChecker{states: f.states}
	sources.ClaimStateChanges = f.states
	f.store = newMemoryRegistry(0)
	var err error
	f.tracker, err = NewEngine(EngineConfig{PollInterval: time.Hour, UnresolvedTimeout: time.Hour},
		log.WithFields("module", "claim_state_test"), f.store, sources)
	require.NoError(t, err)

	// the activity endpoint: one address that sent that bridge
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(5)}}
	f.activity = newTestActivityCache(scanner, cacheActivityClaims{states: f.states, from: testFromAddress})
	f.activityEngine, err = NewActivityEngine(
		ActivityEngineConfig{PollInterval: time.Hour, ClaimStateChanges: f.states},
		log.WithFields("module", "claim_state_test"), f.activity)
	require.NoError(t, err)
	return f
}

func (f *claimStateEnginesFixture) advance(d time.Duration) {
	next := f.clock.Load().Add(d)
	f.clock.Store(&next)
}

func (f *claimStateEnginesFixture) trackerClaimStatus(t *testing.T) types.TrackerClaimStatus {
	t.Helper()
	return mustGet(t, f.store, f.id).ClaimStatus()
}

func (f *claimStateEnginesFixture) activityClaimStatus(t *testing.T) types.TrackerClaimStatus {
	t.Helper()
	entries, _, _, err := f.activity.GetActivity(
		t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	return entries[0].TrackerClaimStatus
}

// TestClaimSeenFirstByActivityTriggersTracker pins that a claim the activity refresh sees first is
// picked up by the tracker right away (its poll interval is an hour), from the shared cache: the
// tracker makes no RPC of its own for it
func TestClaimSeenFirstByActivityTriggersTracker(t *testing.T) {
	f := newClaimStateEnginesFixture(t)
	mustRegister(t, f.store, f.id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.tracker.Start(ctx)
	require.Eventually(t, func() bool { return f.rpcCalls.Load() == 1 }, 5*time.Second, time.Millisecond,
		"the first tick asks the claim of the pending bridge")
	require.Equal(t, types.TrackerClaimStatusPending, f.trackerClaimStatus(t))

	// claimed on-chain; the activity refresh sees it first
	f.onChain.Store(true)
	f.advance(time.Second)
	key := ClaimStateKey{DestinationNetwork: 2, SourceNetwork: testScannedNetworkID, DepositCount: 5}
	claimed, err := f.states.CheckFresh(t.Context(), key, testFromAddress, common.Address{})
	require.NoError(t, err)
	require.True(t, claimed)

	require.Eventually(t, func() bool {
		return f.trackerClaimStatus(t) == types.TrackerClaimStatusClaimed
	}, 5*time.Second, time.Millisecond, "the tracker re-evaluates the bridge without waiting for its tick")
	require.Equal(t, int32(2), f.rpcCalls.Load(), "the tracker read the activity's result from the cache")
	tracking := mustGet(t, f.store, f.id)
	require.Equal(t, types.StepClaimed, tracking.AllSteps()[*tracking.StepIndex()].Step)
}

// TestClaimReorgPropagatesToBothEngines pins both directions of a change through the shared claim
// state, with a reorg: the activity refresh sees the claim gone first and the tracker goes back
// from claimed; then the tracker sees it re-included first and the activity address is refreshed
// right away
func TestClaimReorgPropagatesToBothEngines(t *testing.T) {
	f := newClaimStateEnginesFixture(t)
	f.onChain.Store(true)
	mustRegister(t, f.store, f.id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.tracker.Start(ctx)
	f.activityEngine.Start(ctx)

	ready, err := f.activity.RegisterAndAwait(domain.FromOwner(testFromAddress), false, 5*time.Second)
	require.NoError(t, err)
	require.True(t, ready)
	require.Eventually(t, func() bool {
		return f.trackerClaimStatus(t) == types.TrackerClaimStatusClaimed
	}, 5*time.Second, time.Millisecond)
	require.Equal(t, types.TrackerClaimStatusClaimed, f.activityClaimStatus(t))

	// reorg: the claim is gone and the activity refresh sees it first
	f.onChain.Store(false)
	f.advance(time.Second)
	f.activityEngine.refreshOne(t.Context(), domain.FromOwner(testFromAddress))
	require.Equal(t, types.TrackerClaimStatusReadyToClaim, f.activityClaimStatus(t))
	require.Eventually(t, func() bool {
		return !f.trackerClaimStatus(t).IsClaimed()
	}, 5*time.Second, time.Millisecond, "the tracker goes back without waiting for its tick")

	// re-included: this time the tracker's own read sees it first (its entry has expired)
	f.onChain.Store(true)
	f.advance(DefaultClaimStateTTL)
	claimed, err := cacheClaimChecker{states: f.states}.IsClaimed(t.Context(), claimStateBridge())
	require.NoError(t, err)
	require.True(t, claimed)
	require.Eventually(t, func() bool {
		return f.activityClaimStatus(t) == types.TrackerClaimStatusClaimed
	}, 5*time.Second, time.Millisecond, "the activity address is refreshed without waiting for its poll")
}

// TestFinalClaimNotRecheckedByTracker pins that a tracking whose claim is final is never asked
// about again, not even when the activity side notifies a change for it
func TestFinalClaimNotRecheckedByTracker(t *testing.T) {
	f := newClaimStateEnginesFixture(t)
	f.onChain.Store(true)
	// the claim record is indexed and final (see finalReorgPorts)
	f.sources.claim = &types.ClaimResult{ClaimTx: common.HexToHash("0x0c"), BlockNumber: 700}
	mustRegister(t, f.store, f.id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.tracker.Start(ctx)
	require.Eventually(t, func() bool {
		return f.trackerClaimStatus(t) == types.TrackerClaimStatusClaimedFinalized
	}, 5*time.Second, time.Millisecond)
	require.Equal(t, int32(1), f.rpcCalls.Load())

	f.onChain.Store(false)
	f.advance(time.Hour)
	key := ClaimStateKey{DestinationNetwork: 2, SourceNetwork: testScannedNetworkID, DepositCount: 5}
	_, err := f.states.CheckFresh(t.Context(), key, testFromAddress, common.Address{})
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond) // give the engine loop the change notification
	require.Equal(t, int32(2), f.rpcCalls.Load(), "only the activity's own call")
	require.Equal(t, types.TrackerClaimStatusClaimedFinalized, f.trackerClaimStatus(t))
	require.Equal(t, types.TrackingStatusFinished, mustGet(t, f.store, f.id).TrackingStatus())
}
