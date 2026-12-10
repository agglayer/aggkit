package types

import (
	"encoding/json"
	"fmt"
	"time"

	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/ethereum/go-ethereum/common"
)

// ErrorData is the error structure shared by the REST error responses and the
// WebSocket "error" messages
type ErrorData struct {
	// Code is an HTTP-like error code (e.g. 400 invalid params, 404 bridge tx not found)
	Code int `json:"code"`
	// Message is a human-readable description of the error
	Message string `json:"message"`
}

// MarshalJSON is the implementation of the json.Marshaler interface. It redacts any URL,
// host:port, IP address or DNS name from Message: the tracker's internal error strings keep the
// real endpoint (operators need it in the logs), so this marshaler is the layer that makes them
// client-safe. Every ErrorData literal inside bridgetracker/api redacts explicitly on top of
// this, because the WebSocket close frame carries Message as a bare string that never passes
// through a marshaler (see api.wsSendError)
func (e ErrorData) MarshalJSON() ([]byte, error) {
	e.Message = aggkitcommon.RedactSensitive(e.Message)
	type errorDataAlias ErrorData
	return json.Marshal(errorDataAlias(e))
}

// BridgeType identifies the direction of a bridge
type BridgeType int

const (
	// BridgeTypeL1ToL2 is a bridge from mainnet to a rollup
	BridgeTypeL1ToL2 BridgeType = iota
	// BridgeTypeL2ToL1 is a bridge from a rollup to mainnet
	BridgeTypeL2ToL1
	// BridgeTypeL2ToL2 is a bridge between two rollups
	BridgeTypeL2ToL2
)

// String representation of the enum
func (b BridgeType) String() string {
	switch b {
	case BridgeTypeL1ToL2:
		return "L1->L2"
	case BridgeTypeL2ToL1:
		return "L2->L1"
	case BridgeTypeL2ToL2:
		return "L2->L2"
	default:
		return fmt.Sprintf("Unknown(%d)", int(b))
	}
}

// BridgeLeafType identifies the kind of leaf the bridge created (asset or message)
type BridgeLeafType int

const (
	// BridgeLeafTypeAsset the bridge was created with bridgeAsset (leaf_type=0)
	BridgeLeafTypeAsset BridgeLeafType = iota
	// BridgeLeafTypeMessage the bridge was created with bridgeMessage (leaf_type=1)
	BridgeLeafTypeMessage
)

// String representation of the enum
func (b BridgeLeafType) String() string {
	switch b {
	case BridgeLeafTypeAsset:
		return "Asset"
	case BridgeLeafTypeMessage:
		return "Message"
	default:
		return fmt.Sprintf("Unknown(%d)", int(b))
	}
}

// BridgeStep identifies each step a bridge goes through, from its creation
// with bridgeAsset until it is claimed on the destination network
type BridgeStep int

