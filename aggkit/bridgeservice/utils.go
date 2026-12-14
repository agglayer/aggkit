package bridgeservice

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strconv"

	bridgetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	claimsynctypes "github.com/agglayer/aggkit/aggkit/claimsync/types"
	"github.com/agglayer/aggkit/aggkit/l1infotreesync"
	"github.com/ethereum/go-ethereum/common"
	"github.com/gin-gonic/gin"
)

const (
	// DefaultPageSize is the default number of records to be fetched
	DefaultPageSize = uint32(20)
	// MaxPageSize is the maximum number of records to be fetched
	MaxPageSize = 200
	// DefaultPage is the default page number to be used when fetching records
	DefaultPage = uint32(1)
	// MaxNetworkIDs is the maximum number of network IDs allowed in a single request
	MaxNetworkIDs = 5

	// maxGlobalIndexDigits is the maximum number of decimal digits of a global_index
	// query parameter. The largest valid global index (see maxGlobalIndex) has 20 digits.
	maxGlobalIndexDigits = 20
	// maxAmountDigits is the maximum number of decimal digits of an amount query
	// parameter. 2^256-1 has 78 digits.
	maxAmountDigits = 78
)

var (
	// maxGlobalIndex is the largest valid global index: the mainnet flag (bit 64)
	// plus a 32-bit deposit count, i.e. 2^64 + 2^32 - 1. Rollup-origin indexes
	// (rollup index in bits 32-63, deposit count in bits 0-31) are all below it.
	maxGlobalIndex = new(big.Int).Sub(
		new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 64), new(big.Int).Lsh(big.NewInt(1), 32)), //nolint:mnd
		big.NewInt(1),
	)
	// maxAmount is the largest value of a uint256, 2^256 - 1.
	maxAmount = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)) //nolint:mnd
)

// validatePaginationParams validates the page number and page size
func validatePaginationParams(pageNumber, pageSize uint32) error {
	if pageNumber == 0 {
		return bridgesync.ErrInvalidPageNumber
	}

	if pageSize == 0 {
		return bridgesync.ErrInvalidPageSize
	}

	if pageSize > MaxPageSize {
		return fmt.Errorf("page size must be less than or equal to %d", MaxPageSize)
	}

	return nil
}

type UintParam interface {
	~uint32 | ~uint64
}

// parseUintQuery parses a uint32 or uint64 query parameter from the request context.
// If the parameter is mandatory and not present or invalid, it returns an error.
// If the parameter is optional, it returns the default value if not provided or invalid.
func parseUintQuery[T UintParam](c *gin.Context, key string, mandatory bool, defaultVal T) (T, error) {
	paramStr := c.Query(key)
	if paramStr == "" {
		if mandatory {
			return 0, fmt.Errorf("%s is mandatory", key)
		}
		return defaultVal, nil
	}

	param64, err := strconv.ParseUint(paramStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s parameter: %w", key, err)
	}

	var result T
	switch any(result).(type) {
	case uint32:
		if param64 > uint64(^uint32(0)) {
			return 0, fmt.Errorf("%s value out of range for uint32", key)
		}
		result = T(uint32(param64))
	case uint64:
		result = T(param64)
	default:
		return 0, fmt.Errorf("unsupported type for %s", key)
	}

	return result, nil
}

// parseOptionalAddressQuery returns the raw value of an optional hex address query parameter.
// An absent or empty parameter returns "", meaning that no filter was requested.
// A non-empty value that is not a hex address returns an error, so that a malformed
// filter is rejected instead of being silently dropped.
// The bridgesync syncers apply the same check to their address arguments (GetBridgesPaged to
// fromAddress and txnSender, GetTokenMappings to originTokenAddress), so a caller other than the handlers still
// cannot get an unfiltered page back: keep both checks in step.
func parseOptionalAddressQuery(c *gin.Context, key string) (string, error) {
	paramStr := c.Query(key)
	if paramStr != "" && !common.IsHexAddress(paramStr) {
		return "", fmt.Errorf("invalid %s parameter, it should be a hex address", key)
	}

	return paramStr, nil
}

