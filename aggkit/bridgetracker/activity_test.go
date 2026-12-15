package bridgetracker

import (
	"context"
	"errors"
	"math"
	"math/big"
	"sync"
	"testing"
	"time"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// allActivity is a GetActivity page holding every entry, for tests that read the whole activity
var allActivity = domain.ActivityPage{PageNumber: 1, PageSize: math.MaxUint32}

var testFromAddress = common.HexToAddress("0x1111111111111111111111111111111111111111")

// testScannedNetworkID is the network these tests' bridges were scanned from, matching
// testBridge's hardcoded OriginNetwork so most tests need not care about the distinction (see
// TestActivityCache_BridgeNetworkIDUsesScannedNetworkNotBridgeOriginNetwork for a test that does)
const testScannedNetworkID = uint32(1)

func testBridge(globalIndex int64) *bridgeservicetypes.BridgeResponse {
	return &bridgeservicetypes.BridgeResponse{
		OriginNetwork:      1,
		DestinationNetwork: 2,
		DepositCount:       uint32(globalIndex),
		GlobalIndex:        bridgeservicetypes.BigIntString(big.NewInt(globalIndex).String()),
		TxHash:             bridgeservicetypes.Hash("0xtx"),
	}
}

// testScannedBridge wraps testBridge with testScannedNetworkID, the network these tests treat
// as "the bridge service that returned it"
func testScannedBridge(globalIndex int64) *domain.ScannedBridge {
	return scannedBridge(testBridge(globalIndex), testScannedNetworkID)
}

func scannedBridge(bridge *bridgeservicetypes.BridgeResponse, networkID uint32) *domain.ScannedBridge {
	return &domain.ScannedBridge{Bridge: bridge, NetworkID: networkID}
}

// fakeActivityScanner is a hand-rolled ActivityBridgeScanner for tests: it returns whichever of
// bridges is not in known, mirroring ActivitySource.BridgesFrom's real contract, plus whatever
// invalidated is configured (see domain.ActivityBridgeScanner.BridgesFrom's invalidated return).
// calls records how many times it was invoked, lastKnown the known argument it was last called
// with — both guarded by mu, since ActivityEngine.tick refreshes every supervised address
// concurrently and several can share one fakeActivityScanner (e.g.
// TestActivityEngineTickRefreshesAllRegisteredAddresses). hook, if set, runs synchronously on
// every call, before results/bridges is consulted, receiving this call's own 1-indexed call
// number (captured atomically with the increment, so it stays correct even if another
// goroutine's call increments the shared counter further before this one resumes past hook) —
// lets a test pause one specific call to open a race window, e.g. a flush_cache + re-register
// racing with an in-flight RefreshAddress (see
// TestActivityCache_StaleRefreshDoesNotCorruptNewRegistrationAfterFlush). results, if set, is
// consulted by call number instead of bridges/invalidated/warnings/err and the known-filtering
// loop below, so a test can script exactly what each of several calls returns regardless of
// what a live known map would otherwise filter out
type fakeActivityScanner struct {
	bridges     []*domain.ScannedBridge
	err         error
	warnings    []domain.ActivityWarning
	invalidated []domain.BridgeKey
	hook        func(call int)
	results     []activityScanResult

	mu        sync.Mutex
	calls     int
	lastKnown map[domain.BridgeKey]domain.KnownBridge
}

// activityScanResult is one fakeActivityScanner.results entry — see its own doc
type activityScanResult struct {
	bridges     []*domain.ScannedBridge
	invalidated []domain.BridgeKey
	warnings    []domain.ActivityWarning
	err         error
}

func (f *fakeActivityScanner) BridgesFrom(
	_ context.Context, _ domain.ActivityOwner, known map[domain.BridgeKey]domain.KnownBridge,
) ([]*domain.ScannedBridge, []domain.BridgeKey, []domain.ActivityWarning, error) {
	f.mu.Lock()
	f.calls++
	call := f.calls
	f.lastKnown = known
	f.mu.Unlock()

	if f.hook != nil {
		f.hook(call)
	}
	if f.results != nil {
		r := f.results[call-1]
		return r.bridges, r.invalidated, r.warnings, r.err
	}
	if f.err != nil {
		return nil, nil, nil, f.err
	}
	out := make([]*domain.ScannedBridge, 0, len(f.bridges))
	for _, b := range f.bridges {
		if _, ok := known[b.Key()]; ok {
			continue
		}
		out = append(out, b)
	}
	return out, f.invalidated, f.warnings, nil
}

// fakeActivityClaims is a hand-rolled ActivityClaimChecker for tests: isClaimed/claimInfo are
// consulted in FIFO order per call, one entry per expected IsClaimed/ClaimInfo invocation, so a
// test can assert exactly how many times each was called (and fail loudly if called more).
// isClaimedErrs, if non-nil, is consulted alongside isClaimed: a non-nil entry makes that call
// fail instead of returning the paired isClaimed value; claimInfoErrs does the same for
// ClaimInfo and claimInfo. lastIsClaimedNetworkID records the
// NetworkID of the last ScannedBridge IsClaimed was called with. readyToClaim/readyToClaimErr
// configure IsReadyToClaim's own (single, reused) result, defaulting to "not ready, no error"
// for tests that don't care about it; readyToClaims/readyToClaimErrs, if non-nil, are consulted
// in FIFO order instead — one entry per expected IsReadyToClaim invocation — for tests that need
// a mix of pending/ready-to-claim bridges in the same call. mu guards every call counter/index
// below: ActivityEngine.tick refreshes every supervised address concurrently, and several can
// share one fakeActivityClaims (e.g. TestActivityEngineTickRefreshesAllRegisteredAddresses)
type fakeActivityClaims struct {
	isClaimed        []bool
	isClaimedErrs    []error
	claimInfo        []*bridgeservicetypes.ClaimResponse
	claimInfoErrs    []error
	readyToClaim     bool
	readyToClaimErr  error
	readyToClaims    []bool
	readyToClaimErrs []error

	mu                     sync.Mutex
	isClaimedCalls         int
	lastIsClaimedNetworkID uint32
	claimInfoCalls         int
	readyToClaimCalls      int
}

func (f *fakeActivityClaims) IsClaimed(_ context.Context, bridge *domain.ScannedBridge) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.lastIsClaimedNetworkID = bridge.NetworkID
	i := f.isClaimedCalls
	f.isClaimedCalls++
	if i < len(f.isClaimedErrs) && f.isClaimedErrs[i] != nil {
		return false, f.isClaimedErrs[i]
	}
	return f.isClaimed[i], nil
}

