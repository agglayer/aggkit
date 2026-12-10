package domain

import (
	"context"
	"fmt"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
)

// WaitingGERInjectionSource is the driven port to the Global Exit Root injection state on a
// bridge's destination network
type WaitingGERInjectionSource interface {
	// InjectedGER returns the GER injected on the destination network that covers bridge, or
	// nil if no covering GER has been injected yet. Only queried when the destination is an L2
	InjectedGER(ctx context.Context, bridge *BridgeInfo) (*types.GERData, error)

	// InjectedGERAtIndex returns the GER injected at leafIndex on bridge's destination
	// network, or nil if not injected yet. Only queried right after StepWaitL1SettledGER,
	// when the destination is an L2
	InjectedGERAtIndex(ctx context.Context, bridge *BridgeInfo, leafIndex uint32) (*types.GERData, error)
}

// WaitingGERInjectionResolver resolves StepWaitingGERInjection: whether the Global Exit Root
// covering the bridge has been injected on its destination network. Only ever the current step
// when the destination is an L2, since ExpectedPath omits it for L2->L1 paths. Which GER to
// check depends on the step right before it: StepWaitingGERUpdate for an L1-originated bridge
// (the GER the deposit itself produced on L1), or StepWaitL1SettledGER for an L2-originated one
// (the GER produced by the certificate's settlement, see types.L1SettledGERResult)
type WaitingGERInjectionResolver struct {
	port WaitingGERInjectionSource
}

// NewWaitingGERInjectionResolver returns a WaitingGERInjectionResolver reading injected GERs
// through port
func NewWaitingGERInjectionResolver(port WaitingGERInjectionSource) *WaitingGERInjectionResolver {
	return &WaitingGERInjectionResolver{port: port}
}

// Resolve implements StepResolver
func (r *WaitingGERInjectionResolver) Resolve(
	logger aggkitcommon.Logger, ctx context.Context, tracking *TrackingData, idx int,
) (any, error) {
	leafIndex, err := r.getLeafIndexFromPreviousStep(tracking, idx)
	if err != nil {
		return nil, fmt.Errorf("previous step: %w", err)
	}
	logger.Infof("WaitingGERInjectionResolver: checking injected GER at leaf index %d", leafIndex)
	injected, err := r.port.InjectedGERAtIndex(ctx, tracking.Info(), leafIndex)

	if err != nil {
		return nil, fmt.Errorf("injected GER: %w", err)
	}
	if injected == nil {
		return nil, ErrStepPending
	}

	return newInjectedGERResult(injected), nil
}

// newInjectedGERResult is the StepWaitingGERInjection result for injected, the GER injection
// found on the destination network. Shared by the resolver and by ReverifySteps, which refreshes
// the stored result when the injection moved (see replaceInjection)
func newInjectedGERResult(injected *types.GERData) *types.InjectedGERResult {
	result := &types.InjectedGERResult{}
	if injected.GER != nil {
		result.L1InfoTreeLeaf.GER = *injected.GER
	}
	if injected.BlockNumber != nil {
		result.L1InfoTreeLeaf.BlockNumber = *injected.BlockNumber
	}
	if injected.BlockTimestamp != nil {
		result.L1InfoTreeLeaf.BlockTimestamp = *injected.BlockTimestamp
	}
	// L2InjectedGER stays nil (see InjectedGERResult's doc comment) when the destination's
	// bridge-service instance does not report the actual L2 injection block yet
	if injected.L2BlockNumber != nil {
		result.L2InjectedGER = &types.InjectedL2GERBlock{BlockNumber: *injected.L2BlockNumber}
		result.L2InjectedGER.BlockTimestamp = injected.L2BlockTimestamp
	}
	result.L2InjectionWarning = injected.L2InjectionUnresolvedReason
	return result
}

func (r *WaitingGERInjectionResolver) getLeafIndexFromPreviousStep(
	tracking *TrackingData, idx int,
) (uint32, error) {
	return injectionLeafIndex(tracking.AllSteps(), idx)
}

// injectionLeafIndex returns the L1 info tree leaf index the StepWaitingGERInjection at idx waits
// for on the destination network, read off the step right before it. Shared by the resolver and
// by ReverifySteps, which re-checks that same leaf is still injected
func injectionLeafIndex(steps []BridgeStepPath, idx int) (uint32, error) {
	if idx < 1 || idx >= len(steps) {
		return 0, fmt.Errorf("no step before StepWaitingGERInjection at index %d", idx)
	}
	switch steps[idx-1].Step {
	case types.StepWaitL1SettledGER:
		settlement := steps[idx-1].ResultL1SettledGer
		if settlement == nil || settlement.L1InfoTreeIndex == nil {
			// StepWaitL1SettledGER never completes without a resolved leaf index (straight from
			// UpdateL1InfoTreeV2, or resolved by that step itself otherwise — see
			// WaitL1SettledGERResolver), so this only guards against an inconsistent read
			return 0, ErrStepPending
		}
		return *settlement.L1InfoTreeIndex, nil
	case types.StepWaitingGERUpdate:
		update := steps[idx-1].ResultGerUpdate
		if update == nil {
			// StepWaitingGERUpdate never completes without a resolved GER (straight from
			// UpdateL1InfoTree/UpdateL1InfoTreeV2, or resolved by that step itself otherwise — see
			// WaitingGERUpdateResolver), so this only guards against an inconsistent read
			return 0, ErrStepPending
		}
		return update.L1InfoTreeIndex, nil
	default:
		return 0, fmt.Errorf("unexpected previous step %v for StepWaitingGERInjection", steps[idx-1].Step)
	}
}

// StartDate has no deterministic value of its own: this step's beginning is always "the
// previous step just finished" (chained by UpdateStep)
func (r *WaitingGERInjectionResolver) StartDate(_ *BridgeInfo, _ any) *time.Time {
	return nil
}

// EndDate returns the L2 injection's own block timestamp, only known once the destination's
// bridge-service instance reports it (InjectedGERResult.L2InjectedGER) — deliberately not
// L1InfoTreeLeaf's own BlockTimestamp, the L1 event that produced the GER, not the L2 injection
// itself (that exact conflation was #1818, see InjectedGERResult's own doc)
func (r *WaitingGERInjectionResolver) EndDate(result any) *time.Time {
	injected, ok := result.(*types.InjectedGERResult)
	if !ok || injected.L2InjectedGER == nil {
		return nil
	}
	return blockTimePtr(injected.L2InjectedGER.BlockTimestamp)
}

// Warning surfaces InjectedGERResult.L2InjectionWarning — the root cause, from
// sources.GERSource.InjectedGERAtIndex, of why L2InjectedGER is nil (or, once known, why its own
// BlockTimestamp still is): no L2GlobalExitRootAddress configured for the destination network to
// even attempt the fallback scan, that scan's own UpdateHashChainValue search exhausting its
// lookback window, a genuine RPC/contract-binding failure while attempting it, or the
// destination bridge-service reporting the block but not (yet) its own timestamp
func (r *WaitingGERInjectionResolver) Warning(result any) *string {
	injected, ok := result.(*types.InjectedGERResult)
	if !ok || injected.L2InjectionWarning == "" {
		return nil
	}
	return &injected.L2InjectionWarning
}
