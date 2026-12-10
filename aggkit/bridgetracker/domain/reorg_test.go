package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	domainmocks "github.com/agglayer/aggkit/aggkit/bridgetracker/domain/mocks"
	finalitymocks "github.com/agglayer/aggkit/aggkit/bridgetracker/finality/mocks"
	trackermocks "github.com/agglayer/aggkit/aggkit/bridgetracker/mocks"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var (
	reorgTxHash    = common.HexToHash("0xb1")
	reorgBlockHash = common.HexToHash("0xbb")
	reorgClaimTx   = common.HexToHash("0xc1")
	reorgNow       = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	// errReorgInProgress is what the bridge service answers while it resolves a reorg of its own
	errReorgInProgress = errors.New("503 Service Unavailable: a syncer is temporarily inconsistent (reorg being resolved)")
	reorgLogger        = log.WithFields("module", "reorg_test")
)

// reorgCheckers holds strict mocks: a test only sets the expectations of the calls it allows, so
// any other call fails it
type reorgCheckers struct {
	origin   *domainmocks.OriginBlockSource
	finality *finalitymocks.Resolver
	claimed  *trackermocks.ClaimChecker
	claims   *trackermocks.ClaimSource
	injected *domainmocks.InjectedGERChecker
	leaves   *trackermocks.GERSource
}

func newReorgCheckers(t *testing.T) *reorgCheckers {
	t.Helper()
	return &reorgCheckers{
		origin:   domainmocks.NewOriginBlockSource(t),
		finality: finalitymocks.NewResolver(t),
		claimed:  trackermocks.NewClaimChecker(t),
		claims:   trackermocks.NewClaimSource(t),
		injected: domainmocks.NewInjectedGERChecker(t),
		leaves:   trackermocks.NewGERSource(t),
	}
}

func (c *reorgCheckers) ports() domain.ReorgCheckers {
	return domain.ReorgCheckers{
		OriginBlocks: c.origin, Finality: c.finality, ClaimChecker: c.claimed, Claims: c.claims,
		InjectedGERs: c.injected, Leaves: c.leaves,
	}
}

func bridgeFor(bridgeType types.BridgeType) *domain.BridgeInfo {
	info := &domain.BridgeInfo{
		LeafType: types.BridgeLeafTypeAsset, DepositCount: 7, BlockNumber: 1000, BlockHash: reorgBlockHash,
	}
	switch bridgeType {
	case types.BridgeTypeL1ToL2:
		info.NetworkID, info.DestinationNetwork = 0, 1
	case types.BridgeTypeL2ToL1:
		info.NetworkID, info.DestinationNetwork = 1, 0
	default:
		info.NetworkID, info.DestinationNetwork = 1, 2
	}
	return info
}

// trackingAt builds a resolved tracking of bridgeType whose steps before current are Done (with
// the results the reorg checks read) and current is InProgress. current StepClaimed with
// claimDone true means every step Done, the claim not final
func trackingAt(bridgeType types.BridgeType, current types.BridgeStep, claimDone bool) *domain.TrackingData {
	info := bridgeFor(bridgeType)
	leafIndex := uint32(5)
	start := reorgNow.Add(-time.Hour)
	path := domain.ExpectedPath(bridgeType)
	steps := make([]domain.BridgeStepPath, len(path))
	reached := false
	for i, stepID := range path {
		step := domain.BridgeStepPath{Step: stepID, Status: types.StepStatusPending}
		switch {
		case stepID == current && (!claimDone || stepID != types.StepClaimed):
			reached = true
			step.Status = types.StepStatusInProgress
			step.StartDate = &start
		case !reached:
			step.Status = types.StepStatusDone
			step.StartDate, step.EndDate = &start, &start
			switch stepID {
			case types.StepWaitingGERUpdate:
				step.SetResult(&types.GERUpdateResult{L1InfoTreeIndex: leafIndex})
			case types.StepWaitL1SettledGER:
				step.SetResult(&types.L1SettledGERResult{L1InfoTreeIndex: &leafIndex})
			case types.StepWaitingGERInjection:
				step.SetResult(&types.InjectedGERResult{})
			case types.StepWaitingL1InfoLeafAvailable:
				step.SetResult(&types.L1InfoLeafAvailableResult{L1InfoTreeIndex: leafIndex})
			case types.StepClaimed:
				step.SetResult(&types.ClaimResult{ClaimTx: reorgClaimTx, BlockNumber: 3000, BlockTimestamp: 1700003000})
			}
		}
		steps[i] = step
	}
	return domain.NewTrackingData(
		domain.TrackingID{NetworkID: info.NetworkID, TxHash: reorgTxHash}, domain.TrackingBridgeTx{Info: info}, steps)
}

// stillInjected is an InjectedGERPresent answer that the injection is still there, reporting
// nothing about where (no GER, no L2 block): it can never be told moved, the stored result stays
func stillInjected() *types.GERData {
	return &types.GERData{}
}

func claimedTracking(bridgeType types.BridgeType) *domain.TrackingData {
	return trackingAt(bridgeType, types.StepClaimed, true)
}

// stepOf returns the step stepID of tracking
func stepOf(t *testing.T, tracking *domain.TrackingData, stepID types.BridgeStep) domain.BridgeStepPath {
	t.Helper()
	for _, step := range tracking.AllSteps() {
		if step.Step == stepID {
			return step
		}
	}
	require.FailNow(t, "step not in path", "%s", stepID)
	return domain.BridgeStepPath{}
}