func (f *fakeActivityClaims) ClaimInfo(
	context.Context, *domain.ScannedBridge,
) (*bridgeservicetypes.ClaimResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := f.claimInfoCalls
	f.claimInfoCalls++
	if i < len(f.claimInfoErrs) && f.claimInfoErrs[i] != nil {
		return nil, f.claimInfoErrs[i]
	}
	return f.claimInfo[i], nil
}

func (f *fakeActivityClaims) IsReadyToClaim(context.Context, *domain.ScannedBridge) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := f.readyToClaimCalls
	f.readyToClaimCalls++
	if i < len(f.readyToClaimErrs) && f.readyToClaimErrs[i] != nil {
		return false, f.readyToClaimErrs[i]
	}
	if i < len(f.readyToClaims) {
		return f.readyToClaims[i], nil
	}
	if f.readyToClaimErr != nil {
		return false, f.readyToClaimErr
	}
	return f.readyToClaim, nil
}

// newTestActivityCache builds an ActivityCache, backed by a fresh in-memory supervised registry.
// Idle eviction is entirely owned by whichever ActivityEngine (if any) a test wires separately.
func newTestActivityCache(scanner ActivityBridgeScanner, claims ActivityClaimChecker) *ActivityCache {
	supervised := NewMemoryRegistry(10)
	return NewActivityCache(scanner, claims, supervised, reportedFinality(), log.WithFields("module", "activity_test"))
}

// mustRegisterActivity registers addr (with includeTracking=false — no test using this helper
// cares about tracking) and fails the test on error, returning whether it is ready (see
// domain.ActivitySupervisedStore.RegisterAndAwait) for the few tests that care; callers that
// don't care simply ignore the return value
func mustRegisterActivity(
	t *testing.T, registry ActivitySupervisedStore, addr common.Address, timeout time.Duration,
) bool {
	t.Helper()
	ready, err := registry.RegisterAndAwait(domain.FromOwner(addr), false, timeout)
	require.NoError(t, err)
	return ready
}

// refreshAndGet registers addr (a no-op if already registered) with includeTracking passed
// straight into RegisterAndAwait — so even this first refresh already enriches tracking, exactly
// like activityCommand.Execute (see domain.ActivitySupervisedStore.RegisterAndAwait's doc) —
// then runs one RefreshAddress + GetActivity round trip, collapsing what RegisterAndAwait/
// ActivityEngine/GetActivity do across separate calls in production into one synchronous step
// for tests that don't exercise the engine or timing directly.
func refreshAndGet(
	t *testing.T, registry ActivityRegistry, addr common.Address, includeTracking bool, filter types.ActivityFilter,
) ([]*domain.ActivityEntry, []domain.ActivityWarning, error) {
	t.Helper()
	ctx := t.Context()
	if _, err := registry.RegisterAndAwait(domain.FromOwner(addr), includeTracking, 0); err != nil {
		return nil, nil, err
	}
	if err := registry.RefreshAddress(ctx, domain.FromOwner(addr)); err != nil {
		return nil, nil, err
	}
	entries, _, warnings, err := registry.GetActivity(ctx, domain.FromOwner(addr), includeTracking, filter, allActivity)
	return entries, warnings, err
}

// TestActivityCache_UnclaimedBridgeIsRecheckedEveryCall verifies an unclaimed bridge's claim
// state is re-verified on every refresh, and that includeTracking=false never registers it with
// the tracker.
func TestActivityCache_UnclaimedBridgeIsRecheckedEveryCall(t *testing.T) {
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false, false}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	for range 2 {
		require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
		entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.Equal(t, types.ClaimStatusUnclaimed, entries[0].ClaimStatus)
		require.Nil(t, entries[0].Claim)
		require.Nil(t, entries[0].Tracking)
	}
	require.Equal(t, 2, claims.isClaimedCalls)
	require.Equal(t, 0, claims.claimInfoCalls)
}

// TestActivityCache_GetActivityIsCacheOnly verifies GetActivity never scans or consults
// claims/the tracker itself: only RefreshAddress does. This is the key regression test for the
// split between the two.
func TestActivityCache_GetActivityIsCacheOnly(t *testing.T) {
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), true, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing has been refreshed yet")
	require.Equal(t, 0, scanner.calls, "GetActivity must never scan")
	require.Equal(t, 0, claims.isClaimedCalls, "GetActivity must never consult claims")

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	require.Equal(t, 1, scanner.calls, "RefreshAddress is the one that scans")

	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), true, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, 1, scanner.calls, "a later GetActivity must still never scan")
}

// TestActivityCache_IncludeTrackingRegistersUnclaimedBridge verifies includeTracking=true
// registers a still-unclaimed bridge with the supervised store (register-only) and reports its
// snapshot, keyed by the scanned network — not Bridge.OriginNetwork.
func TestActivityCache_IncludeTrackingRegistersUnclaimedBridge(t *testing.T) {
	bridge := testBridge(1)
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{scannedBridge(bridge, testScannedNetworkID)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false}}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, true, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, types.ClaimStatusUnclaimed, entries[0].ClaimStatus)
	require.NotNil(t, entries[0].Tracking)

	wantID := domain.TrackingID{
		NetworkID: testScannedNetworkID, TxHash: common.HexToHash(string(bridge.TxHash)),
		Log: domain.LogIndex(uint32(bridge.BlockPos)),
	}
	require.Equal(t, wantID, entries[0].Tracking.ID())
}