const (
	// StepWaitingGERUpdate the bridge has been created (BridgeEvent emitted) on an L1
	// origin, but the Global Exit Root has not been updated yet (e.g.
	// forceUpdateGlobalExitRoot=false)
	StepWaitingGERUpdate BridgeStep = iota
	// StepWaitingLERUpdate the bridge has been created (BridgeEvent emitted) on an L2
	// origin, but its Local Exit Root has not been updated yet
	StepWaitingLERUpdate
	// StepPendingInclusion the bridge is not yet part of any certificate
	StepPendingInclusion
	// StepCertificatePending the bridge is included in a certificate sent to the Agglayer;
	// covers every status the certificate goes through (Pending, Proven, Candidate, InError)
	// until it settles — those intermediate statuses do not change the step, only the
	// certificate data carried in its Result (see BridgeStepPath.Result)
	StepCertificatePending
	// StepWaitL1SettledGER the certificate has settled, but its settlement tx has not been
	// confirmed on L1 yet: the tracker waits for that tx to reach the configured L1 finality
	// and its receipt to carry both VerifyBatchesTrustedAggregator and UpdateL1InfoTree
	// (UpdateL1InfoTreeV2 is captured too, if present, but is not required). Only reached by
	// L2-originated bridges (L2->L1 and L2->L2), right after StepCertificatePending
	StepWaitL1SettledGER
	// StepWaitingGERInjection the certificate is settled but the Global Exit Root has
	// not been injected on the destination network yet. Skipped for an L2->L1 bridge: mainnet
	// needs no injection, its own settlement already is the L1 Global Exit Root update
	StepWaitingGERInjection
	// StepWaitingL1InfoLeafAvailable the bridge-service instance that will build the claim
	// proof — the origin network's own instance, or the destination's when the origin is
	// mainnet (which has no bridge-service deployment of its own) — has not caught its own L1
	// info tree sync up to this bridge's deposit yet (GET /bridge/v1/l1-info-tree-index). That
	// sync can lag
	// behind whatever this tracker itself uses elsewhere: StepWaitL1SettledGER's own L1 RPC
	// scan, or StepWaitingGERInjection's destination-side injection check (an L2-side fact —
	// whether the GER's injection tx landed on that network's own contract, unrelated to
	// whether the origin's own proof-building instance has caught up). So this is always
	// checked, on every route, right before StepWaitingClaim — never skipped, never inferred
	// from a sibling step (see #1823)
	StepWaitingL1InfoLeafAvailable
	// StepWaitingClaim the bridge is ready to be claimed: the proof-building instance has the
	// bridge's L1 info tree index (StepWaitingL1InfoLeafAvailable)
	StepWaitingClaim
	// StepClaimed the bridge has been claimed on the destination network
	StepClaimed
)

var bridgeStepNames = map[BridgeStep]string{
	StepWaitingGERUpdate:           "WaitingGERUpdate",
	StepWaitingLERUpdate:           "WaitingLERUpdate",
	StepPendingInclusion:           "PendingInclusion",
	StepCertificatePending:         "CertificatePending",
	StepWaitL1SettledGER:           "WaitL1SettledGER",
	StepWaitingL1InfoLeafAvailable: "WaitingL1InfoLeafAvailable",
	StepWaitingGERInjection:        "WaitingGERInjection",
	StepWaitingClaim:               "WaitingClaim",
	StepClaimed:                    "Claimed",
}

// String representation of the enum
func (s BridgeStep) String() string {
	if name, ok := bridgeStepNames[s]; ok {
		return name
	}
	return fmt.Sprintf("Unknown(%d)", int(s))
}

// StepStatus is the status of a single step within the bridge path
type StepStatus int

const (
	// StepStatusPending the step has not started yet
	StepStatusPending StepStatus = iota
	// StepStatusInProgress the step is the one currently in progress
	StepStatusInProgress
	// StepStatusDone the step has been completed
	StepStatusDone
	// StepStatusError the step failed; details are carried in BridgeStepPath.Error
	StepStatusError
	// StepStatusSkipped the step could not be verified (its resolver kept failing, or its
	// milestone was still pending for the tracker's own sources), but the
	// bridge's destination network already confirmed the claim independently (see
	// ClaimChecker.IsClaimed), so the tracker gave up trying to populate this step specifically
	// and moved on instead of leaving the whole bridge stuck in StepStatusError, or pending
	// while it is already claimed. The step whose
	// failure triggered the fallback keeps its own real BridgeStepPath.Error.ErrorType
	// (Transient/Permanent) and description, so a genuine unresolved error stays distinguishable
	// from a step that was simply never attempted; any other step skipped alongside it (never
	// itself attempted), and a step skipped while it was only pending, carries no Error at all,
	// since it has no real error to report. StepWaitingClaim is never skipped (the claim seen
	// on-chain is its own check: it becomes Done), and StepWaitingGERInjection /
	// StepWaitingL1InfoLeafAvailable are backfilled to Done while the claim is not final, once the
	// tracker's sources report them (see domain.BackfillSkippedSteps)
	StepStatusSkipped
)

