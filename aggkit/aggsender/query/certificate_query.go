package query

import (
	"context"
	"fmt"
	"math/big"

	"github.com/agglayer/aggkit/aggkit/agglayer"
	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	"github.com/agglayer/aggkit/aggkit/aggsender/converters"
	"github.com/agglayer/aggkit/aggkit/aggsender/types"
	claimsynctypes "github.com/agglayer/aggkit/aggkit/claimsync/types"
	"github.com/ethereum/go-ethereum/common"
)

var _ types.CertificateQuerier = (*certificateQuerier)(nil)

// certificateQuerier handles querying for certificate ranges
// settled and pending certificates
type certificateQuerier struct {
	l2BridgeSyncer     types.L2BridgeSyncer
	l2ClaimSyncer      claimsynctypes.ClaimSyncer
	aggchainFEPQuerier types.AggchainFEPRollupQuerier
	agglayerClient     agglayer.AgglayerClientInterface
	initialLER         common.Hash
}

func NewCertificateQuerier(
	bridgeSyncer types.L2BridgeSyncer,
	l2ClaimSyncer claimsynctypes.ClaimSyncer,
	aggchainFEPQuerier types.AggchainFEPRollupQuerier,
	agglayerClient agglayer.AgglayerClientInterface,
	initialLER common.Hash,
) types.CertificateQuerier {
	return &certificateQuerier{
		l2BridgeSyncer:     bridgeSyncer,
		l2ClaimSyncer:      l2ClaimSyncer,
		aggchainFEPQuerier: aggchainFEPQuerier,
		agglayerClient:     agglayerClient,
		initialLER:         initialLER,
	}
}

// GetSettledBlocksFromCertHeader queries each of the three block number sources independently
// using the provided certificate header.
// A failure in one source is recorded in the corresponding error field without
// stopping the other queries.
func (c *certificateQuerier) GetSettledBlocksFromCertHeader(ctx context.Context,
	cert *agglayertypes.CertificateHeader) types.SettledBlocks {
	var result types.SettledBlocks

	if cert != nil {
		// 1. Latest settled bridge exit block (from NewLocalExitRoot)
		result.LastBridgeExitBlock, result.LastBridgeExitBlockErr = c.getBlockNumFromLER(ctx, cert.NewLocalExitRoot)
		if result.LastBridgeExitBlockErr != nil {
			result.LastBridgeExitBlockErr = fmt.Errorf(
				"failed to resolve the bridge exit block number for NewLocalExitRoot %s: %w",
				cert.NewLocalExitRoot.String(), result.LastBridgeExitBlockErr)
		}

		// 2. Latest settled imported bridge exit block (from agglayer network state)
		networkState, err := c.agglayerClient.GetNetworkInfo(ctx, cert.NetworkID)
		if err != nil {
			result.LastImportedBridgeExitBlockErr = fmt.Errorf(
				"failed to get latest settled imported bridge exit from agglayer: %w", err)
		} else if settledIBE := networkState.SettledImportedBridgeExit; settledIBE != nil {
			result.SettledImportedBridgeExit = settledIBE
			result.LastImportedBridgeExitBlock, result.LastImportedBridgeExitBlockErr =
				c.getBlockNumFromGlobalIndex(ctx, settledIBE.GlobalIndex, settledIBE.BridgeExitHash)
			if result.LastImportedBridgeExitBlockErr != nil {
				result.LastImportedBridgeExitBlockErr = fmt.Errorf(
					"failed to resolve the block number for last imported bridge exit %s: %w",
					settledIBE.GlobalIndex.String(), result.LastImportedBridgeExitBlockErr)
			}
		}
	}

	// 3. Last settled L2 block number from aggchain FEP contract (0 for PP networks)
	result.LastSettledL2BlockNum, result.LastSettledL2BlockNumErr = c.getLastSettledFEPBlock()
	if result.LastSettledL2BlockNumErr != nil {
		result.LastSettledL2BlockNumErr = fmt.Errorf(
			"failed to get last settled L2 block: %w", result.LastSettledL2BlockNumErr)
	}

	return result
}

// GetLastSettledCertificateToBlock determines the highest block number up to which
// certificates have been settled by examining three sources of settlement data.
//
// The method validates that the provided certificate is in Settled status, then
// calculates the maximum block number from:
// 1. The latest settled bridge exit block (from NewLocalExitRoot if present)
// 2. The latest settled imported bridge exit block (from agglayer)
// 3. The last settled L2 block number (from aggchain FEP contract)
//
// Parameters:
//   - ctx: Context for cancellation and timeouts
//   - cert: Certificate header that must be in Settled status
//
// Returns:
//   - uint64: The highest block number representing the last settled certificate boundary
//   - error: If certificate is not settled or any query operation fails
//
// The returned block number represents the safe boundary up to which all
// certificates can be considered settled across all relevant settlement mechanisms.
func (c *certificateQuerier) GetLastSettledCertificateToBlock(
	ctx context.Context,
	cert *agglayertypes.CertificateHeader) (uint64, error) {
	// even if previous certificate is nil (when this is the beginning of the network)
	// we need to return a valid last settled block number
	// because FEP networks can start from a non-zero block
	if cert != nil && cert.Status != agglayertypes.Settled {
		return 0, fmt.Errorf("certificate %s is not settled", cert.String())
	}

	blocks := c.GetSettledBlocksFromCertHeader(ctx, cert)

	return blocks.LatestBlock()
}