// TestActivityCache_SameTxBridgesTrackedIndependently pins per-event tracking: two bridges
// created by the same tx (different global indexes and log positions) are registered with the
// tracker under their own event identity, so each gets its own snapshot instead of both sharing
// the tx's
func TestActivityCache_SameTxBridgesTrackedIndependently(t *testing.T) {
	first, second := testBridge(1), testBridge(2)
	first.BlockPos, second.BlockPos = 3, 9
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{
		scannedBridge(first, testScannedNetworkID), scannedBridge(second, testScannedNetworkID),
	}}
	claims := &fakeActivityClaims{isClaimed: []bool{false, false}}
	cache := newTestActivityCache(scanner, claims)
	supervised := cache.refresher.supervised

	// the tracker already resolved the second bridge only, to readyToClaim
	secondID := domain.BridgeTrackingID(testScannedNetworkID, second)
	_, err := supervised.Get(secondID, true)
	require.NoError(t, err)
	require.NoError(t, supervised.UpdateTracking(secondID,
		domain.TrackingBridgeTx{Info: &BridgeInfo{NetworkID: testScannedNetworkID, LogIndex: 9}},
		[]BridgeStepPath{
			{Step: types.StepWaitingClaim, Status: types.StepStatusInProgress},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}))

	entries, _, err := refreshAndGet(t, cache, testFromAddress, true, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	byPos := make(map[uint64]*domain.ActivityEntry, len(entries))
	for _, entry := range entries {
		require.NotNil(t, entry.Tracking)
		byPos[entry.Bridge.BlockPos] = entry
	}
	require.Equal(t, domain.LogIndex(3), byPos[3].Tracking.ID().Log)
	require.Equal(t, domain.LogIndex(9), byPos[9].Tracking.ID().Log)
	require.Nil(t, byPos[3].Tracking.Info(), "the first bridge must not inherit the second one's facts")
	require.Equal(t, types.TrackerClaimStatusPending, byPos[3].TrackerClaimStatus)
	require.NotNil(t, byPos[9].Tracking.Info())
	require.Equal(t, types.TrackerClaimStatusReadyToClaim, byPos[9].TrackerClaimStatus)
	require.Equal(t, 2, supervised.GetNumTracker(), "one tracker entry per bridge, not per tx")
}

// TestActivityCache_TrackerClaimStatusMirrorsClaimState pins how ActivityEntry.TrackerClaimStatus
// is derived for every combination the wire "Claimed" field can report: TrackerClaimStatusClaimed/
// Error mirror ClaimStatus directly; while unclaimed, includeTracking=true copies the tracker's
// own snapshot (a fresh, unresolved snapshot reads TrackerClaimStatusPending, per
// domain.TrackingData.ClaimStatus), and never falls back to IsReadyToClaim, while
// includeTracking=false resolves it directly through IsReadyToClaim instead.
func TestActivityCache_TrackerClaimStatusMirrorsClaimState(t *testing.T) {
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}

	testCases := []struct {
		name            string
		isClaimed       bool
		isClaimedErr    error
		includeTracking bool
		readyToClaim    bool
		want            types.TrackerClaimStatus
		wantReadyCalls  int
	}{
		{
			name:      "claimed -> TrackerClaimStatusClaimed",
			isClaimed: true,
			want:      types.TrackerClaimStatusClaimed,
		},
		{
			name:         "isClaimed() failure -> TrackerClaimStatusError",
			isClaimedErr: errors.New("boom"),
			want:         types.TrackerClaimStatusError,
		},
		{
			name:            "unclaimed, includeTracking=true -> copied from the tracker's own snapshot",
			isClaimed:       false,
			includeTracking: true,
			readyToClaim:    true, // must be ignored: tracking short-circuits IsReadyToClaim
			want:            types.TrackerClaimStatusPending,
			wantReadyCalls:  0,
		},
		{
			name:            "unclaimed, includeTracking=false, not yet ready -> TrackerClaimStatusPending",
			isClaimed:       false,
			includeTracking: false,
			readyToClaim:    false,
			want:            types.TrackerClaimStatusPending,
			wantReadyCalls:  1,
		},
		{
			name:            "unclaimed, includeTracking=false, ready -> TrackerClaimStatusReadyToClaim",
			isClaimed:       false,
			includeTracking: false,
			readyToClaim:    true,
			want:            types.TrackerClaimStatusReadyToClaim,
			wantReadyCalls:  1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
			claims := &fakeActivityClaims{
				isClaimed:     []bool{tc.isClaimed},
				isClaimedErrs: []error{tc.isClaimedErr},
				claimInfo:     []*bridgeservicetypes.ClaimResponse{claim},
				readyToClaim:  tc.readyToClaim,
			}
			cache := newTestActivityCache(scanner, claims)

			entries, _, err := refreshAndGet(t, cache, testFromAddress, tc.includeTracking, types.ActivityFilterAll)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			require.Equal(t, tc.want, entries[0].TrackerClaimStatus)
			require.Equal(t, tc.wantReadyCalls, claims.readyToClaimCalls)
		})
	}
}

