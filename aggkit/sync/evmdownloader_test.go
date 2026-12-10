package sync

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/reorgdetector"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	aggkittypesmocks "github.com/agglayer/aggkit/aggkit/types/mocks"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var (
	contractAddr   = common.HexToAddress("f00")
	eventSignature = crypto.Keccak256Hash([]byte("foo"))
)

const (
	syncBlockChunck = uint64(10)
)

type testEvent common.Hash

func TestFinality(t *testing.T) {
	d, _ := NewTestDownloader(t, time.Millisecond*100)
	require.Equal(t, aggkittypes.LatestBlock, d.Finality())
}

func TestGetEventsByBlockRange(t *testing.T) {
	type testCase struct {
		description        string
		inputLogs          []types.Log
		fromBlock, toBlock uint64
		expectedBlocks     EVMBlocks
		setupMocks         func(*aggkittypesmocks.MultiDownloader)
		contextCancelled   bool
	}
	testCases := make([]testCase, 0, 9)
	ctx := context.Background()
	d, clientMock := NewTestDownloader(t, time.Millisecond*100)

	// case 0: single block, no events
	case0 := testCase{
		description:    "case 0: single block, no events",
		inputLogs:      []types.Log{},
		fromBlock:      1,
		toBlock:        3,
		expectedBlocks: EVMBlocks{},
	}
	testCases = append(testCases, case0)

	// case 1: single block, single event
	logC1, updateC1 := generateEvent(3)
	logsC1 := []types.Log{
		*logC1,
	}
	blocksC1 := EVMBlocks{
		{
			EVMBlockHeader: EVMBlockHeader{
				Num:        logC1.BlockNumber,
				Hash:       logC1.BlockHash,
				ParentHash: common.HexToHash("foo"),
			},
			Events: []interface{}{updateC1},
		},
	}
	case1 := testCase{
		description:    "case 1: single block, single event",
		inputLogs:      logsC1,
		fromBlock:      3,
		toBlock:        3,
		expectedBlocks: blocksC1,
	}
	testCases = append(testCases, case1)

	// case 2: single block, multiple events
	logC2_1, updateC2_1 := generateEvent(5)
	logC2_2, updateC2_2 := generateEvent(5)
	logC2_3, updateC2_3 := generateEvent(5)
	logC2_4, updateC2_4 := generateEvent(5)
	logsC2 := []types.Log{
		*logC2_1,
		*logC2_2,
		*logC2_3,
		*logC2_4,
	}
	blocksC2 := []*EVMBlock{
		{
			EVMBlockHeader: EVMBlockHeader{
				Num:        logC2_1.BlockNumber,
				Hash:       logC2_1.BlockHash,
				ParentHash: common.HexToHash("foo"),
			},
			Events: []interface{}{
				updateC2_1,
				updateC2_2,
				updateC2_3,
				updateC2_4,
			},
		},
	}
	case2 := testCase{
		description:    "case 2: single block, multiple events",
		inputLogs:      logsC2,
		fromBlock:      5,
		toBlock:        5,
		expectedBlocks: blocksC2,
	}
	testCases = append(testCases, case2)

	// case 3: multiple blocks, some events
	logC3_1, updateC3_1 := generateEvent(7)
	logC3_2, updateC3_2 := generateEvent(7)
	logC3_3, updateC3_3 := generateEvent(8)
	logC3_4, updateC3_4 := generateEvent(8)
	logsC3 := []types.Log{
		*logC3_1,
		*logC3_2,
		*logC3_3,
		*logC3_4,
	}
	blocksC3 := EVMBlocks{
		{
			EVMBlockHeader: EVMBlockHeader{
				Num:        logC3_1.BlockNumber,
				Hash:       logC3_1.BlockHash,
				ParentHash: common.HexToHash("foo"),
			},
			Events: []interface{}{
				updateC3_1,
				updateC3_2,
			},
		},
		{
			EVMBlockHeader: EVMBlockHeader{
				Num:        logC3_3.BlockNumber,
				Hash:       logC3_3.BlockHash,
				ParentHash: common.HexToHash("foo"),
			},
			Events: []interface{}{
				updateC3_3,
				updateC3_4,
			},
		},
	}
	case3 := testCase{
		description:    "case 3: multiple blocks, some events",
		inputLogs:      logsC3,
		fromBlock:      7,
		toBlock:        8,
		expectedBlocks: blocksC3,
	}
	testCases = append(testCases, case3)

	// case 4: context cancelled
	case4 := testCase{
		description:      "case 4: context cancelled",
		inputLogs:        []types.Log{},
		fromBlock:        1,
		toBlock:          3,
		expectedBlocks:   nil,
		contextCancelled: true,
	}
	testCases = append(testCases, case4)

	// case 5: block hash mismatch with retry success
	logC5, updateC5 := generateEvent(10)
	logsC5 := []types.Log{*logC5}
	blocksC5 := EVMBlocks{
		{
			EVMBlockHeader: EVMBlockHeader{
				Num:        logC5.BlockNumber,
				Hash:       logC5.BlockHash,
				ParentHash: common.HexToHash("foo"),
			},
			Events: []interface{}{updateC5},
		},
	}
	case5 := testCase{
		description:    "case 5: block hash mismatch with retry success",
		inputLogs:      logsC5,
		fromBlock:      10,
		toBlock:        10,
		expectedBlocks: blocksC5,
		setupMocks: func(clientMock *aggkittypesmocks.MultiDownloader) {
			// First call returns different hash (mismatch)
			parentHash := common.HexToHash("foo")
			header := types.Header{
				Number:     big.NewInt(int64(10)),
				ParentHash: common.HexToHash("foo"),
			}
			blockHash := header.Hash()
			clientMock.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(10)).
				Return(&aggkittypes.BlockHeader{
					Number:     10,
					Hash:       blockHash,
					ParentHash: &parentHash,
				}, nil).Once()
			// Second call returns correct hash
			clientMock.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(10)).
				Return(&aggkittypes.BlockHeader{
					Number:     10,
					Hash:       blockHash,
					ParentHash: &parentHash,
				}, nil).Once()
		},
	}
	testCases = append(testCases, case5)

	// case 6: block hash mismatch persists -> the range is refetched (never reported as an empty
	// result) until the context/provider is canceled. The mock returns context.Canceled on the
	// header query once the mismatch attempts are exhausted, which makes the downloader report
	// cancellation (nil) instead of a bogus empty range.
	logC6, _ := generateEvent(15)
	logsC6 := []types.Log{*logC6}
	case6 := testCase{
		description:    "case 6: block hash mismatch persists and refetches range until canceled",
		inputLogs:      logsC6,
		fromBlock:      15,
		toBlock:        15,
		expectedBlocks: nil,
		setupMocks: func(clientMock *aggkittypesmocks.MultiDownloader) {
			// Return a different hash than the log's block hash for the mismatch attempts.
			for i := 0; i < MaxRetryCountBlockHashMismatch; i++ {
				parentHash := common.HexToHash("bar") // Different parent hash to create different block hash
				clientMock.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(15)).
					Return(&aggkittypes.BlockHeader{
						Number:     15,
						ParentHash: &parentHash, // Different parent hash to create different block hash
						// The hash will be different from logC6.BlockHash, causing mismatch
					}, nil).Once()
			}
			// After the mismatch attempts, the header query is canceled: the downloader must
			// stop refetching and report cancellation, not an empty range.
			clientMock.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(15)).
				Return(nil, context.Canceled)
		},
	}
	testCases = append(testCases, case6)

	// case 7: logs with removed flag should be filtered out
	logC7_1, _ := generateEvent(20)
	logC7_2, updateC7_2 := generateEvent(20)
	logC7_1.Removed = true // This log should be filtered out
	logsC7 := []types.Log{*logC7_1, *logC7_2}
	blocksC7 := EVMBlocks{
		{
			EVMBlockHeader: EVMBlockHeader{
				Num:        logC7_2.BlockNumber,
				Hash:       logC7_2.BlockHash,
				ParentHash: common.HexToHash("foo"),
			},
			Events: []interface{}{updateC7_2}, // Only the non-removed log
		},
	}
	case7 := testCase{
		description:    "case 7: logs with removed flag should be filtered out",
		inputLogs:      logsC7,
		fromBlock:      20,
		toBlock:        20,
		expectedBlocks: blocksC7,
	}
	testCases = append(testCases, case7)

	// case 8: logs with non-matching topics should be filtered out
	logC8_1, updateC8_1 := generateEvent(25)
	logC8_2 := &types.Log{
		Address:     contractAddr,
		BlockNumber: 25,
		Topics: []common.Hash{
			common.HexToHash("0x1234567890abcdef"), // Non-matching topic
			common.HexToHash("0xabcdef1234567890"),
		},
		BlockHash: logC8_1.BlockHash,
		Data:      nil,
	}
	logsC8 := []types.Log{*logC8_1, *logC8_2}
	blocksC8 := EVMBlocks{
		{
			EVMBlockHeader: EVMBlockHeader{
				Num:        logC8_1.BlockNumber,
				Hash:       logC8_1.BlockHash,
				ParentHash: common.HexToHash("foo"),
			},
			Events: []interface{}{updateC8_1}, // Only the matching topic log
		},
	}
	case8 := testCase{
		description:    "case 8: logs with non-matching topics should be filtered out",
		inputLogs:      logsC8,
		fromBlock:      25,
		toBlock:        25,
		expectedBlocks: blocksC8,
	}
	testCases = append(testCases, case8)

	for i, tc := range testCases {
		t.Run(fmt.Sprintf("test_case_%d_%s", i, tc.description), func(t *testing.T) {
			// Reset mock for each test case
			clientMock.ExpectedCalls = nil

			query := ethereum.FilterQuery{
				FromBlock: new(big.Int).SetUint64(tc.fromBlock),
				Addresses: []common.Address{contractAddr},
				ToBlock:   new(big.Int).SetUint64(tc.toBlock),
			}

			if tc.contextCancelled {
				// Create a cancelled context
				cancelledCtx, cancel := context.WithCancel(context.Background())
				cancel()
				clientMock.EXPECT().FilterLogs(cancelledCtx, query).Return(tc.inputLogs, nil)
			} else {
				clientMock.EXPECT().FilterLogs(mock.Anything, query).Return(tc.inputLogs, nil)
			}

			// Setup custom mocks if provided
			if tc.setupMocks != nil {
				tc.setupMocks(clientMock)
			} else {
				// Default mock setup for block headers
				for _, b := range tc.expectedBlocks {
					parentHash := common.HexToHash("foo")
					header := types.Header{
						Number:     big.NewInt(int64(b.Num)),
						ParentHash: common.HexToHash("foo"),
					}
					blockHash := header.Hash()
					clientMock.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(b.Num)).
						Return(&aggkittypes.BlockHeader{
							Number:     b.Num,
							Hash:       blockHash,
							ParentHash: &parentHash,
						}, nil)
				}
			}

			var actualBlocks EVMBlocks
			if tc.contextCancelled {
				cancelledCtx, cancel := context.WithCancel(context.Background())
				cancel()
				actualBlocks = d.GetEventsByBlockRange(cancelledCtx, tc.fromBlock, tc.toBlock)
			} else {
				actualBlocks = d.GetEventsByBlockRange(ctx, tc.fromBlock, tc.toBlock)
			}

			require.Equal(t, tc.expectedBlocks, actualBlocks, tc.description)
		})
	}
}