var stepStatusNames = map[StepStatus]string{
	StepStatusPending:    "pending",
	StepStatusInProgress: "inProgress",
	StepStatusDone:       "done",
	StepStatusError:      "error",
	StepStatusSkipped:    "skipped",
}

// String representation of the enum
func (s StepStatus) String() string {
	if name, ok := stepStatusNames[s]; ok {
		return name
	}
	return fmt.Sprintf("Unknown(%d)", int(s))
}

// LERType identifies which exit tree the Local Exit Root belongs to
type LERType int

const (
	// LERTypeNA the Local Exit Root is not available / not applicable
	LERTypeNA LERType = iota
	// LERTypeMainnet the Local Exit Root belongs to the mainnet exit tree
	LERTypeMainnet
	// LERTypeLocal the Local Exit Root belongs to a rollup local exit tree
	LERTypeLocal
)

// String representation of the enum
func (l LERType) String() string {
	switch l {
	case LERTypeNA:
		return "NA"
	case LERTypeMainnet:
		return "Mainnet"
	case LERTypeLocal:
		return "Local"
	default:
		return fmt.Sprintf("Unknown(%d)", int(l))
	}
}

// Duration is a time.Duration that marshals to/from a human-readable
// string (e.g. "5m0s") instead of nanoseconds
type Duration struct {
	time.Duration
}

// NewDuration returns a Duration wrapper
func NewDuration(d time.Duration) *Duration {
	return &Duration{Duration: d}
}

// MarshalJSON is the implementation of the json.Marshaler interface
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

// UnmarshalJSON is the implementation of the json.Unmarshaler interface
func (d *Duration) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	duration, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = duration
	return nil
}

// StepErrorType classifies a step error by whether it is expected to clear on retry —
// StepErrorWarning is the one exception: it does not classify a failure at all (see ErrorStep's
// own doc)
type StepErrorType int

const (
	// StepErrorTransient the error is expected to be resolved by retrying the step
	StepErrorTransient StepErrorType = iota
	// StepErrorPermanent the error will not resolve by retrying and requires intervention
	StepErrorPermanent
	// StepErrorExhausted the error was transient but retries have been given up on
	StepErrorExhausted
	// StepErrorWarning: the step completed normally (Status stays StepStatusDone) — this is not
	// a reason it failed or was retried, only an explanation for why some optional, non-blocking
	// piece of the step's own Result could not be resolved deterministically this time (e.g.
	// StepWaitingGERInjection completing without the L2 injection block — see
	// WaitingGERInjectionResolver.Warning), so EndDate fell back to now instead of a real
	// on-chain fact. isTerminalStepError/isTransientStepError both gate on Status ==
	// StepStatusError first, so a Warning never reads as a failure
	StepErrorWarning
)

var stepErrorTypeNames = map[StepErrorType]string{
	StepErrorTransient: "transient",
	StepErrorPermanent: "permanent",
	StepErrorExhausted: "exhausted",
	StepErrorWarning:   "warning",
}

// String representation of the enum
func (e StepErrorType) String() string {
	if name, ok := stepErrorTypeNames[e]; ok {
		return name
	}
	return fmt.Sprintf("Unknown(%d)", int(e))
}

// ErrorStep carries the details of a step that is in StepStatusError
type ErrorStep struct {
	ErrorType StepErrorType `json:"error_type"`
	// ErrorTypeString is the string representation of ErrorType, auto-populated on JSON marshaling
	ErrorTypeString string `json:"error_type_string"`
	// RetryCount is the number of retries attempted so far for this step
	RetryCount int `json:"retry_count"`
	// Description holds the human-readable description of the error; one entry per occurrence
	Description []string `json:"description"`
}

