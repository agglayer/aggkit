package domain

import (
	"context"
	"fmt"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
)

// PendingInclusionResolver resolves StepPendingInclusion: whether the bridge has been included
// in any certificate yet. Only ever the current step of an L2-originated path, since
// ExpectedPath omits it otherwise. Met the moment a certificate exists, regardless of its
// status, with a *types.PendingInclusionResult as Result — see CertificatePendingResolver for
// what happens from there
type PendingInclusionResolver struct {
	port CertificateSource
}

// NewPendingInclusionResolver returns a PendingInclusionResolver reading certificates through port
func NewPendingInclusionResolver(port CertificateSource) *PendingInclusionResolver {
	return &PendingInclusionResolver{port: port}
}

// Resolve implements StepResolver
func (r *PendingInclusionResolver) Resolve(
	logger aggkitcommon.Logger, ctx context.Context, tracking *TrackingData, _ int,
) (any, error) {
	cert, err := r.port.CertificateFor(ctx, tracking.Info())
	if err != nil {
		return nil, fmt.Errorf("certificate: %w", err)
	}
	if cert == nil {
		return nil, ErrStepPending
	}

	return &types.PendingInclusionResult{
		CertificateID: cert.CertificateID,
		NewLER:        cert.NewLocalExitRoot,
		PreviousLER:   cert.PreviousLocalExitRoot,
	}, nil // met: the certificate that includes the bridge, move on
}

// StartDate has no deterministic value of its own: this step's beginning is always "the
// previous step just finished" (chained by UpdateStep)
func (r *PendingInclusionResolver) StartDate(_ *BridgeInfo, _ any) *time.Time {
	return nil
}

// EndDate has no deterministic value: inclusion in a certificate is an Agglayer-side fact with
// no block/timestamp of its own until the certificate settles (the next step)
func (r *PendingInclusionResolver) EndDate(_ any) *time.Time {
	return nil
}

// Warning has nothing to report: EndDate's own lack of a deterministic value is structural (see
// its own doc), not a partial-failure mode worth explaining
func (r *PendingInclusionResolver) Warning(_ any) *string {
	return nil
}