// TestActivityCache_TrackerClaimedNeedsOnChainConfirmation pins that a tracker snapshot reading
// claimed is never served as claimed while the same refresh's on-chain isClaimed() said
// unclaimed: it falls back to pending. Any other tracker status is served as is
func TestActivityCache_TrackerClaimedNeedsOnChainConfirmation(t *testing.T) {
	testCases := []struct {
		name  string
		steps []BridgeStepPath
		want  types.TrackerClaimStatus
	}{
		{
			name: "tracker claimed, on-chain unclaimed -> pending",
			steps: []BridgeStepPath{
				{Step: types.StepWaitingClaim, Status: types.StepStatusDone},
				{Step: types.StepClaimed, Status: types.StepStatusDone},
			},
			want: types.TrackerClaimStatusPending,
		},
		{
			name: "tracker readyToClaim, on-chain unclaimed -> readyToClaim",
			steps: []BridgeStepPath{
				{Step: types.StepWaitingClaim, Status: types.StepStatusInProgress},
				{Step: types.StepClaimed, Status: types.StepStatusPending},
			},
			want: types.TrackerClaimStatusReadyToClaim,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			bridge := testBridge(1)
			scanner := &fakeActivityScanner{
				bridges: []*domain.ScannedBridge{scannedBridge(bridge, testScannedNetworkID)},
			}
			claims := &fakeActivityClaims{isClaimed: []bool{false}}
			cache := newTestActivityCache(scanner, claims)

			id := domain.BridgeTrackingID(testScannedNetworkID, bridge)
			_, err := cache.refresher.supervised.Get(id, true)
			require.NoError(t, err)
			tx := domain.TrackingBridgeTx{Info: &BridgeInfo{NetworkID: testScannedNetworkID}}
			require.NoError(t, cache.refresher.supervised.UpdateTracking(id, tx, tc.steps))

			entries, _, err := refreshAndGet(t, cache, testFromAddress, true, types.ActivityFilterAll)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			require.Equal(t, types.ClaimStatusUnclaimed, entries[0].ClaimStatus)
			require.NotNil(t, entries[0].Tracking)
			require.Equal(t, tc.want, entries[0].TrackerClaimStatus)
		})
	}
}

// TestActivityCache_ReadyToClaimFailureLeavesPendingAndReportsError verifies a failed
// IsReadyToClaim check does not fail the whole entry: TrackerClaimStatus conservatively stays
// TrackerClaimStatusPending, and the failure is reported under Errors["readiness"].
func TestActivityCache_ReadyToClaimFailureLeavesPendingAndReportsError(t *testing.T) {
	wantErr := errors.New("l1 info tree index unavailable")
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false}, readyToClaimErr: wantErr}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, types.TrackerClaimStatusPending, entries[0].TrackerClaimStatus)
	require.Equal(t, wantErr.Error(), entries[0].Errors["readiness"])
}

// TestActivityCache_SettledBridgeIsNeverRechecked verifies a bridge that is settled — claimed,
// claim record fetched, bridge and claim blocks final — is never rechecked on a later refresh,
// and is served as claimed_finalized / finalized.
func TestActivityCache_SettledBridgeIsNeverRechecked(t *testing.T) {
	claim := finalClaim(&bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"})
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{finalScannedBridge(1)}}
	// only one IsClaimed/ClaimInfo entry: a second consultation would panic on out-of-range
	claims := &fakeActivityClaims{isClaimed: []bool{true}, claimInfo: []*bridgeservicetypes.ClaimResponse{claim}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, types.ClaimStatusClaimed, entries[0].ClaimStatus)
	require.Equal(t, claim, entries[0].Claim)
	require.Equal(t, types.TrackerClaimStatusClaimedFinalized, entries[0].TrackerClaimStatus)
	require.True(t, entries[0].Finalized)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, claim, entries[0].Claim)
	require.Equal(t, 1, claims.isClaimedCalls)
	require.Equal(t, 1, claims.claimInfoCalls)
	require.Equal(t, 2, scanner.calls) // BridgesFrom is still called every refresh to find new bridges
}

// TestActivityCache_FlushActivityForcesRecheck verifies that, unlike a plain refresh,
// FlushActivity discards a settled (claimed + indexed) entry entirely, so the next refresh
// re-verifies it from scratch instead of reusing it untouched (see settled)
func TestActivityCache_FlushActivityForcesRecheck(t *testing.T) {
	claim := finalClaim(&bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"})
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{finalScannedBridge(1)}}
	// two isClaimed/claimInfo entries: a third consultation would panic on out-of-range, proving
	// FlushActivity causes exactly one extra recheck, not unbounded rechecks
	claims := &fakeActivityClaims{
		isClaimed: []bool{true, true},
		claimInfo: []*bridgeservicetypes.ClaimResponse{claim, claim},
	}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Equal(t, types.ClaimStatusClaimed, entries[0].ClaimStatus)

	// a plain refresh would leave the settled entry untouched (see
	// TestActivityCache_ClaimedAndIndexedBridgeIsNeverRechecked) -- flushing forces a recheck
	cache.FlushActivity(domain.FromOwner(testFromAddress))
	entries, _, err = refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Equal(t, types.ClaimStatusClaimed, entries[0].ClaimStatus)
	require.Equal(t, claim, entries[0].Claim)
	require.Equal(t, 2, claims.isClaimedCalls)
	require.Equal(t, 2, claims.claimInfoCalls)

	// flushing an address with nothing cached is a harmless no-op
	require.NotPanics(t, func() { cache.FlushActivity(domain.FromOwner(common.HexToAddress("0x02"))) })
}

// TestActivityCache_ClaimedButNotYetIndexedBridgeIsRetried verifies a bridge reported as claimed
// on-chain, but whose claim record the destination bridge service has not indexed yet (ClaimInfo
// returns nil), has its claim record retried on the next refresh — isClaimed() is asked again
// too, since a claim that is not final yet can still be reorged out (see
// ActivityEntryRefresher.Refresh).
func TestActivityCache_ClaimedButNotYetIndexedBridgeIsRetried(t *testing.T) {
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{
		isClaimed: []bool{true, true},
		claimInfo: []*bridgeservicetypes.ClaimResponse{nil, claim},
	}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, types.ClaimStatusClaimed, entries[0].ClaimStatus)
	require.Nil(t, entries[0].Claim)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, types.ClaimStatusClaimed, entries[0].ClaimStatus)
	require.Equal(t, claim, entries[0].Claim)
	require.Equal(t, 2, claims.isClaimedCalls, "isClaimed is asked again while the claim is not final")
	require.Equal(t, 2, claims.claimInfoCalls)
}