// MarshalJSON is the implementation of the json.Marshaler interface. It populates the string
// representation of the numeric enum fields and redacts any URL, host:port, IP address or DNS
// name from every Description entry. Descriptions are stored raw (they are the error strings the
// tracker also logs, where operators need the real endpoint); this is the layer that makes them
// client-safe, and it covers both wire carriers of an ErrorStep - api.TrackingData.Error and
// api.BridgeStepPath.Error - since encoding/json invokes it for either
func (e ErrorStep) MarshalJSON() ([]byte, error) {
	e.ErrorTypeString = e.ErrorType.String()
	e.Description = aggkitcommon.RedactSensitiveSlice(e.Description)
	type errorStepAlias ErrorStep
	return json.Marshal(errorStepAlias(e))
}

// GERUpdateResult is the result of StepWaitingGERUpdate once it completes: the GER produced
// by the update on the origin network (L1) and the block it was updated in
type GERUpdateResult struct {
	// L1InfoTreeIndex is the leaf index the update landed at, resolved from the contract's own
	// leaf count (1-based) as of the update's block: index = count - 1
	L1InfoTreeIndex uint32      `json:"l1_info_tree_index"`
	GER             common.Hash `json:"ger"`
	MainnetExitRoot common.Hash `json:"mer"`
	RollupExitRoot  common.Hash `json:"rer"`
	BlockNumber     uint64      `json:"block_number"`
	BlockTimestamp  uint64      `json:"block_timestamp"`
	LogIndex        uint        `json:"log_index"`
}

// InjectedGERResult is the result of StepWaitingGERInjection once it completes: the GER covering
// the bridge, resolved to its L1 Info Tree leaf (L1InfoTreeLeaf, always known once the step
// completes) and, once actually injected on the destination network, that injection's own L2
// block/timestamp (L2InjectedGER). L2InjectedGER is nil when the destination's bridge-service
// instance does not report it yet (predates injected_l2_block_num/injected_l2_block_timestamp on
// GET /bridge/v1/injected-l1-info-leaf, see bridgeservice/types.L1InfoTreeLeafResponse) — in that
// case L1InfoTreeLeaf's own BlockNumber/BlockTimestamp are the L1 event that produced the leaf,
// not the L2 injection block, and must not be mistaken for it (this conflation was #1818)
type InjectedGERResult struct {
	L1InfoTreeLeaf InjectedGERL1Leaf   `json:"l1_info_tree_leaf"`
	L2InjectedGER  *InjectedL2GERBlock `json:"l2_injected_ger,omitempty"`
	// L2InjectionWarning explains why L2InjectedGER is nil, or (once known) why its own
	// BlockTimestamp still is — carried from GERData.L2InjectionUnresolvedReason (see
	// sources.GERSource.InjectedGERAtIndex). Not serialized here: WaitingGERInjectionResolver's
	// own Warning surfaces it as this step's Error (ErrorType StepErrorWarning) instead, so
	// clients see it in the one place every other step-level explanation already lives. Empty
	// once L2InjectedGER and its own BlockTimestamp are both fully known
	L2InjectionWarning string `json:"-"`
}

// InjectedGERL1Leaf is the L1 Info Tree leaf covering the bridge: its GER and the L1 block/
// timestamp of the UpdateL1InfoTree/UpdateL1InfoTreeV2 event that produced it
type InjectedGERL1Leaf struct {
	GER            common.Hash `json:"ger"`
	BlockNumber    uint64      `json:"block_number"`
	BlockTimestamp uint64      `json:"block_timestamp"`
}

// L1InfoLeafAvailableResult is the result of StepWaitingL1InfoLeafAvailable once it completes:
// the L1 info tree leaf index covering the bridge's origin deposit, as resolved by the
// bridge-service instance that will build the claim proof for it (GET
// /bridge/v1/l1-info-tree-index, queried against the origin network's own instance, or the
// destination's when the origin is mainnet — see #1823)
type L1InfoLeafAvailableResult struct {
	L1InfoTreeIndex uint32 `json:"l1_info_tree_index"`
}