// parseBigIntQuery parses the global_index query parameter from the request context.
// Returns nil if the parameter is not provided (empty string).
// Returns an error if the parameter is provided but is not a valid global index:
// it must be an unsigned decimal integer without leading zeros, of at most
// maxGlobalIndexDigits digits and not above maxGlobalIndex.
func parseBigIntQuery(c *gin.Context) (*big.Int, error) {
	paramStr := c.Query(globalIndexParam)
	if paramStr == "" {
		return nil, nil
	}

	globalIndex, err := parseBoundedUnsignedDecimal(paramStr, maxGlobalIndexDigits, maxGlobalIndex)
	if err != nil {
		return nil, fmt.Errorf("invalid %s parameter, it should be a numeric: %w", globalIndexParam, err)
	}

	return globalIndex, nil
}

// parseAmountParam parses an amount: an unsigned decimal integer without leading
// zeros, of at most maxAmountDigits digits and not above 2^256-1.
func parseAmountParam(s string) (*big.Int, error) {
	return parseBoundedUnsignedDecimal(s, maxAmountDigits, maxAmount)
}

// parseBoundedUnsignedDecimal parses s as an unsigned base-10 integer.
// The length and the character set are checked before any big.Int decoding,
// whose cost is super-linear in the number of digits, so an oversized input is
// rejected in constant time. Signs, base prefixes (0x, 0b, 0o), underscores and
// leading zeros (other than "0" itself) are rejected; so is a value above maxValue.
func parseBoundedUnsignedDecimal(s string, maxDigits int, maxValue *big.Int) (*big.Int, error) {
	if s == "" {
		return nil, errors.New("empty value")
	}
	if len(s) > maxDigits {
		return nil, fmt.Errorf("too many digits: maximum %d allowed", maxDigits)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return nil, errors.New("only decimal digits are allowed")
		}
	}
	if len(s) > 1 && s[0] == '0' {
		return nil, errors.New("leading zeros are not allowed")
	}

	value, ok := new(big.Int).SetString(s, decimalBase)
	if !ok {
		return nil, errors.New("not a decimal integer")
	}
	if value.Cmp(maxValue) > 0 {
		return nil, fmt.Errorf("value out of range: maximum %s", maxValue.String())
	}

	return value, nil
}

// parseNetworkIDSliceParam parses a slice of uint32 parameters from the request context
// and enforces a maximum limit on the number of network IDs to prevent DoS attacks
func parseNetworkIDSliceParam(c *gin.Context, key string) ([]uint32, error) {
	vals := c.QueryArray(key)

	// Check if the number of network IDs exceeds the maximum allowed
	if len(vals) > MaxNetworkIDs {
		return nil, fmt.Errorf("too many network IDs provided: maximum %d allowed, got %d", MaxNetworkIDs, len(vals))
	}

	result := make([]uint32, 0, len(vals))
	for _, v := range vals {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid network ID '%s': %w", v, err)
		}
		result = append(result, uint32(n))
	}
	return result, nil
}

// NewBridgeResponse creates a new BridgeResponse instance out of the provided Bridge instance
func NewBridgeResponse(bridge *bridgesync.Bridge, networkID uint32,
	etrogL1UpgradeBlock uint64) *bridgetypes.BridgeResponse {
	globalIndex, _ := bridgesync.GlobalIndexForBridge(
		bridge.DestinationNetwork, bridge.BlockNum, bridge.DepositCount, networkID, etrogL1UpgradeBlock)

	// Convert FromAddress to pointer if not nil
	var fromAddr *bridgetypes.Address
	if bridge.FromAddress != nil {
		addr := bridgetypes.Address(bridge.FromAddress.Hex())
		fromAddr = &addr
	}

	return &bridgetypes.BridgeResponse{
		BlockNum:           bridge.BlockNum,
		BlockPos:           bridge.BlockPos,
		FromAddress:        fromAddr,
		TxHash:             bridgetypes.Hash(bridge.TxHash.Hex()),
		GlobalIndex:        bridgetypes.BigIntString(globalIndex.String()),
		BlockTimestamp:     bridge.BlockTimestamp,
		LeafType:           bridge.LeafType,
		OriginNetwork:      bridge.OriginNetwork,
		OriginAddress:      bridgetypes.Address(bridge.OriginAddress.Hex()),
		DestinationNetwork: bridge.DestinationNetwork,
		DestinationAddress: bridgetypes.Address(bridge.DestinationAddress.Hex()),
		Amount:             bridgetypes.BigIntString(bridge.Amount.String()),
		Metadata:           fmt.Sprintf("0x%s", hex.EncodeToString(bridge.Metadata)),
		DepositCount:       bridge.DepositCount,
		BridgeHash:         bridgetypes.Hash(bridge.Hash().Hex()),
		TxnSender:          bridgetypes.Address(bridge.TxnSender.Hex()),
		ToAddress:          bridgetypes.Address(bridge.ToAddress.Hex()),
	}
}

