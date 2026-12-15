package l1infotreesync

import (
	"context"
	"errors"
	"math/big"
	"path"
	"testing"
	"time"

	"github.com/agglayer/aggkit/sync"
	aggkittypes "github.com/agglayer/aggkit/types"
	aggkittypesmocks "github.com/agglayer/aggkit/types/mocks"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestGetRollupExitTreeMerkleProof(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetRollupExitTreeMerkleProof(context.Background(), 0, common.Hash{})
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetLatestInfoUntilBlock(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLatestL1InfoLeafUntilBlock(context.Background(), 0)
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetInfoByIndex(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetInfoByIndex(context.Background(), 0)
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestL1InfoTreeSync_GetLatestL1InfoGER(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLatestL1InfoGER(context.Background())
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetL1InfoTreeRootByIndex(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetL1InfoTreeRootByIndex(context.Background(), 0)
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetLastRollupExitRoot(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLastRollupExitRoot(context.Background())
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetLastL1InfoTreeRoot(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLastL1InfoTreeRoot(context.Background())
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetLastProcessedBlock(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLastProcessedBlock(context.Background())
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestIsActive(t *testing.T) {
	dbPath := path.Join(t.TempDir(), "l1infotreesyncProcessor.db")
	p, err := newProcessor(dbPath)
	require.NoError(t, err)
	defer p.db.Close()

	s := L1InfoTreeSync{processor: p}
	ctx := context.Background()

	require.True(t, s.IsActive(ctx))

	p.halt("test halt reason")
	require.False(t, s.IsActive(ctx))

	p.unhalt()
	require.True(t, s.IsActive(ctx))
}

func TestGetLocalExitRoot(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLocalExitRoot(context.Background(), 0, common.Hash{})
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetLastVerifiedBatches(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLastVerifiedBatches(0)
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetFirstVerifiedBatches(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetFirstVerifiedBatches(0)
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetFirstVerifiedBatchesAfterBlock(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetFirstVerifiedBatchesAfterBlock(0, 0)
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetFirstL1InfoWithRollupExitRoot(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetFirstL1InfoWithRollupExitRoot(common.Hash{})
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetLastInfo(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetLastInfo()
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetFirstInfo(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetFirstInfo()
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetFirstInfoAfterBlock(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetFirstInfoAfterBlock(0)
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestGetL1InfoTreeMerkleProofFromIndexToRoot(t *testing.T) {
	s := L1InfoTreeSync{
		processor: &processor{
			halted: true,
		},
	}
	_, err := s.GetL1InfoTreeMerkleProofFromIndexToRoot(context.Background(), 0, common.Hash{})
	require.Error(t, err)
	require.True(t, errors.Is(err, sync.ErrInconsistentState))
}

func TestRegisterRoutes(t *testing.T) {
	s := L1InfoTreeSync{}
	engine := gin.New()
	s.RegisterRoutes(engine)

	paths := make(map[string]bool, len(engine.Routes()))
	for _, route := range engine.Routes() {
		paths[route.Path] = true
	}
	require.True(t, paths[L1InfoTreeSyncV1Prefix+"/status"])
	require.True(t, paths[L1InfoTreeSyncV1Prefix+"/info-by-global-exit-root"])
	require.True(t, paths[L1InfoTreeSyncV1Prefix+"/info-by-root"])
}

func TestIsUpToDate(t *testing.T) {
	t.Parallel()

	t.Run("processor halted", func(t *testing.T) {
		t.Parallel()

		s := L1InfoTreeSync{
			processor: &processor{
				halted: true,
			},
		}

		mockL1Client := aggkittypesmocks.NewBaseEthereumClienter(t)
		ctx := context.Background()
		result, err := s.IsUpToDate(ctx, mockL1Client)

		require.Error(t, err)
		require.True(t, errors.Is(err, sync.ErrInconsistentState))
		require.False(t, result)
	})

	t.Run("GetLastProcessedBlock fails", func(t *testing.T) {
		t.Parallel()

		path := path.Join(t.TempDir(), "l1infotreesyncProcessor.db")
		processor, err := newProcessor(path)
		require.NoError(t, err)
		s := L1InfoTreeSync{
			processor: processor,
		}
		processor.db.Close()

		mockL1Client := aggkittypesmocks.NewBaseEthereumClienter(t)
		ctx := context.Background()
		result, err := s.IsUpToDate(ctx, mockL1Client)

		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get last processed block")
		require.False(t, result)
	})

	t.Run("BlockByNumber fails", func(t *testing.T) {
		t.Parallel()

		path := path.Join(t.TempDir(), "l1infotreesyncProcessor.db")
		processor, err := newProcessor(path)
		require.NoError(t, err)
		defer processor.db.Close()
		s := L1InfoTreeSync{
			processor: processor,
		}

		mockL1Client := aggkittypesmocks.NewBaseEthereumClienter(t)
		mockL1Client.EXPECT().HeaderByNumber(mock.Anything, mock.Anything).Return(nil, errors.New("RPC error"))

		ctx := context.Background()
		result, err := s.IsUpToDate(ctx, mockL1Client)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to get the latest finalized L1 block")
		require.False(t, result)
	})

	t.Run("success", func(t *testing.T) {
		t.Parallel()

		path := path.Join(t.TempDir(), "l1infotreesyncProcessor.db")
		processor, err := newProcessor(path)
		require.NoError(t, err)
		defer processor.db.Close()
		s := L1InfoTreeSync{
			processor: processor,
		}

		block := ethtypes.NewBlock(&ethtypes.Header{Number: big.NewInt(0)}, nil, nil, nil)
		mockL1Client := aggkittypesmocks.NewBaseEthereumClienter(t)
		mockL1Client.EXPECT().HeaderByNumber(mock.Anything, mock.Anything).Return(block.Header(), nil)

		ctx := context.Background()
		result, err := s.IsUpToDate(ctx, mockL1Client)
		require.NoError(t, err)
		require.True(t, result)
	})
}

func TestFinality(t *testing.T) {
	s := L1InfoTreeSync{cfg: Config{BlockFinality: aggkittypes.LatestBlock}}
	require.Equal(t, aggkittypes.LatestBlock, s.Finality())
}

func TestFinality_MultidownloaderModeReturnsOwnBlockFinality(t *testing.T) {
	want := aggkittypes.BlockNumberFinality{Block: aggkittypes.Latest, Offset: -12}

	s := L1InfoTreeSync{cfg: Config{BlockFinality: want}}
	require.Equal(t, want, s.Finality())
}

func TestFinality_ReadOnlyReturnsZeroValue(t *testing.T) {
	s := L1InfoTreeSync{}
	require.Equal(t, aggkittypes.BlockNumberFinality{}, s.Finality())
}

func TestL1InfoTreeSync_GetCompletionPercentage(t *testing.T) {
	mockEVMDriver := NewDriverInterfaceMock(t)
	s := L1InfoTreeSync{
		driver: mockEVMDriver,
	}
	mockEVMDriver.EXPECT().GetCompletionPercentage().Return(nil).Once()

	require.Nil(t, s.GetCompletionPercentage(), "expected GetCompletionPercentage to return nil for legacy syncer")
	percent := float64(10.0)
	mockEVMDriver.EXPECT().GetCompletionPercentage().Return(&percent).Once()
	require.Equal(t, &percent, s.GetCompletionPercentage())
}

func TestL1InfoTreeSync_SubscribeToGERReorg(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := path.Join(t.TempDir(), "l1infotreesync_subscribe_reorg.sqlite")

	l1InfoTreeSync, err := NewReadOnly(ctx, dbPath)
	require.NoError(t, err)

	// Subscribe via public interface
	reorgCh := l1InfoTreeSync.SubscribeToGERReorg("test-consumer")

	// Create state
	info := &UpdateL1InfoTree{
		MainnetExitRoot: common.HexToHash("beef"),
		RollupExitRoot:  common.HexToHash("5ca1e"),
		ParentHash:      common.HexToHash("1010101"),
		Timestamp:       420,
		BlockPosition:   0,
	}
	err = l1InfoTreeSync.processor.ProcessBlock(ctx, sync.Block{
		Num:    1,
		Hash:   common.HexToHash("block1"),
		Events: []interface{}{Event{UpdateL1InfoTree: info}},
	})
	require.NoError(t, err)

	// Trigger reorg
	err = l1InfoTreeSync.processor.Reorg(ctx, 1)
	require.NoError(t, err)

	// Verify event received
	select {
	case event := <-reorgCh:
		require.Equal(t, uint64(1), event.FirstReorgedBlock)
		require.Len(t, event.ReorgedLeaves, 1)
	case <-time.After(1 * time.Second):
		t.Fatal("timeout waiting for reorg event")
	}
}
