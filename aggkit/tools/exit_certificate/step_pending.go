package exit_certificate

import (
	"context"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"

	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/bridgesyncerlite"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

// Leaf types of the bridge leaves the PENDING_CLAIMS step keeps.
const (
	pendingLeafTypeAsset   uint8 = 0
	pendingLeafTypeMessage uint8 = 1
)

// PendingBridge is an L2→L1 bridge (asset, leafType 0, or message, leafType 1) emitted before the
// exit certificate that has not been claimed on L1. It is not part of the certificate's bridge_exits
// (it belongs to a previously settled certificate), but its leaf is in the local exit tree, so it is
// provable against the certificate's NewLocalExitRoot. Metadata is the raw bridge metadata (what
// claimAsset / claimMessage need).
type PendingBridge struct {
	DepositCount       uint32         `json:"depositCount"`
	BlockNumber        uint64         `json:"blockNumber"`
	LeafType           uint8          `json:"leafType"`
	OriginNetwork      uint32         `json:"originNetwork"`
	OriginAddress      common.Address `json:"originAddress"`
	DestinationNetwork uint32         `json:"destinationNetwork"`
	DestinationAddress common.Address `json:"destinationAddress"`
	Amount             *big.Int       `json:"amount"`
	Metadata           hexutil.Bytes  `json:"metadata"`
	TxHash             common.Hash    `json:"txHash"`
}

// RunStepPending lists the L2→L1 bridges emitted before the exit certificate that are still unclaimed
// on L1: the assets and, only with options.pendingClaimMessages, the messages.
//
// Approach:
//  1. Read every leaf of the local exit tree DB written by Step G2 (genesis→targetBlock bridges
//     followed by the certificate's exits). The last gResult.BridgeExitCount leaves belong to the
//     certificate and are skipped: the claimer already serves them.
//  2. Keep the assets (leaf_type=0) destined to L1 (destination_network=0) and, with
//     options.pendingClaimMessages, the messages (leaf_type=1) too. A message is claimed with
//     claimMessage, which the claimer serves through its API v2. The option is off by default: the first
//     mainnet run listed assets only, and the default keeps that output.
//  3. Call isClaimed(depositCount, l2NetworkId) on the L1 bridge for each one and keep the unclaimed
//     (claimAsset and claimMessage share the claimed bitmap).
func RunStepPending(
	ctx context.Context, cfg *Config, dbPath string, gResult *StepGResult,
) ([]PendingBridge, error) {
	log.Info("═══════════════════════════════════════════")
	log.Info(" STEP PENDING_CLAIMS — Unclaimed pre-certificate L2→L1 bridges")
	log.Info("═══════════════════════════════════════════")

	if cfg.L1RPCURL == "" {
		return nil, fmt.Errorf("step pending_claims requires l1RpcUrl in parameters")
	}

	// G2 returns early (no tree DB, NewLocalExitRoot=EmptyLER) when the certificate has no bridge exits,
	// so there is neither a DB to read nor a root the pre-certificate leaves could be proven against.
	// Fail explicitly instead of opening (and creating) an empty DB and reporting "nothing pending".
	if gResult.BridgeExitCount == 0 {
		return nil, fmt.Errorf("the certificate has no bridge exits: step g builds no local exit tree, so the " +
			"pre-certificate bridges cannot be listed or proven against its NewLocalExitRoot")
	}
	if _, statErr := os.Stat(dbPath); statErr != nil {
		return nil, fmt.Errorf("local exit tree DB %q not found (run step g first): %w", dbPath, statErr)
	}

	syncer, err := bridgesyncerlite.New(ctx, bridgesyncerlite.Config{DBPath: dbPath}, nil)
	if err != nil {
		return nil, fmt.Errorf("open local exit tree DB %q: %w", dbPath, err)
	}
	bridges, err := syncer.GetBridges(ctx)
	if closeErr := syncer.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, fmt.Errorf("read bridges from %q: %w", dbPath, err)
	}

	withMessages := cfg.Options.PendingClaimMessages
	if withMessages {
		log.Info("Mode: assets and messages (options.pendingClaimMessages=true)")
	} else {
		log.Info("Mode: assets only (options.pendingClaimMessages=false): messages are not listed")
	}

	candidates, err := selectPendingCandidates(bridges, gResult.BridgeExitCount, withMessages)
	if err != nil {
		return nil, err
	}
	log.Infof("Local exit tree: %d leaves, %d pre-certificate exits to L1 to check (%d messages)",
		len(bridges), len(candidates), countPendingMessages(candidates))

	claimedSet, err := checkClaimedOnL1(ctx, cfg, candidates)
	if err != nil {
		return nil, fmt.Errorf("check isClaimed on L1: %w", err)
	}
	pending := filterPendingBridges(candidates, claimedSet)
	log.Infof("Already claimed on L1: %d, pending: %d (%d messages)",
		len(claimedSet), len(pending), countPendingMessages(pending))
	return pending, nil
}

