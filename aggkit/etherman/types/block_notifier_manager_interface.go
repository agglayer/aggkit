package types

import (
	"context"

	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
)

type BlockNotifierManager interface {
	GetBlockNotifier(ctx context.Context, finality aggkittypes.BlockNumberFinality) (BlockNotifier, error)
	GetCurrentBlockNumber(ctx context.Context, finality aggkittypes.BlockNumberFinality) (uint64, error)
}
