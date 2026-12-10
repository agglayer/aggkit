package domain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
)

// ErrBridgeTxNotFound is returned by BridgeEventSource.FindBridge when the transaction does
// not exist on the network yet. ResolveBridgeTx keeps retrying for up to unresolvedTimeout (the
// tx may simply not be mined yet) before marking the bridge as terminally failed
var ErrBridgeTxNotFound = errors.New("bridge tx not found")

// ErrBridgeTxNotABridge is returned by BridgeEventSource.FindBridge when the transaction
// exists but is definitely not a bridge transaction (reverted, or mined without emitting a
// BridgeEvent log): unlike ErrBridgeTxNotFound, retrying cannot change this, so it is wrapped
// as Permanent — ResolveBridgeTx marks the bridge as terminally failed immediately, no retries
var ErrBridgeTxNotABridge = Permanent(errors.New("tx is not a bridge transaction"))

// ErrSourceUnavailable is returned by BridgeEventSource.FindBridge when the bridge's origin
// network has no source configured to resolve it (e.g. no JSON-RPC client for a
// statically-configured network): like ErrBridgeTxNotABridge, this is a permanent condition
// that retrying cannot change, so it is wrapped as Permanent too
var ErrSourceUnavailable = Permanent(errors.New("bridge source unavailable"))

// ErrAmbiguousBridgeTx is returned by BridgeEventSource.FindBridge for a tx-only TrackingID
// (no LogSelector) whose tx emitted more than one canonical BridgeEvent: tracking any one of
// them under the tx alone would attribute it to the others too, so the caller must pick one by
// its log index instead. The receipt is final by then, so this is
// permanent like ErrBridgeTxNotABridge; the wrapping error lists the candidate log indexes
var ErrAmbiguousBridgeTx = Permanent(errors.New("tx emitted several BridgeEvents, select one by log_index"))

// ErrBridgeLogNotFound is returned by BridgeEventSource.FindBridge when the TrackingID selects
// a log index at which the tx emitted no canonical BridgeEvent. Permanent, same reasoning as
// ErrAmbiguousBridgeTx; the wrapping error lists the log indexes that do hold one
var ErrBridgeLogNotFound = Permanent(errors.New("tx emitted no BridgeEvent at the selected log_index"))

// ErrInvalidUpstreamData is returned by BridgeEventSource.FindBridge when the origin network's
// JSON-RPC answers with data that contradicts itself (e.g. a BridgeEvent log mined in another
// block than its receipt, or a block header that is not the receipt's block). Unlike
// ErrBridgeTxNotABridge it is deliberately not Permanent: a defective or briefly out-of-sync
// endpoint (or a reorg between two of the calls) may answer coherently on a later attempt, so
// ResolveBridgeTx retries it like any other transient failure, bounded by the unresolved timeout
var ErrInvalidUpstreamData = errors.New("inconsistent upstream data")

// BridgeEventSource is the driven port resolving the BridgeEvent behind a supervised tx on its
// origin network (RPC receipt or bridge service, resolved per network via the finder)
type BridgeEventSource interface {
	// FindBridge returns the facts of the bridge created by the tx — the BridgeEvent at
	// id.Log if set, else the tx's only one —, ErrBridgeTxNotFound if the tx does not exist
	// yet, ErrBridgeTxNotABridge if it exists but is definitely not a bridge transaction,
	// ErrAmbiguousBridgeTx if id.Log is not set and the tx emitted several BridgeEvents,
	// ErrBridgeLogNotFound if id.Log is set but selects none of them, or ErrSourceUnavailable
	// if the origin network has no source configured to resolve it. Other errors are transient,
	// including ErrInvalidUpstreamData (the upstream's receipt, log and block header do not
	// describe one same block): no BridgeInfo is returned for it
	FindBridge(ctx context.Context, id TrackingID) (*BridgeInfo, error)
}

// ResolveBridgeTx resolves a supervised bridge's tx-level facts through source.FindBridge,
// deciding the resulting TrackingData — everything but its persistence, left to the caller (see
// Engine.resolveBridgeTx, which logs and persists the returned snapshot).
//
//   - Already resolved (IsDone): returned unchanged, no call to FindBridge at all — retrying an
//     already-successful resolution is a no-op.
//   - Success: Info/Error are updated and, the first time the bridge resolves, AllSteps is
//     seeded with the full pending path for its BridgeType (PendingPath, given resolvers so the
//     first step's own StartDate can prefer a deterministic value over now — see its own doc) —
//     clients see the whole route the bridge will walk from the moment it resolves.
//   - Permanent failure (see Permanent/IsPermanent): the tx-level Error becomes Permanent, with
//     no retries.
//   - Transient failure (ErrBridgeTxNotFound, or anything else FindBridge returns): the
//     tx-level Error accumulates a retry, turning Exhausted once Timeout has elapsed since
//     StartDate (the moment the bridge was first seen unresolved). Description is capped to its
//     most recent maxErrorDescriptions entries (see appendErrorDescription), RetryCount is not.
func ResolveBridgeTx(
	ctx context.Context, source BridgeEventSource, resolvers map[types.BridgeStep]StepResolver,
	tracking *TrackingData, unresolvedTimeout time.Duration, now time.Time,
) (*TrackingData, error) {
	if tracking == nil {
		return nil, errors.New("nil tracking data")
	}
	tx := tracking.BridgeTx()
	if tx.IsDone() {
		return tracking, nil
	}
	if tx.StartDate.IsZero() {
		tx.StartDate = now
		tx.Timeout = unresolvedTimeout
	}

	id := tracking.ID()
	info, err := source.FindBridge(ctx, id)
	if err == nil {
		tx.Info = info
		tx.Error = nil
		allSteps := tracking.AllSteps()
		if allSteps == nil {
			allSteps = PendingPath(info.BridgeType(), info, resolvers, now)
		}
		return NewTrackingData(id, tx, allSteps), nil
	}

	// the tx may simply not be mined yet: give it until Timeout before giving up, same as any
	// other transient failure — only the persisted description reads more specifically
	description := err.Error()
	if errors.Is(err, ErrBridgeTxNotFound) {
		description = fmt.Sprintf("%s does not exist on the network", id)
	}

	if IsPermanent(err) {
		tx.Error = &types.ErrorStep{
			ErrorType:   types.StepErrorPermanent,
			Description: []string{description},
		}
		return NewTrackingData(id, tx, tracking.AllSteps()), err
	}

	retryCount, descriptions := 1, []string{description}
	if tx.Error != nil {
		retryCount = tx.Error.RetryCount + 1
		descriptions = appendErrorDescription(tx.Error.Description, description)
	}
	errorType := types.StepErrorTransient
	if tx.IsOutdated(now) {
		errorType = types.StepErrorExhausted
	}
	tx.Error = &types.ErrorStep{
		ErrorType:   errorType,
		RetryCount:  retryCount,
		Description: descriptions,
	}
	return NewTrackingData(id, tx, tracking.AllSteps()), err
}