func generateEvent(blockNum uint32) (*types.Log, testEvent) {
	h := common.HexToHash(strconv.Itoa(int(blockNum)))
	header := types.Header{
		Number:     big.NewInt(int64(blockNum)),
		ParentHash: common.HexToHash("foo"),
	}
	blockHash := header.Hash()
	log := &types.Log{
		Address:     contractAddr,
		BlockNumber: uint64(blockNum),
		Topics: []common.Hash{
			eventSignature,
			h,
		},
		BlockHash: blockHash,
		Data:      nil,
	}
	return log, testEvent(h)
}

func TestWaitForNewBlocks(t *testing.T) {
	ctx := context.Background()
	d, clientMock := NewTestDownloader(t, time.Millisecond*100)

	// at first attempt
	currentBlock := uint64(5)
	expectedBlock := uint64(6)
	aggkittypesBlockHeader := aggkittypes.NewBlockHeader(6, common.Hash{}, 0, nil)
	clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(aggkittypesBlockHeader, nil).Once()
	actualBlock := d.WaitForNewBlocks(ctx, currentBlock)
	assert.Equal(t, expectedBlock, actualBlock)

	// 2 iterations
	clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(aggkittypes.NewBlockHeader(5, common.Hash{}, 0, nil), nil).Once()
	clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(aggkittypes.NewBlockHeader(6, common.Hash{}, 0, nil), nil).Once()

	actualBlock = d.WaitForNewBlocks(ctx, currentBlock)
	assert.Equal(t, expectedBlock, actualBlock)

	// after error from client
	clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(nil, errors.New("foo")).Once()
	clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(aggkittypes.NewBlockHeader(6, common.Hash{}, 0, nil), nil).Once()
	actualBlock = d.WaitForNewBlocks(ctx, currentBlock)
	assert.Equal(t, expectedBlock, actualBlock)
}

func TestWaitForNewBlocksWithReorgDetection(t *testing.T) {
	ctx := context.Background()

	t.Run("reorg detected - different hash", func(t *testing.T) {
		rh := &RetryHandler{
			MaxRetryAttemptsAfterError: 5,
			RetryAfterErrorPeriod:      time.Millisecond,
		}
		clientMock := aggkittypesmocks.NewMultiDownloader(t)
		reorgDetectorMock := NewReorgDetectorMock(t)

		d, err := NewEVMDownloader("test",
			clientMock, syncBlockChunck, aggkittypes.LatestBlock, time.Millisecond,
			buildAppender(), []common.Address{contractAddr}, rh,
			aggkittypes.FinalizedBlock,
			reorgDetectorMock, "test-reorg-detector-id",
		)
		require.NoError(t, err)

		latestSyncedBlock := uint64(5)
		currentBlockNumber := uint64(4)

		latestHeader := &types.Header{Number: big.NewInt(int64(currentBlockNumber))}

		headerHash := latestHeader.Hash()
		trackedBlock := &reorgdetector.Header{Hash: common.HexToHash("0x456")}

		clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(
			aggkittypes.NewBlockHeaderFromEthHeader(latestHeader), nil).Once()
		reorgDetectorMock.EXPECT().GetTrackedBlockByBlockNumber("test-reorg-detector-id", currentBlockNumber).Return(trackedBlock, nil).Once()
		reorgDetectorMock.EXPECT().AddBlockToTrack(ctx, "test-reorg-detector-id", currentBlockNumber, headerHash).Return(nil).Once()

		actualBlock := d.WaitForNewBlocks(ctx, latestSyncedBlock)
		assert.Equal(t, uint64(4), actualBlock)

		reorgDetectorMock.AssertExpectations(t)
		clientMock.AssertExpectations(t)
	})

	t.Run("reorg detector error", func(t *testing.T) {
		rh := &RetryHandler{
			MaxRetryAttemptsAfterError: 5,
			RetryAfterErrorPeriod:      time.Millisecond,
		}
		clientMock := aggkittypesmocks.NewMultiDownloader(t)
		reorgDetectorMock := NewReorgDetectorMock(t)

		d, err := NewEVMDownloader("test",
			clientMock, syncBlockChunck, aggkittypes.LatestBlock, time.Millisecond,
			buildAppender(), []common.Address{contractAddr}, rh,
			aggkittypes.FinalizedBlock,
			reorgDetectorMock, "test-reorg-detector-id",
		)
		require.NoError(t, err)

		latestSyncedBlock := uint64(5)
		currentBlockNumber := uint64(5)

		latestHeader := &types.Header{Number: big.NewInt(int64(currentBlockNumber))}
		latestHeaderNext := &types.Header{Number: big.NewInt(int64(currentBlockNumber + 1))}

		clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(
			aggkittypes.NewBlockHeaderFromEthHeader(latestHeader), nil).Once()
		reorgDetectorMock.EXPECT().GetTrackedBlockByBlockNumber("test-reorg-detector-id", currentBlockNumber).Return(nil, errors.New("database error")).Once()
		clientMock.EXPECT().HeaderByNumber(ctx, mock.Anything).Return(aggkittypes.NewBlockHeaderFromEthHeader(latestHeaderNext), nil).Once()
		headerHashNext := latestHeaderNext.Hash()
		reorgDetectorMock.EXPECT().AddBlockToTrack(ctx, "test-reorg-detector-id", currentBlockNumber+1, headerHashNext).Return(nil).Once()

		actualBlock := d.WaitForNewBlocks(ctx, latestSyncedBlock)
		assert.Equal(t, uint64(6), actualBlock)

		reorgDetectorMock.AssertExpectations(t)
		clientMock.AssertExpectations(t)
	})
}

func TestGetBlockHeader(t *testing.T) {
	ctx := context.Background()
	d, clientMock := NewTestDownloader(t, time.Millisecond)

	blockNum := uint64(5)
	blockNumBig := aggkittypes.NewBlockNumber(blockNum)
	parentHash := common.HexToHash("0x4343")
	returnedBlockEth := &aggkittypes.BlockHeader{
		Number:     blockNum,
		Hash:       common.HexToHash("0xabc"),
		ParentHash: &parentHash,
	}
	returnedBlock := &aggkittypes.BlockHeader{
		Number:     blockNum,
		Hash:       returnedBlockEth.Hash,
		ParentHash: returnedBlockEth.ParentHash,
	}
	expectedBlock := EVMBlockHeader{
		Num:        5,
		Hash:       returnedBlockEth.Hash,
		ParentHash: *returnedBlockEth.ParentHash,
	}

	// at first attempt
	clientMock.EXPECT().HeaderByNumber(ctx, blockNumBig).Return(returnedBlock, nil).Once()
	actualBlock, isCanceled := d.GetBlockHeader(ctx, blockNum)
	assert.Equal(t, expectedBlock, actualBlock)
	assert.False(t, isCanceled)

	// after error from client
	clientMock.EXPECT().HeaderByNumber(ctx, blockNumBig).Return(nil, errors.New("foo")).Once()
	clientMock.EXPECT().HeaderByNumber(ctx, blockNumBig).Return(returnedBlock, nil).Once()
	actualBlock, isCanceled = d.GetBlockHeader(ctx, blockNum)
	assert.Equal(t, expectedBlock, actualBlock)
	assert.False(t, isCanceled)

	// header not found default
	clientMock.EXPECT().HeaderByNumber(ctx, blockNumBig).Return(nil, ethereum.NotFound).Once()
	clientMock.EXPECT().HeaderByNumber(ctx, blockNumBig).Return(returnedBlock, nil).Once()
	actualBlock, isCanceled = d.GetBlockHeader(ctx, 5)
	assert.Equal(t, expectedBlock, actualBlock)
	assert.False(t, isCanceled)

	// header not found default TO
	d, clientMock = NewTestDownloader(t, 0)
	clientMock.EXPECT().HeaderByNumber(ctx, blockNumBig).Return(nil, ethereum.NotFound).Once()
	clientMock.EXPECT().HeaderByNumber(ctx, blockNumBig).Return(returnedBlock, nil).Once()
	actualBlock, isCanceled = d.GetBlockHeader(ctx, 5)
	assert.Equal(t, expectedBlock, actualBlock)
	assert.False(t, isCanceled)
}