func currentStepOf(t *testing.T, tracking *domain.TrackingData) types.BridgeStep {
	t.Helper()
	return tracking.AllSteps()[*tracking.StepIndex()].Step
}

// requireRewoundTo asserts tracking was moved back to stepID: reopened InProgress with nothing of
// its previous completion left, and every later step back to Pending
func requireRewoundTo(t *testing.T, tracking *domain.TrackingData, stepID types.BridgeStep) {
	t.Helper()
	require.Equal(t, stepID, currentStepOf(t, tracking))
	after := false
	for _, step := range tracking.AllSteps() {
		switch {
		case step.Step == stepID:
			after = true
			require.Equal(t, types.StepStatusInProgress, step.Status)
			require.NotNil(t, step.StartDate, "a reopened step keeps when it started")
			require.Nil(t, step.EndDate)
			require.Nil(t, step.Result())
			require.Nil(t, step.Error)
			require.False(t, step.BlockFinalized)
		case after:
			require.Equal(t, domain.BridgeStepPath{Step: step.Step, Status: types.StepStatusPending}, step,
				"%s: back to pending as if never reached", step.Step)
		default:
			require.Equal(t, types.StepStatusDone, step.Status, "%s: before the rewind point, untouched", step.Step)
		}
	}
}

var allBridgeTypes = []types.BridgeType{types.BridgeTypeL1ToL2, types.BridgeTypeL2ToL1, types.BridgeTypeL2ToL2}

// readinessStep is the earliest step ReverifySteps re-checks at readyToClaim on each path: the GER
// injection where there is one, the L1 info leaf otherwise (L2->L1)
func readinessStep(bridgeType types.BridgeType) types.BridgeStep {
	if bridgeType == types.BridgeTypeL2ToL1 {
		return types.StepWaitingL1InfoLeafAvailable
	}
	return types.StepWaitingGERInjection
}

// expectReadinessPresent allows the readiness checks of bridgeType at readyToClaim and answers
// that everything is still there, not final
func (c *reorgCheckers) expectReadinessPresent(bridgeType types.BridgeType) {
	if bridgeType != types.BridgeTypeL2ToL1 {
		c.injected.EXPECT().InjectedGERPresent(mock.Anything, mock.Anything, uint32(5)).
			Return(stillInjected(), false, nil).Once()
	}
	index := uint32(5)
	c.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, mock.Anything).Return(&index, nil).Once()
	if bridgeType == types.BridgeTypeL2ToL1 {
		// no injection to vouch for the leaf: its own finality is asked (#1987)
		c.injected.EXPECT().L1InfoLeafFinalized(mock.Anything, mock.Anything, index).Return(false, nil).Once()
	}
}

func TestCheckOrigin(t *testing.T) {
	t.Run("final origin: nothing is asked", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepPendingInclusion, false)
		info := *tracking.Info()
		info.BlockFinalized = true
		tracking = domain.NewTrackingData(tracking.ID(), domain.TrackingBridgeTx{Info: &info}, tracking.AllSteps())

		updated, reorged := domain.CheckOrigin(t.Context(), reorgLogger, checkers.ports(), tracking)
		require.False(t, reorged)
		require.Same(t, tracking, updated)
	})

	t.Run("still canonical, not final yet: unchanged", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepPendingInclusion, false)
		checkers.origin.EXPECT().CanonicalBlockHash(mock.Anything, uint32(1), uint64(1000)).Return(reorgBlockHash, nil).Once()
		checkers.finality.EXPECT().IsFinal(mock.Anything, uint32(1), reorgTxHash, uint64(1000), (*bool)(nil)).
			Return(false, nil).Once()

		updated, reorged := domain.CheckOrigin(t.Context(), reorgLogger, checkers.ports(), tracking)
		require.False(t, reorged)
		require.Same(t, tracking, updated)
		require.False(t, updated.Info().BlockFinalized)
	})

	t.Run("still canonical and final: block_finalized set", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepPendingInclusion, false)
		checkers.origin.EXPECT().CanonicalBlockHash(mock.Anything, uint32(1), uint64(1000)).Return(reorgBlockHash, nil).Once()
		checkers.finality.EXPECT().IsFinal(mock.Anything, uint32(1), reorgTxHash, uint64(1000), (*bool)(nil)).
			Return(true, nil).Once()

		updated, reorged := domain.CheckOrigin(t.Context(), reorgLogger, checkers.ports(), tracking)
		require.False(t, reorged)
		require.True(t, updated.Info().BlockFinalized)
		require.False(t, tracking.Info().BlockFinalized, "the previous snapshot is never modified in place")
		require.Equal(t, tracking.AllSteps(), updated.AllSteps())
	})

	t.Run("hash changed: reorged out", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepPendingInclusion, false)
		checkers.origin.EXPECT().CanonicalBlockHash(mock.Anything, uint32(1), uint64(1000)).
			Return(common.HexToHash("0xcc"), nil).Once()

		updated, reorged := domain.CheckOrigin(t.Context(), reorgLogger, checkers.ports(), tracking)
		require.True(t, reorged)
		require.Same(t, tracking, updated)

		reset := domain.ResetBridgeTx(updated)
		require.Nil(t, reset.Info())
		require.Nil(t, reset.AllSteps())
		require.Equal(t, types.TrackingStatusRegistered, reset.TrackingStatus())
	})

	t.Run("transient errors keep the state", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepPendingInclusion, false)
		checkers.origin.EXPECT().CanonicalBlockHash(mock.Anything, uint32(1), uint64(1000)).
			Return(common.Hash{}, errors.New("rpc down")).Once()

		updated, reorged := domain.CheckOrigin(t.Context(), reorgLogger, checkers.ports(), tracking)
		require.False(t, reorged)
		require.Same(t, tracking, updated)

		checkers.origin.EXPECT().CanonicalBlockHash(mock.Anything, uint32(1), uint64(1000)).Return(reorgBlockHash, nil).Once()
		checkers.finality.EXPECT().IsFinal(mock.Anything, uint32(1), reorgTxHash, uint64(1000), (*bool)(nil)).
			Return(false, errors.New("rpc down")).Once()
		updated, reorged = domain.CheckOrigin(t.Context(), reorgLogger, checkers.ports(), tracking)
		require.False(t, reorged)
		require.Same(t, tracking, updated)
	})
}

