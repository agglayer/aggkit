package domain

import (
	"context"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
)

// isBackfillable reports whether a step skipped by the claimed-bridge fallback (see
// skipToClaimed) is filled in afterwards by BackfillSkippedSteps: only the cheap destination-side
// readiness steps, each one bridge-service request. The certificate/settlement steps of the
// routes leaving an L2 (agglayer calls, L1 settlement search) are not: they stay Skipped
func isBackfillable(step types.BridgeStep) bool {
	return step == types.StepWaitingGERInjection || step == types.StepWaitingL1InfoLeafAvailable
}

// BackfillSkippedSteps fills in, with their real facts, the steps the claimed-bridge fallback
// skipped (see skipToClaimed) once the tracker's own sources catch up: a bridge seen claimed
// on-chain before the destination's bridge service indexed its GER injection gets that injection,
// and the L1 info leaf, recorded when the bridge service reports them.
//
// The Skipped steps are tried in path order, each through its own resolver and only if the step
// before it is Done (a resolver builds on the previous step's result, e.g. the GER injection on the
// leaf index of the GER update); it stops at the first one that cannot be resolved this time
// (pending, an error, or not a backfillable step, see isBackfillable). A resolved step goes from
// Skipped straight to Done with its result, its error cleared (or the resolver's warning) and the
// dates its resolver gives (StartDate: its own, else the EndDate of the step before; EndDate: its
// own deterministic value, nil when it has none — not now, which would date it after the claim).
// A Skipped step never becomes InProgress: StepClaimed stays the current step, so step_index and
// claim_status do not move.
//
// Failures are silent: no step error, no retry count, nothing on the tracking; the step stays
// Skipped and is tried again on the next call. A final tracking (TrackingData.IsFinal) is never
// looked at: whatever is still Skipped then stays Skipped. tracking is returned unchanged when
// nothing was filled in
func BackfillSkippedSteps(
	ctx context.Context, logger aggkitcommon.Logger, resolvers map[types.BridgeStep]StepResolver,
	tracking *TrackingData,
) *TrackingData {
	steps := tracking.AllSteps()
	if !tracking.BridgeTx().IsDone() || steps == nil || tracking.IsFinal() {
		return tracking
	}
	claimedIdx := indexOfStep(steps, types.StepClaimed)
	if claimedIdx < 0 {
		return tracking
	}

	id := tracking.ID()
	working := append([]BridgeStepPath(nil), steps...)
	changed := false
	for i := 1; i < claimedIdx; i++ {
		step := working[i]
		if step.Status != types.StepStatusSkipped {
			continue
		}
		if !isBackfillable(step.Step) || working[i-1].Status != types.StepStatusDone {
			break
		}
		resolver, ok := resolvers[step.Step]
		if !ok {
			break
		}
		// the resolver reads the steps backfilled so far (the previous step's result)
		result, err := resolver.Resolve(logger, ctx, NewTrackingData(id, tracking.BridgeTx(), working), i)
		if err != nil {
			logger.Debugf("%s: backfilling skipped %s: %v (kept skipped, retried next tick)", id, step.Step, err)
			break
		}
		working[i] = backfilledStep(tracking.Info(), step, working[i-1], result, resolver)
		changed = true
		logger.Debugf("%s: backfilled skipped %s", id, step.Step)
	}
	if !changed {
		return tracking
	}
	return NewTrackingData(id, tracking.BridgeTx(), working)
}

// backfilledStep returns step, Skipped, as Done with result (see BackfillSkippedSteps for dates)
func backfilledStep(
	info *BridgeInfo, step, previous BridgeStepPath, result any, resolver StepResolver,
) BridgeStepPath {
	step.SetResult(result)
	step.Status = types.StepStatusDone
	step.Error = nil
	step.BlockFinalized = false
	step.StartDate = nil
	if previous.EndDate != nil {
		startDate := *previous.EndDate
		step.StartDate = &startDate
	}
	if sd := resolver.StartDate(info, result); sd != nil {
		step.StartDate = sd
	}
	step.EndDate = resolver.EndDate(result)
	if w := resolver.Warning(result); w != nil {
		step.Error = &types.ErrorStep{ErrorType: types.StepErrorWarning, Description: []string{*w}}
	}
	return step
}