func TestFilterQueryToString(t *testing.T) {
	addr1 := common.HexToAddress("0xf000")
	addr2 := common.HexToAddress("0xabcd")
	query := ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(1000),
		Addresses: []common.Address{addr1, addr2},
		ToBlock:   new(big.Int).SetUint64(1100),
	}

	assert.Equal(t, "FromBlock: 1000, ToBlock: 1100, Addresses: [0x000000000000000000000000000000000000f000 0x000000000000000000000000000000000000ABcD], Topics: []", filterQueryToString(query))

	query = ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(1000),
		Addresses: []common.Address{addr1, addr2},
		ToBlock:   new(big.Int).SetUint64(1100),
		Topics:    [][]common.Hash{{common.HexToHash("0x1234"), common.HexToHash("0x5678")}},
	}
	assert.Equal(t, "FromBlock: 1000, ToBlock: 1100, Addresses: [0x000000000000000000000000000000000000f000 0x000000000000000000000000000000000000ABcD], Topics: [[0x0000000000000000000000000000000000000000000000000000000000001234 0x0000000000000000000000000000000000000000000000000000000000005678]]", filterQueryToString(query))
}

func TestGetLogs(t *testing.T) {
	t.Run("timeout scenario", func(t *testing.T) {
		mockEthClient := aggkittypesmocks.NewMultiDownloader(t)
		sut := EVMDownloaderImplementation{
			ethClient:        mockEthClient,
			addressesToQuery: []common.Address{contractAddr},
			log:              log.WithFields("test", "EVMDownloaderImplementation"),
			rh: &RetryHandler{
				RetryAfterErrorPeriod:      time.Millisecond,
				MaxRetryAttemptsAfterError: 5,
			},
		}
		ctx := context.TODO()
		// First call times out
		mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return(nil, fmt.Errorf("network error %w", context.DeadlineExceeded)).After(10 * time.Millisecond).Once()
		// Second call succeeds after retry
		mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return(nil, nil).Once()
		logs := sut.GetLogs(ctx, 0, 1)
		require.Equal(t, []types.Log{}, logs)
	})

	t.Run("success scenario", func(t *testing.T) {
		mockEthClient := aggkittypesmocks.NewMultiDownloader(t)
		sut := EVMDownloaderImplementation{
			ethClient:        mockEthClient,
			addressesToQuery: []common.Address{contractAddr},
			log:              log.WithFields("test", "EVMDownloaderImplementation"),
			rh: &RetryHandler{
				RetryAfterErrorPeriod:      time.Millisecond,
				MaxRetryAttemptsAfterError: 5,
			},
		}
		ctx := context.TODO()
		// Call succeeds immediately
		mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return(nil, nil).Once()
		logs := sut.GetLogs(ctx, 0, 1)
		require.Equal(t, []types.Log{}, logs)
	})
}

func TestDownloadBeforeFinalized(t *testing.T) {
	steps := []evmTestStep{
		{finalizedBlock: 33, fromBlock: 1, toBlock: 11, waitForNewBlocks: true, waitForNewBlocksRequest: 0, waitForNewBlockReply: 35, getBlockHeader: &EVMBlockHeader{Num: 11}},
		{finalizedBlock: 33, fromBlock: 12, toBlock: 22, eventsReponse: EVMBlocks{createEVMBlock(t, 14, true)}, getBlockHeader: &EVMBlockHeader{Num: 22}},
		// It returns the last block of range, so it don't need to create a empty one
		{finalizedBlock: 33, fromBlock: 23, toBlock: 33, eventsReponse: EVMBlocks{createEVMBlock(t, 33, true)}},
		// It reaches the top of chain (block 35) with no events, and finalized (33) is still behind
		// fromBlock (34): requestToBlock is reported as an (unfinalized) empty block instead of
		// looping forever without making progress (regression test for the aggsender-stall bug).
		{finalizedBlock: 33, fromBlock: 34, toBlock: 35, getBlockHeader: &EVMBlockHeader{Num: 35}},
		// Chain advances to 60. Still below finalized(33)/(35), so the range keeps extending
		// (RPC-friendly) instead of being reported block by block...
		{finalizedBlock: 33, fromBlock: 36, toBlock: 46, waitForNewBlocks: true, waitForNewBlocksRequest: 35, waitForNewBlockReply: 60},
		{finalizedBlock: 35, fromBlock: 36, toBlock: 56},
		// ...until it reaches the new top (block 60), which gets reported as empty even though
		// finalized (35) is still behind it.
		{finalizedBlock: 35, fromBlock: 36, toBlock: 60, getBlockHeader: &EVMBlockHeader{Num: 60}},
		{finalizedBlock: 35, fromBlock: 61, toBlock: 61, waitForNewBlocks: true, waitForNewBlocksRequest: 60, waitForNewBlockReply: 61, getBlockHeader: &EVMBlockHeader{Num: 61}},
		{finalizedBlock: 35, fromBlock: 62, toBlock: 62, waitForNewBlocks: true, waitForNewBlocksRequest: 61, waitForNewBlockReply: 62, getBlockHeader: &EVMBlockHeader{Num: 62}},
	}
	runSteps(t, 1, steps)
}

func TestCaseAskLastBlockIfFinalitySameAsTargetBlock(t *testing.T) {
	steps := []evmTestStep{
		{finalizedBlock: 105, fromBlock: 99, toBlock: 105, waitForNewBlocks: true, waitForNewBlocksRequest: 0, waitForNewBlockReply: 105, getBlockHeader: &EVMBlockHeader{Num: 105}},
		{finalizedBlock: 110, fromBlock: 106, toBlock: 110, waitForNewBlocks: true, waitForNewBlocksRequest: 105, waitForNewBlockReply: 110, getBlockHeader: &EVMBlockHeader{Num: 110}},
		// Here is the bug:
		// - the range 111-115 returns block: 106. So the code must emit the block 106 and also the block 115 as empty (last block)
		{finalizedBlock: 115, fromBlock: 111, toBlock: 115, waitForNewBlocks: true, waitForNewBlocksRequest: 110, waitForNewBlockReply: 115, eventsReponse: EVMBlocks{createEVMBlock(t, 106, false)}, getBlockHeader: &EVMBlockHeader{Num: 115}},
	}
	runSteps(t, 99, steps)
}

func buildAppender() LogAppenderMap {
	appender := make(LogAppenderMap)
	appender[eventSignature] = func(b *EVMBlock, l types.Log) error {
		b.Events = append(b.Events, testEvent(l.Topics[1]))
		return nil
	}
	return appender
}

func NewTestDownloader(t *testing.T, retryPeriod time.Duration) (*EVMDownloader, *aggkittypesmocks.MultiDownloader) {
	t.Helper()

	rh := &RetryHandler{
		MaxRetryAttemptsAfterError: 5,
		RetryAfterErrorPeriod:      retryPeriod,
	}
	clientMock := aggkittypesmocks.NewMultiDownloader(t)
	d, err := NewEVMDownloader("test",
		clientMock, syncBlockChunck, aggkittypes.LatestBlock, time.Millisecond,
		buildAppender(), []common.Address{contractAddr}, rh,
		aggkittypes.FinalizedBlock,
		nil,                      // reorgDetector - nil for tests
		"test-reorg-detector-id", // reorgDetectorID
	)
	require.NoError(t, err)
	return d, clientMock
}

func createEVMBlock(t *testing.T, num uint64, isSafeBlock bool) *EVMBlock {
	t.Helper()
	return &EVMBlock{
		IsFinalizedBlock: isSafeBlock,
		EVMBlockHeader: EVMBlockHeader{
			Num:        num,
			Hash:       common.HexToHash(fmt.Sprintf("0x%.2X", num)),
			ParentHash: common.HexToHash(fmt.Sprintf("0x%.2X", num-1)),
			Timestamp:  uint64(time.Now().Unix()),
		},
	}
}

type evmTestStep struct {
	finalizedBlock          uint64
	fromBlock, toBlock      uint64
	eventsReponse           EVMBlocks
	waitForNewBlocks        bool
	waitForNewBlocksRequest uint64
	waitForNewBlockReply    uint64
	getBlockHeader          *EVMBlockHeader
}

