package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// fakeFacts is a canned BridgeFacts that records which facts were queried, to assert
// ResolveSteps stops at the first unmet milestone and skips facts for already-Done steps
type fakeFacts struct {
	originGER                *types.GERData
	originLER                *types.LERUpdateResult
	certificate              *types.CertificateInclusionData
	injectedGER              *types.GERData
	injectedGERAtIndex       *types.GERData
	l1InfoTreeIndex          *uint32
	l1InfoTreeIndexForBridge *uint32
	claimed                  bool
	claim                    *types.ClaimResult
	settlement               *types.L1SettledGERResult

	originGERErr                error
	originLERErr                error
	certificateErr              error
	injectedGERErr              error
	injectedGERAtIndexErr       error
	l1InfoTreeIndexErr          error
	l1InfoTreeIndexForBridgeErr error
	claimedErr                  error
	claimErr                    error
	settlementErr               error
	originGERWaitForContext     bool

	// covers/coversErr and earliestSettlementTx/earliestSettlementTxErr back
	// SettlementHistorySource (see #1817's exact-settlement search in WaitL1SettledGERResolver).
	// covers defaults to false, matching the "normal path" every existing test case here relies
	// on -- WaitL1SettledGERResolver.Resolve keeps cert.SettlementTxHash as-is unless it is true
	covers                  bool
	coversErr               error
	earliestSettlementTx    *common.Hash
	earliestSettlementTxErr error

	queried []string
}

// originGERLeafCount is the canned leaf count fakeFacts.FindFirstL1InfoTreeAfterBlock resolves
// every originGER fixture to, giving GERUpdateResult.L1InfoTreeIndex a fixed, non-zero value
// (leafCount - 1) that WaitingGERInjectionResolver's previous-step lookup can read back
const originGERLeafCount = 6

