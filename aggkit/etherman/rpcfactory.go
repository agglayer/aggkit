package etherman

import (
	"context"
	"fmt"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/log"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
)

// NewRPCClient creates a new RPC client based on the provided configuration.
// It supports both basic RPC mode and OPNode mode.
// In basic mode, it simply creates a client with the given URL.
// In OPNode mode, it creates a client that uses the OPNode client to get the finalized block.
func NewRPCClient(ctx context.Context,
	logger aggkitcommon.Logger,
	cfg ethermanconfig.RPCClientConfig) (aggkittypes.EthClienter, error) {
	mode := cfg.Mode
	if mode == ethermanconfig.RPCModeDefault {
		mode = ethermanconfig.RPCModeBasic
	}
	switch mode {
	case ethermanconfig.RPCModeBasic:
		log.Debugf("Creating basic RPC client with URL %s", aggkitcommon.URLSchemeHost(cfg.URL))
		ethClient, err := DialWithRetry(ctx, logger, &cfg)
		if err != nil {
			return nil, fmt.Errorf("fails to create basic RPC client. Err: %w", err)
		}
		return ethClient, nil
	case ethermanconfig.RPCModeOp:
		return NewRPCClientModeOp(ctx, logger, cfg)
	}
	return nil, fmt.Errorf("invalid RPC mode %s", cfg.Mode)
}
