package etherman

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/opnode"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
)

const (
	ExtraParamFieldName = "OpNodeURL"
)

type OpNodeClienter interface {
	FinalizedL2Block() (*opnode.BlockInfo, error)
}

// RPCOpNodeDecorator is a decorator for the ethclient.Client that intercepts calls to the HeaderByNumber method
// and if the block number is the FinalizedBlockNumber, it will ask the OpNodeClient for the finalized block
// instead of asking the ethclient.Client
type RPCOpNodeDecorator struct {
	aggkittypes.EthClienter
	OpNodeClient OpNodeClienter
}

// NewRPCClientModeOp creates a new RPC client that uses the OPNode client to get the finalized block
func NewRPCClientModeOp(ctx context.Context,
	logger aggkitcommon.Logger,
	cfg ethermanconfig.RPCClientConfig) (aggkittypes.EthClienter, error) {
	opNodeURL, err := cfg.GetString(ExtraParamFieldName)
	if err != nil {
		opNodeURL, err = cfg.GetString(strings.ToLower(ExtraParamFieldName))
		if err != nil {
			return nil, fmt.Errorf("field %s not found in extra params of RPC client %s. Err: %w",
				ExtraParamFieldName, aggkitcommon.URLSchemeHost(cfg.URL), err)
		}
	}

	log.Debugf("Creating OPNode RPC client with URL %s %s:%s", aggkitcommon.URLSchemeHost(cfg.URL),
		ExtraParamFieldName, aggkitcommon.URLSchemeHost(opNodeURL))
	ethClient, err := DialWithRetry(ctx, logger, &cfg)
	if err != nil {
		return nil, fmt.Errorf("fails to create RPC client. Err: %w", err)
	}
	opNodeClient := opnode.NewOpNodeClient(opNodeURL)
	return NewRPCOpNodeDecorator(ethClient, opNodeClient), nil
}

// SupportNonEthereumWithMaxGapsInBlocks forwards the setting of the decorated client (0 if it doesn't have it),
// so wrapping the client doesn't hide it (see GapsInBlocksSupporter)
func (d *RPCOpNodeDecorator) SupportNonEthereumWithMaxGapsInBlocks() uint64 {
	if c, ok := d.EthClienter.(GapsInBlocksSupporter); ok {
		return c.SupportNonEthereumWithMaxGapsInBlocks()
	}
	return 0
}

func NewRPCOpNodeDecorator(client aggkittypes.EthClienter, opNodeClient OpNodeClienter) *RPCOpNodeDecorator {
	return &RPCOpNodeDecorator{
		EthClienter:  client,
		OpNodeClient: opNodeClient,
	}
}

func (f *RPCOpNodeDecorator) HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error) {
	if number != nil && rpc.BlockNumber(number.Int64()) == rpc.FinalizedBlockNumber {
		// Is asking for finalized block, so we intercept the call and ask to op-node
		blockInfo, err := f.OpNodeClient.FinalizedL2Block()
		if err != nil {
			return nil, err
		}
		return f.EthClienter.HeaderByNumber(ctx, new(big.Int).SetUint64(blockInfo.Number))
	}
	return f.EthClienter.HeaderByNumber(ctx, number)
}
