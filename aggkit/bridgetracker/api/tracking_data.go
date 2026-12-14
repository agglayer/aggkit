package api

import (
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/ethereum/go-ethereum/common"
)

// TrackingData is the body of every GET /tracker/v1/network/{network_id}/tx/{tx_hash}
// response (always 200 OK) and of every WebSocket "status" message: TrackingStatus carries
// the bridge's full lifecycle, and BridgeStatus carries the detail behind it once resolved
type TrackingData struct {
	// TrackingStatus is the string representation of the bridge's lifecycle status
	TrackingStatus string `json:"tracking_status"`
	// ClaimStatus is a simplified claim-readiness summary, one of "pending",
	// "readyToClaim", "claimed", "claimed_finalized" or "error" — see
	// domain.TrackingData.ClaimStatus for exactly how it is derived from TrackingStatus and the
	// current step: "claimed" as soon as the destination bridge contract's isClaimed() reports
	// the claim (StepClaimed current, even while its claim record is not indexed yet).
	// "claimed_finalized" is the only final state: "claimed" can still go back to
	// "readyToClaim" or "pending" if a reorg removes the claim, and TrackingStatus only reads
	// "finished" once it is "claimed_finalized". For most clients this is all that is needed to
	// know whether the bridge can be claimed; TrackingStatus/AllSteps remain for anything that
	// needs the full detail
	ClaimStatus string `json:"claim_status" enums:"pending,readyToClaim,claimed,claimed_finalized,error"`
	// NetworkID is the network of the request (0 -> Mainnet)
	NetworkID uint32 `json:"network_id"`
	// TxHash is the transaction hash of the request
	TxHash common.Hash `json:"tx_hash"`
	// LogIndex is the log index of the BridgeEvent the request selected (?log_index, or the
	// bridge's own block_pos in activity results); omitted for a tx-only request
	LogIndex *uint32 `json:"log_index,omitempty"`
	// BridgeStatus is nil until the tracker resolves the bridge; from then on it carries
	// the full BridgeStatus. Marshaled explicitly as null while unresolved (no omitempty)
	// so clients can poll on its presence without an extra field to check
	BridgeStatus *BridgeStatus `json:"bridge_status"`
	// StepIndex is the index into AllSteps of the step that explains TrackingStatus: the
	// step currently in progress when Running, the step in error when Error, or the last
	// step (Claimed) when Finished. nil while BridgeStatus/AllSteps are nil
	StepIndex *int `json:"step_index"`
	// AllSteps holds all expected steps of the bridge's route; GER/LER, certificate and
	// claim data are reported per step in each entry's Result. nil while BridgeStatus is nil
	AllSteps []BridgeStepPath `json:"all_steps"`
	// Error mirrors whatever currently explains the bridge not progressing, if anything: a
	// terminal give-up to even resolve it (e.g. the tx does not exist on the network or is
	// not a bridge transaction — TrackingStatus is Error and BridgeStatus/StepIndex/AllSteps
	// stay nil forever), a transient FindBridge failure still being retried (TrackingStatus
	// is unaffected), or the same error already nested in AllSteps[StepIndex].Error once the
	// bridge is otherwise resolved. nil while nothing has failed
	Error *types.ErrorStep `json:"error"`
}

// trackingDataFrom builds the wire TrackingData from a supervised-registry snapshot
func trackingDataFrom(t *domain.TrackingData) TrackingData {
	id := t.ID()
	var logIndex *uint32
	if id.Log.Set {
		index := id.Log.Index
		logIndex = &index
	}
	return TrackingData{
		TrackingStatus: t.TrackingStatus().String(),
		ClaimStatus:    t.ClaimStatus().String(),
		NetworkID:      id.NetworkID,
		TxHash:         id.TxHash,
		LogIndex:       logIndex,
		BridgeStatus:   newBridgeStatus(t.Info()),
		StepIndex:      t.StepIndex(),
		AllSteps:       newBridgeStepPaths(t.AllSteps()),
		Error:          t.Error(),
	}
}