func TestReverifyStepsClaimGoneBackToReadyToClaim(t *testing.T) {
	for _, bridgeType := range allBridgeTypes {
		t.Run(bridgeType.String(), func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := claimedTracking(bridgeType)
			require.Equal(t, types.TrackerClaimStatusClaimed, tracking.ClaimStatus())
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, tracking.Info()).Return(false, nil).Once()
			checkers.expectReadinessPresent(bridgeType)

			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			requireRewoundTo(t, updated, types.StepWaitingClaim)
			require.Equal(t, types.TrackerClaimStatusReadyToClaim, updated.ClaimStatus())
			require.Equal(t, types.TrackingStatusRunning, updated.TrackingStatus())
		})
	}
}

func TestReverifyStepsClaimAndReadinessGoneBackToPending(t *testing.T) {
	for _, bridgeType := range allBridgeTypes {
		t.Run(bridgeType.String(), func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := claimedTracking(bridgeType)
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, tracking.Info()).Return(false, nil).Once()
			if bridgeType == types.BridgeTypeL2ToL1 {
				checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(nil, nil).Once()
			} else {
				checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
					Return(nil, false, nil).Once()
			}

			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			requireRewoundTo(t, updated, readinessStep(bridgeType))
			require.Equal(t, types.TrackerClaimStatusPending, updated.ClaimStatus())
		})
	}
}

func TestReverifyStepsReadyToClaimInjectionOrLeafGone(t *testing.T) {
	for _, bridgeType := range allBridgeTypes {
		t.Run(bridgeType.String()+"/first readiness step gone", func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := trackingAt(bridgeType, types.StepWaitingClaim, false)
			require.Equal(t, types.TrackerClaimStatusReadyToClaim, tracking.ClaimStatus())
			if bridgeType == types.BridgeTypeL2ToL1 {
				checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(nil, nil).Once()
			} else {
				checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
					Return(nil, false, nil).Once()
			}

			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			requireRewoundTo(t, updated, readinessStep(bridgeType))
			require.Equal(t, types.TrackerClaimStatusPending, updated.ClaimStatus())
		})
	}

	for _, bridgeType := range []types.BridgeType{types.BridgeTypeL1ToL2, types.BridgeTypeL2ToL2} {
		t.Run(bridgeType.String()+"/injection still there, leaf gone", func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := trackingAt(bridgeType, types.StepWaitingClaim, false)
			checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
				Return(stillInjected(), false, nil).Once()
			checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(nil, nil).Once()

			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			requireRewoundTo(t, updated, types.StepWaitingL1InfoLeafAvailable)
		})
	}
}

func TestReverifyStepsReadyToClaimStillThere(t *testing.T) {
	for _, bridgeType := range allBridgeTypes {
		t.Run(bridgeType.String(), func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := trackingAt(bridgeType, types.StepWaitingClaim, false)
			checkers.expectReadinessPresent(bridgeType)

			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			require.Same(t, tracking, updated)
		})
	}
}

// TestReverifyStepsFinalInjectionIsNotCheckedAgain pins the cost bound of readyToClaim: an
// injection reported final finalizes it and the L1 info leaf after it, and neither is asked again
func TestReverifyStepsFinalInjectionIsNotCheckedAgain(t *testing.T) {
	checkers := newReorgCheckers(t)
	tracking := trackingAt(types.BridgeTypeL1ToL2, types.StepWaitingClaim, false)
	checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
		Return(stillInjected(), true, nil).Once()

	updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
	require.True(t, stepOf(t, updated, types.StepWaitingGERInjection).BlockFinalized)
	require.True(t, stepOf(t, updated, types.StepWaitingL1InfoLeafAvailable).BlockFinalized)
	require.Equal(t, types.StepWaitingClaim, currentStepOf(t, updated))

	// strict mocks: no further expectation, any check would fail the test
	again := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), updated, reorgNow)
	require.Same(t, updated, again)
}