// TestActivityCache_ScannerErrorFailsTheRefresh verifies a scanner failure fails RefreshAddress
// entirely.
func TestActivityCache_ScannerErrorFailsTheRefresh(t *testing.T) {
	wantErr := errors.New("bridge service unreachable")
	scanner := &fakeActivityScanner{err: wantErr}
	cache := newTestActivityCache(scanner, &fakeActivityClaims{})
	mustRegisterActivity(t, cache, testFromAddress, 0)

	err := cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress))
	require.ErrorIs(t, err, wantErr)
}

// TestActivityCache_IsClaimedFailureReportsErrorStatus verifies a failed isClaimed() check
// (e.g. no bridge contract address configured for the destination network) is reported as
// ClaimStatusError — never silently as ClaimStatusUnclaimed — and is retried on the next refresh
// (unlike a confirmed claim, an error is not permanent).
func TestActivityCache_IsClaimedFailureReportsErrorStatus(t *testing.T) {
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{
		isClaimed:     []bool{false, false},
		isClaimedErrs: []error{errors.New("no bridge contract address configured for network 2"), nil},
	}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, types.ClaimStatusError, entries[0].ClaimStatus)
	require.Nil(t, entries[0].Claim)
	require.Equal(t, "no bridge contract address configured for network 2", entries[0].Errors["claim"])

	// the error state is not settled: it is retried on the next refresh
	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Equal(t, types.ClaimStatusUnclaimed, entries[0].ClaimStatus)
	require.Equal(t, 2, claims.isClaimedCalls)
	require.Nil(t, entries[0].Errors, "a successful recheck must not carry over the previous failure")
}

// TestActivityCache_FilterPendingExcludesClaimedAndErrored verifies ActivityFilterPending
// returns only bridges still unclaimed and not yet ready to claim — excluding claimed,
// ready-to-claim, and errored ones. The claimed bridge's claim record is still fetched during
// the refresh regardless (a background refresh cannot know a future request's filter), it is
// just excluded from this particular filtered result.
func TestActivityCache_FilterPendingExcludesClaimedAndErrored(t *testing.T) {
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}
	pendingBridge := testScannedBridge(2)
	scanner := &fakeActivityScanner{
		bridges: []*domain.ScannedBridge{
			testScannedBridge(1), pendingBridge, testScannedBridge(3), testScannedBridge(4),
		},
	}
	claims := &fakeActivityClaims{
		isClaimed:     []bool{true, false, false, false},
		isClaimedErrs: []error{nil, nil, errors.New("boom"), nil},
		claimInfo:     []*bridgeservicetypes.ClaimResponse{claim},
		readyToClaims: []bool{false, true}, // pendingBridge (not ready), then testScannedBridge(4) (ready)
	}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterPending)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, pendingBridge.Bridge, entries[0].Bridge)
	require.Equal(t, types.ClaimStatusUnclaimed, entries[0].ClaimStatus)
	require.Equal(t, types.TrackerClaimStatusPending, entries[0].TrackerClaimStatus)
	require.Equal(t, 1, claims.claimInfoCalls, "the claimed bridge's record is still fetched during the refresh")
}

// TestActivityCache_FilterReadyToClaimReturnsOnlyReady verifies ActivityFilterReadyToClaim
// returns only bridges still unclaimed and ready to claim — excluding claimed, still-pending,
// and errored ones.
func TestActivityCache_FilterReadyToClaimReturnsOnlyReady(t *testing.T) {
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}
	readyBridge := testScannedBridge(3)
	scanner := &fakeActivityScanner{
		bridges: []*domain.ScannedBridge{
			testScannedBridge(1), testScannedBridge(2), readyBridge, testScannedBridge(4),
		},
	}
	claims := &fakeActivityClaims{
		isClaimed:     []bool{true, false, false, false},
		isClaimedErrs: []error{nil, errors.New("boom"), nil, nil},
		claimInfo:     []*bridgeservicetypes.ClaimResponse{claim},
		readyToClaims: []bool{true, false}, // readyBridge (ready), then testScannedBridge(4) (not ready)
	}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterReadyToClaim)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, readyBridge.Bridge, entries[0].Bridge)
	require.Equal(t, types.ClaimStatusUnclaimed, entries[0].ClaimStatus)
	require.Equal(t, types.TrackerClaimStatusReadyToClaim, entries[0].TrackerClaimStatus)
}

// TestActivityCache_FilterErrorReturnsOnlyErrored verifies ActivityFilterError returns only
// bridges whose isClaimed() check failed, excluding claimed and pending ones.
func TestActivityCache_FilterErrorReturnsOnlyErrored(t *testing.T) {
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}
	erroredBridge := testScannedBridge(3)
	wantErr := errors.New("boom")
	scanner := &fakeActivityScanner{
		bridges: []*domain.ScannedBridge{testScannedBridge(1), testScannedBridge(2), erroredBridge},
	}
	claims := &fakeActivityClaims{
		isClaimed:     []bool{true, false, false},
		isClaimedErrs: []error{nil, nil, wantErr},
		claimInfo:     []*bridgeservicetypes.ClaimResponse{claim},
	}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterError)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, erroredBridge.Bridge, entries[0].Bridge)
	require.Equal(t, types.ClaimStatusError, entries[0].ClaimStatus)
	require.Equal(t, wantErr.Error(), entries[0].Errors["claim"])
}

