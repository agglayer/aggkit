package domain

import (
	"fmt"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/ethereum/go-ethereum/common"
)

// LogSelector optionally narrows a TrackingID down to one BridgeEvent of its tx: the index of
// that event's log (BridgeInfo.LogIndex, the log's position within its block — the same value
// bridgesync keeps as BlockPos). The zero value selects nothing ("tx-only"): the tx must then
// emit exactly one canonical BridgeEvent (see ErrAmbiguousBridgeTx). Comparable, since
// TrackingID is a map key
type LogSelector struct {
	// Set reports whether Index selects a log at all
	Set bool
	// Index is the selected log's index; meaningless unless Set
	Index uint32
}

// LogIndex returns the LogSelector picking the BridgeEvent log at index
func LogIndex(index uint32) LogSelector {
	return LogSelector{Set: true, Index: index}
}

// TrackingID identifies a supervised bridge: the network the creating tx was sent to, its
// hash and, optionally, which of the tx's BridgeEvents (Log). A tx can create several bridges
// (e.g. a router or multicall performing two bridge calls), each one tracked independently
// under its own Log; the zero Log is the tx-only identity, only resolvable when the tx emits a
// single BridgeEvent
type TrackingID struct {
	NetworkID uint32
	TxHash    common.Hash
	Log       LogSelector
}

// String implements fmt.Stringer, for use in logs/traces
func (id TrackingID) String() string {
	if id.Log.Set {
		return fmt.Sprintf("network=%d/tx=%s/log=%d", id.NetworkID, id.TxHash, id.Log.Index)
	}
	return fmt.Sprintf("network=%d/tx=%s", id.NetworkID, id.TxHash)
}

// TrackingData is the snapshot of a supervised bridge at a given moment
type TrackingData struct {
	id               TrackingID
	trackingBridgeTx TrackingBridgeTx
	allSteps         []BridgeStepPath
}

// NewTrackingData builds the snapshot of a supervised bridge from its identity, tracked tx
// facts and its expected path (nil while the tracker has not resolved the bridge yet).
// TrackingStatus is not stored: it is fully derived from those two (see TrackingStatus)
func NewTrackingData(
	id TrackingID, bridgeTx TrackingBridgeTx, allSteps []BridgeStepPath,
) *TrackingData {
	return &TrackingData{id: id, trackingBridgeTx: bridgeTx, allSteps: allSteps}
}

// Error returns whatever error currently explains the bridge's state, if any: the current
// step's error once AllSteps is resolved (nil if that step is not in error), or the tx-level
// Error while it is not — set for a terminal give-up (handleUnresolved / handlePermanentFailure) as
// well as a transient FindBridge failure still being retried (persistResolveError); nil if
// nothing has failed
func (t *TrackingData) Error() *types.ErrorStep {
	if t == nil {
		return &types.ErrorStep{
			ErrorType:   types.StepErrorPermanent,
			RetryCount:  0,
			Description: []string{"tracking data is nil"},
		}
	}
	stepIndex := t.StepIndex()
	if stepIndex != nil {
		if *stepIndex < 0 || *stepIndex >= len(t.allSteps) {
			return &types.ErrorStep{
				ErrorType: types.StepErrorPermanent,
				Description: []string{fmt.Sprintf(
					"step index %d out of range: allSteps has %d entries", *stepIndex, len(t.allSteps),
				)},
			}
		}
		return t.allSteps[*stepIndex].Error
	}
	return t.trackingBridgeTx.Error
}

// TrackingBridgeTx is intended for debugging purposes only.
func (t *TrackingData) TrackingBridgeTx() TrackingBridgeTx {
	if t == nil {
		return TrackingBridgeTx{}
	}
	return t.trackingBridgeTx
}

func (t *TrackingData) AllSteps() []BridgeStepPath {
	if t == nil {
		return nil
	}
	return t.allSteps
}

// StepIndex returns the index into AllSteps of the step that explains TrackingStatus: the
// first step in a terminal error (permanent, or transient turned exhausted) if any step failed
// that way, the step currently in progress — a step whose error is still transient counts as
// in progress here too, mirroring TrackingBridgeTx.IsInTerminalError (see
// isTerminalStepError) — if the bridge is still running, else the first step still pending (a
// snapshot with nothing in progress but steps left to do is not finished: e.g. a store read
// mid-way through a multi-step transition), or the last step (Claimed, always the tail of every
// path) once every step is done or skipped. nil while AllSteps is nil
func (t *TrackingData) StepIndex() *int {
	if t == nil || t.allSteps == nil {
		return nil
	}
	for i, step := range t.allSteps {
		if isTerminalStepError(step) {
			return &i
		}
	}
	for i, step := range t.allSteps {
		if step.Status == types.StepStatusInProgress || isTransientStepError(step) {
			return &i
		}
	}
	for i, step := range t.allSteps {
		if step.Status == types.StepStatusPending {
			return &i
		}
	}
	lastIdx := len(t.allSteps) - 1
	return &lastIdx
}