// FindFirstL1InfoTreeAfterBlock implements WaitingGERUpdateSource, translating the canned
// originGER fixture (kept shaped like BridgeFacts.OriginGER used to be, for minimal test churn)
// into the port's own result type
func (f *fakeFacts) FindFirstL1InfoTreeAfterBlock(
	ctx context.Context, _ uint64, _ uint32,
) (*ResultFindFirstL1InfoTreeAfterBlock, error) {
	f.queried = append(f.queried, "originGER")
	if f.originGERWaitForContext {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.originGERErr != nil || f.originGER == nil {
		return nil, f.originGERErr
	}
	return &ResultFindFirstL1InfoTreeAfterBlock{
		LeafCount:   originGERLeafCount,
		GER:         *f.originGER.GER,
		BlockNumber: *f.originGER.BlockNumber,
	}, nil
}

func (f *fakeFacts) OriginLER(_ context.Context, _ *BridgeInfo) (*types.LERUpdateResult, error) {
	f.queried = append(f.queried, "originLER")
	return f.originLER, f.originLERErr
}

func (f *fakeFacts) CertificateFor(_ context.Context, _ *BridgeInfo) (*types.CertificateInclusionData, error) {
	f.queried = append(f.queried, "certificate")
	return f.certificate, f.certificateErr
}

func (f *fakeFacts) InjectedGER(_ context.Context, _ *BridgeInfo) (*types.GERData, error) {
	f.queried = append(f.queried, "injectedGER")
	return f.injectedGER, f.injectedGERErr
}

func (f *fakeFacts) InjectedGERAtIndex(
	_ context.Context, _ *BridgeInfo, _ uint32,
) (*types.GERData, error) {
	f.queried = append(f.queried, "injectedGERAtIndex")
	return f.injectedGERAtIndex, f.injectedGERAtIndexErr
}

func (f *fakeFacts) L1InfoTreeIndexForGER(
	_ context.Context, _ *BridgeInfo, _ common.Hash,
) (*uint32, error) {
	f.queried = append(f.queried, "l1InfoTreeIndexForGER")
	return f.l1InfoTreeIndex, f.l1InfoTreeIndexErr
}

func (f *fakeFacts) L1InfoTreeIndexForBridge(_ context.Context, _ *BridgeInfo) (*uint32, error) {
	f.queried = append(f.queried, "l1InfoTreeIndexForBridge")
	return f.l1InfoTreeIndexForBridge, f.l1InfoTreeIndexForBridgeErr
}

func (f *fakeFacts) IsClaimed(ctx context.Context, _ *BridgeInfo) (bool, error) {
	f.queried = append(f.queried, "isClaimed")
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return f.claimed, f.claimedErr
}

func (f *fakeFacts) ClaimFor(_ context.Context, _ *BridgeInfo) (*types.ClaimResult, error) {
	f.queried = append(f.queried, "claimFor")
	return f.claim, f.claimErr
}

func (f *fakeFacts) SettlementGERUpdate(
	_ context.Context, _ *BridgeInfo, _ common.Hash,
) (*types.L1SettledGERResult, error) {
	f.queried = append(f.queried, "settlementGERUpdate")
	return f.settlement, f.settlementErr
}

// Covers/EarliestSettlementTxCovering implement SettlementHistorySource. Deliberately not
// appended to f.queried: every existing table case's expectedQueried asserts an exact call
// sequence that predates this port, and covers defaults false (the normal path, see the field's
// own doc), so logging these calls would force touching every one of those cases for no
// behavioral reason
func (f *fakeFacts) Covers(_ context.Context, _ *BridgeInfo, _ common.Hash) (bool, error) {
	return f.covers, f.coversErr
}

func (f *fakeFacts) EarliestSettlementTxCovering(
	_ context.Context, _ *BridgeInfo, _ uint64, _ *types.SettlementSearchProgress,
) (*common.Hash, *types.SettlementSearchProgress, error) {
	return f.earliestSettlementTx, nil, f.earliestSettlementTxErr
}

var resolveStepsTestID = TrackingID{NetworkID: 1, TxHash: common.HexToHash("0x01")}

var errFakeUpdateStep = errors.New("fake update step error")

// errFakeUpdateStepWithURL and its redacted counterpart are shared by every UpdateStep subtest,
// and by TestResolveStepsRedactsErrorBeforeClaimedSkipFallback, that pin an ErrorStep Description
// entry keeping the raw error in memory (what the tracker also logs) while coming out redacted on
// the wire (a backend URL and a bare IP, both of which RedactSensitive replaces).
var (
	errFakeUpdateStepWithURL  = errors.New(`post "http://1.2.3.4:8545": dial tcp 1.2.3.4:8545: connect: no route to host`)
	redactedFakeUpdateStepURL = `post <redacted-url>: dial tcp <redacted-host>: connect: no route to host`
)

// testResolvers wires every step to a resolver reading through f, mirroring
// bridgetracker.createResolvers but backed by the single canned fakeFacts double
func testResolvers(f *fakeFacts) map[types.BridgeStep]StepResolver {
	return map[types.BridgeStep]StepResolver{
		types.StepWaitingGERUpdate:           NewWaitingGERUpdateResolver(log.NewLoggerNil(), f),
		types.StepWaitingLERUpdate:           NewWaitingLERUpdateResolver(f),
		types.StepPendingInclusion:           NewPendingInclusionResolver(f),
		types.StepCertificatePending:         NewCertificatePendingResolver(f),
		types.StepWaitL1SettledGER:           NewWaitL1SettledGERResolver(f, f, f),
		types.StepWaitingL1InfoLeafAvailable: NewWaitingL1InfoLeafAvailableResolver(f),
		types.StepWaitingGERInjection:        NewWaitingGERInjectionResolver(f),
		types.StepWaitingClaim:               NewWaitingClaimResolver(f),
		types.StepClaimed:                    NewClaimedResolver(f),
	}
}

// newTracking seeds a fresh (PendingPath) or given path for bridgeType, wrapped as TrackingData.
// Info is set to a zero BridgeInfo (not nil): ResolveSteps only ever runs on a resolved bridge
// (BridgeTx().IsDone(), see its doc), and WaitingGERUpdateResolver reads tracking.Info() directly
func newTracking(bridgeType types.BridgeType, prevSteps []BridgeStepPath, now time.Time) *TrackingData {
	steps := prevSteps
	if steps == nil {
		steps = PendingPath(bridgeType, &BridgeInfo{}, nil, now)
	}
	return NewTrackingData(resolveStepsTestID, TrackingBridgeTx{Info: &BridgeInfo{}}, steps)
}

func TestResolveSteps(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)

	ger := common.Hash{1}
	blockNumber := uint64(100)
	originGER := &types.GERData{NetworkID: 0, GER: &ger, BlockNumber: &blockNumber}
	originGERLeafIndex := uint32(originGERLeafCount - 1)
	originLER := &types.LERUpdateResult{NetworkID: 1, LER: common.Hash{2}, BlockNumber: 200}
	injectedGER := &types.GERData{NetworkID: 2, GER: &common.Hash{1}}
	settlementTxHash := common.Hash{4}
	settledCertBlockNumber := uint64(400)
	settledCertBlockTimestamp := uint64(1700000400)
	settledCertData := types.CertificateData{
		Status: agglayertypes.Settled, SettlementTxHash: &settlementTxHash,
		BlockNumber: &settledCertBlockNumber, BlockTimestamp: &settledCertBlockTimestamp,
	}
	settledCert := &types.CertificateInclusionData{CertificateData: settledCertData}
	settlementLeafIndex := uint32(7)
	settlementResult := &types.L1SettledGERResult{
		TxHash: settlementTxHash, SettlementBlockNumber: 400, L1InfoTreeIndex: &settlementLeafIndex,
		HasVerifyBatchesTrustedAggregator: true, HasUpdateL1InfoTree: true,
	}
	claim := &types.ClaimResult{ClaimTx: common.Hash{3}, BlockNumber: 300}
	bridgeL1InfoTreeIndex := uint32(9)

	testCases := []struct {
		name            string
		bridgeType      types.BridgeType
		facts           fakeFacts
		prevSteps       []BridgeStepPath
		expectedStep    types.BridgeStep
		expectedQueried []string
		// resultOf, if set, is checked against the Result of the named step in the outcome
		resultOf types.BridgeStep
		result   any
	}{
		{
			name:            "L1 origin, no origin GER -> WaitingGERUpdate, later facts not queried",
			bridgeType:      types.BridgeTypeL1ToL2,
			facts:           fakeFacts{},
			expectedStep:    types.StepWaitingGERUpdate,
			expectedQueried: []string{"originGER"},
		},
		{
			name:            "L1->L2 never queries certificate or LER",
			bridgeType:      types.BridgeTypeL1ToL2,
			facts:           fakeFacts{originGER: originGER},
			expectedStep:    types.StepWaitingGERInjection,
			expectedQueried: []string{"originGER", "injectedGERAtIndex"},
			resultOf:        types.StepWaitingGERUpdate,
			result:          &types.GERUpdateResult{L1InfoTreeIndex: originGERLeafIndex, GER: ger, BlockNumber: blockNumber},
		},
		{
			name:            "L2 origin, no origin LER -> WaitingLERUpdate, later facts not queried",
			bridgeType:      types.BridgeTypeL2ToL1,
			facts:           fakeFacts{},
			expectedStep:    types.StepWaitingLERUpdate,
			expectedQueried: []string{"originLER"},
		},
		{
			name:            "L2 origin without certificate -> PendingInclusion",
			bridgeType:      types.BridgeTypeL2ToL1,
			facts:           fakeFacts{originLER: originLER},
			expectedStep:    types.StepPendingInclusion,
			expectedQueried: []string{"originLER", "certificate"},
			resultOf:        types.StepWaitingLERUpdate,
			result:          originLER,
		},
		{
			// a fresh path completes PendingInclusion and lands on CertificatePending in the
			// same call, so certificate is queried twice: PendingInclusionResolver and
			// CertificatePendingResolver each fetch it independently, nothing is cached
			// between them
			name:       "certificate pending -> CertificatePending, cert shown while waiting",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER: originLER,
				certificate: &types.CertificateInclusionData{
					CertificateData: types.CertificateData{Status: agglayertypes.Pending},
				},
			},
			expectedStep:    types.StepCertificatePending,
			expectedQueried: []string{"originLER", "certificate", "certificate"},
			resultOf:        types.StepCertificatePending,
			result:          &types.CertificateData{Status: agglayertypes.Pending},
		},
		{
			name:       "certificate proven -> stays at CertificatePending, cert shown while waiting",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER: originLER,
				certificate: &types.CertificateInclusionData{
					CertificateData: types.CertificateData{Status: agglayertypes.Proven},
				},
			},
			expectedStep:    types.StepCertificatePending,
			expectedQueried: []string{"originLER", "certificate", "certificate"},
			resultOf:        types.StepCertificatePending,
			result:          &types.CertificateData{Status: agglayertypes.Proven},
		},
		{
			name:       "certificate in error -> stays at CertificatePending, cert shown while waiting",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER: originLER,
				certificate: &types.CertificateInclusionData{
					CertificateData: types.CertificateData{Status: agglayertypes.InError},
				},
			},
			expectedStep:    types.StepCertificatePending,
			expectedQueried: []string{"originLER", "certificate", "certificate"},
			resultOf:        types.StepCertificatePending,
			result:          &types.CertificateData{Status: agglayertypes.InError},
		},
		{
			name:         "L2->L1 settled but settlement tx not confirmed on L1 yet -> WaitL1SettledGER",
			bridgeType:   types.BridgeTypeL2ToL1,
			facts:        fakeFacts{originLER: originLER, certificate: settledCert},
			expectedStep: types.StepWaitL1SettledGER,
			expectedQueried: []string{
				"originLER", "certificate", "certificate", "settlementGERUpdate",
			},
			resultOf: types.StepCertificatePending,
			result:   &settledCertData,
		},
		{
			// L2->L1 skips StepWaitingGERInjection (mainnet needs no injection), but still has to
			// wait for the destination's own bridge-service instance to index the settled leaf
			// (StepWaitingL1InfoLeafAvailable, see #1823) before it is claimable
			name:       "L2->L1 settlement confirmed on L1, leaf not yet indexed by destination",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER: originLER, certificate: settledCert, settlement: settlementResult,
			},
			expectedStep: types.StepWaitingL1InfoLeafAvailable,
			expectedQueried: []string{
				"originLER", "certificate", "certificate", "settlementGERUpdate", "l1InfoTreeIndexForBridge",
			},
			resultOf: types.StepWaitL1SettledGER,
			result:   settlementResult,
		},
		{
			name:       "L2->L1 leaf indexed by the proof-building instance -> claimable",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER: originLER, certificate: settledCert, settlement: settlementResult,
				l1InfoTreeIndexForBridge: &bridgeL1InfoTreeIndex,
			},
			expectedStep: types.StepWaitingClaim,
			expectedQueried: []string{
				"originLER", "certificate", "certificate", "settlementGERUpdate", "l1InfoTreeIndexForBridge", "isClaimed",
			},
			resultOf: types.StepWaitingL1InfoLeafAvailable,
			result:   &types.L1InfoLeafAvailableResult{L1InfoTreeIndex: bridgeL1InfoTreeIndex},
		},
		{
			name:       "L2->L2 settlement confirmed, without injected GER -> WaitingGERInjection",
			bridgeType: types.BridgeTypeL2ToL2,
			facts: fakeFacts{
				originLER: originLER, certificate: settledCert, settlement: settlementResult,
			},
			expectedStep: types.StepWaitingGERInjection,
			expectedQueried: []string{
				"originLER", "certificate", "certificate", "settlementGERUpdate", "injectedGERAtIndex",
			},
		},
		{
			name:       "L2->L2 claimed -> Claimed, terminal, with Claim result",
			bridgeType: types.BridgeTypeL2ToL2,
			facts: fakeFacts{
				originLER:                originLER,
				certificate:              settledCert,
				settlement:               settlementResult,
				injectedGERAtIndex:       injectedGER,
				l1InfoTreeIndexForBridge: &bridgeL1InfoTreeIndex,
				claimed:                  true,
				claim:                    claim,
			},
			expectedStep: types.StepClaimed,
			expectedQueried: []string{
				"originLER", "certificate", "certificate", "settlementGERUpdate",
				// StepWaitingGERInjection checks the L2-side injection; StepWaitingL1InfoLeafAvailable
				// right after it is a completely different check (the proof-building instance's own
				// L1 info tree sync) and is never skipped, even though GER injection just succeeded
				"injectedGERAtIndex", "l1InfoTreeIndexForBridge", "isClaimed", "claimFor",
			},
			resultOf: types.StepClaimed,
			result:   claim,
		},
		{
			// UpdateL1InfoTreeV2 did not fire: the settlement evidence is confirmed but its GER
			// has not been resolved to a leaf index yet, so the step stays put
			name:       "L2->L2 settlement confirmed via V1 only, leaf index not resolved yet",
			bridgeType: types.BridgeTypeL2ToL2,
			facts: fakeFacts{
				originLER:   originLER,
				certificate: settledCert,
				settlement: &types.L1SettledGERResult{
					TxHash: settlementTxHash, SettlementBlockNumber: 400,
					HasVerifyBatchesTrustedAggregator: true, HasUpdateL1InfoTree: true,
				},
			},
			expectedStep: types.StepWaitL1SettledGER,
			expectedQueried: []string{
				"originLER", "certificate", "certificate", "settlementGERUpdate", "l1InfoTreeIndexForGER",
			},
			resultOf: types.StepWaitL1SettledGER,
			result: &types.L1SettledGERResult{
				TxHash: settlementTxHash, SettlementBlockNumber: 400,
				HasVerifyBatchesTrustedAggregator: true, HasUpdateL1InfoTree: true,
			},
		},
		{
			// UpdateL1InfoTreeV2 did not fire, but the extra GER -> leaf lookup just resolved:
			// the step completes with the leaf index filled in, and moves the bridge on
			name:       "L2->L2 settlement confirmed via V1 only, leaf index resolved -> WaitingGERInjection",
			bridgeType: types.BridgeTypeL2ToL2,
			facts: fakeFacts{
				originLER:   originLER,
				certificate: settledCert,
				settlement: &types.L1SettledGERResult{
					TxHash: settlementTxHash, SettlementBlockNumber: 400,
					HasVerifyBatchesTrustedAggregator: true, HasUpdateL1InfoTree: true,
				},
				l1InfoTreeIndex: &settlementLeafIndex,
			},
			expectedStep: types.StepWaitingGERInjection,
			expectedQueried: []string{
				"originLER", "certificate", "certificate", "settlementGERUpdate",
				"l1InfoTreeIndexForGER", "injectedGERAtIndex",
			},
			resultOf: types.StepWaitL1SettledGER,
			result: &types.L1SettledGERResult{
				TxHash: settlementTxHash, SettlementBlockNumber: 400, L1InfoTreeIndex: &settlementLeafIndex,
				HasVerifyBatchesTrustedAggregator: true, HasUpdateL1InfoTree: true,
			},
		},
		{
			name:       "L1->L2 claimed",
			bridgeType: types.BridgeTypeL1ToL2,
			facts: fakeFacts{
				originGER: originGER, injectedGERAtIndex: injectedGER,
				l1InfoTreeIndexForBridge: &bridgeL1InfoTreeIndex,
				claimed:                  true, claim: claim,
			},
			expectedStep: types.StepClaimed,
			expectedQueried: []string{
				"originGER", "injectedGERAtIndex", "l1InfoTreeIndexForBridge", "isClaimed", "claimFor",
			},
		},
		{
			name:       "L1->L2 with GER update already done skips OriginGER",
			bridgeType: types.BridgeTypeL1ToL2,
			facts:      fakeFacts{},
			prevSteps: []BridgeStepPath{
				{
					Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone,
					ResultGerUpdate: &types.GERUpdateResult{
						L1InfoTreeIndex: originGERLeafIndex, GER: ger, BlockNumber: blockNumber,
					},
				},
				{Step: types.StepWaitingGERInjection, Status: types.StepStatusInProgress},
				{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusPending},
				{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
				{Step: types.StepClaimed, Status: types.StepStatusPending},
			},
			expectedStep:    types.StepWaitingGERInjection,
			expectedQueried: []string{"injectedGERAtIndex"},
		},
		{
			name:       "L2->L2 with every milestone done but the claim only queries isClaimed and claimFor",
			bridgeType: types.BridgeTypeL2ToL2,
			facts:      fakeFacts{claimed: true, claim: claim},
			prevSteps: []BridgeStepPath{
				{Step: types.StepWaitingLERUpdate, Status: types.StepStatusDone},
				{Step: types.StepPendingInclusion, Status: types.StepStatusDone},
				{Step: types.StepCertificatePending, Status: types.StepStatusDone},
				{Step: types.StepWaitingGERInjection, Status: types.StepStatusDone},
				{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusDone},
				{Step: types.StepWaitingClaim, Status: types.StepStatusInProgress},
				{Step: types.StepClaimed, Status: types.StepStatusPending},
			},
			expectedStep:    types.StepClaimed,
			expectedQueried: []string{"isClaimed", "claimFor"},
			resultOf:        types.StepClaimed,
			result:          claim,
		},
		{
			name:       "an in-progress step is still queried",
			bridgeType: types.BridgeTypeL2ToL1,
			facts:      fakeFacts{},
			prevSteps: []BridgeStepPath{
				{Step: types.StepWaitingLERUpdate, Status: types.StepStatusInProgress},
				{Step: types.StepPendingInclusion, Status: types.StepStatusPending},
				{Step: types.StepCertificatePending, Status: types.StepStatusPending},
				{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
				{Step: types.StepClaimed, Status: types.StepStatusPending},
			},
			expectedStep:    types.StepWaitingLERUpdate,
			expectedQueried: []string{"originLER"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tracking := newTracking(tc.bridgeType, tc.prevSteps, now)

			result, err := ResolveSteps(
				context.Background(), log.NewLoggerNil(), testResolvers(&tc.facts), &tc.facts, 0, tracking, now,
			)
			require.NoError(t, err)
			require.Equal(t, tc.expectedQueried, tc.facts.queried)

			idx := result.StepIndex()
			require.NotNil(t, idx)
			require.Equal(t, tc.expectedStep, result.AllSteps()[*idx].Step)

			if tc.resultOf != 0 || tc.result != nil {
				sp := result.AllSteps()[indexOfStep(result.AllSteps(), tc.resultOf)]
				require.Equal(t, tc.result, sp.Result())
			}

			if tc.facts.certificate != nil {
				if pIdx := indexOfStep(result.AllSteps(), types.StepPendingInclusion); pIdx >= 0 {
					if pi := result.AllSteps()[pIdx]; pi.Status == types.StepStatusDone {
						require.Equal(t, &types.PendingInclusionResult{
							CertificateID: tc.facts.certificate.CertificateID,
							NewLER:        tc.facts.certificate.NewLocalExitRoot,
							PreviousLER:   tc.facts.certificate.PreviousLocalExitRoot,
						}, pi.Result(), "PendingInclusion carries the certificate ID and LER transition once met")
					}
				}
			}
		})
	}
}