// InjectedL2GERBlock is the L2 block the GER was actually injected at on the destination
// network. BlockTimestamp is only known once resolved from the destination's L2 RPC (see
// l2gersync.L2GERSync.GetFirstGERAfterL1InfoTreeIndex), so it may briefly be absent right after
// upgrading a bridge-service instance that only just started reporting BlockNumber, resolving on
// a later request
type InjectedL2GERBlock struct {
	BlockNumber    uint64  `json:"block_number"`
	BlockTimestamp *uint64 `json:"block_timestamp,omitempty"`
}

// LERUpdateResult is the result of StepWaitingLERUpdate once it completes: the LER produced
// by the update on the origin L2 network and the block it was updated in. BlockTimestamp is
// that same block's timestamp — free to populate here, no extra RPC call needed, since the LER
// is read back at the exact block the bridge's own deposit was emitted in (see
// sources.LERSource.OriginLER), the same block BridgeInfo.BlockTimestamp already carries
type LERUpdateResult struct {
	NetworkID      uint32      `json:"network_id"`
	LER            common.Hash `json:"ler"`
	BlockNumber    uint64      `json:"block_number"`
	BlockTimestamp uint64      `json:"block_timestamp"`
}

// ClaimResult is the result of StepClaimed once it completes: the claim transaction on
// the destination network and the block it was mined in
type ClaimResult struct {
	ClaimTx        common.Hash `json:"claim_tx"`
	BlockNumber    uint64      `json:"block_number"`
	BlockTimestamp uint64      `json:"block_timestamp"`
	// ReportedFinalized is the block_finalized the destination bridge service reported for this
	// claim (nil when omitted). Input of the finality check that closes the tracking
	// (domain.FinalizeClaim): it is never served nor persisted, whether the claim is final is
	// kept on the step itself (domain.BridgeStepPath.BlockFinalized)
	ReportedFinalized *bool `json:"-"`
}

// L1SettledGERResult is the result of StepWaitL1SettledGER once it completes: the evidence,
// read off the certificate's settlement tx receipt on L1, that the settlement propagated to
// the L1 Global Exit Root. HasVerifyBatchesTrustedAggregator and HasUpdateL1InfoTree are both
// required for the step to complete; HasUpdateL1InfoTreeV2 is only informational.
// SettlementBlockNumber/SettlementBlockTimestamp/SettlementLogIndex locate the settlement tx's
// own VerifyBatchesTrustedAggregator log — the event that confirms this tx is a genuine
// certificate settlement. GER is the Global Exit Root produced by the settlement (computed
// from UpdateL1InfoTree's mainnet/rollup exit roots), used by StepWaitingGERInjection to check
// whether it has reached the destination. GERBlockNumber/GERBlockTimestamp/GERLogIndex locate
// the UpdateL1InfoTree event GER was computed from: normally the same block as the settlement
// (HasUpdateL1InfoTree true), but when the settlement tx's own receipt does not carry the
// event (the settlement did not move the GER itself), they instead point to the closest
// earlier one on L1 (see sources.SettlementSource.findEventUpdateL1InfoTreeBackwards), whose
// GER is still the one this settlement propagated. L1InfoTreeIndex is the leaf index GER
// landed at: populated straight from UpdateL1InfoTreeV2's LeafCount when that (optional) event
// fires, otherwise resolved by the step itself with one extra lookup (GER -> leaf) before it
// can complete — either way, by the time this step is Done, L1InfoTreeIndex is never nil.
// UsedEarlierSettlement is true when this evidence comes from an earlier settlement than the
// one StepCertificatePending tracked (see WaitL1SettledGERResolver.exactSettlementTxHash and
// issue #1817): SettlementBlockTimestamp can then land before StepCertificatePending's own
// EndDate, which chained this step's StartDate — WaitL1SettledGERResolver.StartDate uses this
// flag to pin StartDate to this same EndDate instead, since the milestone was, in truth, already
// met before the tracker ever started actively waiting on it
type L1SettledGERResult struct {
	TxHash                            common.Hash `json:"tx_hash"`
	SettlementBlockNumber             uint64      `json:"settlement_block_number"`
	SettlementBlockTimestamp          uint64      `json:"settlement_block_timestamp"`
	SettlementLogIndex                uint        `json:"settlement_log_index"`
	GER                               common.Hash `json:"ger"`
	GERBlockNumber                    uint64      `json:"ger_block_number"`
	GERBlockTimestamp                 uint64      `json:"ger_block_timestamp"`
	GERLogIndex                       uint        `json:"ger_log_index"`
	L1InfoTreeIndex                   *uint32     `json:"l1_info_tree_index,omitempty"`
	HasVerifyBatchesTrustedAggregator bool        `json:"has_verify_batches_trusted_aggregator"`
	HasUpdateL1InfoTree               bool        `json:"has_update_l1_info_tree"`
	HasUpdateL1InfoTreeV2             bool        `json:"has_update_l1_info_tree_v2"`
	UsedEarlierSettlement             bool        `json:"used_earlier_settlement,omitempty"`
}

