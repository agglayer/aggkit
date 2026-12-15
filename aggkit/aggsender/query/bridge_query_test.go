package query

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/aggsender/mocks"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	claimsynctypes "github.com/agglayer/aggkit/aggkit/claimsync/types"
	claimsynctypesmocks "github.com/agglayer/aggkit/aggkit/claimsync/types/mocks"
	"github.com/agglayer/aggkit/aggkit/log"
	treetypes "github.com/agglayer/aggkit/aggkit/tree/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

func TestGetBridgesAndClaims(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	testCases := []struct {
		name            string
		fromBlock       uint64
		toBlock         uint64
		mockFn          func(*mocks.L2BridgeSyncer, *claimsynctypesmocks.ClaimSyncer)
		expectedBridges []bridgesync.Bridge
		expectedClaims  []claimsynctypes.Claim
		expectedError   string
	}{
		{
			name:      "success - valid bridges and claims",
			fromBlock: 100,
			toBlock:   200,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer, mockClaimSyncer *claimsynctypesmocks.ClaimSyncer) {
				mockSyncer.EXPECT().GetBridges(ctx, uint64(100), uint64(200)).Return([]bridgesync.Bridge{
					{BlockNum: 100, BlockPos: 1},
				}, nil)
				mockClaimSyncer.EXPECT().GetClaims(ctx, uint64(100), uint64(200)).Return([]claimsynctypes.Claim{
					{BlockNum: 200, BlockPos: 1},
				}, nil)
			},
			expectedBridges: []bridgesync.Bridge{
				{BlockNum: 100, BlockPos: 1},
			},
			expectedClaims: []claimsynctypes.Claim{
				{BlockNum: 200, BlockPos: 1},
			},
		},
		{
			name:      "error - failed to fetch bridges",
			fromBlock: 100,
			toBlock:   200,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer, mockClaimSyncer *claimsynctypesmocks.ClaimSyncer) {
				mockSyncer.EXPECT().GetBridges(ctx, uint64(100), uint64(200)).Return(nil, errors.New("some error"))
			},
			expectedBridges: nil,
			expectedClaims:  nil,
			expectedError:   "error getting bridges: some error",
		},
		{
			name:      "error - failed to fetch claims",
			fromBlock: 100,
			toBlock:   200,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer, mockClaimSyncer *claimsynctypesmocks.ClaimSyncer) {
				mockSyncer.EXPECT().GetBridges(ctx, uint64(100), uint64(200)).Return([]bridgesync.Bridge{
					{BlockNum: 100, BlockPos: 1},
				}, nil)
				mockClaimSyncer.EXPECT().GetClaims(ctx, uint64(100), uint64(200)).Return(nil, errors.New("some error"))
			},
			expectedError: "error getting claims: some error",
		},
		{
			name:      "no bridges and claims - empty cert",
			fromBlock: 100,
			toBlock:   200,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer, mockClaimSyncer *claimsynctypesmocks.ClaimSyncer) {
				mockSyncer.EXPECT().GetBridges(ctx, uint64(100), uint64(200)).Return(nil, nil)
				mockClaimSyncer.EXPECT().GetClaims(ctx, uint64(100), uint64(200)).Return(nil, nil)
			},
			expectedBridges: nil,
			expectedClaims:  nil,
		},
	}

	for _, tc := range testCases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mockSyncer := new(mocks.L2BridgeSyncer)
			mockSyncer.EXPECT().OriginNetwork().Return(1).Once()
			mockClaimSyncer := claimsynctypesmocks.NewClaimSyncer(t)
			AgglayerBridgeL2Reader := new(mocks.AgglayerBridgeL2Reader)
			tc.mockFn(mockSyncer, mockClaimSyncer)

			bridgeQuerier := NewBridgeDataQuerier(nil, mockSyncer, mockClaimSyncer, 0, AgglayerBridgeL2Reader)

			bridges, claims, err := bridgeQuerier.GetBridgesAndClaims(ctx, tc.fromBlock, tc.toBlock)
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
			} else {
				require.Len(t, bridges, len(tc.expectedBridges))
				require.Len(t, claims, len(tc.expectedClaims))
				require.Equal(t, tc.expectedBridges, bridges)
				require.Equal(t, tc.expectedClaims, claims)
			}

			mockSyncer.AssertExpectations(t)
		})
	}
}