func runSteps(t *testing.T, fromBlock uint64, steps []evmTestStep) {
	t.Helper()
	mockEthDownloader := NewEVMDownloaderMock(t)

	ctx := context.Background()
	ctx1, cancel := context.WithCancel(ctx)
	defer cancel()

	downloader, _ := NewTestDownloader(t, time.Millisecond)
	downloader.EVMDownloaderInterface = mockEthDownloader

	for i := 0; i < len(steps); i++ {
		log.Info("iteration: ", i, "------------------------------------------------")
		downloadCh := make(chan EVMBlock, 100)
		downloader, _ := NewTestDownloader(t, time.Millisecond)
		downloader.EVMDownloaderInterface = mockEthDownloader
		downloader.setStopDownloaderOnIterationN(i + 1)
		expectedBlocks := EVMBlocks{}
		for _, step := range steps[:i+1] {
			mockEthDownloader.EXPECT().GetLastFinalizedBlock(mock.Anything).Return(step.finalizedBlock, nil).Once()
			if step.waitForNewBlocks {
				mockEthDownloader.EXPECT().WaitForNewBlocks(mock.Anything, step.waitForNewBlocksRequest).Return(step.waitForNewBlockReply).Once()
			}
			mockEthDownloader.EXPECT().GetEventsByBlockRange(mock.Anything, step.fromBlock, step.toBlock).
				Return(step.eventsReponse).Once()
			expectedBlocks = append(expectedBlocks, step.eventsReponse...)
			if step.getBlockHeader != nil {
				log.Infof("iteration:%d : GetBlockHeader(%d) ", i, step.getBlockHeader.Num)
				mockEthDownloader.EXPECT().GetBlockHeader(mock.Anything, step.getBlockHeader.Num).Return(*step.getBlockHeader, false).Once()
				expectedBlocks = append(expectedBlocks, &EVMBlock{
					EVMBlockHeader:   *step.getBlockHeader,
					IsFinalizedBlock: step.getBlockHeader.Num <= step.finalizedBlock,
				})
			}
		}
		downloader.Download(ctx1, fromBlock, downloadCh, nil, false)
		mockEthDownloader.AssertExpectations(t)
		for _, expectedBlock := range expectedBlocks {
			log.Debugf("waiting block %d ", expectedBlock.Num)
			actualBlock := <-downloadCh
			log.Debugf("block %d received!", actualBlock.Num)
			require.Equal(t, *expectedBlock, actualBlock)
		}
	}
}

func TestTooManyResultsErrorHandling(t *testing.T) {
	mockEthClient := aggkittypesmocks.NewMultiDownloader(t)
	sut := EVMDownloaderImplementation{
		ethClient:        mockEthClient,
		addressesToQuery: []common.Address{contractAddr},
		log:              log.WithFields("test", "EVMDownloaderImplementation"),
		rh: &RetryHandler{
			RetryAfterErrorPeriod:      time.Millisecond,
			MaxRetryAttemptsAfterError: 5,
		},
	}

	ctx := context.Background()
	fromBlock := uint64(100)
	toBlock := uint64(200)

	// First call returns "too many results" error
	tooManyResultsErr := errors.New("Query returned more than 20000 results.")
	mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return(nil, tooManyResultsErr).Once()

	// Second call for first batch (100-149) succeeds
	firstBatchLogs := []types.Log{
		{
			Address:     contractAddr,
			BlockNumber: 125,
			Topics:      []common.Hash{eventSignature},
			BlockHash:   common.HexToHash("0x123"),
		},
	}
	mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return(firstBatchLogs, nil).Once()

	// Third call for second batch (150-199) succeeds
	secondBatchLogs := []types.Log{
		{
			Address:     contractAddr,
			BlockNumber: 175,
			Topics:      []common.Hash{eventSignature},
			BlockHash:   common.HexToHash("0x456"),
		},
	}
	mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return(secondBatchLogs, nil).Once()

	// Fourth call for third batch (200-200) succeeds
	thirdBatchLogs := []types.Log{
		{
			Address:     contractAddr,
			BlockNumber: 200,
			Topics:      []common.Hash{eventSignature},
			BlockHash:   common.HexToHash("0x789"),
		},
	}
	mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return(thirdBatchLogs, nil).Once()

	result := sut.getUnfilteredLogs(ctx, fromBlock, toBlock)

	// Should combine all batches
	expected := make([]types.Log, 0, len(firstBatchLogs)+len(secondBatchLogs)+len(thirdBatchLogs))
	expected = append(expected, firstBatchLogs...)
	expected = append(expected, secondBatchLogs...)
	expected = append(expected, thirdBatchLogs...)
	assert.Equal(t, expected, result)
}

func TestGetLastFinalizedBlock(t *testing.T) {
	ctx := context.Background()

	t.Run("With finalizedBlockType set", func(t *testing.T) {
		mockClient := aggkittypesmocks.NewMultiDownloader(t)
		finalizedBlockType := aggkittypes.FinalizedBlock
		blockFinality := aggkittypes.LatestBlock

		sut := EVMDownloaderImplementation{
			ethClient:          mockClient,
			finalizedBlockType: &finalizedBlockType,
			blockFinality:      blockFinality,
			log:                log.WithFields("test", "EVMDownloaderImplementation"),
		}

		mockClient.EXPECT().BlockNumber(ctx,
			finalizedBlockType).Return(uint64(100), nil).Once()

		blockNumber, err := sut.GetLastFinalizedBlock(ctx)
		require.NoError(t, err)
		require.Equal(t, uint64(100), blockNumber)
	})

	t.Run("With finalizedBlockType nil - uses blockFinality", func(t *testing.T) {
		mockClient := aggkittypesmocks.NewMultiDownloader(t)
		blockFinality := aggkittypes.LatestBlock

		sut := EVMDownloaderImplementation{
			ethClient:          mockClient,
			finalizedBlockType: nil,
			blockFinality:      blockFinality,
			log:                log.WithFields("test", "EVMDownloaderImplementation"),
		}

		mockClient.EXPECT().BlockNumber(ctx,
			blockFinality).Return(uint64(200), nil).Once()

		blockNumber, err := sut.GetLastFinalizedBlock(ctx)
		require.NoError(t, err)
		require.Equal(t, uint64(200), blockNumber)
	})
}

// newMockDownloader returns an EVMDownloader with a mocked EVMDownloaderInterface injected.
func newMockDownloader(t *testing.T) (*EVMDownloader, *EVMDownloaderMock) {
	t.Helper()
	downloader, _ := NewTestDownloader(t, time.Millisecond)
	iface := NewEVMDownloaderMock(t)
	downloader.EVMDownloaderInterface = iface
	return downloader, iface
}

func blockHeader(num uint64) EVMBlockHeader {
	return EVMBlockHeader{
		Num:  num,
		Hash: common.HexToHash(fmt.Sprintf("0x%x", num)),
	}
}

func drainChannel(ch chan EVMBlock) []EVMBlock {
	result := make([]EVMBlock, 0)
	for b := range ch {
		result = append(result, b)
	}
	return result
}

// TestDownload_LastBlockNum_BlockWithEvents verifies that when lastBlockNum is set and the
// target block has events, the block is reported and Download stops.
func TestDownload_LastBlockNum_BlockWithEvents(t *testing.T) {
	t.Parallel()
	downloader, iface := newMockDownloader(t)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	lastBlock := uint64(5)
	// Initial WaitForNewBlocks called with 0
	iface.EXPECT().WaitForNewBlocks(mock.Anything, uint64(0)).Return(uint64(10)).Once()
	iface.EXPECT().GetLastFinalizedBlock(mock.Anything).Return(uint64(10), nil).Once()
	eventsBlock := &EVMBlock{
		IsFinalizedBlock: true,
		EVMBlockHeader:   blockHeader(5),
		Events:           []any{testEvent(common.HexToHash("0xAA"))},
	}
	iface.EXPECT().GetEventsByBlockRange(mock.Anything, uint64(5), uint64(5)).Return(EVMBlocks{eventsBlock}).Once()

	downloadCh := make(chan EVMBlock, 10)
	downloader.Download(ctx, 5, downloadCh, &lastBlock, false)

	received := drainChannel(downloadCh)
	require.Len(t, received, 1)
	require.Equal(t, uint64(5), received[0].Num)
	require.Equal(t, eventsBlock.Events, received[0].Events)
	require.True(t, received[0].IsFinalizedBlock)
}

// TestDownload_EmptyBlock verifies empty-block reporting for every combination of
// includeEmptyFirstBlock and finality zone. GetBlockHeader must always be called exactly once.
func TestDownload_EmptyBlock(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                 string
		finalizedBlock       uint64
		includeEmptyFirst    bool
		wantIsFinalizedBlock bool
	}{
		// finalized zone — normal path (includeEmptyFirstBlock=false)
		{"finalized/noFlag", 10, false, true},
		// finalized zone — pre-report path (includeEmptyFirstBlock=true); GetBlockHeader called once, not twice
		{"finalized/withFlag", 10, true, true},
		// not-finalized zone — pre-report path forces immediate report without waiting for finality
		{"notFinalized/withFlag", 3, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			downloader, iface := newMockDownloader(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			lastBlock := uint64(5)
			iface.EXPECT().WaitForNewBlocks(mock.Anything, uint64(0)).Return(uint64(10)).Once()
			iface.EXPECT().GetLastFinalizedBlock(mock.Anything).Return(tc.finalizedBlock, nil).Once()
			iface.EXPECT().GetEventsByBlockRange(mock.Anything, uint64(5), uint64(5)).Return(EVMBlocks{}).Once()
			iface.EXPECT().GetBlockHeader(mock.Anything, uint64(5)).Return(blockHeader(5), false).Once()

			downloadCh := make(chan EVMBlock, 10)
			downloader.Download(ctx, 5, downloadCh, &lastBlock, tc.includeEmptyFirst)

			received := drainChannel(downloadCh)
			require.Len(t, received, 1)
			require.Equal(t, uint64(5), received[0].Num)
			require.Empty(t, received[0].Events)
			require.Equal(t, tc.wantIsFinalizedBlock, received[0].IsFinalizedBlock)
		})
	}
}