// TestReverifyStepsInjectionReincludedElsewhere pins that a GER injection a destination reorg
// re-included in another block (or at the same height in a block with another timestamp) before
// the tick has its stored result and dates refreshed before the step is marked final, so the
// snapshots never keep the orphaned block number and timestamp
func TestReverifyStepsInjectionReincludedElsewhere(t *testing.T) {
	ger := common.HexToHash("0x9e")
	storedTs := uint64(1700002000)
	// trackingWithInjection is a readyToClaim L1 -> L2 tracking whose injection was found at L2
	// block 2000 (ts storedTs)
	trackingWithInjection := func() *domain.TrackingData {
		tracking := trackingAt(types.BridgeTypeL1ToL2, types.StepWaitingClaim, false)
		steps := append([]domain.BridgeStepPath(nil), tracking.AllSteps()...)
		for i := range steps {
			if steps[i].Step == types.StepWaitingGERInjection {
				ts := storedTs
				steps[i].SetResult(&types.InjectedGERResult{
					L1InfoTreeLeaf: types.InjectedGERL1Leaf{GER: ger, BlockNumber: 100, BlockTimestamp: 1700000100},
					L2InjectedGER:  &types.InjectedL2GERBlock{BlockNumber: 2000, BlockTimestamp: &ts},
				})
				end := time.Unix(int64(storedTs), 0).UTC()
				steps[i].EndDate = &end
			}
		}
		return domain.NewTrackingData(tracking.ID(), tracking.BridgeTx(), steps)
	}
	injectionAt := func(l2Block uint64, l2Ts *uint64, reason string) *types.GERData {
		l1Block, l1Ts := uint64(100), uint64(1700000100)
		return &types.GERData{
			GER: &ger, BlockNumber: &l1Block, BlockTimestamp: &l1Ts,
			L2BlockNumber: &l2Block, L2BlockTimestamp: l2Ts, L2InjectionUnresolvedReason: reason,
		}
	}
	u64 := func(v uint64) *uint64 { return &v }

	t.Run("another block, reported final: refreshed, then final", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingWithInjection()
		checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
			Return(injectionAt(2005, u64(1700002007), ""), true, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		injection := stepOf(t, updated, types.StepWaitingGERInjection)
		require.Equal(t, uint64(2005), injection.ResultInjectedGer.L2InjectedGER.BlockNumber)
		require.Equal(t, uint64(1700002007), *injection.ResultInjectedGer.L2InjectedGER.BlockTimestamp)
		require.Equal(t, time.Unix(1700002007, 0).UTC(), *injection.EndDate)
		require.Equal(t, stepOf(t, tracking, types.StepWaitingGERInjection).StartDate, injection.StartDate)
		require.Nil(t, injection.Error)
		require.True(t, injection.BlockFinalized)
		require.True(t, stepOf(t, updated, types.StepWaitingL1InfoLeafAvailable).BlockFinalized)
		require.Equal(t, types.StepWaitingClaim, currentStepOf(t, updated))
		require.Equal(t, uint64(2000), stepOf(t, tracking, types.StepWaitingGERInjection).
			ResultInjectedGer.L2InjectedGER.BlockNumber, "the previous snapshot is never modified in place")
	})

	t.Run("same height, another timestamp, not final: refreshed", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingWithInjection()
		checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
			Return(injectionAt(2000, u64(1700002003), ""), false, nil).Once()
		index := uint32(5)
		checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(&index, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		injection := stepOf(t, updated, types.StepWaitingGERInjection)
		require.Equal(t, uint64(1700002003), *injection.ResultInjectedGer.L2InjectedGER.BlockTimestamp)
		require.Equal(t, time.Unix(1700002003, 0).UTC(), *injection.EndDate)
		require.False(t, injection.BlockFinalized)
	})

	t.Run("another block, timestamp not reported: refreshed with the warning", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingWithInjection()
		const reason = "destination bridge-service reported the L2 injection block (2005) but not its timestamp"
		checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
			Return(injectionAt(2005, nil, reason), true, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		injection := stepOf(t, updated, types.StepWaitingGERInjection)
		require.Equal(t, uint64(2005), injection.ResultInjectedGer.L2InjectedGER.BlockNumber)
		require.Nil(t, injection.ResultInjectedGer.L2InjectedGER.BlockTimestamp)
		require.Equal(t, reorgNow, *injection.EndDate, "no orphaned timestamp kept: now, as when the step completes")
		require.NotNil(t, injection.Error)
		require.Equal(t, types.StepErrorWarning, injection.Error.ErrorType)
		require.Equal(t, []string{reason}, injection.Error.Description)
		require.Equal(t, types.StepStatusDone, injection.Status)
		require.True(t, injection.BlockFinalized)
	})

	t.Run("same place, or location not reported: kept as is", func(t *testing.T) {
		for name, answer := range map[string]*types.GERData{
			"same block and timestamp": injectionAt(2000, u64(storedTs), ""),
			"timestamp not reported":   injectionAt(2000, nil, "no timestamp"),
			"L2 block not reported":    {GER: &ger, L2InjectionUnresolvedReason: "no L2 block"},
		} {
			t.Run(name, func(t *testing.T) {
				checkers := newReorgCheckers(t)
				tracking := trackingWithInjection()
				checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
					Return(answer, false, nil).Once()
				index := uint32(5)
				checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(&index, nil).Once()

				require.Same(t, tracking,
					domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
			})
		}
	})

	t.Run("another GER now covers the bridge: refreshed", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingWithInjection()
		later := common.HexToHash("0x9f")
		answer := injectionAt(2000, u64(storedTs), "")
		answer.GER = &later
		checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
			Return(answer, true, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		require.Equal(t, later, stepOf(t, updated, types.StepWaitingGERInjection).ResultInjectedGer.L1InfoTreeLeaf.GER)
	})
}

// TestReverifyStepsL2ToL1LeafFinality pins #1987: on the path with no GER injection step the L1
// info leaf is asked for its own finality, with the index l1-info-tree-index just returned, and
// is never re-checked once final
func TestReverifyStepsL2ToL1LeafFinality(t *testing.T) {
	// the index stored in the step when it completed (see trackingAt)
	currentIndex := uint32(5)

	t.Run("final: marked and never re-checked", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepWaitingClaim, false)
		checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(&currentIndex, nil).Once()
		checkers.injected.EXPECT().L1InfoLeafFinalized(mock.Anything, tracking.Info(), currentIndex).Return(true, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		require.NotSame(t, tracking, updated)
		leaf := stepOf(t, updated, types.StepWaitingL1InfoLeafAvailable)
		require.True(t, leaf.BlockFinalized)
		require.Equal(t, types.StepStatusDone, leaf.Status)
		before := stepOf(t, tracking, types.StepWaitingL1InfoLeafAvailable)
		require.Equal(t, before.Result(), leaf.Result(), "the stored result is kept as it was")
		require.Equal(t, types.StepWaitingClaim, currentStepOf(t, updated))
		require.Equal(t, types.TrackerClaimStatusReadyToClaim, updated.ClaimStatus())
		require.False(t, before.BlockFinalized, "the previous snapshot is not modified in place")

		// strict mocks: no further expectation, any check on a later tick would fail the test
		for range 3 {
			require.Same(t, updated, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), updated, reorgNow))
		}
	})

	notFinal := map[string]struct {
		finalized bool
		err       error
	}{
		// block_finalized false, or omitted (a bridge service that predates it): the adapter
		// answers false for both
		"not final or omitted": {finalized: false},
		"finality check fails": {finalized: false, err: errReorgInProgress},
		// an error never proves anything, whatever comes with it
		"finality check fails with a value": {finalized: true, err: errReorgInProgress},
	}
	for name, answer := range notFinal {
		t.Run(name+": kept, re-checked on every tick", func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepWaitingClaim, false)
			const ticks = 3
			checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).
				Return(&currentIndex, nil).Times(ticks)
			checkers.injected.EXPECT().L1InfoLeafFinalized(mock.Anything, tracking.Info(), currentIndex).
				Return(answer.finalized, answer.err).Times(ticks)

			for range ticks {
				updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
				require.Same(t, tracking, updated, "nothing moves, back or forward")
			}
		})
	}

	t.Run("leaf answered at another index: finality not asked, re-checked on every tick", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepWaitingClaim, false)
		movedIndex := uint32(9)
		const ticks = 3
		checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).
			Return(&movedIndex, nil).Times(ticks)

		for range ticks {
			// strict mocks: an L1InfoLeafFinalized call would fail the test
			require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
		}
	})

	t.Run("leaf gone: back to it, its finality is not asked", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepWaitingClaim, false)
		checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(nil, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		requireRewoundTo(t, updated, types.StepWaitingL1InfoLeafAvailable)
	})

	t.Run("index check fails: kept, its finality is not asked", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepWaitingClaim, false)
		checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).
			Return(&currentIndex, errReorgInProgress).Once()

		require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
	})

	t.Run("claim gone, leaf final: back to readyToClaim with the leaf final", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := claimedTracking(types.BridgeTypeL2ToL1)
		checkers.claimed.EXPECT().IsClaimed(mock.Anything, tracking.Info()).Return(false, nil).Once()
		checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(&currentIndex, nil).Once()
		checkers.injected.EXPECT().L1InfoLeafFinalized(mock.Anything, tracking.Info(), currentIndex).Return(true, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		require.Equal(t, types.StepWaitingClaim, currentStepOf(t, updated))
		require.Equal(t, types.TrackerClaimStatusReadyToClaim, updated.ClaimStatus())
		require.True(t, stepOf(t, updated, types.StepWaitingL1InfoLeafAvailable).BlockFinalized)
	})
}