func TestGetExitRootByIndex(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	testCases := []struct {
		name          string
		index         uint32
		mockFn        func(*mocks.L2BridgeSyncer)
		expectedHash  common.Hash
		expectedError string
	}{
		{
			name:  "success - valid exit root",
			index: 1,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer) {
				mockSyncer.EXPECT().GetExitRootByIndex(ctx, uint32(1)).Return(treetypes.Root{
					Hash: common.HexToHash("0x1234"),
				}, nil)
			},
			expectedHash: common.HexToHash("0x1234"),
		},
		{
			name:  "error - failed to fetch exit root",
			index: 2,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer) {
				mockSyncer.EXPECT().GetExitRootByIndex(ctx, uint32(2)).Return(treetypes.Root{}, errors.New("some error"))
			},
			expectedError: "error getting exit root by index: 2. Error: some error",
		},
	}

	for _, tc := range testCases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mockSyncer := new(mocks.L2BridgeSyncer)
			mockSyncer.EXPECT().OriginNetwork().Return(1).Once()
			AgglayerBridgeL2Reader := new(mocks.AgglayerBridgeL2Reader)
			tc.mockFn(mockSyncer)

			bridgeQuerier := NewBridgeDataQuerier(nil, mockSyncer, nil, 0, AgglayerBridgeL2Reader)

			hash, err := bridgeQuerier.GetExitRootByIndex(ctx, tc.index)
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.expectedHash, hash)
			}

			mockSyncer.AssertExpectations(t)
		})
	}
}

func TestGetLastProcessedBlock(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	type testCase struct {
		name           string
		claimSyncer    claimsynctypes.ClaimSyncer
		setupBridge    func(*mocks.L2BridgeSyncer)
		expectedBlock  uint64
		expectedFound  bool
		expectedErrMsg string
	}

	tests := []testCase{
		{
			name: "bridge error",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(0), false, errors.New("bridge error"))
			},
			expectedErrMsg: "error getting last processed block: bridge error",
		},
		{
			name: "bridge not found",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(0), false, nil)
			},
			expectedFound: false,
		},
		{
			name: "no claim syncer returns bridge block",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(150), true, nil)
			},
			expectedBlock: 150,
			expectedFound: true,
		},
		{
			name: "claim syncer error",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(150), true, nil)
			},
			claimSyncer: func() claimsynctypes.ClaimSyncer {
				m := claimsynctypesmocks.NewClaimSyncer(t)
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(0), false, errors.New("claim error"))
				return m
			}(),
			expectedErrMsg: "error getting claim syncer last processed block: claim error",
		},
		{
			name: "claim syncer not found",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(150), true, nil)
			},
			claimSyncer: func() claimsynctypes.ClaimSyncer {
				m := claimsynctypesmocks.NewClaimSyncer(t)
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(0), false, nil)
				return m
			}(),
			expectedFound: false,
		},
		{
			name: "claim block is behind bridge block - returns claim block",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(150), true, nil)
			},
			claimSyncer: func() claimsynctypes.ClaimSyncer {
				m := claimsynctypesmocks.NewClaimSyncer(t)
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(100), true, nil)
				return m
			}(),
			expectedBlock: 100,
			expectedFound: true,
		},
		{
			name: "claim block is ahead of bridge block - returns bridge block",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(150), true, nil)
			},
			claimSyncer: func() claimsynctypes.ClaimSyncer {
				m := claimsynctypesmocks.NewClaimSyncer(t)
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(200), true, nil)
				return m
			}(),
			expectedBlock: 150,
			expectedFound: true,
		},
		{
			name: "claim block equals bridge block - returns bridge block",
			setupBridge: func(m *mocks.L2BridgeSyncer) {
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(150), true, nil)
			},
			claimSyncer: func() claimsynctypes.ClaimSyncer {
				m := claimsynctypesmocks.NewClaimSyncer(t)
				m.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(150), true, nil)
				return m
			}(),
			expectedBlock: 150,
			expectedFound: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mockBridge := mocks.NewL2BridgeSyncer(t)
			mockBridge.EXPECT().OriginNetwork().Return(uint32(1)).Once()
			tc.setupBridge(mockBridge)

			querier := NewBridgeDataQuerier(nil, mockBridge, tc.claimSyncer, 0, mocks.NewAgglayerBridgeL2Reader(t))

			block, found, err := querier.GetLastProcessedBlock(ctx)
			if tc.expectedErrMsg != "" {
				require.ErrorContains(t, err, tc.expectedErrMsg)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.expectedFound, found)
				if tc.expectedFound {
					require.Equal(t, tc.expectedBlock, block)
				}
			}
		})
	}
}