// TestActivityCache_FilterClaimedExcludesPending verifies ActivityFilterClaimed returns only
// confirmed-claimed bridges, excluding both unclaimed ones and ones whose check errored.
func TestActivityCache_FilterClaimedExcludesPending(t *testing.T) {
	claimedBridge := testScannedBridge(1)
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}

	scanner := &fakeActivityScanner{
		bridges: []*domain.ScannedBridge{claimedBridge, testScannedBridge(2), testScannedBridge(3)},
	}
	claims := &fakeActivityClaims{
		isClaimed:     []bool{true, false, false},
		isClaimedErrs: []error{nil, nil, errors.New("boom")},
		claimInfo:     []*bridgeservicetypes.ClaimResponse{claim},
	}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterClaimed)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, claimedBridge.Bridge, entries[0].Bridge)
	require.Equal(t, types.ClaimStatusClaimed, entries[0].ClaimStatus)
	require.Equal(t, claim, entries[0].Claim)
}

// TestActivityCache_ClaimedBridgeExcludedFromPendingButVisibleUnderAll verifies a claimed bridge
// (its claim record already fetched during the refresh, regardless of filter) is excluded from
// a filterBridges=pending read but shows up once filterBridges=all is used instead — the same
// cached entry, read with two different filters, with no extra refresh needed in between.
func TestActivityCache_ClaimedBridgeExcludedFromPendingButVisibleUnderAll(t *testing.T) {
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	// a single isClaimed/claimInfo entry: a second consultation would panic on out-of-range
	claims := &fakeActivityClaims{isClaimed: []bool{true}, claimInfo: []*bridgeservicetypes.ClaimResponse{claim}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)
	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))

	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterPending, allActivity)
	require.NoError(t, err)
	require.Empty(t, entries, "a claimed bridge must not appear under filterBridges=pending")

	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, claim, entries[0].Claim)
	require.Equal(t, 1, claims.isClaimedCalls)
	require.Equal(t, 1, claims.claimInfoCalls, "no second refresh happened, so ClaimInfo was fetched exactly once")
}

// TestActivityCache_ScannerReceivesGrowingKnownSet verifies the scanner is called with an empty
// known set the first refresh (nothing cached yet), and with the previously found bridge's key
// once it has been cached.
func TestActivityCache_ScannerReceivesGrowingKnownSet(t *testing.T) {
	bridge := testScannedBridge(1)
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{bridge}}
	claims := &fakeActivityClaims{isClaimed: []bool{false, false}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	require.Empty(t, scanner.lastKnown, "nothing cached yet on the first refresh")

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	require.Contains(t, scanner.lastKnown, bridge.Key())
}

// TestActivityCache_SourceIsCarriedForwardAcrossRechecks verifies a bridge's Source (which
// system supplied it — the bridge service or the RPC fallback, see domain.ActivitySourceKind) is
// recorded on first scan and survives every later recheck, even once the scanner itself stops
// reporting it (because it is now cached/"known" — see fakeActivityScanner): the synthetic
// re-check pass in RefreshAddress must carry Source forward from the cached entry, not reset it
// to its zero value.
func TestActivityCache_SourceIsCarriedForwardAcrossRechecks(t *testing.T) {
	bridge := testScannedBridge(1)
	bridge.Source = domain.ActivitySourceRPC
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{bridge}}
	claims := &fakeActivityClaims{isClaimed: []bool{false, false}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, domain.ActivitySourceRPC, entries[0].Source)

	// second refresh: the scanner no longer reports it (already known), so this exercises the
	// synthetic recheck path, not a fresh scan result
	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, domain.ActivitySourceRPC, entries[0].Source, "Source must survive the recheck, not reset to empty")
}

// TestActivityCache_ForgetsInvalidatedBridges verifies a bridge the scanner reports as
// invalidated (see domain.ActivityBridgeScanner.BridgesFrom's invalidated return — a bridge an
// RPC-based source once reported that a reorg has since removed, with nothing yet re-including
// it) is forgotten: removed from the cache and absent from the result, even though it was cached
// and unclaimed just before this refresh.
func TestActivityCache_ForgetsInvalidatedBridges(t *testing.T) {
	bridge := testScannedBridge(1)
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{bridge}}
	claims := &fakeActivityClaims{isClaimed: []bool{false, false}}
	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	// second refresh: the scanner no longer finds it at all, and reports it invalidated instead
	scanner.bridges = nil
	scanner.invalidated = []domain.BridgeKey{bridge.Key()}

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Empty(t, entries, "an invalidated bridge must be forgotten, not served with stale data")
}

// TestActivityCache_PruneIdleForgetsUnaccessedAddresses verifies PruneIdle forgets an address
// last accessed before the cutoff, proven indirectly by observing isClaimed() being asked again
// for a bridge that had already settled — which would not happen if its cached state had
// survived — and leaves a recently accessed address untouched.
func TestActivityCache_PruneIdleForgetsUnaccessedAddresses(t *testing.T) {
	claim := &bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"}
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{
		isClaimed: []bool{true, true},
		claimInfo: []*bridgeservicetypes.ClaimResponse{claim, claim},
	}

	supervised := NewMemoryRegistry(10)
	cache := NewActivityCache(scanner, claims, supervised, reportedFinality(), log.WithFields("module", "activity_test"))
	now := time.Now()
	cache.now = func() time.Time { return now }

	entries, _, err := refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Equal(t, claim, entries[0].Claim)
	require.Equal(t, 1, claims.isClaimedCalls, "settled after the first refresh")

	pruned, err := cache.PruneIdle(now.Add(-time.Minute))
	require.NoError(t, err)
	require.Equal(t, 0, pruned, "just accessed, not idle yet")

	now = now.Add(2 * time.Minute) // past idleTimeout

	pruned, err = cache.PruneIdle(now.Add(-time.Minute))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)

	entries, _, err = refreshAndGet(t, cache, testFromAddress, false, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Equal(t, claim, entries[0].Claim)
	require.Equal(t, 2, claims.isClaimedCalls, "the address was forgotten, so isClaimed is asked again from scratch")
}