// TestDownload_LastBlockNum_MultipleBlocksInRange verifies that when lastBlockNum > fromBlock,
// all blocks up to lastBlockNum are reported and Download stops after that.
func TestDownload_LastBlockNum_MultipleBlocksInRange(t *testing.T) {
	t.Parallel()
	downloader, iface := newMockDownloader(t)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	lastBlock := uint64(7)
	iface.EXPECT().WaitForNewBlocks(mock.Anything, uint64(0)).Return(uint64(10)).Once()
	iface.EXPECT().GetLastFinalizedBlock(mock.Anything).Return(uint64(10), nil).Once()
	// Block 6 has events; block 7 is empty → reportEmptyBlock(7) called
	eventsBlock6 := &EVMBlock{
		IsFinalizedBlock: true,
		EVMBlockHeader:   blockHeader(6),
		Events:           []any{testEvent(common.HexToHash("0xBB"))},
	}
	iface.EXPECT().GetEventsByBlockRange(mock.Anything, uint64(5), uint64(7)).Return(EVMBlocks{eventsBlock6}).Once()
	hdr7 := blockHeader(7)
	iface.EXPECT().GetBlockHeader(mock.Anything, uint64(7)).Return(hdr7, false).Once()

	downloadCh := make(chan EVMBlock, 10)
	downloader.Download(ctx, 5, downloadCh, &lastBlock, false)

	received := drainChannel(downloadCh)
	require.Len(t, received, 2)
	require.Equal(t, uint64(6), received[0].Num)
	require.Equal(t, eventsBlock6.Events, received[0].Events)
	require.Equal(t, uint64(7), received[1].Num)
	require.Empty(t, received[1].Events)
	require.True(t, received[1].IsFinalizedBlock)
}

// --- SetLogsHook ---

func TestEVMDownloaderImplementation_SetLogsHook_NoPreviousHook(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "SetLogsHook")}

	hook := LogsHookFunc(func(_ context.Context, _, _ uint64, logs []types.Log) []types.Log { return logs })
	prev := sut.SetLogsHook(hook)

	require.Nil(t, prev, "no previous hook should be returned when none was set")
	require.NotNil(t, sut.logsHook)
}

func TestEVMDownloaderImplementation_SetLogsHook_ReplacesPreviousHook(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "SetLogsHook")}

	firstHook := LogsHookFunc(func(_ context.Context, _, _ uint64, logs []types.Log) []types.Log { return logs })
	secondHook := LogsHookFunc(func(_ context.Context, _, _ uint64, _ []types.Log) []types.Log { return nil })

	sut.SetLogsHook(firstHook)
	prev := sut.SetLogsHook(secondHook)

	require.NotNil(t, prev, "previous hook should be returned")
	// Verify prev is the first hook by calling it and checking it returns logs unchanged.
	sentinel := []types.Log{{BlockNumber: 99}}
	require.Equal(t, sentinel, prev(context.Background(), 0, 0, sentinel))
	// Current hook is second (returns nil).
	require.Nil(t, sut.logsHook(context.Background(), 0, 0, sentinel))
}

func TestEVMDownloaderImplementation_SetLogsHook_ClearsHook(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "SetLogsHook")}

	hook := LogsHookFunc(func(_ context.Context, _, _ uint64, logs []types.Log) []types.Log { return logs })
	sut.SetLogsHook(hook)
	prev := sut.SetLogsHook(nil)

	require.NotNil(t, prev, "previous hook should be returned when clearing")
	require.Nil(t, sut.logsHook)
}

func TestEVMDownloader_SetLogsHook_DelegatesToImplementation(t *testing.T) {
	t.Parallel()
	downloader, _ := NewTestDownloader(t, time.Millisecond)
	// NewTestDownloader sets EVMDownloaderInterface to a real *EVMDownloaderImplementation.
	impl, ok := downloader.EVMDownloaderInterface.(*EVMDownloaderImplementation)
	require.True(t, ok)

	hook := LogsHookFunc(func(_ context.Context, _, _ uint64, logs []types.Log) []types.Log { return logs })
	prev := downloader.SetLogsHook(hook)

	require.Nil(t, prev, "no previous hook")
	require.NotNil(t, impl.logsHook, "hook should be set on the underlying implementation")
}

func TestEVMDownloader_SetLogsHook_ReturnsNilForNonImplementation(t *testing.T) {
	t.Parallel()
	// Replace the underlying implementation with a mock (not *EVMDownloaderImplementation).
	downloader, iface := newMockDownloader(t)
	_ = iface // mock is not *EVMDownloaderImplementation

	hook := LogsHookFunc(func(_ context.Context, _, _ uint64, logs []types.Log) []types.Log { return logs })
	prev := downloader.SetLogsHook(hook)

	require.Nil(t, prev, "should return nil when underlying impl is not *EVMDownloaderImplementation")
}

func TestEVMDownloaderImplementation_SetLogsHook_HookInvokedInGetEventsByBlockRange(t *testing.T) {
	t.Parallel()
	mockEthClient := aggkittypesmocks.NewMultiDownloader(t)
	sut := EVMDownloaderImplementation{
		ethClient:        mockEthClient,
		addressesToQuery: []common.Address{contractAddr},
		log:              log.WithFields("test", "SetLogsHook"),
		rh: &RetryHandler{
			RetryAfterErrorPeriod:      time.Millisecond,
			MaxRetryAttemptsAfterError: 5,
		},
	}

	rawLog := types.Log{BlockNumber: 10, Topics: []common.Hash{eventSignature}, Address: contractAddr}
	// FilterLogs returns one log; the hook filters it out.
	mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{rawLog}, nil).Once()

	var hookCalledFrom, hookCalledTo uint64
	sut.SetLogsHook(func(_ context.Context, from, to uint64, logs []types.Log) []types.Log {
		hookCalledFrom = from
		hookCalledTo = to
		return nil // drop all logs
	})

	blocks := sut.GetEventsByBlockRange(context.Background(), 1, 20)

	require.Empty(t, blocks, "hook dropped all logs so no blocks should be emitted")
	require.Equal(t, uint64(1), hookCalledFrom)
	require.Equal(t, uint64(20), hookCalledTo)
}

func TestReportEmptyBlock_MissingBlock(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		resolvedNum  uint64
		wantReported bool
	}{
		{"block exists", 10, true},
		{"missing block resolved to a previous block inside the window", 8, true},
		{"missing block resolved to the first block of the window", 5, true},
		{"missing block resolved before the window is not reported", 4, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			downloader, iface := newMockDownloader(t)
			iface.EXPECT().GetBlockHeader(mock.Anything, uint64(10)).Return(blockHeader(tc.resolvedNum), false).Once()

			downloadCh := make(chan EVMBlock, 1)
			downloader.reportEmptyBlock(t.Context(), downloadCh, 10, 5, 20)
			close(downloadCh)

			received := drainChannel(downloadCh)
			if !tc.wantReported {
				require.Empty(t, received)
				return
			}
			require.Len(t, received, 1)
			require.Equal(t, tc.resolvedNum, received[0].Num)
			require.True(t, received[0].IsFinalizedBlock)
		})
	}
}

func TestReportEmptyBlock_Canceled(t *testing.T) {
	t.Parallel()
	downloader, iface := newMockDownloader(t)
	iface.EXPECT().GetBlockHeader(mock.Anything, uint64(10)).Return(EVMBlockHeader{}, true).Once()
	downloadCh := make(chan EVMBlock, 1)
	downloader.reportEmptyBlock(t.Context(), downloadCh, 10, 5, 20)
	close(downloadCh)
	require.Empty(t, drainChannel(downloadCh))
}

// TestDownload_LastBlockMissingResolvesToReportedBlock verifies that when the end of the window is a missing block
// that resolves to a block already reported (with events), it is not reported a second time as an empty block.
func TestDownload_LastBlockMissingResolvesToReportedBlock(t *testing.T) {
	t.Parallel()
	downloader, iface := newMockDownloader(t)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	lastBlock := uint64(7)
	iface.EXPECT().WaitForNewBlocks(mock.Anything, uint64(0)).Return(uint64(10)).Once()
	iface.EXPECT().GetLastFinalizedBlock(mock.Anything).Return(uint64(10), nil).Once()
	// Block 6 has events and block 7 is missing, so it resolves to block 6
	eventsBlock6 := &EVMBlock{
		IsFinalizedBlock: true,
		EVMBlockHeader:   blockHeader(6),
		Events:           []any{testEvent(common.HexToHash("0xBB"))},
	}
	iface.EXPECT().GetEventsByBlockRange(mock.Anything, uint64(5), uint64(7)).Return(EVMBlocks{eventsBlock6}).Once()
	iface.EXPECT().GetBlockHeader(mock.Anything, uint64(7)).Return(blockHeader(6), false).Once()

	downloadCh := make(chan EVMBlock, 10)
	downloader.Download(ctx, 5, downloadCh, &lastBlock, false)

	received := drainChannel(downloadCh)
	require.Len(t, received, 1, "block 6 must be reported only once")
	require.Equal(t, uint64(6), received[0].Num)
	require.Equal(t, eventsBlock6.Events, received[0].Events)
}