// TestResolveStepsClaimedNotIndexedYet pins the window between isClaimed() going true on-chain
// and the destination bridge service indexing the claim tx: StepWaitingClaim completes in this
// same call — its on-chain check needs nothing else — but StepClaimed, which still needs its own
// ClaimFor fact (nil here, i.e. not indexed yet), stays the current step instead of being
// auto-completed alongside it (see UpdateStep's doc, "including StepClaimed, which gets its own
// resolver call")
func TestResolveStepsClaimedNotIndexedYet(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	tracking := newTracking(types.BridgeTypeL2ToL2, []BridgeStepPath{
		{Step: types.StepWaitingLERUpdate, Status: types.StepStatusDone},
		{Step: types.StepPendingInclusion, Status: types.StepStatusDone},
		{Step: types.StepCertificatePending, Status: types.StepStatusDone},
		{Step: types.StepWaitingGERInjection, Status: types.StepStatusDone},
		{Step: types.StepWaitingClaim, Status: types.StepStatusInProgress},
		{Step: types.StepClaimed, Status: types.StepStatusPending},
	}, now)
	facts := fakeFacts{claimed: true} // isClaimed() -> true; ClaimFor (claim) left nil: not indexed yet

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts, 0, tracking, now)
	require.NoError(t, err)
	require.Equal(t, []string{"isClaimed", "claimFor"}, facts.queried)

	steps := result.AllSteps()
	waitingClaim := steps[indexOfStep(steps, types.StepWaitingClaim)]
	require.Equal(t, types.StepStatusDone, waitingClaim.Status, "on-chain isClaimed() is authoritative on its own")

	claimed := steps[indexOfStep(steps, types.StepClaimed)]
	require.Equal(t, types.StepStatusInProgress, claimed.Status, "still waiting on its own ClaimFor fact")
	require.Nil(t, claimed.Result(), "no claim tx indexed yet")

	idx := result.StepIndex()
	require.NotNil(t, idx)
	require.Equal(t, types.StepClaimed, steps[*idx].Step)
}

// terminallyFailedTracking returns a tracking snapshot stuck with StepWaitL1SettledGER already
// StepErrorPermanent, shared by the two TestResolveStepsOnTerminalStepError* tests below: one
// pins that its resolver is never called again regardless, the other that the claimed-bridge
// fallback can still rescue it (agglayer/aggkit#1836)
func terminallyFailedTracking(now time.Time) *TrackingData {
	permanentlyFailed := BridgeStepPath{
		Step: types.StepWaitL1SettledGER, Status: types.StepStatusError,
		Error: &types.ErrorStep{
			ErrorType:   types.StepErrorPermanent,
			Description: []string{ErrBadSettlementTx.Error()},
		},
	}
	return newTracking(types.BridgeTypeL2ToL1, []BridgeStepPath{
		{Step: types.StepWaitingLERUpdate, Status: types.StepStatusDone},
		{Step: types.StepPendingInclusion, Status: types.StepStatusDone},
		{Step: types.StepCertificatePending, Status: types.StepStatusDone},
		permanentlyFailed,
		{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusPending},
		{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
		{Step: types.StepClaimed, Status: types.StepStatusPending},
	}, now)
}

// TestResolveStepsOnTerminalStepErrorNeverRetriesItsResolver pins that ResolveSteps never calls
// a step's resolver again once it already failed for a reason retrying cannot fix
// (StepErrorPermanent): only the claimed-bridge fallback's IsClaimed check runs against it (see
// TestResolveStepsOnTerminalStepErrorIsRescuedWhenClaimed for when that succeeds); here it
// reports the bridge not claimed, so the snapshot comes back unchanged and no fact besides
// IsClaimed is ever queried — unlike TestResolveStepsErrors, which pins the same short-circuit
// for a milestone still unmet (ErrStepPending)
func TestResolveStepsOnTerminalStepErrorNeverRetriesItsResolver(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	tracking := terminallyFailedTracking(now)
	// facts that would let every remaining step succeed if its resolver were ever called,
	// proving it is not — only claimed stays false, so the fallback itself does not rescue it
	facts := fakeFacts{l1InfoTreeIndexForBridge: new(uint32), claim: &types.ClaimResult{ClaimTx: common.Hash{9}}}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts, 0, tracking, now)
	require.NoError(t, err)
	require.Equal(t, []string{"isClaimed"}, facts.queried,
		"only the claimed-bridge fallback's own check runs; no step resolver is ever called again")
	require.Equal(t, tracking.AllSteps(), result.AllSteps(), "the snapshot is returned unchanged")
}

// TestResolveStepsOnTerminalStepErrorIsRescuedWhenClaimed pins the other half of #1836: once the
// destination network confirms the claim, a step already stuck in StepErrorPermanent from an
// earlier call — not just one failing fresh this call — is still rescued by the claimed-bridge
// fallback, cascading the skip through every step still pending up to StepClaimed, which then
// resolves for real
func TestResolveStepsOnTerminalStepErrorIsRescuedWhenClaimed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	tracking := terminallyFailedTracking(now)
	claim := &types.ClaimResult{ClaimTx: common.Hash{9}}
	facts := fakeFacts{l1InfoTreeIndexForBridge: new(uint32), claimed: true, claim: claim}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts, 0, tracking, now)
	require.NoError(t, err)
	require.Equal(t, []string{"isClaimed", "claimFor"}, facts.queried,
		"WaitingClaim's own resolver is skipped over too, never called: it falls inside the skipped range")

	steps := result.AllSteps()
	for _, stepID := range []types.BridgeStep{types.StepWaitL1SettledGER, types.StepWaitingL1InfoLeafAvailable} {
		sp := steps[indexOfStep(steps, stepID)]
		require.Equal(t, types.StepStatusSkipped, sp.Status, "%s", stepID)
	}
	require.Equal(t, types.StepStatusDone, steps[indexOfStep(steps, types.StepWaitingClaim)].Status,
		"WaitingClaim's check is isClaimed() itself: Done, not skipped")
	settledGERStep := steps[indexOfStep(steps, types.StepWaitL1SettledGER)]
	require.Equal(t, types.StepErrorPermanent, settledGERStep.Error.ErrorType,
		"the step that actually failed keeps its own real error type, not StepErrorSkipped")
	require.Contains(t, settledGERStep.Error.Description[0], ErrBadSettlementTx.Error(),
		"the reason recorded when it originally failed, not a generic one")
	require.Nil(t, settledGERStep.StartDate, "Skipped means never actually verified, so no real span to report")
	require.Nil(t, settledGERStep.EndDate, "Skipped means never actually verified, so no real span to report")

	for _, stepID := range []types.BridgeStep{types.StepWaitingL1InfoLeafAvailable, types.StepWaitingClaim} {
		sp := steps[indexOfStep(steps, stepID)]
		require.Nil(t, sp.Error, "%s: never attempted, so no real error of its own to report", stepID)
		require.Nil(t, sp.StartDate, "%s: never attempted, so it never started", stepID)
		require.Nil(t, sp.EndDate, "%s: never attempted, so it never ended either", stepID)
	}

	claimedStep := steps[indexOfStep(steps, types.StepClaimed)]
	require.Equal(t, types.StepStatusDone, claimedStep.Status)
	require.Equal(t, claim, claimedStep.Result())

	// ResolveSteps alone never closes a tracking: the claim is not known final yet (#1970)
	require.Equal(t, types.TrackingStatusRunning, result.TrackingStatus())
	require.Equal(t, types.TrackerClaimStatusClaimed, result.ClaimStatus())
}