func TestOriginNetwork(t *testing.T) {
	t.Parallel()

	mockSyncer := new(mocks.L2BridgeSyncer)
	mockSyncer.EXPECT().OriginNetwork().Return(uint32(1)).Once()

	AgglayerBridgeL2Reader := new(mocks.AgglayerBridgeL2Reader)

	bridgeQuerier := NewBridgeDataQuerier(nil, mockSyncer, nil, 0, AgglayerBridgeL2Reader)

	originNetwork := bridgeQuerier.OriginNetwork()
	require.Equal(t, uint32(1), originNetwork)

	mockSyncer.AssertExpectations(t)
}

func TestWaitForSyncerToCatchUp(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	testCases := []struct {
		name                string
		delayBetweenRetries time.Duration
		block               uint64
		mockFn              func(*mocks.L2BridgeSyncer)
		expectedError       string
	}{
		{
			name:  "fail to get last processed block",
			block: 100,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer) {
				mockSyncer.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(0), false, errors.New("some error")).Once()
			},
			expectedError: "bridgeDataQuerier - error getting last processed block: some error",
		},
		{
			name:                "success - delay between retries is zero",
			delayBetweenRetries: 0,
			block:               10,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer) {
				mockSyncer.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(100), true, nil).Once()
			},
		},
		{
			name:                "success - after multiple retries",
			block:               10,
			delayBetweenRetries: 10 * time.Millisecond,
			mockFn: func(mockSyncer *mocks.L2BridgeSyncer) {
				mockSyncer.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(0), false, nil).Times(3)
				mockSyncer.EXPECT().GetLastProcessedBlock(ctx).Return(uint64(10), true, nil).Once()
			},
		},
	}

	for _, tc := range testCases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mockSyncer := mocks.NewL2BridgeSyncer(t)
			mockReader := mocks.NewAgglayerBridgeL2Reader(t)
			if tc.mockFn != nil {
				tc.mockFn(mockSyncer)
			}

			bridgeQuerier := &bridgeDataQuerier{
				log:                    log.WithFields("test", "TestWaitForSyncerToCatchUp"),
				bridgeSyncer:           mockSyncer,
				delayBetweenRetries:    tc.delayBetweenRetries,
				agglayerBridgeL2Reader: mockReader,
			}

			err := bridgeQuerier.WaitForSyncerToCatchUp(ctx, tc.block)
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
			}

			mockSyncer.AssertExpectations(t)
		})
	}
}

func TestGetUnsetClaimsForBlockRange(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	testCases := []struct {
		name          string
		fromBlock     uint64
		toBlock       uint64
		mockFn        func(*mocks.AgglayerBridgeL2Reader)
		expectedError string
	}{
		{
			name:      "error - failed to get unset claims from reader",
			fromBlock: 100,
			toBlock:   200,
			mockFn: func(mockReader *mocks.AgglayerBridgeL2Reader) {
				// No mocks needed for syncer as the error occurs before calling it
				mockReader.EXPECT().GetUnsetClaimsForBlockRange(ctx, uint64(100), uint64(200)).Return(nil, errors.New("failed to get unclaim block range: error")).Once()
			},
			expectedError: "failed to get unclaim block range: error",
		},
		{
			name:      "success - empty unclaims list",
			fromBlock: 100,
			toBlock:   200,
			mockFn: func(mockReader *mocks.AgglayerBridgeL2Reader) {
				// No mocks needed for syncer as there are no unclaims to process
				mockReader.EXPECT().GetUnsetClaimsForBlockRange(ctx, uint64(100), uint64(200)).Return(nil, nil).Once()
			},
		},
	}

	for _, tc := range testCases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mockSyncer := new(mocks.L2BridgeSyncer)
			mockSyncer.EXPECT().OriginNetwork().Return(uint32(1)).Once()
			AgglayerBridgeL2Reader := new(mocks.AgglayerBridgeL2Reader)
			tc.mockFn(AgglayerBridgeL2Reader)

			bridgeQuerier := NewBridgeDataQuerier(log.WithFields("test", "TestGetUnsetClaimsForBlockRange"), mockSyncer, nil, 0, AgglayerBridgeL2Reader)

			unclaims, err := bridgeQuerier.GetUnsetClaimsForBlockRange(ctx, tc.fromBlock, tc.toBlock)
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
			} else {
				require.NoError(t, err)
				require.Len(t, unclaims, 0) // Empty list case
			}

			mockSyncer.AssertExpectations(t)
			AgglayerBridgeL2Reader.AssertExpectations(t)
		})
	}
}