// TestReverifyStepsLeafFinalityOnlyWithoutInjectionStep pins that #1987 changes nothing where the
// path has a GER injection step (L1->L2, L2->L2): the leaf's own finality is never asked there,
// the injection's is what settles the leaf step. The mocks are strict, so an L1InfoLeafFinalized
// call would fail the test
func TestReverifyStepsLeafFinalityOnlyWithoutInjectionStep(t *testing.T) {
	for _, bridgeType := range []types.BridgeType{types.BridgeTypeL1ToL2, types.BridgeTypeL2ToL2} {
		t.Run(bridgeType.String()+"/injection not final: leaf re-checked on every tick, as before", func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := trackingAt(bridgeType, types.StepWaitingClaim, false)
			index := uint32(5)
			const ticks = 3
			checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), index).
				Return(stillInjected(), false, nil).Times(ticks)
			checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, tracking.Info()).Return(&index, nil).Times(ticks)

			for range ticks {
				require.Same(t, tracking,
					domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
			}
		})

		t.Run(bridgeType.String()+"/injection final: leaf final with it, as before", func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := trackingAt(bridgeType, types.StepWaitingClaim, false)
			checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, tracking.Info(), uint32(5)).
				Return(stillInjected(), true, nil).Once()

			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			require.True(t, stepOf(t, updated, types.StepWaitingGERInjection).BlockFinalized)
			require.True(t, stepOf(t, updated, types.StepWaitingL1InfoLeafAvailable).BlockFinalized)
			require.Same(t, updated, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), updated, reorgNow))
		})
	}
}