// TestResolveStepsSkipsOnAlreadyClaimed pins the fallback that lets a bridge finalize even when
// an intermediate step can never be verified (agglayer/aggkit#1836): once a step's resolver
// fails, ResolveSteps asks claimChecker.IsClaimed directly — independent of whatever historical
// fact that step could not check — and, since the destination network already confirms the
// claim here, marks the failing step and every other one still pending before StepClaimed as
// StepStatusSkipped instead of leaving the bridge stuck in TrackingStatusError. StepClaimed
// itself is never skipped: it still gets its own resolver call right after, and completes for
// real with the actual claim tx details
func TestResolveStepsSkipsOnAlreadyClaimed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	claim := &types.ClaimResult{ClaimTx: common.Hash{9}, BlockNumber: 500}
	factsErr := errors.New("origin GER event pruned from RPC history")

	tracking := newTracking(types.BridgeTypeL1ToL2, nil, now)
	facts := fakeFacts{originGERErr: factsErr, claimed: true, claim: claim}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts, 0, tracking, now)
	require.NoError(t, err)
	require.Equal(t, []string{"originGER", "isClaimed", "claimFor"}, facts.queried)

	steps := result.AllSteps()

	gerUpdate := steps[indexOfStep(steps, types.StepWaitingGERUpdate)]
	require.Equal(t, types.StepStatusSkipped, gerUpdate.Status, "the step that actually failed")
	require.Equal(t, types.StepErrorTransient, gerUpdate.Error.ErrorType,
		"keeps its own real error type, not StepErrorSkipped, since factsErr is a genuine transient failure")
	require.Contains(t, gerUpdate.Error.Description[0], factsErr.Error(), "keeps its own real failure as the reason")
	require.Equal(t, &now, gerUpdate.StartDate,
		"index 0's StartDate is the bridge's own creation moment (seeded by PendingPath), not a stale chained value — kept even when this step itself never verified its own milestone")
	require.Nil(t, gerUpdate.EndDate, "Skipped means never actually verified, so no real completion instant to report")

	waitingClaim := steps[indexOfStep(steps, types.StepWaitingClaim)]
	require.Equal(t, types.StepStatusDone, waitingClaim.Status, "WaitingClaim's check is isClaimed() itself")
	require.Nil(t, waitingClaim.EndDate, "the claim's own time belongs to StepClaimed")
	for _, stepID := range []types.BridgeStep{types.StepWaitingGERInjection, types.StepWaitingL1InfoLeafAvailable} {
		sp := steps[indexOfStep(steps, stepID)]
		require.Equal(t, types.StepStatusSkipped, sp.Status, "%s: never attempted, skipped alongside the failing step", stepID)
		require.Nil(t, sp.Error, "%s: never attempted, so no real error of its own to report", stepID)
		require.Nil(t, sp.StartDate, "%s: never attempted, so it never started", stepID)
		require.Nil(t, sp.EndDate, "%s: never attempted, so it never ended either", stepID)
	}

	claimed := steps[indexOfStep(steps, types.StepClaimed)]
	require.Equal(t, types.StepStatusDone, claimed.Status, "StepClaimed is resolved for real, never skipped")
	require.Equal(t, claim, claimed.Result())

	// ResolveSteps alone never closes a tracking: the claim is not known final yet (#1970)
	require.Equal(t, types.TrackingStatusRunning, result.TrackingStatus())
	require.Equal(t, types.TrackerClaimStatusClaimed, result.ClaimStatus())
}

// TestResolveStepsRedactsErrorBeforeClaimedSkipFallback pins that the ErrorStep built directly
// inside ResolveSteps' case err != nil branch (idxError, handed to trySkipToClaimed and, once
// the destination network confirms the claim, persisted verbatim by skipToClaimed as the failing
// step's own Error) behaves exactly like UpdateStep's own stepErr branches: the raw error stays in
// the in-memory Description (it is the string the tracker logs) and the client only ever sees the
// redacted form, produced by ErrorStep.MarshalJSON
func TestResolveStepsRedactsErrorBeforeClaimedSkipFallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	claim := &types.ClaimResult{ClaimTx: common.Hash{9}, BlockNumber: 500}

	tracking := newTracking(types.BridgeTypeL1ToL2, nil, now)
	facts := fakeFacts{originGERErr: errFakeUpdateStepWithURL, claimed: true, claim: claim}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts, 0, tracking, now)
	require.NoError(t, err)

	steps := result.AllSteps()
	gerUpdate := steps[indexOfStep(steps, types.StepWaitingGERUpdate)]
	require.Equal(t, types.StepStatusSkipped, gerUpdate.Status)
	require.Equal(t, []string{"origin GER: " + errFakeUpdateStepWithURL.Error()}, gerUpdate.Error.Description,
		"idxError's Description keeps the raw error in memory, for the logs")
	requireErrorStepRedactedOnTheWire(t, gerUpdate.Error,
		[]string{"origin GER: " + redactedFakeUpdateStepURL})
}

// requireErrorStepRedactedOnTheWire marshals e the way the REST and WebSocket responses do and
// asserts its description comes out as want, with neither a URL nor the raw host surviving.
// Redaction lives in types.ErrorStep.MarshalJSON, so this is where the client-facing guarantee for
// a step (or tx-level) error description is asserted.
func requireErrorStepRedactedOnTheWire(t *testing.T, e *types.ErrorStep, want []string) {
	t.Helper()

	data, err := json.Marshal(e)
	require.NoError(t, err)

	var wire struct {
		Description []string `json:"description"`
	}
	require.NoError(t, json.Unmarshal(data, &wire))
	require.Equal(t, want, wire.Description, "description served to the client")
	require.NotContains(t, string(data), "://")
	require.NotContains(t, string(data), "1.2.3.4")
}

func TestResolveStepsRecoversAfterResolverTimeout(t *testing.T) {
	t.Parallel()

	now := time.Now()
	tracking := newTracking(types.BridgeTypeL1ToL2, nil, now)
	claim := &types.ClaimResult{ClaimTx: common.Hash{9}}
	facts := fakeFacts{originGERWaitForContext: true, claimed: true, claim: claim}
	resolvers := testResolvers(&facts)

	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	failed, err := ResolveSteps(ctx, log.NewLoggerNil(), resolvers, &facts, 0, tracking, now)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, types.StepErrorTransient, failed.Error().ErrorType)
	require.Equal(t, []string{"originGER", "isClaimed"}, facts.queried)

	facts.queried = nil
	retryCtx, retryCancel := context.WithTimeout(t.Context(), time.Second)
	defer retryCancel()
	recovered, err := ResolveSteps(retryCtx, log.NewLoggerNil(), resolvers, &facts, 0, failed, now)
	require.NoError(t, err)
	require.Equal(t, []string{"isClaimed", "claimFor"}, facts.queried)
	require.Equal(t, types.StepStatusSkipped, recovered.AllSteps()[0].Status)
	require.Equal(t, types.StepErrorTransient, recovered.AllSteps()[0].Error.ErrorType,
		"keeps its own real error type, not StepErrorSkipped")
	require.Contains(t, recovered.AllSteps()[0].Error.Description[0], context.DeadlineExceeded.Error())
	require.Equal(t, types.TrackerClaimStatusClaimed, recovered.ClaimStatus())
	require.Equal(t, claim, recovered.AllSteps()[len(recovered.AllSteps())-1].Result())
}

// TestResolveStepsSkipDoesNotApplyWhenNotClaimed pins that the fallback changes nothing when the
// destination network does not (yet) confirm the claim: the failing step is recorded as a plain
// error exactly as it would be without the fallback, one extra IsClaimed call notwithstanding
func TestResolveStepsSkipDoesNotApplyWhenNotClaimed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	factsErr := errors.New("origin GER event pruned from RPC history")

	tracking := newTracking(types.BridgeTypeL1ToL2, nil, now)
	facts := fakeFacts{originGERErr: factsErr, claimed: false}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts, 0, tracking, now)
	require.ErrorIs(t, err, factsErr)

	steps := result.AllSteps()
	gerUpdate := steps[indexOfStep(steps, types.StepWaitingGERUpdate)]
	require.Equal(t, types.StepStatusError, gerUpdate.Status)
	require.Equal(t, types.StepErrorTransient, gerUpdate.Error.ErrorType)

	require.Equal(t, types.TrackingStatusRunning, result.TrackingStatus(), "still retried, not stuck as Error nor falsely Finished")
}

// TestResolveStepsNeverSkipsStepClaimed pins that the claimed-skip fallback never applies to
// StepClaimed itself: once the on-chain check (StepWaitingClaim) already confirms the bridge is
// claimed, StepClaimed always gets a real resolver call — if that keeps failing (e.g. the
// destination bridge-service never indexed a very old claim tx), it stays StepStatusError,
// retried on every tick, instead of being force-skipped without ever attempting to fetch its
// actual claim result
func TestResolveStepsNeverSkipsStepClaimed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	factsErr := errors.New("claim tx not indexed")
	tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
		{Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone},
		{Step: types.StepWaitingGERInjection, Status: types.StepStatusDone},
		{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusDone},
		{Step: types.StepWaitingClaim, Status: types.StepStatusDone},
		{Step: types.StepClaimed, Status: types.StepStatusInProgress},
	}, now)
	facts := fakeFacts{claimed: true, claimErr: factsErr}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts, 0, tracking, now)
	require.ErrorIs(t, err, factsErr)
	require.Equal(t, []string{"claimFor"}, facts.queried,
		"IsClaimed is never consulted again: the fallback never applies to StepClaimed itself")

	steps := result.AllSteps()
	claimed := steps[indexOfStep(steps, types.StepClaimed)]
	require.Equal(t, types.StepStatusError, claimed.Status)
	require.Equal(t, types.StepErrorTransient, claimed.Error.ErrorType)
}