// SettlementSearchProgress is StepWaitL1SettledGER's own transient Result while
// EarliestSettlementTxCovering's L1-log backwards search (see issue #1817) has not finished
// within one engine tick: an old bridge's search can take far longer than the engine's
// per-tick resolve timeout allows in one call, so this cursor lets the next tick resume the
// backwards walk from NextToBlock instead of restarting it from the tracked certificate's own
// settlement block every time. Never the step's final Result — once the search finds the
// covering/non-covering transition, this is replaced by the resolved settlement tx hash's own
// L1SettledGERResult (or, on the network's very first certificate, is never produced at all)
type SettlementSearchProgress struct {
	// NextToBlock is the highest block still left to search, one below the last chunk already
	// searched with no non-covering settlement found in it
	NextToBlock uint64 `json:"next_to_block"`
	// LastCoveringTxHash is the most recent (highest) settlement tx hash seen so far that still
	// covers the bridge -- the best answer found if the search has not yet reached the
	// covering/non-covering transition, or genesis
	LastCoveringTxHash *common.Hash `json:"last_covering_tx_hash,omitempty"`
}

// GERData holds the exit roots of a Global Exit Root update relevant to a bridge
type GERData struct {
	// NetworkID is the network the GER belongs to (0 -> Mainnet)
	NetworkID uint32 `json:"network_id"`
	// GER is the Global Exit Root
	GER *common.Hash `json:"ger,omitempty"`
	// MER is the Mainnet Exit Root
	MER *common.Hash `json:"mer,omitempty"`
	// RER is the Rollup Exit Root
	RER *common.Hash `json:"rer,omitempty"`
	// LER is the Local Exit Root
	LER *common.Hash `json:"ler,omitempty"`
	// LERType identifies which exit tree the LER belongs to
	LERType LERType `json:"ler_type"`
	// LERTypeString is the string representation of LERType, auto-populated on JSON marshaling
	LERTypeString string `json:"ler_type_string"`
	// BlockNumber is the block where the GER update happened. Populated when resolving the
	// origin GER of an L1-originated bridge, and the GER injected on a bridge's destination
	// network (see StepWaitingGERInjection's InjectedGERResult, which carries it on the wire).
	// Internal only otherwise: GERData is not serialized on any tracker response, it is the
	// domain layer's currency to decide GER coverage
	BlockNumber *uint64 `json:"-"`
	// BlockTimestamp is BlockNumber's block timestamp. Populated (and carried on the wire) under
	// the same conditions as BlockNumber
	BlockTimestamp *uint64 `json:"-"`
	// L2BlockNumber/L2BlockTimestamp are the actual L2 block/timestamp the GER was injected at on
	// the destination network. Only set by InjectedGERAtIndex — either straight from the
	// destination's bridge-service instance (see bridgeservice/types.L1InfoTreeLeafResponse's
	// InjectedL2BlockNumber/InjectedL2BlockTimestamp), or, when that instance does not report it,
	// resolved instead by findL2InjectionBlockBackwards's own on-chain scan. Unlike
	// BlockNumber/BlockTimestamp above — always the L1 event, even here — these stay nil while
	// unknown instead of being backfilled with the L1 block, which is exactly the #1818 bug this
	// pair exists to avoid repeating
	L2BlockNumber *uint64 `json:"-"`
	// L2BlockTimestamp is L2BlockNumber's timestamp; may lag L2BlockNumber briefly if resolving
	// it from the L2 RPC failed (see l2gersync.L2GERSync.GetFirstGERAfterL1InfoTreeIndex)
	L2BlockTimestamp *uint64 `json:"-"`
	// L2InjectionUnresolvedReason explains, in human-readable terms, why L2BlockNumber (or, once
	// known, only L2BlockTimestamp) could not be resolved this call: no L2GlobalExitRootAddress
	// configured for this network to even attempt the fallback scan, that scan's own
	// UpdateHashChainValue search exhausting its lookback window without finding the event, a
	// genuine RPC/contract-binding failure while attempting it, or the destination bridge-service
	// itself reporting the block but not yet its timestamp (see InjectedGERAtIndex). Empty once
	// L2BlockNumber and L2BlockTimestamp are both known — this is not an error field, just the
	// reason there was nothing (or only partial data) to report this time
	L2InjectionUnresolvedReason string `json:"-"`
}