// NewClaimResponse creates ClaimResponse instance out of the provided Claim
func NewClaimResponse(claim *claimsynctypes.Claim, populateProofs bool) *bridgetypes.ClaimResponse {
	response := &bridgetypes.ClaimResponse{
		GlobalIndex:        bridgetypes.BigIntString(claim.GlobalIndex.String()),
		DestinationNetwork: claim.DestinationNetwork,
		TxHash:             bridgetypes.Hash(claim.TxHash.Hex()),
		Amount:             bridgetypes.BigIntString(claim.Amount.String()),
		BlockNum:           claim.BlockNum,
		DestinationAddress: bridgetypes.Address(claim.DestinationAddress.Hex()),
		OriginAddress:      bridgetypes.Address(claim.OriginAddress.Hex()),
		OriginNetwork:      claim.OriginNetwork,
		BlockTimestamp:     claim.BlockTimestamp,
		MainnetExitRoot:    bridgetypes.Hash(claim.MainnetExitRoot.Hex()),
		RollupExitRoot:     bridgetypes.Hash(claim.RollupExitRoot.Hex()),
		GlobalExitRoot:     bridgetypes.Hash(claim.GlobalExitRoot.Hex()),
		Metadata:           fmt.Sprintf("0x%s", hex.EncodeToString(claim.Metadata)),
		IsMessage:          claim.IsMessage,
	}

	// Only populate proof fields if requested
	if populateProofs {
		localProof := bridgetypes.ConvertToProofResponse(claim.ProofLocalExitRoot)
		rollupProof := bridgetypes.ConvertToProofResponse(claim.ProofRollupExitRoot)
		response.ProofLocalExitRoot = &localProof
		response.ProofRollupExitRoot = &rollupProof
	}

	return response
}

// NewTokenMappingResponse creates TokenMappingResponse instance out of the provided TokenMapping
func NewTokenMappingResponse(tokenMapping *bridgesync.TokenMapping) *bridgetypes.TokenMappingResponse {
	return &bridgetypes.TokenMappingResponse{
		BlockNum:            tokenMapping.BlockNum,
		BlockPos:            tokenMapping.BlockPos,
		BlockTimestamp:      tokenMapping.BlockTimestamp,
		TxHash:              bridgetypes.Hash(tokenMapping.TxHash.Hex()),
		OriginNetwork:       tokenMapping.OriginNetwork,
		OriginTokenAddress:  bridgetypes.Address(tokenMapping.OriginTokenAddress.Hex()),
		WrappedTokenAddress: bridgetypes.Address(tokenMapping.WrappedTokenAddress.Hex()),
		Metadata:            fmt.Sprintf("0x%s", hex.EncodeToString(tokenMapping.Metadata)),
		IsNotMintable:       tokenMapping.IsNotMintable,
		Type:                tokenMapping.Type,
	}
}

// NewTokenMigrationResponse creates LegacyTokenMigrationResponse instance out of the provided LegacyTokenMigration
func NewTokenMigrationResponse(
	tokenMigration *bridgesync.LegacyTokenMigration) *bridgetypes.LegacyTokenMigrationResponse {
	return &bridgetypes.LegacyTokenMigrationResponse{
		BlockNum:            tokenMigration.BlockNum,
		BlockPos:            tokenMigration.BlockPos,
		BlockTimestamp:      tokenMigration.BlockTimestamp,
		TxHash:              bridgetypes.Hash(tokenMigration.TxHash.Hex()),
		Sender:              bridgetypes.Address(tokenMigration.Sender.Hex()),
		LegacyTokenAddress:  bridgetypes.Address(tokenMigration.LegacyTokenAddress.Hex()),
		UpdatedTokenAddress: bridgetypes.Address(tokenMigration.UpdatedTokenAddress.Hex()),
		Amount:              bridgetypes.BigIntString(tokenMigration.Amount.String()),
	}
}

