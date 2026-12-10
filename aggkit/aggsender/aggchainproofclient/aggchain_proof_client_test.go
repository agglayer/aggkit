package aggchainproofclient

import (
	"context"
	"errors"
	"testing"
	"time"

	agglayerInteropTypesV1Proto "buf.build/gen/go/agglayer/interop/protocolbuffers/go/agglayer/interop/types/v1"
	aggkitProverV1Proto "buf.build/gen/go/agglayer/provers/protocolbuffers/go/aggkit/prover/v1"
	agglayer "github.com/agglayer/aggkit/aggkit/agglayer/types"
	aggkitProverMocks "github.com/agglayer/aggkit/aggkit/aggsender/mocks"
	"github.com/agglayer/aggkit/aggkit/aggsender/types"
	configtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/etherman"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	aggkitgrpc "github.com/agglayer/aggkit/aggkit/grpc"
	"github.com/agglayer/aggkit/aggkit/l1infotreesync"
	"github.com/agglayer/aggkit/aggkit/tree"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestGenerateAggchainProof_Exploratory(t *testing.T) {
	t.Skip("exploratory test")
	defaultTime := configtypes.NewDuration(300 * time.Second)
	client, err := NewAggchainProofClient(&aggkitgrpc.ClientConfig{
		URL:            "localhost:32800",
		RequestTimeout: defaultTime,
	})
	require.NoError(t, err)
	require.NotNil(t, client)
	ctx := context.Background()
	l1_rpc_endpoint := "http://127.0.0.1:32769"
	l1client, err := etherman.DialWithRetry(ctx, nil, &ethermanconfig.RPCClientConfig{URL: l1_rpc_endpoint})
	require.NoError(t, err)
	blockNumber, err := l1client.BlockNumber(ctx)
	require.NoError(t, err)
	t.Logf("Current L1 block number: %d", blockNumber)

	header, err := l1client.CustomHeaderByNumber(ctx, aggkittypes.NewBlockNumber(blockNumber))
	require.NoError(t, err)
	blockHash := header.Hash
	t.Logf("Current L1 block hash: %s", blockHash.Hex())
	globalIndex := &agglayer.GlobalIndex{
		MainnetFlag: true,
		RollupIndex: 1,
		LeafIndex:   1,
	}
	req := &types.AggchainProofRequest{
		LastProvenBlock:    241,
		RequestedEndBlock:  6841,
		L1InfoTreeRootHash: blockHash,
		L1InfoTreeLeaf: l1infotreesync.L1InfoTreeLeaf{
			BlockNumber:       header.Number,
			PreviousBlockHash: blockHash,
		},
		ImportedBridgeExitsWithBlockNumber: []*agglayer.ImportedBridgeExitWithBlockNumber{
			{
				BlockNumber: 241,
				ImportedBridgeExit: &agglayer.ImportedBridgeExit{
					GlobalIndex: globalIndex,
				},
			},
		},
		Unclaims: []*agglayer.Unclaim{
			{
				BlockNumber: 6841,
				GlobalIndex: globalIndex,
			},
		},
	}

	result, err := client.GenerateAggchainProof(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, result)
	t.Logf("Received Aggchain Proof: %+v", result)
}
func TestGenerateAggchainProof_Success(t *testing.T) {
	mockClient := aggkitProverMocks.NewAggchainProofServiceClient(t)
	client := &AggchainProofClient{
		client:        mockClient,
		grpcClientCfg: aggkitgrpc.DefaultConfig(),
	}

	expectedResponse := &aggkitProverV1Proto.GenerateAggchainProofResponse{
		AggchainProof: &agglayerInteropTypesV1Proto.AggchainProof{
			AggchainParams: &agglayerInteropTypesV1Proto.FixedBytes32{
				Value: common.HexToHash("0x1").Bytes(),
			},
			Context: map[string][]byte{
				"key1": []byte("value1"),
			},
			Proof: &agglayerInteropTypesV1Proto.AggchainProof_Sp1Stark{
				Sp1Stark: &agglayerInteropTypesV1Proto.SP1StarkProof{
					Version: "0.1",
					Proof:   []byte("dummy-proof"),
					Vkey:    []byte("dummy-vkey"),
				},
			},
		},
		LastProvenBlock:   100,
		EndBlock:          200,
		LocalExitRootHash: &agglayerInteropTypesV1Proto.FixedBytes32{Value: common.Hash{}.Bytes()},
		CustomChainData:   []byte{},
	}

	mockClient.On("GenerateAggchainProof", mock.Anything, mock.Anything).Return(expectedResponse, nil)

	request := &types.AggchainProofRequest{
		LastProvenBlock:    100,
		RequestedEndBlock:  200,
		L1InfoTreeRootHash: common.Hash{},
		L1InfoTreeLeaf:     l1infotreesync.L1InfoTreeLeaf{},
		L1InfoTreeMerkleProof: agglayer.MerkleProof{
			Root:  common.Hash{},
			Proof: [common.HashLength]common.Hash{},
		},
		GERLeavesWithBlockNumber:           nil,
		ImportedBridgeExitsWithBlockNumber: nil,
		RemovedGERs: []*agglayer.RemovedGER{
			{
				GlobalExitRoot: common.HexToHash("0x1111111111111111111111111111111111111111111111111111111111111111"),
				BlockNumber:    150,
				LogIndex:       1,
			},
			{
				GlobalExitRoot: common.HexToHash("0x2222222222222222222222222222222222222222222222222222222222222222"),
				BlockNumber:    175,
				LogIndex:       2,
			},
		},
		Unclaims: []*agglayer.Unclaim{
			{
				GlobalIndex: &agglayer.GlobalIndex{
					MainnetFlag: true,
					RollupIndex: 1,
					LeafIndex:   1,
				},
				BlockNumber: 160,
				LogIndex:    3,
			},
			{
				GlobalIndex: &agglayer.GlobalIndex{
					MainnetFlag: false,
					RollupIndex: 2,
					LeafIndex:   2,
				},
				BlockNumber: 185,
				LogIndex:    4,
			},
		},
	}

	result, err := client.GenerateAggchainProof(context.Background(), request)

	require.NoError(t, err)
	require.Equal(t, []byte("dummy-proof"), result.SP1StarkProof.Proof)
	require.Equal(t, uint64(100), result.LastProvenBlock)
	require.Equal(t, uint64(200), result.EndBlock)
	require.Equal(t, common.Hash{}, result.LocalExitRoot)
	require.Equal(t, []byte{}, result.CustomChainData)
	require.Equal(t, map[string][]byte{"key1": []byte("value1")}, result.Context)
	require.Equal(t, common.HexToHash("0x1").Bytes(), result.AggchainParams.Bytes())
	mockClient.AssertExpectations(t)
}

func TestGenerateAggchainProof_Error(t *testing.T) {
	mockClient := aggkitProverMocks.NewAggchainProofServiceClient(t)
	client := &AggchainProofClient{
		client:        mockClient,
		grpcClientCfg: aggkitgrpc.DefaultConfig(),
	}

	expectedError := errors.New("Generate error")

	mockClient.On("GenerateAggchainProof", mock.Anything, mock.Anything).Return((*aggkitProverV1Proto.GenerateAggchainProofResponse)(nil), expectedError)

	request := &types.AggchainProofRequest{
		LastProvenBlock:    300,
		RequestedEndBlock:  400,
		L1InfoTreeRootHash: common.BytesToHash([]byte("0x")),
		L1InfoTreeLeaf: l1infotreesync.L1InfoTreeLeaf{
			BlockNumber: 1,
			Hash:        common.HexToHash("0x2"),
		},
		L1InfoTreeMerkleProof: agglayer.MerkleProof{
			Root:  common.HexToHash("0x3"),
			Proof: [common.HashLength]common.Hash{common.HexToHash("0x4")},
		},
		GERLeavesWithBlockNumber: map[common.Hash]*agglayer.ProvenInsertedGERWithBlockNumber{
			common.HexToHash("0x5"): {
				BlockNumber: 1,
				ProvenInsertedGERLeaf: agglayer.ProvenInsertedGER{
					ProofGERToL1Root: &agglayer.MerkleProof{
						Root:  common.HexToHash("0x8"),
						Proof: [common.HashLength]common.Hash{common.HexToHash("0x9")},
					},
					L1Leaf: &agglayer.L1InfoTreeLeaf{
						Inner: &agglayer.L1InfoTreeLeafInner{
							GlobalExitRoot: common.HexToHash("0xa"),
							BlockHash:      common.HexToHash("0xb"),
							Timestamp:      1,
						},
						L1InfoTreeIndex: 4,
						MainnetExitRoot: common.HexToHash("0xb"),
						RollupExitRoot:  common.HexToHash("0xc"),
					},
				},
			},
		},
		ImportedBridgeExitsWithBlockNumber: []*agglayer.ImportedBridgeExitWithBlockNumber{
			{
				BlockNumber: 1,
				ImportedBridgeExit: &agglayer.ImportedBridgeExit{
					BridgeExit: &agglayer.BridgeExit{
						LeafType:           1,
						DestinationNetwork: 1,
						DestinationAddress: common.HexToAddress("0x1"),
						Amount:             common.Big1,
						Metadata:           []byte("metadata"),
						TokenInfo: &agglayer.TokenInfo{
							OriginNetwork:      1,
							OriginTokenAddress: common.HexToAddress("0x2"),
						},
					},
					GlobalIndex: &agglayer.GlobalIndex{
						MainnetFlag: true,
						RollupIndex: 1,
						LeafIndex:   1,
					},
					ClaimData: &agglayer.ClaimFromMainnet{
						ProofLeafMER: &agglayer.MerkleProof{
							Root:  common.HexToHash("0x3"),
							Proof: tree.EmptyProof,
						},
						ProofGERToL1Root: &agglayer.MerkleProof{
							Root:  common.HexToHash("0x4"),
							Proof: tree.EmptyProof,
						},
						L1Leaf: &agglayer.L1InfoTreeLeaf{
							L1InfoTreeIndex: 1,
							RollupExitRoot:  common.HexToHash("0x5"),
							MainnetExitRoot: common.HexToHash("0x6"),
							Inner: &agglayer.L1InfoTreeLeafInner{
								GlobalExitRoot: common.HexToHash("0x7"),
								BlockHash:      common.HexToHash("0x8"),
								Timestamp:      1,
							},
						},
					},
				},
			},
			{
				BlockNumber: 2,
				ImportedBridgeExit: &agglayer.ImportedBridgeExit{
					BridgeExit: &agglayer.BridgeExit{
						LeafType:           1,
						DestinationNetwork: 2,
						DestinationAddress: common.HexToAddress("0x11"),
						Amount:             common.Big2,
						Metadata:           []byte("metadata2"),
						TokenInfo: &agglayer.TokenInfo{
							OriginNetwork:      1,
							OriginTokenAddress: common.HexToAddress("0x22"),
						},
					},
					GlobalIndex: &agglayer.GlobalIndex{
						MainnetFlag: false,
						RollupIndex: 11,
						LeafIndex:   11,
					},
					ClaimData: &agglayer.ClaimFromRollup{
						ProofLeafLER: &agglayer.MerkleProof{
							Root:  common.HexToHash("0x33"),
							Proof: tree.EmptyProof,
						},
						ProofGERToL1Root: &agglayer.MerkleProof{
							Root:  common.HexToHash("0x44"),
							Proof: tree.EmptyProof,
						},
						ProofLERToRER: &agglayer.MerkleProof{
							Root:  common.HexToHash("0x555"),
							Proof: tree.EmptyProof,
						},
						L1Leaf: &agglayer.L1InfoTreeLeaf{
							L1InfoTreeIndex: 11,
							RollupExitRoot:  common.HexToHash("0x55"),
							MainnetExitRoot: common.HexToHash("0x66"),
							Inner: &agglayer.L1InfoTreeLeafInner{
								GlobalExitRoot: common.HexToHash("0x77"),
								BlockHash:      common.HexToHash("0x88"),
								Timestamp:      11,
							},
						},
					},
				},
			},
		},
		RemovedGERs: []*agglayer.RemovedGER{
			{
				GlobalExitRoot: common.HexToHash("0x5555555555555555555555555555555555555555555555555555555555555555"),
				BlockNumber:    350,
				LogIndex:       5,
			},
			{
				GlobalExitRoot: common.HexToHash("0x6666666666666666666666666666666666666666666666666666666666666666"),
				BlockNumber:    375,
				LogIndex:       6,
			},
		},
		Unclaims: []*agglayer.Unclaim{
			{
				GlobalIndex: &agglayer.GlobalIndex{
					MainnetFlag: true,
					RollupIndex: 3,
					LeafIndex:   3,
				},
				BlockNumber: 360,
				LogIndex:    7,
			},
			{
				GlobalIndex: &agglayer.GlobalIndex{
					MainnetFlag: false,
					RollupIndex: 4,
					LeafIndex:   4,
				},
				BlockNumber: 385,
				LogIndex:    8,
			},
		},
	}

	result, err := client.GenerateAggchainProof(context.Background(), request)
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, "Generate error", err.Error())
	mockClient.AssertExpectations(t)
}
