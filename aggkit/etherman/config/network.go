package config

import (
	"errors"
	"fmt"
	"time"

	"github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/config/types"
	gethcommon "github.com/ethereum/go-ethereum/common"
)

var (
	ErrMissingRPCURL                       = errors.New("missing RPC URL")
	ErrMissingRollupAddress                = errors.New("missing rollup address")
	ErrMissingRollupManagerAddress         = errors.New("missing rollup manager address")
	ErrMissingPOLTokenAddress              = errors.New("missing POL token address")
	ErrMissingGlobalExitRootManagerAddress = errors.New("missing global exit root manager address")
	ErrInvalidBlocksChunkSize              = errors.New("blocks chunk size must be greater than 0")
	ErrInvalidRollupManagerCreationBlock   = errors.New("rollup manager creation block must be greater than 0")
)

// Config holds the common configuration for the Aggkit services
type CommonConfig struct {
	// L2URL is the URL of the L2 node
	L2RPC RPCClientConfig `mapstructure:"L2RPC"`
}

// L2NetworkConfig holds configuration specific to the L2 network
type L2NetworkConfig struct {
	// InitialLER is an optional override for the initial Local Exit Root.
	// If set, the RollupManager contract is not queried for the initial LER.
	// Note: 0x000...000 is a valid value. Omit this field to use the contract.
	InitialLER *gethcommon.Hash `mapstructure:"InitialLER"`
}

// L1NetworkConfig represents the configuration of the network used in L1
type L1NetworkConfig struct {
	// RPC client configuration for the L1 network
	RPC RPCClientConfig `mapstructure:"RPC"`
	// Chain ID of the L1 network
	ChainID uint64 `json:"chainId"`
	// RollupAddr Address of the L1 rollup contract
	RollupAddr gethcommon.Address `json:"polygonZkEVMAddress"`
	// RollupManagerAddr Address of the L1 contract
	RollupManagerAddr gethcommon.Address `json:"polygonRollupManagerAddress"`
	// POLTokenAddr Address of the L1 POL token Contract
	POLTokenAddr gethcommon.Address `json:"polTokenAddress"`
	// GlobalExitRootManagerAddr Address of the L1 GlobalExitRootManager contract
	GlobalExitRootManagerAddr gethcommon.Address `json:"polygonZkEVMGlobalExitRootAddress"`
	// BlocksChunkSize defines the number of blocks to be queried in each chunk when filtering events
	BlocksChunkSize uint64 `json:"blocksChunkSize"`
	// RollupManagerCreationBlock is the block number when the RollupManager contract was deployed
	RollupManagerCreationBlock uint64 `json:"rollupManagerCreationBlock"`
}

// Validate checks if the L1NetworkConfig is valid
func (c *L1NetworkConfig) Validate() error {
	if err := c.RPC.Validate(); err != nil {
		return fmt.Errorf("invalid RPC configuration: %w", err)
	}
	if c.RollupAddr == (gethcommon.Address{}) {
		return ErrMissingRollupAddress
	}
	if c.RollupManagerAddr == (gethcommon.Address{}) {
		return ErrMissingRollupManagerAddress
	}
	if c.POLTokenAddr == (gethcommon.Address{}) {
		return ErrMissingPOLTokenAddress
	}
	if c.GlobalExitRootManagerAddr == (gethcommon.Address{}) {
		return ErrMissingGlobalExitRootManagerAddress
	}
	if c.BlocksChunkSize == 0 {
		return ErrInvalidBlocksChunkSize
	}
	if c.RollupManagerCreationBlock == 0 {
		return ErrInvalidRollupManagerCreationBlock
	}
	return nil
}

type RPCMode string

var (
	RPCModeDefault RPCMode = ""
	RPCModeBasic   RPCMode = "basic"
	RPCModeOp      RPCMode = "op"
)