// TestActivityCache_RegisterAndAwaitWaitsForRefresh verifies RegisterAndAwait blocks a new
// address's caller until RefreshAddress completes, when given a positive timeout.
func TestActivityCache_RegisterAndAwaitWaitsForRefresh(t *testing.T) {
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false}}
	cache := newTestActivityCache(scanner, claims)

	type registerResult struct {
		ready bool
		err   error
	}
	done := make(chan registerResult, 1)
	go func() {
		ready, err := cache.RegisterAndAwait(domain.FromOwner(testFromAddress), false, time.Second)
		done <- registerResult{ready: ready, err: err}
	}()

	select {
	case addr := <-cache.Triggers():
		require.Equal(t, domain.FromOwner(testFromAddress), addr)
		require.NoError(t, cache.RefreshAddress(t.Context(), addr))
	case <-time.After(time.Second):
		t.Fatal("RegisterAndAwait never signaled the trigger")
	}

	select {
	case res := <-done:
		require.NoError(t, res.err)
		require.True(t, res.ready, "ready must be true once the refresh completed before timeout")
	case <-time.After(time.Second):
		t.Fatal("RegisterAndAwait never returned after the refresh completed")
	}

	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

// TestActivityCache_RegisterAndAwaitExistingAddressReturnsImmediately verifies an
// already-registered address never triggers or waits, regardless of timeout.
func TestActivityCache_RegisterAndAwaitExistingAddressReturnsImmediately(t *testing.T) {
	cache := newTestActivityCache(&fakeActivityScanner{}, &fakeActivityClaims{})
	mustRegisterActivity(t, cache, testFromAddress, 0)

	// drain the trigger the first registration signaled, so a second signal would prove a
	// (wrong) re-trigger, not a leftover from before
	<-cache.Triggers()

	mustRegisterActivity(t, cache, testFromAddress, time.Hour)
	select {
	case addr := <-cache.Triggers():
		t.Fatalf("unexpected trigger for already-registered address %s", addr)
	default:
	}
}

// TestActivityCache_RegisterAndAwaitTimeoutFallsBackToWhateverIsCached verifies that if timeout
// elapses before RefreshAddress runs, RegisterAndAwait still returns (no error, ready=false —
// nothing completed in time), and GetActivity simply reports nothing cached yet.
func TestActivityCache_RegisterAndAwaitTimeoutFallsBackToWhateverIsCached(t *testing.T) {
	cache := newTestActivityCache(&fakeActivityScanner{}, &fakeActivityClaims{})

	ready, err := cache.RegisterAndAwait(domain.FromOwner(testFromAddress), false, 10*time.Millisecond)
	require.NoError(t, err)
	require.False(t, ready, "timeout elapsed before any refresh completed")

	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// TestActivityCache_GetActiveAddresses verifies GetActiveAddresses reports every registered
// address, and nothing once it has been pruned.
func TestActivityCache_GetActiveAddresses(t *testing.T) {
	cache := newTestActivityCache(&fakeActivityScanner{}, &fakeActivityClaims{})
	other := common.HexToAddress("0x2222222222222222222222222222222222222222")

	mustRegisterActivity(t, cache, testFromAddress, 0)
	mustRegisterActivity(t, cache, other, 0)

	addrs, err := cache.GetActiveAddresses()
	require.NoError(t, err)
	require.ElementsMatch(t, []domain.ActivityOwner{domain.FromOwner(testFromAddress), domain.FromOwner(other)}, addrs)

	pruned, err := cache.PruneIdle(time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, 2, pruned)

	addrs, err = cache.GetActiveAddresses()
	require.NoError(t, err)
	require.Empty(t, addrs)
}

// TestActivityCache_TimestampsTrackCreationAndLastUpdate verifies CreatedAt is stamped once and
// never changes, while UpdatedAt advances on every recheck of a still-unsettled entry.
func TestActivityCache_TimestampsTrackCreationAndLastUpdate(t *testing.T) {
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{testScannedBridge(1)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false, false}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)
	t1 := time.Now()
	cache.now = func() time.Time { return t1 }

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.True(t, entries[0].CreatedAt.Equal(t1))
	require.True(t, entries[0].UpdatedAt.Equal(t1))

	t2 := t1.Add(time.Minute)
	cache.now = func() time.Time { return t2 }

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.True(t, entries[0].CreatedAt.Equal(t1), "creation time must not change")
	require.True(t, entries[0].UpdatedAt.Equal(t2), "update time must advance on every recheck")
}

// TestActivityCache_CreatedAtUsesBridgeBlockTimestamp verifies CreatedAt prefers the bridge's
// own origin deposit block timestamp over the tick's now, once the bridge service reports one
// (agglayer/aggkit#1840) — mirroring the tracker's own PendingPath/WaitingGERUpdateResolver.
func TestActivityCache_CreatedAtUsesBridgeBlockTimestamp(t *testing.T) {
	bridge := testBridge(1)
	bridge.BlockTimestamp = 1700000400

	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{scannedBridge(bridge, testScannedNetworkID)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)
	now := time.Now()
	cache.now = func() time.Time { return now }

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.True(t, entries[0].CreatedAt.Equal(time.Unix(int64(bridge.BlockTimestamp), 0)),
		"the deposit's own block timestamp, not the tick's now")
	require.True(t, entries[0].UpdatedAt.Equal(now), "UpdatedAt is always now, deliberately")
}

// TestActivityCache_TimestampsFreezeOnceSettled verifies UpdatedAt stops advancing once a bridge
// settles (claimed with its claim record fetched, bridge and claim final), since a settled entry
// is never refreshed again.
func TestActivityCache_TimestampsFreezeOnceSettled(t *testing.T) {
	claim := finalClaim(&bridgeservicetypes.ClaimResponse{TxHash: "0xclaimtx"})
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{finalScannedBridge(1)}}
	// a single isClaimed/claimInfo entry: a second consultation would panic on out-of-range
	claims := &fakeActivityClaims{isClaimed: []bool{true}, claimInfo: []*bridgeservicetypes.ClaimResponse{claim}}

	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)
	t1 := time.Now()
	cache.now = func() time.Time { return t1 }

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.True(t, entries[0].UpdatedAt.Equal(t1))

	cache.now = func() time.Time { return t1.Add(time.Minute) }

	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))
	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.True(t, entries[0].UpdatedAt.Equal(t1), "a settled entry is never refreshed again")
}