// MarshalJSON is the implementation of the json.Marshaler interface.
// It populates the string representation of the numeric enum fields
func (g GERData) MarshalJSON() ([]byte, error) {
	g.LERTypeString = g.LERType.String()
	type gerDataAlias GERData
	return json.Marshal(gerDataAlias(g))
}

// CertificateData holds the Agglayer certificate information related to a bridge
type CertificateData struct {
	CertificateID common.Hash                     `json:"certificate_id"`
	Status        agglayertypes.CertificateStatus `json:"status"`
	// StatusString is the string representation of Status, auto-populated on JSON marshaling
	StatusString string `json:"status_string"`
	// Error is only set if the certificate carries an error message (relevant for InError certs)
	Error            string       `json:"error,omitempty"`
	SettlementTxHash *common.Hash `json:"settlement_tx_hash,omitempty"`
	// BlockNumber/BlockTimestamp locate SettlementTxHash on L1, once its receipt is visible
	// there. Only ever set once Status.IsSettled(): even then, both stay nil for a transient
	// tick (the settlement tx's own receipt can lag a step behind the certificate turning
	// Settled — see CertificatePendingResolver), so nil is not necessarily permanent
	BlockNumber    *uint64 `json:"block_number,omitempty"`
	BlockTimestamp *uint64 `json:"block_timestamp,omitempty"`
}

// MarshalJSON is the implementation of the json.Marshaler interface. It populates the string
// representation of the numeric enum fields and redacts any URL, host:port, IP address or DNS
// name from Error, which is agglayer-supplied text served straight to clients
func (c CertificateData) MarshalJSON() ([]byte, error) {
	c.StatusString = c.Status.String()
	c.Error = aggkitcommon.RedactSensitive(c.Error)
	type certificateDataAlias CertificateData
	return json.Marshal(certificateDataAlias(c))
}

// CertificateInclusionData is the data CertificateSource.CertificateFor resolves for the
// certificate that covers (or may come to cover) a bridge: its status (CertificateData, also
// StepCertificatePending's own Result type) plus the LER transition it produced, which only
// PendingInclusionResolver needs
type CertificateInclusionData struct {
	CertificateData
	// PreviousLocalExitRoot is the LER right before this certificate, nil for a network's first
	// certificate
	PreviousLocalExitRoot *common.Hash
	// NewLocalExitRoot is the LER this certificate advances to, the one that covers the bridge
	NewLocalExitRoot common.Hash
}

// PendingInclusionResult is the result of StepPendingInclusion once it completes: the
// certificate that first includes the bridge and the LER transition it produced
type PendingInclusionResult struct {
	CertificateID common.Hash  `json:"certificate_id"`
	NewLER        common.Hash  `json:"new_ler"`
	PreviousLER   *common.Hash `json:"previous_ler,omitempty"`
}