// isTransientStepError reports whether step is StepStatusError with a still-retryable cause
// (types.StepErrorTransient) — the step-level counterpart of a transient tx-level Error, which
// TrackingStatus/ClaimStatus already treat as not-yet-failed (see
// TrackingBridgeTx.IsInTerminalError). A step in error whose Error is nil is not transient: with
// no ErrorType to read, it cannot be told apart from a permanent one, so it stays an error
func isTransientStepError(step BridgeStepPath) bool {
	return step.Status == types.StepStatusError &&
		step.Error != nil && step.Error.ErrorType == types.StepErrorTransient
}

// isTerminalStepError reports whether step is in error for a reason retrying will not fix:
// permanent, or transient retries exhausted. The mirror image of isTransientStepError
func isTerminalStepError(step BridgeStepPath) bool {
	return step.Status == types.StepStatusError && !isTransientStepError(step)
}

// TrackingStatus derives the bridge's lifecycle status from the snapshot, nothing is stored:
// once AllSteps is resolved it reflects the step that explains it (see StepIndex); until
// then, the tx-level facts say it all — a terminal Error (the tracker gave up resolving the
// tx: exhausted or permanent) reads as Error, a resolved tx (IsDone) as Running, and
// anything else (including a transient failure still being retried) as Registered. A step in
// StepStatusError follows the same rule as the tx-level one: only a terminal cause
// (permanent, or exhausted) reads as Error, a still-retryable transient one reads as Running,
// same as an in-progress step (see isTransientStepError). Every step done (Claimed reached)
// only reads as Finished once the claim is final (see IsFinal): until then a reorg can still
// move the bridge back, so it reads as Running and stays supervised (agglayer/aggkit#1970)
func (t *TrackingData) TrackingStatus() types.TrackingStatus {
	if t == nil {
		return types.TrackingStatusError
	}
	stepIndex := t.StepIndex()
	if stepIndex != nil {
		status := convertStepStatusToTrackingStatus(t.allSteps[*stepIndex])
		if status == types.TrackingStatusFinished && !t.IsFinal() {
			return types.TrackingStatusRunning
		}
		return status
	}
	if t.trackingBridgeTx.IsInTerminalError() {
		return types.TrackingStatusError
	}
	if t.trackingBridgeTx.IsDone() {
		return types.TrackingStatusRunning
	}
	return types.TrackingStatusRegistered
}

// ClaimStatus derives a simplified claim-readiness summary from the snapshot, for clients
// that only care about "is this claimable" without walking AllSteps themselves:
// TrackingStatusError takes priority (types.TrackerClaimStatusError, whether the tracker gave
// up resolving the bridge at all or one of its steps reached an error); otherwise the current
// step decides — for StepClaimed, types.TrackerClaimStatusClaimedFinalized once that step is done
// and the claim's block is final (see IsFinal), and types.TrackerClaimStatusClaimed otherwise,
// types.TrackerClaimStatusReadyToClaim for StepWaitingClaim, and types.TrackerClaimStatusPending
// for every other step, including before the bridge resolves (StepIndex nil).
//
// StepClaimed only becomes the current step once isClaimed() on the destination bridge contract
// reported the bridge claimed (StepWaitingClaim done, or the steps before it skipped), so the
// claim is reported as soon as it is seen on-chain, while StepClaimed itself is still in progress
// because the destination's bridge service has not listed the claim record yet — the same moment
// the activity endpoint reports it claimed (agglayer/aggkit#2020). Like there, "claimed" is not
// final: a claim removed by a reorg reopens the earlier steps (see ReverifySteps)
func (t *TrackingData) ClaimStatus() types.TrackerClaimStatus {
	if t.TrackingStatus() == types.TrackingStatusError {
		return types.TrackerClaimStatusError
	}
	if idx := t.StepIndex(); idx != nil {
		step := t.allSteps[*idx]
		switch step.Step {
		case types.StepClaimed:
			if step.Status == types.StepStatusDone && step.BlockFinalized {
				return types.TrackerClaimStatusClaimedFinalized
			}
			return types.TrackerClaimStatusClaimed
		case types.StepWaitingClaim:
			return types.TrackerClaimStatusReadyToClaim
		}
	}
	return types.TrackerClaimStatusPending
}