// TestDownload_InitialBlockMissing verifies that, when the forced first block can't be reported
// (it is missing on the node and resolves to a block before the window), Download closes the channel
// without sending anything.
func TestDownload_InitialBlockMissing(t *testing.T) {
	t.Parallel()
	for _, finalizedBlock := range []uint64{10, 3} {
		t.Run(fmt.Sprintf("finalized=%d", finalizedBlock), func(t *testing.T) {
			t.Parallel()
			downloader, iface := newMockDownloader(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			lastBlock := uint64(5)
			iface.EXPECT().WaitForNewBlocks(mock.Anything, uint64(0)).Return(uint64(10)).Once()
			iface.EXPECT().GetLastFinalizedBlock(mock.Anything).Return(finalizedBlock, nil).Once()
			iface.EXPECT().GetEventsByBlockRange(mock.Anything, uint64(5), uint64(5)).Return(EVMBlocks{}).Once()
			// block 5 is missing, the client resolves it to block 4 (before the window)
			iface.EXPECT().GetBlockHeader(mock.Anything, uint64(5)).Return(blockHeader(4), false).Once()

			downloadCh := make(chan EVMBlock, 10)
			downloader.Download(ctx, 5, downloadCh, &lastBlock, true)

			require.Empty(t, drainChannel(downloadCh))
			require.NoError(t, ctx.Err())
		})
	}
}

// --- SetLogsEnricher ---

func TestEVMDownloaderImplementation_SetLogsEnricher_NoPrevious(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "SetLogsEnricher")}

	enricher := LogsEnricherFunc(func(_ context.Context, _ []types.Log) error { return nil })
	prev := sut.SetLogsEnricher(enricher)

	require.Nil(t, prev, "no previous enricher should be returned when none was set")
	require.NotNil(t, sut.logsEnricher)
}

func TestEVMDownloaderImplementation_SetLogsEnricher_ReplacesPrevious(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "SetLogsEnricher")}

	first := LogsEnricherFunc(func(_ context.Context, _ []types.Log) error { return nil })
	second := LogsEnricherFunc(func(_ context.Context, _ []types.Log) error { return errors.New("second") })

	sut.SetLogsEnricher(first)
	prev := sut.SetLogsEnricher(second)

	require.NotNil(t, prev, "previous enricher should be returned")
	require.NoError(t, prev(context.Background(), nil))
	require.Error(t, sut.logsEnricher(context.Background(), nil))
}

func TestEVMDownloaderImplementation_SetLogsEnricher_Clears(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "SetLogsEnricher")}

	sut.SetLogsEnricher(func(_ context.Context, _ []types.Log) error { return nil })
	prev := sut.SetLogsEnricher(nil)

	require.NotNil(t, prev, "previous enricher should be returned when clearing")
	require.Nil(t, sut.logsEnricher)
}

func TestEVMDownloader_SetLogsEnricher_DelegatesToImplementation(t *testing.T) {
	t.Parallel()
	downloader, _ := NewTestDownloader(t, time.Millisecond)
	impl, ok := downloader.EVMDownloaderInterface.(*EVMDownloaderImplementation)
	require.True(t, ok)

	prev := downloader.SetLogsEnricher(func(_ context.Context, _ []types.Log) error { return nil })

	require.Nil(t, prev, "no previous enricher")
	require.NotNil(t, impl.logsEnricher, "enricher should be set on the underlying implementation")
}

func TestEVMDownloader_SetLogsEnricher_ReturnsNilForNonImplementation(t *testing.T) {
	t.Parallel()
	downloader, _ := newMockDownloader(t)

	prev := downloader.SetLogsEnricher(func(_ context.Context, _ []types.Log) error { return nil })

	require.Nil(t, prev, "should return nil when underlying impl is not *EVMDownloaderImplementation")
}

// --- InstallLogsEnricher ---

// TestEVMDownloaderImplementation_InstallLogsEnricher_FirstInstallReportsInstalled proves the bool
// result reports the capability, not the previous function: a first install has no previous enricher
// (nil) and must still report installed=true. Deriving the bool from a non-nil previous function
// would wrongly report the first install as unsupported.
func TestEVMDownloaderImplementation_InstallLogsEnricher_FirstInstallReportsInstalled(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "InstallLogsEnricher")}

	enricher := LogsEnricherFunc(func(_ context.Context, _ []types.Log) error { return nil })
	prev, installed := sut.InstallLogsEnricher(enricher)

	require.True(t, installed, "a first install must report the hook as installed even with a nil previous")
	require.Nil(t, prev, "a first install has no previous enricher")
	require.NotNil(t, sut.logsEnricher)
}

func TestEVMDownloaderImplementation_InstallLogsEnricher_ReplacesPreviousReportsInstalled(t *testing.T) {
	t.Parallel()
	sut := EVMDownloaderImplementation{log: log.WithFields("test", "InstallLogsEnricher")}

	first := LogsEnricherFunc(func(_ context.Context, _ []types.Log) error { return nil })
	second := LogsEnricherFunc(func(_ context.Context, _ []types.Log) error { return errors.New("second") })

	_, _ = sut.InstallLogsEnricher(first)
	prev, installed := sut.InstallLogsEnricher(second)

	require.True(t, installed)
	require.NotNil(t, prev, "the previous enricher must be returned")
	require.NoError(t, prev(context.Background(), nil))
	require.Error(t, sut.logsEnricher(context.Background(), nil))
}

func TestEVMDownloader_InstallLogsEnricher_DelegatesToImplementation(t *testing.T) {
	t.Parallel()
	downloader, _ := NewTestDownloader(t, time.Millisecond)
	impl, ok := downloader.EVMDownloaderInterface.(*EVMDownloaderImplementation)
	require.True(t, ok)

	prev, installed := downloader.InstallLogsEnricher(func(_ context.Context, _ []types.Log) error { return nil })

	require.True(t, installed)
	require.Nil(t, prev)
	require.NotNil(t, impl.logsEnricher, "enricher should be set on the underlying implementation")
}

func TestEVMDownloader_InstallLogsEnricher_UnsupportedImplReturnsFalse(t *testing.T) {
	t.Parallel()
	downloader, _ := newMockDownloader(t)

	prev, installed := downloader.InstallLogsEnricher(func(_ context.Context, _ []types.Log) error { return nil })

	require.False(t, installed,
		"an implementation that does not expose the hook must report it as unsupported")
	require.Nil(t, prev)
}

// --- InstallContextualLogAppenders ---

func TestEVMDownloaderImplementation_InstallContextualLogAppenders_AddsTopicsDeduped(t *testing.T) {
	t.Parallel()
	newTopic := crypto.Keccak256Hash([]byte("bar"))
	sut := EVMDownloaderImplementation{
		log:           log.WithFields("test", "InstallContextual"),
		topicsToQuery: []common.Hash{eventSignature},
	}

	appenders := ContextualLogAppenderMap{
		eventSignature: func(context.Context, *EVMBlock, types.Log) error { return nil },
		newTopic:       func(context.Context, *EVMBlock, types.Log) error { return nil },
	}
	require.True(t, sut.InstallContextualLogAppenders(appenders))

	require.Equal(t, appenders, sut.contextualAppender)
	require.Equal(t, []common.Hash{eventSignature, newTopic}, sut.topicsToQuery,
		"an already-queried topic must not be duplicated and the new topic must be added once")
}

func TestEVMDownloader_InstallContextualLogAppenders_DelegatesToImplementation(t *testing.T) {
	t.Parallel()
	downloader, _ := NewTestDownloader(t, time.Millisecond)
	impl, ok := downloader.EVMDownloaderInterface.(*EVMDownloaderImplementation)
	require.True(t, ok)

	appenders := ContextualLogAppenderMap{
		eventSignature: func(context.Context, *EVMBlock, types.Log) error { return nil },
	}
	require.True(t, downloader.InstallContextualLogAppenders(appenders))
	require.Equal(t, appenders, impl.contextualAppender)
}

func TestEVMDownloader_InstallContextualLogAppenders_UnsupportedImplReturnsFalse(t *testing.T) {
	t.Parallel()
	downloader, _ := newMockDownloader(t)

	appenders := ContextualLogAppenderMap{
		eventSignature: func(context.Context, *EVMBlock, types.Log) error { return nil },
	}
	require.False(t, downloader.InstallContextualLogAppenders(appenders),
		"an implementation that does not expose the hook must report it as unsupported")
}