// pendingDBPath is the local exit tree DB Step PENDING_CLAIMS reads: the one Step G2 wrote.
func pendingDBPath(dir string) string {
	return filepath.Join(dir, fileStepGLiteDB)
}

// selectPendingCandidates returns, ordered by deposit count, the asset bridges to L1 (and, when
// withMessages, the message bridges to L1 too) among the leaves emitted before the certificate.
// certificateExits is the number of leaves the certificate appended at the end of the tree
// (StepGResult.BridgeExitCount).
func selectPendingCandidates(
	bridges []bridgesyncerlite.BridgeLeaf, certificateExits uint64, withMessages bool,
) ([]PendingBridge, error) {
	if certificateExits > uint64(len(bridges)) {
		return nil, fmt.Errorf("the certificate has %d bridge exits but the local exit tree has only %d leaves "+
			"(run step g first)", certificateExits, len(bridges))
	}
	preCertificate := uint64(len(bridges)) - certificateExits

	candidates := make([]PendingBridge, 0)
	for i := range bridges {
		b := &bridges[i]
		if uint64(b.DepositCount) >= preCertificate {
			continue
		}
		if b.DestinationNetwork != 0 {
			continue
		}
		isMessage := withMessages && b.LeafType == pendingLeafTypeMessage
		if b.LeafType != pendingLeafTypeAsset && !isMessage {
			continue
		}
		candidates = append(candidates, PendingBridge{
			DepositCount:       b.DepositCount,
			BlockNumber:        b.BlockNum,
			LeafType:           b.LeafType,
			OriginNetwork:      b.OriginNetwork,
			OriginAddress:      b.OriginAddress,
			DestinationNetwork: b.DestinationNetwork,
			DestinationAddress: b.DestinationAddress,
			Amount:             b.Amount,
			Metadata:           b.Metadata,
			TxHash:             b.TxHash,
		})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].DepositCount < candidates[j].DepositCount })
	return candidates, nil
}

// countPendingMessages returns how many of the bridges are messages (leaf_type=1).
func countPendingMessages(bridges []PendingBridge) int {
	n := 0
	for i := range bridges {
		if bridges[i].LeafType == pendingLeafTypeMessage {
			n++
		}
	}
	return n
}

// checkClaimedOnL1 calls isClaimed(depositCount, l2NetworkId) on the L1 bridge for each candidate
// and returns the set of claimed deposit counts. The bridge computes
// globalIndex = leafIndex + sourceBridgeNetwork * 2^32, and a rollup's leaves are claimed with
// sourceBridgeNetwork = its network id.
func checkClaimedOnL1(
	ctx context.Context, cfg *Config, candidates []PendingBridge,
) (map[uint32]struct{}, error) {
	if len(candidates) == 0 {
		return map[uint32]struct{}{}, nil
	}

	deposits := make([]L1Deposit, len(candidates))
	calls := make([]RPCCall, len(candidates))
	for i, c := range candidates {
		deposits[i] = L1Deposit{DepositCount: c.DepositCount}
		calls[i] = RPCCall{
			Method: "eth_call",
			Params: []any{
				map[string]string{
					"to":   cfg.L1BridgeAddress.Hex(),
					"data": encodeIsClaimed(c.DepositCount, cfg.L2NetworkID),
				},
				"latest",
			},
		}
	}

	results, err := concurrentBatchRPC(
		ctx, cfg.L1RPCURL, calls, cfg.Options.RPCBatchSize, cfg.Options.ConcurrencyLimit,
		"L1 RPC/isClaimed",
	)
	if err != nil {
		return nil, fmt.Errorf("batch isClaimed: %w", err)
	}
	return parseClaimedResults(results, deposits)
}

// filterPendingBridges drops the candidates whose deposit count is in claimedSet.
func filterPendingBridges(candidates []PendingBridge, claimedSet map[uint32]struct{}) []PendingBridge {
	pending := make([]PendingBridge, 0)
	for _, c := range candidates {
		if _, claimed := claimedSet[c.DepositCount]; !claimed {
			pending = append(pending, c)
		}
	}
	return pending
}