func TestReverifyStepsTransientErrorsKeepState(t *testing.T) {
	t.Run("isClaimed fails", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := claimedTracking(types.BridgeTypeL1ToL2)
		checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(false, errors.New("rpc down")).Once()

		require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
	})

	t.Run("claim record answers 503 (reorg being resolved)", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := claimedTracking(types.BridgeTypeL1ToL2)
		checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(true, nil).Once()
		checkers.claims.EXPECT().ClaimFor(mock.Anything, mock.Anything).Return(nil, errReorgInProgress).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		require.Same(t, tracking, updated)
		require.Equal(t, types.TrackerClaimStatusClaimed, updated.ClaimStatus())
	})

	t.Run("claim record not indexed (anymore) while isClaimed is true", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := claimedTracking(types.BridgeTypeL1ToL2)
		checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(true, nil).Once()
		checkers.claims.EXPECT().ClaimFor(mock.Anything, mock.Anything).Return(nil, nil).Once()

		require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
	})

	t.Run("injection check answers 503", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL2, types.StepWaitingClaim, false)
		checkers.injected.EXPECT().InjectedGERPresent(mock.Anything, mock.Anything, uint32(5)).
			Return(nil, false, errReorgInProgress).Once()

		require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
	})

	t.Run("leaf check answers 503", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepWaitingClaim, false)
		checkers.leaves.EXPECT().L1InfoTreeIndexForBridge(mock.Anything, mock.Anything).Return(nil, errReorgInProgress).Once()

		require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
	})
}

func TestReverifyStepsClaimFinalized(t *testing.T) {
	for _, bridgeType := range allBridgeTypes {
		t.Run(bridgeType.String(), func(t *testing.T) {
			checkers := newReorgCheckers(t)
			tracking := claimedTracking(bridgeType)
			info := tracking.Info()
			reported := true
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, info).Return(true, nil).Once()
			checkers.claims.EXPECT().ClaimFor(mock.Anything, info).Return(&types.ClaimResult{
				ClaimTx: reorgClaimTx, BlockNumber: 3000, BlockTimestamp: 1700003000, ReportedFinalized: &reported,
			}, nil).Once()
			checkers.finality.EXPECT().IsFinal(mock.Anything, info.DestinationNetwork, reorgClaimTx, uint64(3000), &reported).
				Return(true, nil).Once()

			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			require.True(t, updated.IsFinal())
			require.Equal(t, types.TrackerClaimStatusClaimedFinalized, updated.ClaimStatus())
			require.Equal(t, types.TrackingStatusFinished, updated.TrackingStatus())
			require.True(t, updated.IsTerminal())
			require.True(t, updated.Info().BlockFinalized, "a final claim implies the origin bridge is final")

			// TestReverifyStepsFinalTrackingIsNeverReevaluated: strict mocks, no expectation left
			require.Same(t, updated, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), updated, reorgNow))
			again, reorged := domain.CheckOrigin(t.Context(), reorgLogger, checkers.ports(), updated)
			require.False(t, reorged)
			require.Same(t, updated, again)
			require.Same(t, updated, domain.FinalizeClaim(t.Context(), reorgLogger, checkers.ports(), updated))
		})
	}
}

func TestReverifyStepsClaimNotFinalYet(t *testing.T) {
	checkers := newReorgCheckers(t)
	tracking := claimedTracking(types.BridgeTypeL2ToL1)
	notFinal := false
	checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(true, nil).Once()
	checkers.claims.EXPECT().ClaimFor(mock.Anything, mock.Anything).Return(&types.ClaimResult{
		ClaimTx: reorgClaimTx, BlockNumber: 3000, BlockTimestamp: 1700003000, ReportedFinalized: &notFinal,
	}, nil).Once()
	checkers.finality.EXPECT().IsFinal(mock.Anything, uint32(0), reorgClaimTx, uint64(3000), &notFinal).
		Return(false, nil).Once()

	updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
	require.Same(t, tracking, updated, "same claim, not final: nothing to write")
	require.Equal(t, types.TrackerClaimStatusClaimed, updated.ClaimStatus())
	require.False(t, updated.IsTerminal())
}

// TestReverifyStepsClaimReincludedInAnotherBlock pins that the claim tx re-included elsewhere
// replaces the stored claim (result and dates), still not final
func TestReverifyStepsClaimReincludedInAnotherBlock(t *testing.T) {
	checkers := newReorgCheckers(t)
	tracking := claimedTracking(types.BridgeTypeL1ToL2)
	moved := &types.ClaimResult{ClaimTx: reorgClaimTx, BlockNumber: 3005, BlockTimestamp: 1700003005}
	checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(true, nil).Once()
	checkers.claims.EXPECT().ClaimFor(mock.Anything, mock.Anything).Return(moved, nil).Once()
	checkers.finality.EXPECT().IsFinal(mock.Anything, uint32(1), reorgClaimTx, uint64(3005), (*bool)(nil)).
		Return(false, nil).Once()

	updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
	claimed := stepOf(t, updated, types.StepClaimed)
	require.Equal(t, types.StepStatusDone, claimed.Status)
	require.Equal(t, moved, claimed.Result())
	require.Equal(t, time.Unix(1700003005, 0).UTC(), *claimed.EndDate)
	require.Equal(t, types.TrackerClaimStatusClaimed, updated.ClaimStatus())
	require.Equal(t, uint64(3000), stepOf(t, tracking, types.StepClaimed).ResultClaim.BlockNumber,
		"the previous snapshot is never modified in place")
}