// RPCClientConfig represents the configuration of the RPC client
type RPCClientConfig struct {
	common.RetryPolicyGenericConfig `mapstructure:",squash"`
	// URL is the URL of the RPC client
	URL string `mapstructure:"URL"`
	// Mode defines the mode of the RPC client (basic or op)
	// In basic mode, the client connects to a standard RPC endpoint.
	// In op mode, the client connects to an Optimistic RPC endpoint.
	Mode RPCMode `jsonschema:"enum=basic, enum=op" mapstructure:"Mode"`
	//
	// Common params
	//
	// If true, the block Hash is getted from JSON RPC
	// if false, the block Hash is getted from go-ethereum RLP hashing of header
	HashFromJSON bool `mapstructure:"HashFromJSON"`
	// BatchBlockHeaderRetrieval enables using JSON-RPC batch requests when fetching block headers.
	// Disable this if the node does not support batch requests. Default: true.
	BatchBlockHeaderRetrieval bool `mapstructure:"BatchBlockHeaderRetrieval"`
	// SupportNonEthereumWithMaxGapsInBlocks is an EXCEPTIONAL setting for non-Ethereum networks with gaps in
	// block numbers (e.g. Solana slots). It is the maximum number of previous blocks to look back when a block
	// below the chain head is missing (eth_getBlockByNumber returns null).
	// The nearest previous existing block is returned instead.
	// Set it above the longest run of consecutive missing blocks of the network (e.g. on Solana skipped slots
	// mostly come in whole 4-slot leader windows, with occasional runs of 8-16). A larger value costs nothing
	// extra: the lookback stops at the first existing block, so it only adds calls when a run is that long.
	// If a run is longer than N, the header retrieval fails ("no block found in the previous N blocks") and the
	// syncer retries the same block every RetryAfterErrorPeriod (forever with MaxRetryAttemptsAfterError = -1).
	// It only applies to the single header retrieval: the batch retrieval (BatchBlockHeaderRetrieval) still
	// fails on a missing block.
	// Only set it on the L2 RPC ([Common.L2RPC]) and keep the L2 multidownloader disabled
	// ([L2Multidownloader] Enabled = false, the default): the multidownloader (the default L1 sync, and the L2
	// one if enabled) refuses a non-zero value at startup.
	// 0 disables this behaviour (a missing block is an error). Default: 0.
	SupportNonEthereumWithMaxGapsInBlocks uint64 `mapstructure:"SupportNonEthereumWithMaxGapsInBlocks"`
	//
	// Params specific per client
	// ExtraParams contains any additional parameters that may be needed for the RPC client
	ExtraParams map[string]any `jsonschema:"omitempty" mapstructure:",remain"`
}

// NewDefaultRPCClientConfig returns a new RPCClientConfig with default values
func NewDefaultRPCClientConfig() *RPCClientConfig {
	return &RPCClientConfig{
		Mode:                      RPCModeDefault,
		HashFromJSON:              false,
		BatchBlockHeaderRetrieval: true,
		ExtraParams:               make(map[string]any),
		RetryPolicyGenericConfig: common.RetryPolicyGenericConfig{
			Mode:              common.RetryConfigModeBackoff,
			MaxRetries:        5,                                          //nolint: mnd
			InitialBackoff:    types.Duration{Duration: 5 * time.Second},  //nolint: mnd
			MaxBackoff:        types.Duration{Duration: 60 * time.Second}, //nolint: mnd
			BackoffMultiplier: 2.0,                                        //nolint: mnd
		},
	}
}

// Validate checks if the L2RPCClientConfig is valid
func (c *RPCClientConfig) Validate() error {
	if c.URL == "" {
		return ErrMissingRPCURL
	}

	if err := c.RetryPolicyGenericConfig.Validate(); err != nil {
		return fmt.Errorf("invalid RPC configuration: %w", err)
	}

	if c.Mode != RPCModeDefault && c.Mode != RPCModeBasic && c.Mode != RPCModeOp {
		return fmt.Errorf("invalid RPC mode: %s", c.Mode)
	}
	return nil
}

func (c RPCClientConfig) GetString(key string) (string, error) {
	valueAny, ok := c.ExtraParams[key]
	if !ok {
		return "", fmt.Errorf("field %s not found in extra params of rpcclient config", key)
	}
	stringValue, ok := valueAny.(string)
	if !ok {
		return "", fmt.Errorf("field %s is not a string", key)
	}
	return stringValue, nil
}