func (t *TrackingData) ID() TrackingID {
	if t == nil {
		// TODO:think about this? must be a fatal?
		return TrackingID{}
	}
	return t.id
}

// Info returns the bridge facts resolved once by BridgeEventSource.FindBridge, nil until then
func (t *TrackingData) Info() *BridgeInfo {
	if t == nil {
		return nil
	}
	return t.trackingBridgeTx.Info
}

// BridgeTx returns the tx-level facts of the snapshot (everything but AllSteps), for store
// implementations that need to update one part of a snapshot while preserving the rest
func (t *TrackingData) BridgeTx() TrackingBridgeTx {
	if t == nil {
		return TrackingBridgeTx{}
	}
	return t.trackingBridgeTx
}

// Failed reports whether the tracker gave up trying to resolve the bridge at all: the tx
// does not exist on the network, or is not a bridge transaction. Distinct from a step-level
// error on an otherwise-resolved bridge (TrackingStatus is also Error there, but Info stays
// populated and the engine keeps polling it)
func (t *TrackingData) Failed() bool {
	return t.TrackingStatus() == types.TrackingStatusError && t.Info() == nil
}

// IsTerminal reports whether the snapshot will never change again: the bridge finished (its
// claim is final, see IsFinal), or the tracker gave up resolving it. It is exactly the
// predicate a SupervisedStore's active-list query (GetTrackerActives) excludes by — an entry out
// of the active list is never updated again, so a store is free to forget it once its own
// retention window elapses. A claimed bridge whose claim is not final yet is not terminal: it
// stays in the active list, re-evaluated on every tick in case a reorg moves it back
func (t *TrackingData) IsTerminal() bool {
	return t.Failed() || t.TrackingStatus() == types.TrackingStatusFinished
}

// IsFinal reports whether the tracking is closed for good: its StepClaimed is done and backed
// by a claim whose block is final (BridgeStepPath.BlockFinalized). It is the closing rule of
// agglayer/aggkit#1970 — a final claim implies every fact before it (the claim runs on the same
// chain as the GER injection, at or after its block), so nothing of a final tracking is ever
// re-evaluated again. Until then completed steps can be re-checked and the tracking can move
// backwards (see ReverifySteps)
func (t *TrackingData) IsFinal() bool {
	if t == nil {
		return false
	}
	idx := indexOfStep(t.allSteps, types.StepClaimed)
	return idx >= 0 && t.allSteps[idx].Status == types.StepStatusDone && t.allSteps[idx].BlockFinalized
}

// ClaimDone reports whether StepClaimed is done, final or not
func (t *TrackingData) ClaimDone() bool {
	if t == nil {
		return false
	}
	idx := indexOfStep(t.allSteps, types.StepClaimed)
	return idx >= 0 && t.allSteps[idx].Status == types.StepStatusDone
}

// TerminallyFailed reports whether the tracker gave up resolving the bridge's tx at all: a
// tx-level terminal Error recorded while Info was still nil. Deliberately not Failed(): Failed
// derives from TrackingStatus, which prioritizes AllSteps once it is non-nil — so a step-level
// error persisted in the same batch that also carries the bridge's first-ever Info (still nil
// in a store until its tx-level write lands) would read as Failed() too, which would wrongly
// block that same batch's remaining step writes if used for that check instead. Checking the tx
// fields directly is immune to that write-order dependency
func (t *TrackingData) TerminallyFailed() bool {
	tx := t.BridgeTx()
	return tx.Info == nil && tx.IsInTerminalError()
}

// convertStepStatusToTrackingStatus derives TrackingStatus from a single step — the one
// StepIndex already picked out as current. A transient step error reads as Running, same as
// an in-progress step (see isTransientStepError); only a terminal one (permanent, or
// exhausted) reads as Error. Skipped reads as Finished, same as Done: StepIndex/currentStepIndex
// only ever leave a Skipped step selected as current when it is the last one in AllSteps (see
// skipToClaimed, which never skips StepClaimed itself), so reaching it here means the whole path
// is as settled as it will ever get
func convertStepStatusToTrackingStatus(step BridgeStepPath) types.TrackingStatus {
	switch step.Status {
	case types.StepStatusPending:
		return types.TrackingStatusRunning
	case types.StepStatusInProgress:
		return types.TrackingStatusRunning
	case types.StepStatusDone, types.StepStatusSkipped:
		return types.TrackingStatusFinished
	case types.StepStatusError:
		if isTransientStepError(step) {
			return types.TrackingStatusRunning
		}
		return types.TrackingStatusError
	default:
		return types.TrackingStatusError
	}
}