// TestReverifyStepsClaimReincludedAtSameHeight pins that the claim tx re-included at the same
// height but in a block with another timestamp also replaces the stored claim, so the step dates
// do not keep the orphaned block's timestamp
func TestReverifyStepsClaimReincludedAtSameHeight(t *testing.T) {
	checkers := newReorgCheckers(t)
	tracking := claimedTracking(types.BridgeTypeL1ToL2)
	final := true
	moved := &types.ClaimResult{
		ClaimTx: reorgClaimTx, BlockNumber: 3000, BlockTimestamp: 1700003007, ReportedFinalized: &final,
	}
	checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(true, nil).Once()
	checkers.claims.EXPECT().ClaimFor(mock.Anything, mock.Anything).Return(moved, nil).Once()
	checkers.finality.EXPECT().IsFinal(mock.Anything, uint32(1), reorgClaimTx, uint64(3000), &final).
		Return(true, nil).Once()

	updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
	claimed := stepOf(t, updated, types.StepClaimed)
	require.Equal(t, uint64(1700003007), claimed.ResultClaim.BlockTimestamp)
	require.Equal(t, time.Unix(1700003007, 0).UTC(), *claimed.StartDate)
	require.Equal(t, time.Unix(1700003007, 0).UTC(), *claimed.EndDate)
	require.Equal(t, types.TrackerClaimStatusClaimedFinalized, updated.ClaimStatus())
	require.Equal(t, uint64(1700003000), stepOf(t, tracking, types.StepClaimed).ResultClaim.BlockTimestamp,
		"the previous snapshot is never modified in place")
}

// TestReverifyStepsClaimOpenedButGone pins the claim fallback's half-way state: StepClaimed opened
// (isClaimed was true) but its record not fetched yet, and the claim reorged out meanwhile
func TestReverifyStepsClaimOpenedButGone(t *testing.T) {
	checkers := newReorgCheckers(t)
	tracking := trackingAt(types.BridgeTypeL2ToL1, types.StepClaimed, false)
	require.Equal(t, types.TrackerClaimStatusClaimed, tracking.ClaimStatus(),
		"StepClaimed open: claimed on-chain, its record not indexed yet")
	checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(false, nil).Once()
	checkers.expectReadinessPresent(types.BridgeTypeL2ToL1)

	updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
	requireRewoundTo(t, updated, types.StepWaitingClaim)
	require.Equal(t, types.TrackerClaimStatusReadyToClaim, updated.ClaimStatus(), "claimed -> readyToClaim")

	// still claimed: the forward resolution fetches the record, nothing else is asked here
	checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(true, nil).Once()
	require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
}

// TestReverifyStepsClaimGoneReopensSkippedSteps pins a claim found through the claimed-bridge
// fallback (the readiness steps Skipped, StepClaimed opened) and then reorged out: the skipped
// steps were only inferred from the claim, so the tracking goes back to the first of them instead
// of staying readyToClaim with nothing verified
func TestReverifyStepsClaimGoneReopensSkippedSteps(t *testing.T) {
	for _, bridgeType := range allBridgeTypes {
		t.Run(bridgeType.String(), func(t *testing.T) {
			checkers := newReorgCheckers(t)
			base := trackingAt(bridgeType, types.StepClaimed, false)
			steps := append([]domain.BridgeStepPath(nil), base.AllSteps()...)
			skipping := false
			for i, step := range steps {
				if step.Step == readinessStep(bridgeType) {
					skipping = true
				}
				if step.Step == types.StepClaimed {
					break
				}
				if skipping {
					steps[i] = domain.BridgeStepPath{Step: step.Step, Status: types.StepStatusSkipped}
				}
			}
			tracking := domain.NewTrackingData(base.ID(), base.BridgeTx(), steps)
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, tracking.Info()).Return(false, nil).Once()

			// no readiness check is asked: the skipped steps are resolved again by the forward path
			updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
			requireRewoundTo(t, updated, readinessStep(bridgeType))
			require.Equal(t, types.TrackerClaimStatusPending, updated.ClaimStatus())
		})
	}
}

// TestReverifyStepsClaimGoneReopensStepsSkippedWhilePending pins the reorg path of a skip made
// while the current step was only pending (agglayer/aggkit#2020): ResolveSteps finds the bridge
// claimed while StepWaitingGERInjection is still pending and skips to StepClaimed; the claim is
// then reorged out, so the tracking goes back to the step it skipped from, which is resolved
// again by the forward path, whose next claim check (every tick) finds the claim re-included
func TestReverifyStepsClaimGoneReopensStepsSkippedWhilePending(t *testing.T) {
	for _, bridgeType := range []types.BridgeType{types.BridgeTypeL1ToL2, types.BridgeTypeL2ToL2} {
		t.Run(bridgeType.String(), func(t *testing.T) {
			checkers := newReorgCheckers(t)
			resolvers := map[types.BridgeStep]domain.StepResolver{
				types.StepWaitingGERInjection: domain.NewWaitingGERInjectionResolver(checkers.leaves),
				types.StepClaimed:             domain.NewClaimedResolver(checkers.claims),
			}
			resolve := func(tracking *domain.TrackingData, now time.Time) *domain.TrackingData {
				t.Helper()
				resolved, err := domain.ResolveSteps(
					t.Context(), reorgLogger, resolvers, checkers.claimed, time.Minute, tracking, now)
				require.NoError(t, err)
				return resolved
			}
			// the injection is not indexed by the destination's bridge service: the step is pending
			checkers.leaves.EXPECT().InjectedGERAtIndex(mock.Anything, mock.Anything, uint32(5)).Return(nil, nil)

			// pending for an hour (see trackingAt) and claimed on-chain, the record not indexed yet
			pending := trackingAt(bridgeType, types.StepWaitingGERInjection, false)
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, pending.Info()).Return(true, nil).Once()
			checkers.claims.EXPECT().ClaimFor(mock.Anything, pending.Info()).Return(nil, nil).Once()
			skipped := resolve(pending, reorgNow)
			require.Equal(t, types.StepClaimed, currentStepOf(t, skipped))
			require.Equal(t, types.StepStatusSkipped, stepOf(t, skipped, types.StepWaitingGERInjection).Status)
			require.Equal(t, types.StepStatusDone, stepOf(t, skipped, types.StepWaitingClaim).Status)

			// next tick: the claim was reorged out. No readiness check is asked: the skipped steps
			// are resolved again by the forward path
			nextTick := reorgNow.Add(10 * time.Second)
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, pending.Info()).Return(false, nil).Once()
			rewound := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), skipped, nextTick)
			requireRewoundTo(t, rewound, types.StepWaitingGERInjection)
			require.Equal(t, types.TrackerClaimStatusPending, rewound.ClaimStatus(),
				"claimed -> pending: the reorged-out claim is no longer reported")
			require.Equal(t, &nextTick, stepOf(t, rewound, types.StepWaitingGERInjection).StartDate,
				"reopened now: it was skipped, so when it first started is no longer known")

			// the forward path resolves the reopened step again (still pending) and asks the claim
			// again in the same tick: still not claimed, so it stays pending
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, pending.Info()).Return(false, nil).Once()
			require.Same(t, rewound, resolve(rewound, nextTick))

			// the next tick's check finds the claim re-included after the reorg
			checkers.claimed.EXPECT().IsClaimed(mock.Anything, pending.Info()).Return(true, nil).Once()
			checkers.claims.EXPECT().ClaimFor(mock.Anything, pending.Info()).Return(nil, nil).Once()
			again := resolve(rewound, nextTick.Add(10*time.Second))
			require.Equal(t, types.StepClaimed, currentStepOf(t, again))
			require.Equal(t, types.TrackerClaimStatusClaimed, again.ClaimStatus())
		})
	}
}