// GetNewCertificateToBlock determines the new certificate To block based on the
// NewLocalExitRoot and the last imported bridge exit block.
func (c *certificateQuerier) GetNewCertificateToBlock(
	ctx context.Context,
	cert *agglayertypes.Certificate) (uint64, error) {
	var (
		lastBridgeExitBlock         uint64
		lastImportedBridgeExitBlock uint64
		err                         error
	)

	// if NewLER is not the first empty LER, it means that the certificate
	// or certificate before it had bridge exits, so we can use it to
	// to determine the last bridge exit block
	lastBridgeExitBlock, err = c.getBlockNumFromLER(ctx, cert.NewLocalExitRoot)
	if err != nil {
		return 0, fmt.Errorf("failed to resolve the bridge exit block number for NewLocalExitRoot %s: %w",
			cert.NewLocalExitRoot.String(), err)
	}

	if len(cert.ImportedBridgeExits) > 0 {
		// if there are imported bridge exits, we can use the last one to determine the new certificate to block
		lastImportedBridgeExit := cert.ImportedBridgeExits[len(cert.ImportedBridgeExits)-1]
		lastImportedBridgeExitBlock, err = c.getBlockNumFromGlobalIndex(
			ctx, lastImportedBridgeExit.GlobalIndex.ToBigInt(), lastImportedBridgeExit.BridgeExit.Hash())
		if err != nil {
			return 0, fmt.Errorf("failed to resolve the block number for last imported bridge exit %s: %w",
				lastImportedBridgeExit.GlobalIndex.String(), err)
		}
	}

	return max(lastBridgeExitBlock, lastImportedBridgeExitBlock), nil
}

// CalculateCertificateType determines the type of certificate.
// If AggchainData is present, the type is inferred from its variant (PP or FEP).
// Otherwise, it is derived from the last block number in certificate
func (c *certificateQuerier) CalculateCertificateType(
	cert *agglayertypes.Certificate, certToBlock uint64,
) types.CertificateType {
	switch cert.AggchainData.(type) {
	case *agglayertypes.AggchainDataSignature:
		// AggchainDataSignature → PP type
		return types.CertificateTypePP
	case *agglayertypes.AggchainDataMultisig:
		// AggchainDataMultisig → PP type
		return types.CertificateTypePP
	case *agglayertypes.AggchainDataProof:
		// AggchainDataProof → FEP type
		return types.CertificateTypeFEP
	case *agglayertypes.AggchainDataMultisigWithProof:
		// AggchainDataMultisigWithProof → FEP type
		return types.CertificateTypeFEP
	}

	// no AggchainData → fallback on block-based logic
	return c.CalculateCertificateTypeFromToBlock(certToBlock)
}

// CalculateCertificateTypeFromToBlock determines the type of certificate based on the provided ToBlock number
func (c *certificateQuerier) CalculateCertificateTypeFromToBlock(certToBlock uint64) types.CertificateType {
	if c.aggchainFEPQuerier.IsFEP() {
		// if we are in a FEP network, we can determine the type based on the start of the FEP
		if certToBlock < c.aggchainFEPQuerier.StartL2Block() {
			// if the certificate is for a block before the start of the FEP, it is a PP certificate
			return types.CertificateTypePP
		}
		// otherwise, it is a FEP certificate
		return types.CertificateTypeFEP
	}

	return types.CertificateTypePP // Default to PP if not in FEP mode
}

func (c *certificateQuerier) getBlockNumFromLER(ctx context.Context, localExitRoot common.Hash) (uint64, error) {
	if localExitRoot == c.initialLER {
		return 0, nil // Initial LER means no bridge exits, so return 0
	}

	exitRoot, err := c.l2BridgeSyncer.GetExitRootByHash(ctx, localExitRoot)
	if err != nil {
		return 0, fmt.Errorf("failed to get local exit root by hash %s: %w",
			localExitRoot.String(), err)
	}

	return exitRoot.BlockNum, nil
}

func (c *certificateQuerier) getBlockNumFromGlobalIndex(
	ctx context.Context, globalIndex *big.Int, bridgeExitHash common.Hash) (uint64, error) {
	claims, err := c.l2ClaimSyncer.GetClaimsByGlobalIndex(ctx, globalIndex)
	if err != nil {
		return 0, fmt.Errorf("failed to get claim(s) by global index %s: %w", globalIndex.String(), err)
	}

	for _, claim := range claims {
		ibe, err := converters.ConvertToImportedBridgeExitWithoutClaimData(claim)
		if err != nil {
			return 0, fmt.Errorf("failed to convert claim to imported bridge exit: %w", err)
		}

		if ibe.BridgeExit.Hash() == bridgeExitHash {
			// Found the claim with the matching bridge exit hash
			return claim.BlockNum, nil
		}
	}

	// If no claim matches the bridge exit hash, return an error
	return 0, fmt.Errorf("no claim found for bridge exit hash %s", bridgeExitHash.String())
}

// getLastSettledFEPBlock retrieves the last settled L2 block number from the aggchain FEP contract.
func (c *certificateQuerier) getLastSettledFEPBlock() (uint64, error) {
	lastSettledL2BlockNum, err := c.aggchainFEPQuerier.GetLastSettledL2Block()
	if err != nil {
		return 0, fmt.Errorf("failed to get last settled L2 block: %w", err)
	}

	if lastSettledL2BlockNum == 0 {
		// if the last settled L2 block is zero, it means we do not have any settled blocks
		// on the FEP contract, so we return the starting block of the FEP
		return c.aggchainFEPQuerier.StartL2Block(), nil
	}

	return lastSettledL2BlockNum, nil
}