// TestEVMDownloader_ContextualAppender_ReceivesActiveDownloadContext verifies the downloader invokes
// the contextual appender with the active download context (not a constructor-time context), which
// is the whole point of the optional hook: a canceled download generation can unblock an appender
// whose shared provider flight is still running.
func TestEVMDownloader_ContextualAppender_ReceivesActiveDownloadContext(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond)
	log5, _ := generateEvent(5)

	// WaitForNewBlocks (any header) is consumed first, then GetLastFinalizedBlock, then the block
	// header used to build the block for the fetched log.
	clientMock.EXPECT().HeaderByNumber(mock.Anything, mock.Anything).
		Return(aggkittypes.NewBlockHeader(10, common.Hash{}, 0, nil), nil).Once()
	clientMock.EXPECT().BlockNumber(mock.Anything, mock.Anything).Return(uint64(10), nil).Once()
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
	matchingBlockHeader(t, clientMock, 5)

	type ctxKey struct{}
	var gotCtx context.Context
	require.True(t, d.InstallContextualLogAppenders(ContextualLogAppenderMap{
		eventSignature: func(ctx context.Context, _ *EVMBlock, _ types.Log) error {
			gotCtx = ctx
			return nil
		},
	}))

	ctx := context.WithValue(context.Background(), ctxKey{}, "active-download")
	lastBlock := uint64(5)
	downloadCh := make(chan EVMBlock, 10)
	d.Download(ctx, 5, downloadCh, &lastBlock, false)

	require.NotNil(t, gotCtx, "contextual appender must be invoked during Download")
	require.Equal(t, "active-download", gotCtx.Value(ctxKey{}),
		"contextual appender must receive the active download context, not a constructor-time context")
}

// matchingBlockHeader returns a block header expectation whose hash matches the block hash
// carried by the logs generated by generateEvent for the given block number.
func matchingBlockHeader(t *testing.T, clientMock *aggkittypesmocks.MultiDownloader, blockNum uint64) {
	t.Helper()
	parentHash := common.HexToHash("foo")
	header := types.Header{Number: big.NewInt(int64(blockNum)), ParentHash: common.HexToHash("foo")}
	clientMock.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(blockNum)).
		Return(&aggkittypes.BlockHeader{
			Number:     blockNum,
			Hash:       header.Hash(),
			ParentHash: &parentHash,
		}, nil).Once()
}

func TestEVMDownloader_LogsEnricher_DisabledPreservesOutput(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond)
	log5, ev := generateEvent(5)
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
	matchingBlockHeader(t, clientMock, 5)

	impl, ok := d.EVMDownloaderInterface.(*EVMDownloaderImplementation)
	require.True(t, ok)
	require.Nil(t, impl.logsEnricher, "enricher must be disabled by default")

	blocks := d.GetEventsByBlockRange(context.Background(), 5, 5)
	require.Len(t, blocks, 1)
	require.Equal(t, []interface{}{ev}, blocks[0].Events)
}

func TestEVMDownloader_LogsEnricher_RunsAfterLogsHook(t *testing.T) {
	t.Parallel()

	t.Run("enricher observes the logs produced by the hook", func(t *testing.T) {
		t.Parallel()
		d, clientMock := NewTestDownloader(t, time.Millisecond)
		log5, ev := generateEvent(5)
		clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
		matchingBlockHeader(t, clientMock, 5)

		var order []string
		d.SetLogsHook(func(_ context.Context, _, _ uint64, logs []types.Log) []types.Log {
			order = append(order, "hook")
			return logs
		})
		var enricherLogCount int
		d.SetLogsEnricher(func(_ context.Context, logs []types.Log) error {
			order = append(order, "enricher")
			enricherLogCount = len(logs)
			return nil
		})

		blocks := d.GetEventsByBlockRange(context.Background(), 5, 5)

		require.Equal(t, []string{"hook", "enricher"}, order, "the existing logs hook must run before the enricher")
		require.Equal(t, 1, enricherLogCount)
		require.Len(t, blocks, 1)
		require.Equal(t, []interface{}{ev}, blocks[0].Events)
	})

	t.Run("enricher sees the hook-modified logs", func(t *testing.T) {
		t.Parallel()
		d, clientMock := NewTestDownloader(t, time.Millisecond)
		log5, _ := generateEvent(5)
		clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
		// No block header expectation: if the downloader tried to build a block for the
		// dropped log it would hit an unexpected mock call.

		var order []string
		d.SetLogsHook(func(_ context.Context, _, _ uint64, _ []types.Log) []types.Log {
			order = append(order, "hook")
			return nil // drop everything
		})
		var enricherLogCount int
		d.SetLogsEnricher(func(_ context.Context, logs []types.Log) error {
			order = append(order, "enricher")
			enricherLogCount = len(logs)
			return nil
		})

		blocks := d.GetEventsByBlockRange(context.Background(), 5, 5)

		require.Equal(t, []string{"hook", "enricher"}, order)
		require.Zero(t, enricherLogCount, "enricher must observe the hook-modified (empty) log list")
		require.Empty(t, blocks)
	})
}

func TestEVMDownloader_LogsEnricher_ReceivesActiveDownloadContext(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond)
	log5, _ := generateEvent(5)

	// WaitForNewBlocks (any header) is consumed first, then GetLastFinalizedBlock, then the
	// block header used to build the block for the fetched log.
	clientMock.EXPECT().HeaderByNumber(mock.Anything, mock.Anything).
		Return(aggkittypes.NewBlockHeader(10, common.Hash{}, 0, nil), nil).Once()
	clientMock.EXPECT().BlockNumber(mock.Anything, mock.Anything).Return(uint64(10), nil).Once()
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
	matchingBlockHeader(t, clientMock, 5)

	type ctxKey struct{}
	var gotCtx context.Context
	d.SetLogsEnricher(func(ctx context.Context, _ []types.Log) error {
		gotCtx = ctx
		return nil
	})

	ctx := context.WithValue(context.Background(), ctxKey{}, "active-download")
	lastBlock := uint64(5)
	downloadCh := make(chan EVMBlock, 10)
	d.Download(ctx, 5, downloadCh, &lastBlock, false)

	require.NotNil(t, gotCtx, "enricher must be invoked during Download")
	require.Equal(t, "active-download", gotCtx.Value(ctxKey{}),
		"enricher must receive the active download context, not a constructor-time context")
}

func TestEVMDownloader_LogsEnricher_CanceledDoesNotPublishEmptyCheckpoint(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond)
	log5, _ := generateEvent(5)

	clientMock.EXPECT().HeaderByNumber(mock.Anything, mock.Anything).
		Return(aggkittypes.NewBlockHeader(10, common.Hash{}, 0, nil), nil).Once() // WaitForNewBlocks
	clientMock.EXPECT().BlockNumber(mock.Anything, mock.Anything).Return(uint64(10), nil).Once()
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
	// No block header expectation: an empty checkpoint report would need one and would fail here.

	ctx, cancel := context.WithCancel(context.Background())
	d.SetLogsEnricher(func(enrichCtx context.Context, _ []types.Log) error {
		cancel()
		return enrichCtx.Err()
	})

	downloadCh := make(chan EVMBlock, 10)
	d.Download(ctx, 5, downloadCh, nil, false)

	require.Empty(t, drainChannel(downloadCh),
		"cancellation during enrichment must not publish an empty checkpoint or any progress")
}

// TestEVMDownloaderImplementation_LogsEnricher_ChildContextErrorRetriesWhileParentActive is a
// regression test for a cancellation bug: when the enricher returned an error wrapping
// context.Canceled/context.DeadlineExceeded produced by a child (for example a per-RPC) context
// while the download context was still active, the downloader reported the range as canceled.
// GetEventsByBlockRange then returned a nil (empty) range and Download, whose own context was
// still active, treated it as real progress and advanced the checkpoint, losing the logs. Such a
// child-scoped error must be retried instead.
func TestEVMDownloaderImplementation_LogsEnricher_ChildContextErrorRetriesWhileParentActive(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		childErr error
	}{
		{name: "context.Canceled from a child context", childErr: context.Canceled},
		{name: "context.DeadlineExceeded from a child context", childErr: context.DeadlineExceeded},
		{name: "wrapped child deadline", childErr: fmt.Errorf("rpc deadline exceeded: %w", context.DeadlineExceeded)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, clientMock := NewTestDownloader(t, time.Millisecond)
			log5, ev := generateEvent(5)
			// The retry must reuse the same logs, so only one FilterLogs call is allowed.
			clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).
				Return([]types.Log{*log5}, nil).Once()
			matchingBlockHeader(t, clientMock, 5)

			enrichCalls := 0
			d.SetLogsEnricher(func(_ context.Context, _ []types.Log) error {
				enrichCalls++
				if enrichCalls == 1 {
					return tt.childErr
				}
				return nil
			})

			// The download context stays active the whole time.
			blocks := d.GetEventsByBlockRange(context.Background(), 5, 5)

			require.Equal(t, 2, enrichCalls,
				"a child-scoped context error must be retried while the download context is active")
			require.Len(t, blocks, 1, "the fetched logs must be preserved, not reported as an empty range")
			require.Equal(t, []interface{}{ev}, blocks[0].Events)
		})
	}
}