func TestResolveStepsErrors(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	originLER := &types.LERUpdateResult{NetworkID: 1, LER: common.Hash{2}, BlockNumber: 200}
	settlementTxHash := common.Hash{4}
	settledCertBlockNumber := uint64(400)
	settledCertBlockTimestamp := uint64(1700000400)
	settledCert := &types.CertificateInclusionData{
		CertificateData: types.CertificateData{
			Status: agglayertypes.Settled, SettlementTxHash: &settlementTxHash,
			BlockNumber: &settledCertBlockNumber, BlockTimestamp: &settledCertBlockTimestamp,
		},
	}
	settlementLeafIndex := uint32(7)
	settlementResult := &types.L1SettledGERResult{
		TxHash: settlementTxHash, L1InfoTreeIndex: &settlementLeafIndex,
		HasVerifyBatchesTrustedAggregator: true, HasUpdateL1InfoTree: true,
	}
	factsErr := errors.New("source down")
	bridgeL1InfoTreeIndex := uint32(9)

	testCases := []struct {
		name         string
		bridgeType   types.BridgeType
		facts        fakeFacts
		expectedErr  string
		expectedStep types.BridgeStep
	}{
		{
			name:         "origin GER error",
			bridgeType:   types.BridgeTypeL1ToL2,
			facts:        fakeFacts{originGERErr: factsErr},
			expectedErr:  "origin GER",
			expectedStep: types.StepWaitingGERUpdate,
		},
		{
			name:         "origin LER error",
			bridgeType:   types.BridgeTypeL2ToL1,
			facts:        fakeFacts{originLERErr: factsErr},
			expectedErr:  "origin LER",
			expectedStep: types.StepWaitingLERUpdate,
		},
		{
			name:         "certificate error",
			bridgeType:   types.BridgeTypeL2ToL1,
			facts:        fakeFacts{originLER: originLER, certificateErr: factsErr},
			expectedErr:  "certificate",
			expectedStep: types.StepPendingInclusion,
		},
		{
			name:       "injected GER error",
			bridgeType: types.BridgeTypeL1ToL2,
			facts: fakeFacts{
				originGER:             &types.GERData{GER: &common.Hash{1}, BlockNumber: new(uint64)},
				injectedGERAtIndexErr: factsErr,
			},
			expectedErr:  "injected GER",
			expectedStep: types.StepWaitingGERInjection,
		},
		{
			name:       "settlement GER update error",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER:     originLER,
				certificate:   settledCert,
				settlementErr: factsErr,
			},
			expectedErr:  "settlement GER update",
			expectedStep: types.StepWaitL1SettledGER,
		},
		{
			name:       "claim status error",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER:                originLER,
				certificate:              settledCert,
				settlement:               settlementResult,
				l1InfoTreeIndexForBridge: &bridgeL1InfoTreeIndex,
				claimedErr:               factsErr,
			},
			expectedErr:  "claim status",
			expectedStep: types.StepWaitingClaim,
		},
		{
			name:       "claim info error",
			bridgeType: types.BridgeTypeL2ToL1,
			facts: fakeFacts{
				originLER:                originLER,
				certificate:              settledCert,
				settlement:               settlementResult,
				l1InfoTreeIndexForBridge: &bridgeL1InfoTreeIndex,
				claimed:                  true,
				claimErr:                 factsErr,
			},
			expectedErr:  "claim info",
			expectedStep: types.StepClaimed,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tracking := newTracking(tc.bridgeType, nil, now)

			result, err := ResolveSteps(
				context.Background(), log.NewLoggerNil(), testResolvers(&tc.facts), &tc.facts, 0, tracking, now,
			)
			require.ErrorIs(t, err, factsErr)
			require.ErrorContains(t, err, tc.expectedErr)

			// any step resolved earlier this same tick (e.g. "certificate error": LER resolves
			// before Certificate fails) stays Done — only the step whose resolver actually
			// failed is marked, so retries are counted against it, not whatever was current at
			// entry
			idx := indexOfStep(result.AllSteps(), tc.expectedStep)
			require.GreaterOrEqual(t, idx, 0)
			errStep := result.AllSteps()[idx]
			require.Equal(t, types.StepStatusError, errStep.Status)
			require.NotNil(t, errStep.Error)
			require.Equal(t, types.StepErrorTransient, errStep.Error.ErrorType)
			require.Equal(t, 1, errStep.Error.RetryCount)
			require.Contains(t, errStep.Error.Description[0], tc.expectedErr)

			for i, sp := range result.AllSteps() {
				switch {
				case i == idx:
					continue
				case i < idx:
					require.Equal(t, types.StepStatusDone, sp.Status, "steps resolved earlier this tick stay Done")
				default:
					require.Equal(t, tracking.AllSteps()[i], sp, "steps not yet reached stay untouched")
				}
			}
		})
	}
}

func TestUpdateStep(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	t.Run("no progress and no error returns the same snapshot", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, nil, t1)
		result := UpdateStep(tracking, 0, nil, false, nil, t2, nil)

		require.Same(t, tracking, result)
	})

	t.Run("completing a step closes it and opens the next one", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, nil, t1)
		gerUpdate := &types.GERUpdateResult{GER: common.Hash{1}, BlockNumber: 100}
		advanced := UpdateStep(tracking, 0, gerUpdate, true, nil, t2, nil)

		steps := advanced.AllSteps()
		require.Equal(t, []BridgeStepPath{
			{
				Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone,
				StartDate: &t1, EndDate: &t2, ResultGerUpdate: gerUpdate,
			},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusInProgress, StartDate: &t2},
			{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, steps)
	})

	t.Run("completing WaitingClaim opens Claimed as InProgress, not auto-completed", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone, EndDate: &t1},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusDone, EndDate: &t1},
			{Step: types.StepWaitingClaim, Status: types.StepStatusInProgress, StartDate: &t1},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 2, nil, true, nil, t2, nil)

		last := advanced.AllSteps()[len(advanced.AllSteps())-1]
		require.Equal(t, types.StepClaimed, last.Step)
		require.Equal(t, types.StepStatusInProgress, last.Status, "Claimed now needs its own resolver call to complete")
		require.Equal(t, &t2, last.StartDate)
		require.Nil(t, last.EndDate)
	})

	t.Run("a successful check clears a previous transient error even without progress", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{
				Step: types.StepWaitingGERUpdate, Status: types.StepStatusError, StartDate: &t1,
				Error: &types.ErrorStep{ErrorType: types.StepErrorTransient, RetryCount: 2},
			},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, false, nil, t2, nil)

		require.NotSame(t, tracking, advanced, "the error clearing must be recorded")
		require.Nil(t, advanced.AllSteps()[0].Error)
		require.Equal(t, types.StepStatusInProgress, advanced.AllSteps()[0].Status)
		require.Equal(t, &t1, advanced.AllSteps()[0].StartDate, "the step's original start time is preserved")
	})

	t.Run("attaches a result even though the step is not complete yet", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL2ToL1, []BridgeStepPath{
			{Step: types.StepWaitingLERUpdate, Status: types.StepStatusDone, EndDate: &t1},
			{Step: types.StepPendingInclusion, Status: types.StepStatusDone, EndDate: &t1},
			{Step: types.StepCertificatePending, Status: types.StepStatusInProgress, StartDate: &t1},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		cert := &types.CertificateData{Status: agglayertypes.Pending}
		advanced := UpdateStep(tracking, 2, cert, false, nil, t2, nil)

		require.NotSame(t, tracking, advanced)
		sp := advanced.AllSteps()[2]
		require.Equal(t, types.StepStatusInProgress, sp.Status, "still waiting, not complete")
		require.Equal(t, cert, sp.Result(), "the current (unsettled) certificate is visible while waiting")
		require.Equal(t, &t1, sp.StartDate, "unaffected by the result update")
	})

	t.Run("no progress once the same result has already been recorded", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL2ToL1, []BridgeStepPath{
			{Step: types.StepWaitingLERUpdate, Status: types.StepStatusDone, EndDate: &t1},
			{Step: types.StepPendingInclusion, Status: types.StepStatusDone, EndDate: &t1},
			{
				Step: types.StepCertificatePending, Status: types.StepStatusInProgress, StartDate: &t1,
				ResultCertificateData: &types.CertificateData{Status: agglayertypes.Pending},
			},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		result := UpdateStep(tracking, 2, &types.CertificateData{Status: agglayertypes.Pending}, false, nil, t2, nil)

		require.Same(t, tracking, result, "an equal result is not a change worth republishing")
	})

	t.Run("a non-nil stepErr marks the step as failed instead of completing it", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{Step: types.StepWaitingGERUpdate, Status: types.StepStatusInProgress, StartDate: &t1},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, true, errFakeUpdateStep, t2, nil)

		sp := advanced.AllSteps()[0]
		require.Equal(t, types.StepStatusError, sp.Status, "stepErr takes over regardless of complete")
		require.NotNil(t, sp.Error)
		require.Equal(t, types.StepErrorTransient, sp.Error.ErrorType)
		require.Equal(t, 1, sp.Error.RetryCount)
		require.Equal(t, []string{errFakeUpdateStep.Error()}, sp.Error.Description)
	})

	t.Run("a repeated stepErr accumulates onto the previous retry count and description", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{
				Step: types.StepWaitingGERUpdate, Status: types.StepStatusError, StartDate: &t1,
				Error: &types.ErrorStep{
					ErrorType: types.StepErrorTransient, RetryCount: 1,
					Description: []string{errFakeUpdateStep.Error()},
				},
			},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, false, errFakeUpdateStep, t2, nil)

		sp := advanced.AllSteps()[0]
		require.Equal(t, 2, sp.Error.RetryCount)
		require.Equal(t, []string{errFakeUpdateStep.Error(), errFakeUpdateStep.Error()}, sp.Error.Description)
	})

	t.Run("a stepErr embedding a backend URL is stored raw and redacted on the wire", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{Step: types.StepWaitingGERUpdate, Status: types.StepStatusInProgress, StartDate: &t1},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, false, errFakeUpdateStepWithURL, t2, nil)

		sp := advanced.AllSteps()[0]
		require.Equal(t, 1, sp.Error.RetryCount)
		require.Equal(t, []string{errFakeUpdateStepWithURL.Error()}, sp.Error.Description)
		requireErrorStepRedactedOnTheWire(t, sp.Error, []string{redactedFakeUpdateStepURL})

		// a second failure appends a second entry, RetryCount keeps counting
		advancedAgain := UpdateStep(advanced, 0, nil, false, errFakeUpdateStepWithURL, t2, nil)
		spAgain := advancedAgain.AllSteps()[0]
		require.Equal(t, 2, spAgain.Error.RetryCount)
		require.Equal(t,
			[]string{errFakeUpdateStepWithURL.Error(), errFakeUpdateStepWithURL.Error()},
			spAgain.Error.Description)
		requireErrorStepRedactedOnTheWire(t, spAgain.Error,
			[]string{redactedFakeUpdateStepURL, redactedFakeUpdateStepURL})
	})

	t.Run("a repeated stepErr caps Description to the most recent maxErrorDescriptions, RetryCount keeps counting", func(t *testing.T) {
		t.Parallel()

		existing := make([]string, maxErrorDescriptions)
		for i := range existing {
			existing[i] = fmt.Sprintf("attempt %d", i)
		}
		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{
				Step: types.StepWaitingGERUpdate, Status: types.StepStatusError, StartDate: &t1,
				Error: &types.ErrorStep{
					ErrorType: types.StepErrorTransient, RetryCount: maxErrorDescriptions,
					Description: existing,
				},
			},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, false, errFakeUpdateStep, t2, nil)

		sp := advanced.AllSteps()[0]
		require.Equal(t, maxErrorDescriptions+1, sp.Error.RetryCount, "RetryCount is never trimmed")
		require.Len(t, sp.Error.Description, maxErrorDescriptions, "Description is trimmed to the most recent entries")
		require.Equal(t, existing[1:], sp.Error.Description[:maxErrorDescriptions-1],
			"the oldest entry is dropped, the rest shift down")
		require.Equal(t, errFakeUpdateStep.Error(), sp.Error.Description[maxErrorDescriptions-1],
			"the newest entry is kept last")
	})

	t.Run("a stepErr wrapped as Permanent marks the step StepErrorPermanent with no retry count", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{Step: types.StepWaitingGERUpdate, Status: types.StepStatusInProgress, StartDate: &t1},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, false, Permanent(errFakeUpdateStep), t2, nil)

		sp := advanced.AllSteps()[0]
		require.Equal(t, types.StepStatusError, sp.Status)
		require.NotNil(t, sp.Error)
		require.Equal(t, types.StepErrorPermanent, sp.Error.ErrorType)
		require.Equal(t, 0, sp.Error.RetryCount)
		require.Equal(t, []string{errFakeUpdateStep.Error()}, sp.Error.Description)
	})

	t.Run("a Permanent stepErr embedding a backend URL is redacted before being stored in Description", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{Step: types.StepWaitingGERUpdate, Status: types.StepStatusInProgress, StartDate: &t1},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, false, Permanent(errFakeUpdateStepWithURL), t2, nil)

		sp := advanced.AllSteps()[0]
		require.Equal(t, types.StepErrorPermanent, sp.Error.ErrorType)
		require.Equal(t, []string{errFakeUpdateStepWithURL.Error()}, sp.Error.Description)
		requireErrorStepRedactedOnTheWire(t, sp.Error, []string{redactedFakeUpdateStepURL})
	})

	t.Run("a repeated Permanent stepErr does not accumulate onto a previous transient history", func(t *testing.T) {
		t.Parallel()

		tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
			{
				Step: types.StepWaitingGERUpdate, Status: types.StepStatusError, StartDate: &t1,
				Error: &types.ErrorStep{
					ErrorType: types.StepErrorTransient, RetryCount: 3,
					Description: []string{errFakeUpdateStep.Error(), errFakeUpdateStep.Error(), errFakeUpdateStep.Error()},
				},
			},
			{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
			{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
			{Step: types.StepClaimed, Status: types.StepStatusPending},
		}, t1)

		advanced := UpdateStep(tracking, 0, nil, false, Permanent(errFakeUpdateStep), t2, nil)

		sp := advanced.AllSteps()[0]
		require.Equal(t, types.StepErrorPermanent, sp.Error.ErrorType)
		require.Equal(t, 0, sp.Error.RetryCount, "nothing will retry a permanent step, so the count resets")
		require.Equal(t, []string{errFakeUpdateStep.Error()}, sp.Error.Description)
	})

	t.Run(
		"a plain stepErr on an already-permanently-failed step does not downgrade it to transient",
		func(t *testing.T) {
			t.Parallel()

			// nothing stops ResolveSteps from calling this step's resolver again once it already
			// failed permanently (currentStepIndex only checks Done, not Error) — a later poll
			// returning a plain, non-Permanent-wrapped error (e.g. a transient RPC hiccup while
			// re-checking an already-doomed fact) must not resurrect the step as merely
			// StepErrorTransient: TrackingStatus/ClaimStatus would then misreport it as
			// Running/Pending even though the step will never complete
			tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
				{
					Step: types.StepWaitingGERUpdate, Status: types.StepStatusError, StartDate: &t1,
					Error: &types.ErrorStep{
						ErrorType:   types.StepErrorPermanent,
						Description: []string{"settlement tx receipt does not carry required events"},
					},
				},
				{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
				{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
				{Step: types.StepClaimed, Status: types.StepStatusPending},
			}, t1)

			advanced := UpdateStep(tracking, 0, nil, false, errFakeUpdateStep, t2, nil)

			sp := advanced.AllSteps()[0]
			require.Equal(t, types.StepStatusError, sp.Status)
			require.Equal(t, types.StepErrorPermanent, sp.Error.ErrorType, "the terminal ErrorType is preserved")
			require.Equal(t, 1, sp.Error.RetryCount, "the occurrence is still counted")
			require.Equal(t, []string{
				"settlement tx receipt does not carry required events", errFakeUpdateStep.Error(),
			}, sp.Error.Description, "the occurrence is still recorded onto the existing history")
		},
	)

	t.Run(
		"a stepErr embedding a backend URL appended onto an already-terminal step is redacted",
		func(t *testing.T) {
			t.Parallel()

			tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
				{
					Step: types.StepWaitingGERUpdate, Status: types.StepStatusError, StartDate: &t1,
					Error: &types.ErrorStep{
						ErrorType:   types.StepErrorPermanent,
						Description: []string{"settlement tx receipt does not carry required events"},
					},
				},
				{Step: types.StepWaitingGERInjection, Status: types.StepStatusPending},
				{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
				{Step: types.StepClaimed, Status: types.StepStatusPending},
			}, t1)

			advanced := UpdateStep(tracking, 0, nil, false, errFakeUpdateStepWithURL, t2, nil)

			sp := advanced.AllSteps()[0]
			require.Equal(t, types.StepErrorPermanent, sp.Error.ErrorType, "the terminal ErrorType is preserved")
			require.Equal(t, 1, sp.Error.RetryCount)
			require.Equal(t, []string{
				"settlement tx receipt does not carry required events", errFakeUpdateStepWithURL.Error(),
			}, sp.Error.Description)
			requireErrorStepRedactedOnTheWire(t, sp.Error, []string{
				"settlement tx receipt does not carry required events", redactedFakeUpdateStepURL,
			})
		},
	)
}