// TestActivityCache_BridgeNetworkIDUsesScannedNetworkNotBridgeOriginNetwork verifies
// ActivityEntry.BridgeNetworkID reflects the network the bridge was scanned from (what the
// caller actually asked bridge_service for), not Bridge.OriginNetwork — which is the origin of
// the bridged ASSET and can differ when re-bridging an asset from a third network (see
// domain.ScannedBridge). It also verifies isClaimed()'s on-chain sourceBridgeNetwork argument and
// the tracker's TrackingID both use the scanned network, never Bridge.OriginNetwork.
func TestActivityCache_BridgeNetworkIDUsesScannedNetworkNotBridgeOriginNetwork(t *testing.T) {
	// OriginNetwork (99) is the asset-origin decoy, deliberately different from the network this
	// bridge was actually scanned from (5)
	const scannedNetworkID = uint32(7)
	bridge := testBridge(1)
	bridge.OriginNetwork = 99
	scanner := &fakeActivityScanner{bridges: []*domain.ScannedBridge{scannedBridge(bridge, scannedNetworkID)}}
	claims := &fakeActivityClaims{isClaimed: []bool{false}}

	cache := newTestActivityCache(scanner, claims)

	entries, _, err := refreshAndGet(t, cache, testFromAddress, true, types.ActivityFilterAll)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, scannedNetworkID, entries[0].BridgeNetworkID)
	require.Equal(t, scannedNetworkID, claims.lastIsClaimedNetworkID)
	require.Equal(t, scannedNetworkID, entries[0].Tracking.ID().NetworkID)
}

// TestActivityCache_StaleRefreshDoesNotCorruptNewRegistrationAfterFlush verifies a RefreshAddress
// call that started before a flush_cache=true + re-register races in, and only finishes after
// the new registration has already completed its own (different) refresh, does not overwrite or
// duplicate that new data with its own now-stale scan result — pinning down PR #1856 review
// comment 4060973095's "a refresh can run to completion against a detached cache" scenario for
// this implementation specifically. It is a no-op today because RefreshAddress/upsert/
// finishRefresh close over the *activityAddrCache captured at the very start of the run and
// write straight into that struct, never re-resolving fromAddress through a.byOwner again — a
// flush_cache + re-register meanwhile only ever replaces the *map entry*, leaving the stale
// refresh's captured pointer detached and harmless (its writes land on an orphaned struct
// nothing else can reach). The comment's real, cross-implementation-relevant fix is
// ActivityEngine no longer serializing a fresh registration's trigger behind an in-flight tick
// (see activity_engine.go's refreshOne/startTick) — this test exists to keep that "detached
// struct is inert" property from silently regressing under a future refactor (e.g. one that
// re-resolves fromAddress through the map mid-run instead of writing through the captured
// pointer, which would reintroduce exactly this hazard)
func TestActivityCache_StaleRefreshDoesNotCorruptNewRegistrationAfterFlush(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	scanner := &fakeActivityScanner{
		// call 1 (the stale refresh) returns bridge #1; call 2 (the new registration's own
		// refresh) returns bridge #2 — scripted per-call so both are fully determined up front,
		// regardless of when each call's goroutine actually resumes past the hook below
		results: []activityScanResult{
			{bridges: []*domain.ScannedBridge{testScannedBridge(1)}},
			{bridges: []*domain.ScannedBridge{testScannedBridge(2)}},
		},
	}
	// only call 1 (the stale refresh) blocks; call 2 (the new registration's own refresh) must
	// run to completion synchronously below without waiting on release
	scanner.hook = func(call int) {
		if call == 1 {
			entered <- struct{}{}
			<-release
		}
	}
	claims := &fakeActivityClaims{isClaimed: []bool{false, false}}
	cache := newTestActivityCache(scanner, claims)
	mustRegisterActivity(t, cache, testFromAddress, 0)

	staleDone := make(chan error, 1)
	go func() { staleDone <- cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)) }()

	// wait until the stale refresh has captured its *activityAddrCache and reached the scanner
	// call, where it now sits blocked on release
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("RefreshAddress never reached the scanner")
	}

	// a flush_cache=true request racing in: delete + re-register replaces the map entry with a
	// brand-new *activityAddrCache, detaching the one the stale refresh is holding
	cache.FlushActivity(domain.FromOwner(testFromAddress))
	mustRegisterActivity(t, cache, testFromAddress, 0)

	// the new registration gets its own, independent refresh (call 2 above, bridge #2) — the
	// stale refresh's eventual write (bridge #1) is trivially distinguishable from this one's
	require.NoError(t, cache.RefreshAddress(t.Context(), domain.FromOwner(testFromAddress)))

	entries, _, _, err := cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, testScannedBridge(2).Bridge.GlobalIndex, entries[0].Bridge.GlobalIndex)

	// only now let the stale refresh (bridge #1) resume and finish
	close(release)
	require.NoError(t, <-staleDone)

	entries, _, _, err = cache.GetActivity(t.Context(), domain.FromOwner(testFromAddress), false, types.ActivityFilterAll, allActivity)
	require.NoError(t, err)
	require.Len(t, entries, 1, "the stale refresh must not add bridge #1 back into the new registration's cache")
	require.Equal(t, testScannedBridge(2).Bridge.GlobalIndex, entries[0].Bridge.GlobalIndex,
		"the new registration's own data must survive the stale refresh finishing late")
}