// TestEVMDownloader_LogsEnricher_ChildDeadlineDoesNotAdvanceCheckpoint verifies at the Download
// level that a child-scoped context error while the download context is active does not turn into
// an empty checkpoint: the block carrying the logs must still be published and progress must
// advance over the real block, not over an empty one.
func TestEVMDownloader_LogsEnricher_ChildDeadlineDoesNotAdvanceCheckpoint(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond)
	log5, ev := generateEvent(5)

	clientMock.EXPECT().HeaderByNumber(mock.Anything, mock.Anything).
		Return(aggkittypes.NewBlockHeader(5, common.Hash{}, 0, nil), nil).Once() // WaitForNewBlocks
	clientMock.EXPECT().BlockNumber(mock.Anything, mock.Anything).Return(uint64(5), nil).Once()
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
	matchingBlockHeader(t, clientMock, 5)

	enrichCalls := 0
	d.SetLogsEnricher(func(_ context.Context, _ []types.Log) error {
		enrichCalls++
		if enrichCalls == 1 {
			// A per-RPC child deadline firing while the download context is still
			// active must not be treated as a cancellation.
			return fmt.Errorf("rpc timeout: %w", context.DeadlineExceeded)
		}
		return nil
	})

	lastBlock := uint64(5)
	downloadCh := make(chan EVMBlock, 10)
	d.Download(context.Background(), 5, downloadCh, &lastBlock, false)

	blocks := drainChannel(downloadCh)
	require.Equal(t, 2, enrichCalls)
	require.Len(t, blocks, 1, "the real block must be published instead of an empty checkpoint")
	require.Equal(t, ev, blocks[0].Events[0], "the logs of the range must be preserved")
}

func TestEVMDownloaderImplementation_LogsEnricher_InclusionMismatchRefetchesRange(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond)
	staleLog, staleEvent := generateEvent(5)
	canonicalLog, _ := generateEvent(5)
	// Same block/header, different event payload: the stale log must be dropped after refetch.
	// The appender derives the event from the log topics, so update the expected event too.
	canonicalLog.Topics[1] = common.HexToHash("0xCA")
	canonicalEvent := testEvent(canonicalLog.Topics[1])

	parentHash := common.HexToHash("foo")
	header := types.Header{Number: big.NewInt(5), ParentHash: common.HexToHash("foo")}
	blockHash := header.Hash()

	// First range fetch returns the stale log, the refetch returns the canonical one.
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*staleLog}, nil).Once()
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*canonicalLog}, nil).Once()
	clientMock.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(5)).
		Return(&aggkittypes.BlockHeader{Number: 5, Hash: blockHash, ParentHash: &parentHash}, nil).Once()

	enrichCalls := 0
	d.SetLogsEnricher(func(_ context.Context, _ []types.Log) error {
		enrichCalls++
		if enrichCalls == 1 {
			return fmt.Errorf("source log orphaned: %w", aggkittypes.ErrTransactionInclusionMismatch)
		}
		return nil
	})

	blocks := d.GetEventsByBlockRange(context.Background(), 5, 5)

	require.Equal(t, 2, enrichCalls, "enricher must be re-run on fresh logs after the whole-range refetch")
	require.Len(t, blocks, 1)
	require.Equal(t, []interface{}{canonicalEvent}, blocks[0].Events, "only canonical events must be appended")
	require.NotEqual(t, staleEvent, blocks[0].Events[0], "the stale event must not be appended")
}

func TestEVMDownloaderImplementation_LogsEnricher_TransientErrorRetries(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond) // RetryHandler: 5 attempts, 1ms period
	log5, ev := generateEvent(5)
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
	matchingBlockHeader(t, clientMock, 5)

	enrichCalls := 0
	d.SetLogsEnricher(func(_ context.Context, _ []types.Log) error {
		enrichCalls++
		if enrichCalls < 3 {
			return errors.New("transient network error")
		}
		return nil
	})

	blocks := d.GetEventsByBlockRange(context.Background(), 5, 5)

	require.Equal(t, 3, enrichCalls, "transient errors must be retried on the same logs")
	require.Len(t, blocks, 1)
	require.Equal(t, []interface{}{ev}, blocks[0].Events)
}

func TestEVMDownloaderImplementation_LogsEnricher_TransientErrorBounded(t *testing.T) {
	// Not parallel: it overrides the package-level LogFatalf used by RetryHandler.
	origFatalf := LogFatalf
	t.Cleanup(func() { LogFatalf = origFatalf })
	LogFatalf = func(format string, args ...any) {
		panic(fmt.Sprintf(format, args...))
	}

	appender := buildAppender()
	mockEthClient := aggkittypesmocks.NewMultiDownloader(t)
	sut := EVMDownloaderImplementation{
		ethClient:        mockEthClient,
		addressesToQuery: []common.Address{contractAddr},
		appender:         appender,
		topicsToQuery:    appender.GetTopics(),
		log:              log.WithFields("test", "LogsEnricherBounded"),
		rh: &RetryHandler{
			RetryAfterErrorPeriod:      time.Millisecond,
			MaxRetryAttemptsAfterError: 2,
		},
	}
	log5, _ := generateEvent(5)
	mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil)

	sut.SetLogsEnricher(func(_ context.Context, _ []types.Log) error {
		return errors.New("always transient")
	})

	require.Panics(t, func() {
		sut.GetEventsByBlockRange(context.Background(), 5, 5)
	}, "enricher retries must be bounded by the configured RetryHandler")
}

func TestEVMDownloaderImplementation_Appender_CanceledLoopExits(t *testing.T) {
	t.Parallel()
	mockEthClient := aggkittypesmocks.NewMultiDownloader(t)
	appender := make(LogAppenderMap)
	appender[eventSignature] = func(_ *EVMBlock, _ types.Log) error {
		return errors.New("appender always fails")
	}
	sut := EVMDownloaderImplementation{
		ethClient:        mockEthClient,
		addressesToQuery: []common.Address{contractAddr},
		appender:         appender,
		topicsToQuery:    appender.GetTopics(),
		log:              log.WithFields("test", "AppenderCanceled"),
		rh: &RetryHandler{
			RetryAfterErrorPeriod:      time.Millisecond,
			MaxRetryAttemptsAfterError: -1, // never fatal: the loop must exit on cancellation
		},
	}
	log5, _ := generateEvent(5)
	parentHash := common.HexToHash("foo")
	header := types.Header{Number: big.NewInt(5), ParentHash: common.HexToHash("foo")}
	mockEthClient.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]types.Log{*log5}, nil).Once()
	mockEthClient.EXPECT().HeaderByNumber(mock.Anything, aggkittypes.NewBlockNumber(5)).
		Return(&aggkittypes.BlockHeader{Number: 5, Hash: header.Hash(), ParentHash: &parentHash}, nil).Once()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	done := make(chan EVMBlocks, 1)
	go func() {
		done <- sut.GetEventsByBlockRange(ctx, 5, 5)
	}()

	select {
	case blocks := <-done:
		require.Nil(t, blocks, "canceled appender loop must report cancellation, not a partial/empty range")
	case <-time.After(3 * time.Second):
		t.Fatal("appender retry loop did not exit after context cancellation")
	}
}

func TestGetEventsByBlockRange_TopiclessLogIsIgnored(t *testing.T) {
	t.Parallel()
	d, clientMock := NewTestDownloader(t, time.Millisecond)
	withTopics, ev := generateEvent(5)
	topicless := types.Log{Address: contractAddr, BlockNumber: 5, Topics: nil, BlockHash: withTopics.BlockHash}
	clientMock.EXPECT().FilterLogs(mock.Anything, mock.Anything).
		Return([]types.Log{topicless, *withTopics}, nil).Once()
	matchingBlockHeader(t, clientMock, 5)

	blocks := d.GetEventsByBlockRange(context.Background(), 5, 5)

	require.Len(t, blocks, 1)
	require.Equal(t, []interface{}{ev}, blocks[0].Events, "topicless logs must be ignored without panicking")
}

// TestDownload_CanceledWhileOutputBufferFull verifies that the downloader's output sends are
// cancellation-aware: with a full output buffer (no consumer draining it) a canceled Download
// must return instead of blocking forever on the channel send.
func TestDownload_CanceledWhileOutputBufferFull(t *testing.T) {
	t.Parallel()
	downloader, iface := newMockDownloader(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	lastBlock := uint64(5)
	entered := make(chan struct{})
	iface.EXPECT().WaitForNewBlocks(mock.Anything, uint64(0)).Return(uint64(10)).Once()
	iface.EXPECT().GetLastFinalizedBlock(mock.Anything).Return(uint64(10), nil).Once()
	b5 := &EVMBlock{EVMBlockHeader: blockHeader(5), Events: []any{testEvent(common.HexToHash("0xAA"))}}
	b6 := &EVMBlock{EVMBlockHeader: blockHeader(6), Events: []any{testEvent(common.HexToHash("0xBB"))}}
	iface.EXPECT().GetEventsByBlockRange(mock.Anything, uint64(5), uint64(5)).
		Run(func(_ context.Context, _, _ uint64) { close(entered) }).
		Return(EVMBlocks{b5, b6}).Once()

	// Pre-fill the output buffer so the downloader's next send has to block.
	downloadCh := make(chan EVMBlock, 1)
	downloadCh <- EVMBlock{}

	done := make(chan struct{})
	go func() {
		downloader.Download(ctx, 5, downloadCh, &lastBlock, false)
		close(done)
	}()

	<-entered
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Download did not return after cancellation while the output buffer is full")
	}
}