// TestCertificateResolverSkipsWaypoints pins that a certificate observed already Settled, with
// PendingInclusion still current, completes both PendingInclusion (a plain waypoint, dated, no
// result) and CertificatePending itself (dated, carrying the settled certificate) in the same
// call — querying Certificate twice, once per step, since PendingInclusionResolver and
// CertificatePendingResolver each fetch it independently
func TestCertificateResolverSkipsWaypoints(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	tracking := newTracking(types.BridgeTypeL2ToL1, []BridgeStepPath{
		{Step: types.StepWaitingLERUpdate, Status: types.StepStatusDone, EndDate: &t1},
		{Step: types.StepPendingInclusion, Status: types.StepStatusInProgress, StartDate: &t1},
		{Step: types.StepCertificatePending, Status: types.StepStatusPending},
		{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
		{Step: types.StepClaimed, Status: types.StepStatusPending},
	}, t1)

	settledBlockNumber := uint64(400)
	settledBlockTimestamp := uint64(1700000400)
	cert := &types.CertificateInclusionData{
		CertificateData: types.CertificateData{
			CertificateID: common.Hash{9}, Status: agglayertypes.Settled,
			BlockNumber: &settledBlockNumber, BlockTimestamp: &settledBlockTimestamp,
		},
	}
	facts := &fakeFacts{certificate: cert}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(facts), facts, 0, tracking, t2)
	require.NoError(t, err)
	require.Equal(t, []string{"certificate", "certificate", "isClaimed"}, facts.queried)

	settledAt := blockTime(settledBlockTimestamp)

	steps := result.AllSteps()
	require.Equal(t, types.StepStatusDone, steps[1].Status, "PendingInclusion skipped straight through")
	require.Equal(t, &t2, steps[1].EndDate, "PendingInclusion has no deterministic value of its own")
	require.Equal(t, &types.PendingInclusionResult{CertificateID: cert.CertificateID}, steps[1].Result())
	require.Equal(t, types.StepStatusDone, steps[2].Status)
	require.Equal(t, settledAt, steps[2].EndDate, "the settlement tx's own block timestamp, not now")
	require.Equal(t, &cert.CertificateData, steps[2].Result())
	require.Equal(t, types.StepStatusInProgress, steps[3].Status, "WaitingClaim opens next")
	require.Equal(t, settledAt, steps[3].StartDate, "chained from CertificatePending's own deterministic EndDate")
}

// TestStepResolverEndDate pins, resolver by resolver, which steps carry a deterministic on-chain
// EndDate of their own (per the analysis in agglayer/aggkit#1840) and which fall back to nil —
// UpdateStep then stamps now instead. A zero BlockTimestamp is treated the same as "not resolved
// yet" (see blockTime), matching every fixture elsewhere in this file that never bothers to set
// it when it is not the point of the test
func TestStepResolverEndDate(t *testing.T) {
	t.Parallel()

	ts := uint64(1700000400)
	at := blockTime(ts)

	testCases := []struct {
		name     string
		resolver StepResolver
		result   any
		expected *time.Time
	}{
		{
			name:     "WaitingGERUpdate: the GER update's own L1 block timestamp",
			resolver: &WaitingGERUpdateResolver{},
			result:   &types.GERUpdateResult{BlockTimestamp: ts},
			expected: at,
		},
		{
			name:     "WaitingGERUpdate: zero BlockTimestamp -> nil",
			resolver: &WaitingGERUpdateResolver{},
			result:   &types.GERUpdateResult{},
			expected: nil,
		},
		{
			name:     "WaitingLERUpdate: the LER update's own block timestamp",
			resolver: &WaitingLERUpdateResolver{},
			result:   &types.LERUpdateResult{BlockNumber: 200, BlockTimestamp: ts},
			expected: at,
		},
		{
			name:     "WaitingLERUpdate: zero BlockTimestamp -> nil",
			resolver: &WaitingLERUpdateResolver{},
			result:   &types.LERUpdateResult{BlockNumber: 200},
			expected: nil,
		},
		{
			name:     "PendingInclusion: an Agglayer-side fact, no block of its own",
			resolver: &PendingInclusionResolver{},
			result:   &types.PendingInclusionResult{},
			expected: nil,
		},
		{
			name:     "CertificatePending: the settlement tx's own L1 block timestamp",
			resolver: &CertificatePendingResolver{},
			result:   &types.CertificateData{BlockTimestamp: &ts},
			expected: at,
		},
		{
			name:     "CertificatePending: not settled yet -> nil",
			resolver: &CertificatePendingResolver{},
			result:   &types.CertificateData{},
			expected: nil,
		},
		{
			name:     "WaitL1SettledGER: the VerifyBatchesTrustedAggregator block timestamp",
			resolver: &WaitL1SettledGERResolver{},
			result:   &types.L1SettledGERResult{SettlementBlockTimestamp: ts},
			expected: at,
		},
		{
			name:     "WaitingGERInjection: the actual L2 injection block timestamp",
			resolver: &WaitingGERInjectionResolver{},
			result:   &types.InjectedGERResult{L2InjectedGER: &types.InjectedL2GERBlock{BlockTimestamp: &ts}},
			expected: at,
		},
		{
			name:     "WaitingGERInjection: L2InjectedGER not reported yet -> nil, never L1InfoTreeLeaf's own (#1818)",
			resolver: &WaitingGERInjectionResolver{},
			result:   &types.InjectedGERResult{L1InfoTreeLeaf: types.InjectedGERL1Leaf{BlockTimestamp: ts}},
			expected: nil,
		},
		{
			name:     "WaitingL1InfoLeafAvailable: just an index, no block of its own",
			resolver: &WaitingL1InfoLeafAvailableResolver{},
			result:   &types.L1InfoLeafAvailableResult{},
			expected: nil,
		},
		{
			name:     "WaitingClaim: no result of its own, the next step produces it",
			resolver: &WaitingClaimResolver{},
			result:   nil,
			expected: nil,
		},
		{
			name:     "Claimed: the claim tx's own destination block timestamp",
			resolver: &ClaimedResolver{},
			result:   &types.ClaimResult{BlockTimestamp: ts},
			expected: at,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.expected, tc.resolver.EndDate(tc.result))
		})
	}
}

