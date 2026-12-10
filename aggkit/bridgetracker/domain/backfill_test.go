package domain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// claimedWhileInjectionPending is the #2020 case after ResolveSteps' claim check: claimed
// on-chain while StepWaitingGERInjection was pending, the claim record not indexed yet
func claimedWhileInjectionPending(t *testing.T, now time.Time) *TrackingData {
	t.Helper()
	facts := fakeFacts{claimed: true}
	tracking, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
		time.Minute, pendingInjectionTracking(now), now)
	require.NoError(t, err)
	return tracking
}

func requireCurrentIsClaimed(t *testing.T, tracking *TrackingData) {
	t.Helper()
	steps := tracking.AllSteps()
	require.Equal(t, types.StepClaimed, steps[*tracking.StepIndex()].Step, "step_index stays at Claimed")
	require.Equal(t, types.StepStatusInProgress, steps[*tracking.StepIndex()].Status)
	require.Equal(t, types.TrackerClaimStatusClaimed, tracking.ClaimStatus())
}

func statusOf(tracking *TrackingData, step types.BridgeStep) types.StepStatus {
	steps := tracking.AllSteps()
	return steps[indexOfStep(steps, step)].Status
}

// TestBackfillSkippedStepsIssue2020 pins the #2020 case end to end in the domain: the claim is
// seen while the GER injection is pending, so WaitingClaim is Done, Claimed is the only step in
// progress and the injection and the leaf are Skipped; they are then backfilled, in order, when
// the bridge service indexes them, and step_index stays at Claimed throughout
func TestBackfillSkippedStepsIssue2020(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := claimedWhileInjectionPending(t, now)
	requireCurrentIsClaimed(t, tracking)
	require.Equal(t, types.StepStatusSkipped, statusOf(tracking, types.StepWaitingGERInjection))
	require.Equal(t, types.StepStatusSkipped, statusOf(tracking, types.StepWaitingL1InfoLeafAvailable))
	require.Equal(t, types.StepStatusDone, statusOf(tracking, types.StepWaitingClaim))

	// nothing indexed yet: unchanged, silently
	facts := fakeFacts{}
	require.Same(t, tracking, BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), tracking))
	require.Equal(t, []string{"injectedGERAtIndex"}, facts.queried)

	// the injection is indexed, the leaf is not yet
	ger := common.Hash{7}
	l2Block, l2Timestamp := uint64(77604690), uint64(1796373726)
	facts = fakeFacts{injectedGERAtIndex: &types.GERData{
		GER: &ger, L2BlockNumber: &l2Block, L2BlockTimestamp: &l2Timestamp,
	}}
	partial := BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), tracking)
	require.Equal(t, []string{"injectedGERAtIndex", "l1InfoTreeIndexForBridge"}, facts.queried)
	requireCurrentIsClaimed(t, partial)
	injection := partial.AllSteps()[indexOfStep(partial.AllSteps(), types.StepWaitingGERInjection)]
	require.Equal(t, types.StepStatusDone, injection.Status)
	require.Nil(t, injection.Error)
	require.NotNil(t, injection.ResultInjectedGer)
	require.Equal(t, ger, injection.ResultInjectedGer.L1InfoTreeLeaf.GER)
	require.Equal(t, time.Unix(int64(l2Timestamp), 0).UTC(), *injection.EndDate, "the injection block's time")
	require.Equal(t, now, *injection.StartDate, "chained from the GER update's end")
	require.Equal(t, types.StepStatusSkipped, statusOf(partial, types.StepWaitingL1InfoLeafAvailable))

	// the leaf too: everything before the claim is now verified
	leaf := uint32(126188)
	facts = fakeFacts{l1InfoTreeIndexForBridge: &leaf}
	full := BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), partial)
	require.Equal(t, []string{"l1InfoTreeIndexForBridge"}, facts.queried, "a backfilled step is not asked again")
	requireCurrentIsClaimed(t, full)
	leafStep := full.AllSteps()[indexOfStep(full.AllSteps(), types.StepWaitingL1InfoLeafAvailable)]
	require.Equal(t, types.StepStatusDone, leafStep.Status)
	require.Equal(t, leaf, leafStep.ResultL1InfoLeafAvailable.L1InfoTreeIndex)
	require.Nil(t, leafStep.EndDate, "no on-chain time of its own, and never the backfill's time")
	for _, sp := range full.AllSteps() {
		require.NotEqual(t, types.StepStatusSkipped, sp.Status, "%s", sp.Step)
	}

	// and nothing left to ask
	facts = fakeFacts{}
	require.Same(t, full, BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), full))
	require.Empty(t, facts.queried)
}

// TestBackfillSkippedStepsStopsAtFirstUnresolvable pins the order: a later skipped step is not
// asked while an earlier one cannot be resolved, even if its own fact is available
func TestBackfillSkippedStepsStopsAtFirstUnresolvable(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := claimedWhileInjectionPending(t, now)
	leaf := uint32(1)
	facts := fakeFacts{l1InfoTreeIndexForBridge: &leaf} // the injection is still not indexed

	require.Same(t, tracking, BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), tracking))
	require.Equal(t, []string{"injectedGERAtIndex"}, facts.queried)
}

// TestBackfillSkippedStepsErrorChangesNothing pins that a failed backfill is silent: no error on
// the step, no retry count, the tracking unchanged
func TestBackfillSkippedStepsErrorChangesNothing(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := claimedWhileInjectionPending(t, now)
	facts := fakeFacts{injectedGERAtIndexErr: errors.New("bridge service unavailable")}

	result := BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), tracking)
	require.Same(t, tracking, result)
	for _, sp := range result.AllSteps() {
		require.Nil(t, sp.Error, "%s", sp.Step)
	}
	require.Equal(t, types.TrackingStatusRunning, result.TrackingStatus())
	requireCurrentIsClaimed(t, result)
}

// TestBackfillSkippedStepsNotCertificateSteps pins that the certificate/settlement steps of a
// route leaving an L2 are never backfilled, and nothing after them either
func TestBackfillSkippedStepsNotCertificateSteps(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := skipToClaimed(newTracking(types.BridgeTypeL2ToL1, nil, now), 0, nil, now)
	require.Equal(t, types.StepStatusSkipped, statusOf(tracking, types.StepPendingInclusion))
	leaf := uint32(1)
	facts := fakeFacts{l1InfoTreeIndexForBridge: &leaf}

	require.Same(t, tracking, BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), tracking))
	require.Empty(t, facts.queried, "no agglayer or settlement call, and nothing after them")
	require.Equal(t, types.StepStatusSkipped, statusOf(tracking, types.StepWaitingL1InfoLeafAvailable))
}

// TestBackfillSkippedStepsNothingAfterFinal pins that a final tracking is never backfilled
func TestBackfillSkippedStepsNothingAfterFinal(t *testing.T) {
	now := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := claimedWhileInjectionPending(t, now)
	steps := append([]BridgeStepPath(nil), tracking.AllSteps()...)
	claimed := indexOfStep(steps, types.StepClaimed)
	steps[claimed].Status = types.StepStatusDone
	steps[claimed].BlockFinalized = true
	final := NewTrackingData(tracking.ID(), tracking.BridgeTx(), steps)
	require.True(t, final.IsFinal())

	facts := fakeFacts{injectedGERAtIndex: &types.GERData{}}
	require.Same(t, final, BackfillSkippedSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), final))
	require.Empty(t, facts.queried)
}