// NewL1InfoTreeLeafResponse creates L1InfoTreeLeafResponse instance out of the provided L1InfoTreeLeaf
func NewL1InfoTreeLeafResponse(leaf *l1infotreesync.L1InfoTreeLeaf) *bridgetypes.L1InfoTreeLeafResponse {
	return &bridgetypes.L1InfoTreeLeafResponse{
		BlockNumber:       leaf.BlockNumber,
		BlockPosition:     leaf.BlockPosition,
		L1InfoTreeIndex:   leaf.L1InfoTreeIndex,
		PreviousBlockHash: bridgetypes.Hash(leaf.PreviousBlockHash.Hex()),
		Timestamp:         leaf.Timestamp,
		MainnetExitRoot:   bridgetypes.Hash(leaf.MainnetExitRoot.Hex()),
		RollupExitRoot:    bridgetypes.Hash(leaf.RollupExitRoot.Hex()),
		GlobalExitRoot:    bridgetypes.Hash(leaf.GlobalExitRoot.Hex()),
		Hash:              bridgetypes.Hash(leaf.Hash.Hex()),
	}
}

// bridgerForNetwork returns the bridge syncer of the given network (0 = L1, or this instance's L2), nil if none
func (b *BridgeService) bridgerForNetwork(networkID uint32) Bridger {
	switch networkID {
	case mainnetNetworkID:
		return b.bridgeL1
	case b.networkID:
		return b.bridgeL2
	}
	return nil
}

// claimerForNetwork returns the claim syncer of the given network (0 = L1, or this instance's L2), nil if none
func (b *BridgeService) claimerForNetwork(networkID uint32) Claimer {
	switch networkID {
	case mainnetNetworkID:
		return b.claimL1
	case b.networkID:
		return b.claimL2
	}
	return nil
}

// blockFinalitySource is implemented by the syncers that can tell if a block they served is finalized
type blockFinalitySource interface {
	IsBlockFinalized(ctx context.Context, blockNum uint64, blockHash common.Hash) (finalized, found bool, err error)
}

// blockFinalized asks the syncer whether a block it served (identified by number and hash) is finalized.
// It returns nil (unknown) if the syncer can't tell or fails, so the response omits block_finalized.
func (b *BridgeService) blockFinalized(ctx context.Context, syncer blockFinalitySource, blockNum uint64,
	blockHash common.Hash) *bool {
	if syncer == nil {
		return nil
	}
	finalized, found, err := syncer.IsBlockFinalized(ctx, blockNum, blockHash)
	if err != nil {
		b.logger.Warnf("unable to get the finality of block %d, block_finalized will be omitted: %v", blockNum, err)
		return nil
	}
	if !found {
		return nil
	}
	return &finalized
}

// l1BlockFinalized asks the l1infotreesync syncer whether an L1 block it served (identified by number and
// hash) is finalized. It returns nil (unknown) if the syncer can't tell or fails, so the response omits
// block_finalized.
func (b *BridgeService) l1BlockFinalized(ctx context.Context, blockNum uint64, blockHash common.Hash) *bool {
	if b.l1InfoTree == nil {
		return nil
	}
	return b.blockFinalized(ctx, b.l1InfoTree, blockNum, blockHash)
}

// andFinalized combines the finality of the blocks a response depends on: false if any of them is not
// finalized, unknown (nil) if none is known to be not finalized but any is unknown, true if all are
func andFinalized(a, b *bool) *bool {
	if (a != nil && !*a) || (b != nil && !*b) {
		finalized := false
		return &finalized
	}
	if a == nil || b == nil {
		return nil
	}
	finalized := true
	return &finalized
}