// TestStepResolverWarning pins that only WaitingGERInjectionResolver ever has anything to
// report here — every other resolver's EndDate either has a deterministic value or falls back
// to now with no partial-failure mode worth explaining, so Warning stays nil unconditionally
func TestStepResolverWarning(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name     string
		resolver StepResolver
		result   any
		expected *string
	}{
		{name: "WaitingGERUpdate: nothing to report", resolver: &WaitingGERUpdateResolver{}, result: &types.GERUpdateResult{}},
		{name: "WaitingLERUpdate: nothing to report", resolver: &WaitingLERUpdateResolver{}, result: &types.LERUpdateResult{}},
		{name: "PendingInclusion: nothing to report", resolver: &PendingInclusionResolver{}, result: &types.PendingInclusionResult{}},
		{name: "CertificatePending: nothing to report", resolver: &CertificatePendingResolver{}, result: &types.CertificateData{}},
		{name: "WaitL1SettledGER: nothing to report", resolver: &WaitL1SettledGERResolver{}, result: &types.L1SettledGERResult{}},
		{
			name:     "WaitingL1InfoLeafAvailable: nothing to report",
			resolver: &WaitingL1InfoLeafAvailableResolver{}, result: &types.L1InfoLeafAvailableResult{},
		},
		{name: "WaitingClaim: nothing to report", resolver: &WaitingClaimResolver{}, result: nil},
		{name: "Claimed: nothing to report", resolver: &ClaimedResolver{}, result: &types.ClaimResult{}},
		{
			name:     "WaitingGERInjection: no L2InjectionWarning of its own -> nil",
			resolver: &WaitingGERInjectionResolver{},
			result:   &types.InjectedGERResult{},
		},
		{
			name:     "WaitingGERInjection: surfaces its own L2InjectionWarning",
			resolver: &WaitingGERInjectionResolver{},
			result:   &types.InjectedGERResult{L2InjectionWarning: "no L2GlobalExitRootAddress configured for network 81"},
			expected: strPtr("no L2GlobalExitRootAddress configured for network 81"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.expected, tc.resolver.Warning(tc.result))
		})
	}
}

func strPtr(s string) *string { return &s }

// TestStepResolverStartDate pins the two exceptions to "every step's StartDate simply chains
// from the previous step's EndDate": the first step of any path, whose beginning is the bridge's
// own creation (info.BlockTimestamp), and StepClaimed, whose own milestone is itself a
// point-in-time fact worth its own StartDate rather than whatever WaitingClaim's on-chain check
// happened to be chained in with. Every other resolver returns nil unconditionally
func TestStepResolverStartDate(t *testing.T) {
	t.Parallel()

	ts := uint64(1700000400)
	at := blockTime(ts)
	info := &BridgeInfo{BlockTimestamp: ts}

	testCases := []struct {
		name     string
		resolver StepResolver
		info     *BridgeInfo
		result   any
		expected *time.Time
	}{
		{
			name:     "WaitingGERUpdate: the origin deposit's own block timestamp",
			resolver: &WaitingGERUpdateResolver{},
			info:     info,
			expected: at,
		},
		{
			name:     "WaitingLERUpdate: the origin deposit's own block timestamp",
			resolver: &WaitingLERUpdateResolver{},
			info:     info,
			expected: at,
		},
		{
			name:     "PendingInclusion: chains from the previous step instead",
			resolver: &PendingInclusionResolver{},
			info:     info,
			expected: nil,
		},
		{
			name:     "WaitingClaim: chains from the previous step instead",
			resolver: &WaitingClaimResolver{},
			info:     info,
			expected: nil,
		},
		{
			name:     "Claimed: the same point-in-time fact as its own EndDate",
			resolver: &ClaimedResolver{},
			info:     &BridgeInfo{},
			result:   &types.ClaimResult{BlockTimestamp: ts},
			expected: at,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.expected, tc.resolver.StartDate(tc.info, tc.result))
		})
	}
}

// TestResolveStepsChainsDeterministicDates walks an L1->L2 bridge all the way to StepClaimed in
// one ResolveSteps call, pinning that the resulting timeline is built entirely from on-chain
// facts rather than the tick's own now: each step's EndDate is its own deterministic value where
// one exists, every step's StartDate chains from the step before it's own EndDate, and
// StepClaimed's StartDate is overridden with its own claim tx timestamp instead of whatever it
// was chained in with (agglayer/aggkit#1840)
func TestResolveStepsChainsDeterministicDates(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	depositedAt := uint64(1700000000)
	claimedAt := uint64(1700000400)

	ger := common.Hash{1}
	blockNumber := uint64(100)
	originGER := &types.GERData{NetworkID: 0, GER: &ger, BlockNumber: &blockNumber}
	injectedGER := &types.GERData{NetworkID: 2, GER: &common.Hash{1}}
	bridgeL1InfoTreeIndex := uint32(9)
	claim := &types.ClaimResult{ClaimTx: common.Hash{3}, BlockNumber: 300, BlockTimestamp: claimedAt}

	info := &BridgeInfo{BlockTimestamp: depositedAt}
	facts := &fakeFacts{
		originGER:                originGER,
		injectedGERAtIndex:       injectedGER,
		l1InfoTreeIndexForBridge: &bridgeL1InfoTreeIndex,
		claimed:                  true,
		claim:                    claim,
	}
	resolvers := testResolvers(facts)

	steps := PendingPath(types.BridgeTypeL1ToL2, info, resolvers, now)
	tracking := NewTrackingData(resolveStepsTestID, TrackingBridgeTx{Info: info}, steps)

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), resolvers, facts, 0, tracking, now)
	require.NoError(t, err)

	all := result.AllSteps()
	gerUpdate := all[indexOfStep(all, types.StepWaitingGERUpdate)]
	require.Equal(t, blockTime(depositedAt), gerUpdate.StartDate, "the origin deposit's own block, not now")
	require.Equal(t, now, *gerUpdate.EndDate, "no BlockTimestamp fixture set here -> falls back to now")

	injection := all[indexOfStep(all, types.StepWaitingGERInjection)]
	require.Equal(t, gerUpdate.EndDate, injection.StartDate, "chained from WaitingGERUpdate's own EndDate")

	claimed := all[indexOfStep(all, types.StepClaimed)]
	require.Equal(t, types.StepStatusDone, claimed.Status)
	require.Equal(t, blockTime(claimedAt), claimed.StartDate,
		"overridden with the claim tx's own timestamp, not chained from WaitingClaim")
	require.Equal(t, blockTime(claimedAt), claimed.EndDate)
}

// TestResolveStepsChainsDeterministicDatesL2Origin mirrors
// TestResolveStepsChainsDeterministicDates for an L2-originated path, pinning that
// WaitingLERUpdate's own EndDate is the LER update's own block timestamp (LERSource.OriginLER
// reads it back at the bridge's own origin block, so it costs nothing extra to report — see
// LERUpdateResult's own doc) and that PendingInclusion, which has no deterministic value of its
// own, chains its StartDate from it instead of now
func TestResolveStepsChainsDeterministicDatesL2Origin(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	depositedAt := uint64(1700000000)
	lerUpdatedAt := uint64(1700000100)

	originLER := &types.LERUpdateResult{NetworkID: 1, LER: common.Hash{2}, BlockNumber: 200, BlockTimestamp: lerUpdatedAt}
	info := &BridgeInfo{BlockTimestamp: depositedAt}
	facts := &fakeFacts{originLER: originLER}
	resolvers := testResolvers(facts)

	steps := PendingPath(types.BridgeTypeL2ToL1, info, resolvers, now)
	tracking := NewTrackingData(resolveStepsTestID, TrackingBridgeTx{Info: info}, steps)

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), resolvers, facts, 0, tracking, now)
	require.NoError(t, err)

	all := result.AllSteps()
	lerUpdate := all[indexOfStep(all, types.StepWaitingLERUpdate)]
	require.Equal(t, blockTime(depositedAt), lerUpdate.StartDate, "the origin deposit's own block, not now")
	require.Equal(t, blockTime(lerUpdatedAt), lerUpdate.EndDate, "the LER update's own block timestamp, not now")

	inclusion := all[indexOfStep(all, types.StepPendingInclusion)]
	require.Equal(t, lerUpdate.EndDate, inclusion.StartDate, "chained from WaitingLERUpdate's own EndDate")
}

// TestResolveStepsAttachesWarningOnDoneStep pins agglayer/aggkit#1840's follow-up: a step that
// completes normally (Status stays Done) but whose resolver could not fully resolve some
// optional deterministic data of its own (here, StepWaitingGERInjection's L2 injection block —
// see WaitingGERInjectionResolver.Warning) carries that reason as its own Error, ErrorType
// StepErrorWarning — informational only, never read as a failure by TrackingStatus/ClaimStatus
func TestResolveStepsAttachesWarningOnDoneStep(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC)
	ger := common.Hash{1}
	reason := "no L2GlobalExitRootAddress configured for network 1"

	tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
		{
			Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone,
			ResultGerUpdate: &types.GERUpdateResult{L1InfoTreeIndex: 5},
		},
		{Step: types.StepWaitingGERInjection, Status: types.StepStatusInProgress},
		{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusPending},
		{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
		{Step: types.StepClaimed, Status: types.StepStatusPending},
	}, now)
	facts := &fakeFacts{
		injectedGERAtIndex: &types.GERData{GER: &ger, L2InjectionUnresolvedReason: reason},
	}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(facts), facts, 0, tracking, now)
	require.NoError(t, err)

	injection := result.AllSteps()[indexOfStep(result.AllSteps(), types.StepWaitingGERInjection)]
	require.Equal(t, types.StepStatusDone, injection.Status, "completed normally despite the warning")
	require.NotNil(t, injection.Error)
	require.Equal(t, types.StepErrorWarning, injection.Error.ErrorType)
	require.Equal(t, []string{reason}, injection.Error.Description)

	require.Equal(t, types.StepStatusInProgress, result.AllSteps()[indexOfStep(result.AllSteps(), types.StepWaitingL1InfoLeafAvailable)].Status,
		"the bridge keeps moving forward, unaffected by the warning")
	require.Equal(t, types.TrackingStatusRunning, result.TrackingStatus(), "a warning never reads as a failure")
}