func TestReverifyStepsBeforeReadyToClaimChecksNothing(t *testing.T) {
	checkers := newReorgCheckers(t)
	tracking := trackingAt(types.BridgeTypeL2ToL2, types.StepWaitingL1InfoLeafAvailable, false)
	require.Same(t, tracking, domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow))
}

// TestFinalizeClaimUsesTheReportedValue pins the tick the claim is first found: the block_finalized
// the bridge service sent with it is used right away, without fetching the claim again
func TestFinalizeClaimUsesTheReportedValue(t *testing.T) {
	checkers := newReorgCheckers(t)
	tracking := claimedTracking(types.BridgeTypeL1ToL2)
	reported := true
	steps := append([]domain.BridgeStepPath(nil), tracking.AllSteps()...)
	steps[len(steps)-1].SetResult(&types.ClaimResult{
		ClaimTx: reorgClaimTx, BlockNumber: 3000, ReportedFinalized: &reported,
	})
	tracking = domain.NewTrackingData(tracking.ID(), tracking.BridgeTx(), steps)
	checkers.finality.EXPECT().IsFinal(mock.Anything, uint32(1), reorgClaimTx, uint64(3000), &reported).
		Return(true, nil).Once()

	updated := domain.FinalizeClaim(t.Context(), reorgLogger, checkers.ports(), tracking)
	require.Equal(t, types.TrackerClaimStatusClaimedFinalized, updated.ClaimStatus())
	require.True(t, updated.Info().BlockFinalized)
}

func TestStepsForTx(t *testing.T) {
	steps := []domain.BridgeStepPath{{Step: types.StepClaimed}}
	require.Nil(t, domain.StepsForTx(domain.TrackingBridgeTx{}, steps))
	require.Equal(t, steps, domain.StepsForTx(domain.TrackingBridgeTx{Info: &domain.BridgeInfo{}}, steps))
}

// TestReverifyStepsClaimGoneAfterBackfill pins the reorg path once the skipped steps have been
// backfilled (see domain.BackfillSkippedSteps): the tracking goes back to the first step still
// Skipped (a partial backfill), or to StepWaitingClaim when all were backfilled, where the Done
// GER injection and leaf are re-checked as usual
func TestReverifyStepsClaimGoneAfterBackfill(t *testing.T) {
	t.Run("partial backfill: back to the first step still skipped", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL1ToL2, types.StepClaimed, false)
		steps := append([]domain.BridgeStepPath(nil), tracking.AllSteps()...)
		for i, sp := range steps {
			if sp.Step == types.StepWaitingL1InfoLeafAvailable {
				steps[i] = domain.BridgeStepPath{Step: sp.Step, Status: types.StepStatusSkipped}
			}
		}
		tracking = domain.NewTrackingData(tracking.ID(), tracking.BridgeTx(), steps)
		require.Equal(t, types.TrackerClaimStatusClaimed, tracking.ClaimStatus())
		checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(false, nil).Once()

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		requireRewoundTo(t, updated, types.StepWaitingL1InfoLeafAvailable)
		require.Equal(t, types.StepStatusDone, stepOf(t, updated, types.StepWaitingGERInjection).Status,
			"the backfilled injection before it is kept")
		require.Equal(t, types.TrackerClaimStatusPending, updated.ClaimStatus())
	})

	t.Run("full backfill: back to WaitingClaim, readiness re-checked", func(t *testing.T) {
		checkers := newReorgCheckers(t)
		tracking := trackingAt(types.BridgeTypeL1ToL2, types.StepClaimed, false)
		checkers.claimed.EXPECT().IsClaimed(mock.Anything, mock.Anything).Return(false, nil).Once()
		checkers.expectReadinessPresent(types.BridgeTypeL1ToL2)

		updated := domain.ReverifySteps(t.Context(), reorgLogger, checkers.ports(), tracking, reorgNow)
		requireRewoundTo(t, updated, types.StepWaitingClaim)
		require.Equal(t, types.TrackerClaimStatusReadyToClaim, updated.ClaimStatus())
	})
}
