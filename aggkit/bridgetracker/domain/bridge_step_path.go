package domain

import (
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
)

// BridgeStepPath is the domain-internal representation of one step of the expected path of a
// bridge — ResolveSteps/UpdateStep read and mutate it directly. See api.BridgeStepPath for the
// wire shape published to clients (StepString/StatusString and JSON tags/MarshalJSON belong
// there, not here)
type BridgeStepPath struct {
	Step   types.BridgeStep
	Status types.StepStatus

	StartDate        *time.Time
	EndDate          *time.Time
	ExpectedDuration *types.Duration

	// Result is the data the step has produced so far; its shape depends on Step:
	// *types.GERUpdateResult (StepWaitingGERUpdate), *types.InjectedGERResult
	// (StepWaitingGERInjection), *types.LERUpdateResult (StepWaitingLERUpdate),
	// *types.PendingInclusionResult (StepPendingInclusion), *types.CertificateData
	// (StepCertificatePending), *types.L1SettledGERResult or, while its own backwards search is
	// still in progress, *types.SettlementSearchProgress (StepWaitL1SettledGER),
	// *types.L1InfoLeafAvailableResult (StepWaitingL1InfoLeafAvailable) or *types.ClaimResult
	// (StepClaimed). nil until the step produces one, and for steps
	// that never do. Most steps only set this once Done, but StepCertificatePending (Status
	// still InProgress) may already carry the certificate's current, not yet settled, status —
	// see ErrCertificateNotSettled
	ResultGerUpdate           *types.GERUpdateResult
	ResultInjectedGer         *types.InjectedGERResult
	ResultLerUpdate           *types.LERUpdateResult
	ResultPendingInclusion    *types.PendingInclusionResult
	ResultCertificateData     *types.CertificateData
	ResultL1SettledGer        *types.L1SettledGERResult
	ResultSettlementSearch    *types.SettlementSearchProgress
	ResultL1InfoLeafAvailable *types.L1InfoLeafAvailableResult
	ResultClaim               *types.ClaimResult
	// Error carries the error details when Status is types.StepStatusError, or
	// types.StepStatusSkipped for the step whose real error triggered the claimed-bridge fallback
	// (see skipToClaimed) — its own ErrorType/description are kept as-is, not relabeled. nil for
	// every other step skipped alongside it, never itself attempted, and for a step skipped while
	// it was only pending, which never failed (see ResolveSteps). Also set, with ErrorType
	// types.StepErrorWarning, on a step that otherwise completed normally (Status stays
	// types.StepStatusDone) whose resolver could not fully resolve some optional deterministic
	// data of its own (see StepResolver.Warning, e.g. WaitingGERInjectionResolver) — informational
	// only, not a reason this step failed. nil for every other status
	Error *types.ErrorStep
	// BlockFinalized is whether the fact this Done step stands on can no longer be removed by a
	// reorg (agglayer/aggkit#1970). Domain-internal: persisted with the step, never served (the
	// API exposes it only through claim_status). On StepClaimed it is the closing rule of the
	// whole tracking: the claim's block is final, so ClaimStatus is claimed_finalized and the
	// tracking is never re-evaluated again (see TrackingData.IsFinal). On
	// StepWaitingGERInjection / StepWaitingL1InfoLeafAvailable it only saves re-checking that step
	// (see ReverifySteps). Reset to false whenever the step is reopened
	BlockFinalized bool
}

// SetResult replaces whichever typed Result field currently holds a value with result: at most
// one of them is ever non-nil at a time, mirroring the single Result field this type used to
// have. nil clears all of them (a step whose resolver produced no result this call)
func (b *BridgeStepPath) SetResult(result any) {
	b.ResultGerUpdate = nil
	b.ResultInjectedGer = nil
	b.ResultLerUpdate = nil
	b.ResultPendingInclusion = nil
	b.ResultCertificateData = nil
	b.ResultL1SettledGer = nil
	b.ResultSettlementSearch = nil
	b.ResultL1InfoLeafAvailable = nil
	b.ResultClaim = nil

	switch r := result.(type) {
	case nil:
	case *types.GERUpdateResult:
		b.ResultGerUpdate = r
	case *types.InjectedGERResult:
		b.ResultInjectedGer = r
	case *types.LERUpdateResult:
		b.ResultLerUpdate = r
	case *types.PendingInclusionResult:
		b.ResultPendingInclusion = r
	case *types.CertificateData:
		b.ResultCertificateData = r
	case *types.L1SettledGERResult:
		b.ResultL1SettledGer = r
	case *types.SettlementSearchProgress:
		b.ResultSettlementSearch = r
	case *types.L1InfoLeafAvailableResult:
		b.ResultL1InfoLeafAvailable = r
	case *types.ClaimResult:
		b.ResultClaim = r
	default:
		panic("unexpected result type")
	}
}

// Result returns whichever typed Result field currently holds a value, or nil if none does
func (b *BridgeStepPath) Result() any {
	switch {
	case b.ResultGerUpdate != nil:
		return b.ResultGerUpdate
	case b.ResultInjectedGer != nil:
		return b.ResultInjectedGer
	case b.ResultLerUpdate != nil:
		return b.ResultLerUpdate
	case b.ResultPendingInclusion != nil:
		return b.ResultPendingInclusion
	case b.ResultCertificateData != nil:
		return b.ResultCertificateData
	case b.ResultL1SettledGer != nil:
		return b.ResultL1SettledGer
	case b.ResultSettlementSearch != nil:
		return b.ResultSettlementSearch
	case b.ResultL1InfoLeafAvailable != nil:
		return b.ResultL1InfoLeafAvailable
	case b.ResultClaim != nil:
		return b.ResultClaim
	default:
		return nil
	}
}

// MergeSteps returns prev overwritten index by index with next, keeping any step of prev beyond
// len(next): the same result as one SupervisedStore.UpdateTrackingStep call per step of next,
// for store implementations of SupervisedStore.UpdateTracking. prev itself is never modified
func MergeSteps(prev, next []BridgeStepPath) []BridgeStepPath {
	if len(next) == 0 {
		return prev
	}
	merged := make([]BridgeStepPath, max(len(prev), len(next)))
	copy(merged, prev)
	copy(merged, next)
	return merged
}