// pendingInjectionTracking returns an L1->L2 tracking whose StepWaitingGERInjection is the
// current step, open since pendingSince: the state of agglayer/aggkit#2020, where the destination's
// bridge service has not indexed the GER injection yet (fakeFacts.injectedGERAtIndex left nil
// makes its resolver answer ErrStepPending)
func pendingInjectionTracking(pendingSince time.Time) *TrackingData {
	created := pendingSince.Add(-time.Minute)
	return newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
		{
			Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone, StartDate: &created, EndDate: &pendingSince,
			ResultGerUpdate: &types.GERUpdateResult{L1InfoTreeIndex: originGERLeafCount - 1},
		},
		{Step: types.StepWaitingGERInjection, Status: types.StepStatusInProgress, StartDate: &pendingSince},
		{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusPending},
		{Step: types.StepWaitingClaim, Status: types.StepStatusPending},
		{Step: types.StepClaimed, Status: types.StepStatusPending},
	}, pendingSince)
}

// TestResolveStepsPendingStepSkipsOnAlreadyClaimed pins agglayer/aggkit#2020: the current step is
// only pending (the tracker's own source has not seen its milestone yet), but the destination
// network already reports the bridge claimed. The pending step and every one before StepClaimed
// are Skipped, exactly as the error path does, and StepClaimed is opened and resolved for real
func TestResolveStepsPendingStepSkipsOnAlreadyClaimed(t *testing.T) {
	t.Parallel()

	pendingSince := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	now := pendingSince.Add(10 * time.Second)

	t.Run("claim record already indexed", func(t *testing.T) {
		t.Parallel()

		claim := &types.ClaimResult{ClaimTx: common.Hash{9}, BlockNumber: 500}
		facts := fakeFacts{claimed: true, claim: claim}
		tracking := pendingInjectionTracking(pendingSince)

		result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
			time.Minute, tracking, now)
		require.NoError(t, err)
		require.Equal(t, []string{"injectedGERAtIndex", "isClaimed", "claimFor"}, facts.queried)

		steps := result.AllSteps()
		require.Equal(t, tracking.AllSteps()[0], steps[0], "a step already Done is left untouched")
		require.Equal(t, types.StepStatusDone, steps[indexOfStep(steps, types.StepWaitingClaim)].Status,
			"WaitingClaim's check is isClaimed() itself")
		for _, stepID := range []types.BridgeStep{
			types.StepWaitingGERInjection, types.StepWaitingL1InfoLeafAvailable,
		} {
			sp := steps[indexOfStep(steps, stepID)]
			require.Equal(t, types.StepStatusSkipped, sp.Status, "%s", stepID)
			require.Nil(t, sp.Error, "%s: a pending step never failed, there is no error to report", stepID)
			require.Nil(t, sp.StartDate, "%s", stepID)
			require.Nil(t, sp.EndDate, "%s: never verified, so no completion instant", stepID)
			require.Nil(t, sp.Result(), "%s", stepID)
		}
		claimed := steps[indexOfStep(steps, types.StepClaimed)]
		require.Equal(t, types.StepStatusDone, claimed.Status, "StepClaimed is resolved for real, never skipped")
		require.Equal(t, claim, claimed.Result())
		require.Equal(t, types.TrackerClaimStatusClaimed, result.ClaimStatus())
		require.Equal(t, types.TrackingStatusRunning, result.TrackingStatus(), "the claim is not known final yet")
	})

	t.Run("claim record not indexed yet", func(t *testing.T) {
		t.Parallel()

		// the bridge service that has not indexed the injection has not indexed the claim either
		facts := fakeFacts{claimed: true}
		tracking := pendingInjectionTracking(pendingSince)

		result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
			time.Minute, tracking, now)
		require.NoError(t, err)
		require.Equal(t, []string{"injectedGERAtIndex", "isClaimed", "claimFor"}, facts.queried)

		steps := result.AllSteps()
		require.Equal(t, types.StepStatusSkipped, steps[indexOfStep(steps, types.StepWaitingGERInjection)].Status)
		claimed := steps[indexOfStep(steps, types.StepClaimed)]
		require.Equal(t, types.StepStatusInProgress, claimed.Status, "opened, waiting for its claim record")
		require.Equal(t, &now, claimed.StartDate)
		require.Nil(t, claimed.Result())
		require.Equal(t, types.StepClaimed, steps[*result.StepIndex()].Step)
		require.Equal(t, types.TrackerClaimStatusClaimed, result.ClaimStatus(),
			"claimed on-chain: reported claimed while the claim record is not indexed yet")
	})
}

// TestResolveStepsPendingStepNotClaimedStaysPending pins that the pending-step claim check changes
// nothing when the destination does not report the bridge claimed, or when the check itself
// fails: the step stays pending, and a failed check is never surfaced as a step error
func TestResolveStepsPendingStepNotClaimedStaysPending(t *testing.T) {
	t.Parallel()

	pendingSince := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	now := pendingSince.Add(10 * time.Second)

	for name, facts := range map[string]fakeFacts{
		"not claimed":      {claimed: false},
		"isClaimed errors": {claimedErr: errors.New("destination RPC unreachable")},
		// an answer that comes with an error is never trusted
		"isClaimed errors with true": {claimed: true, claimedErr: errors.New("destination RPC unreachable")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tracking := pendingInjectionTracking(pendingSince)
			result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
				time.Minute, tracking, now)
			require.NoError(t, err, "a failed claim check is not an error of the step")
			require.Equal(t, []string{"injectedGERAtIndex", "isClaimed"}, facts.queried)
			require.Same(t, tracking, result, "nothing to record: still pending, exactly as before")

			injection := result.AllSteps()[indexOfStep(result.AllSteps(), types.StepWaitingGERInjection)]
			require.Equal(t, types.StepStatusInProgress, injection.Status)
			require.Nil(t, injection.Error)
			require.Equal(t, types.TrackerClaimStatusPending, result.ClaimStatus())
		})
	}
}

// TestResolveStepsPendingStepClaimCheckEveryCall pins that, with a pendingClaimCheckTimeout, the
// claim of a bridge whose current step is pending is asked on every call, from the very first one
// (the ClaimChecker's shared cache bounds the on-chain cost, see bridgetracker.ClaimStateCache),
// and never without it
func TestResolveStepsPendingStepClaimCheckEveryCall(t *testing.T) {
	t.Parallel()

	pendingSince := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := pendingInjectionTracking(pendingSince)

	resolveAt := func(pendingClaimCheckTimeout time.Duration, now time.Time) []string {
		facts := fakeFacts{claimed: false}
		result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
			pendingClaimCheckTimeout, tracking, now)
		require.NoError(t, err)
		require.Same(t, tracking, result)
		return facts.queried
	}
	unchecked := []string{"injectedGERAtIndex"}
	checked := []string{"injectedGERAtIndex", "isClaimed"}

	require.Equal(t, checked, resolveAt(time.Minute, pendingSince), "just opened")
	require.Equal(t, checked, resolveAt(time.Minute, pendingSince.Add(10*time.Second)), "next tick")
	require.Equal(t, checked, resolveAt(time.Minute, pendingSince.Add(20*time.Second)), "and the next one")
	require.Equal(t, unchecked, resolveAt(0, pendingSince.Add(24*time.Hour)), "disabled")
}

// TestResolveStepsPendingWaitingClaimMakesNoExtraClaimCheck pins that StepWaitingClaim, whose own
// resolver is the isClaimed() call, is never asked twice in the same call
func TestResolveStepsPendingWaitingClaimMakesNoExtraClaimCheck(t *testing.T) {
	t.Parallel()

	pendingSince := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
		{Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone},
		{Step: types.StepWaitingGERInjection, Status: types.StepStatusDone},
		{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusDone},
		{Step: types.StepWaitingClaim, Status: types.StepStatusInProgress, StartDate: &pendingSince},
		{Step: types.StepClaimed, Status: types.StepStatusPending},
	}, pendingSince)
	facts := fakeFacts{claimed: false}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
		time.Minute, tracking, pendingSince.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, []string{"isClaimed"}, facts.queried, "only the resolver's own call")
	require.Same(t, tracking, result)
}

// TestResolveStepsPendingStepClaimedNeverSkipped pins that a pending StepClaimed (claimed on-chain,
// its record not indexed yet) is never touched by the pending-step claim check
func TestResolveStepsPendingStepClaimedNeverSkipped(t *testing.T) {
	t.Parallel()

	pendingSince := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	tracking := newTracking(types.BridgeTypeL1ToL2, []BridgeStepPath{
		{Step: types.StepWaitingGERUpdate, Status: types.StepStatusDone},
		{Step: types.StepWaitingGERInjection, Status: types.StepStatusDone},
		{Step: types.StepWaitingL1InfoLeafAvailable, Status: types.StepStatusDone},
		{Step: types.StepWaitingClaim, Status: types.StepStatusDone},
		{Step: types.StepClaimed, Status: types.StepStatusInProgress, StartDate: &pendingSince},
	}, pendingSince)
	facts := fakeFacts{claimed: true}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
		time.Minute, tracking, pendingSince.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, []string{"claimFor"}, facts.queried)
	require.Same(t, tracking, result)
}

// TestResolveStepsRecordedErrorThenPendingChecksClaimOnce pins that a call which already made the
// claim check for a recorded step error does not make it again when the retried resolver then
// answers pending: one isClaimed() call per ResolveSteps call at most
func TestResolveStepsRecordedErrorThenPendingChecksClaimOnce(t *testing.T) {
	t.Parallel()

	pendingSince := time.Date(2026, 12, 4, 8, 23, 47, 0, time.UTC)
	steps := append([]BridgeStepPath(nil), pendingInjectionTracking(pendingSince).AllSteps()...)
	steps[1].Status = types.StepStatusError
	steps[1].Error = &types.ErrorStep{
		ErrorType: types.StepErrorTransient, RetryCount: 1, Description: []string{"bridge service unavailable"},
	}
	tracking := newTracking(types.BridgeTypeL1ToL2, steps, pendingSince)
	facts := fakeFacts{claimed: false}

	result, err := ResolveSteps(context.Background(), log.NewLoggerNil(), testResolvers(&facts), &facts,
		time.Minute, tracking, pendingSince.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, []string{"isClaimed", "injectedGERAtIndex"}, facts.queried)

	injection := result.AllSteps()[1]
	require.Equal(t, types.StepStatusInProgress, injection.Status, "the retry answered: the recorded error is cleared")
	require.Nil(t, injection.Error)
}

func TestBlockTime_NotAResolvedTimestamp(t *testing.T) {
	require.Nil(t, blockTime(0))
	require.Nil(t, blockTime(math.MaxInt64+1))
	require.Equal(t, time.Unix(math.MaxInt64, 0).UTC(), *blockTime(math.MaxInt64))
}
