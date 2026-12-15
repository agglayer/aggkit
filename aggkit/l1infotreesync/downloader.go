package l1infotreesync

import (
	"fmt"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayerger"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayermanager"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/sync"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

var (
	updateL1InfoTreeSignatureV1 = crypto.Keccak256Hash([]byte("UpdateL1InfoTree(bytes32,bytes32)"))
	updateL1InfoTreeSignatureV2 = crypto.Keccak256Hash(
		[]byte("UpdateL1InfoTreeV2(bytes32,uint32,uint256,uint64)"),
	)
	// verifyBatchesTrustedAggregatorSignature covers pessimistic/aggchain rollups too: the rollup
	// manager emits VerifyBatchesTrustedAggregator (with the new LER, zero NumBatch/StateRoot) on
	// every pessimistic verification alongside VerifyPessimisticStateTransition, precisely so that
	// syncers only need this one event.
	verifyBatchesTrustedAggregatorSignature = crypto.Keccak256Hash(
		[]byte("VerifyBatchesTrustedAggregator(uint32,uint64,bytes32,bytes32,address)"),
	)
	initL1InfoRootMapSignature = crypto.Keccak256Hash([]byte("InitL1InfoRootMap(uint32,bytes32)"))
)

func checkSMCIsRollupManager(rollupManagerAddr common.Address,
	agglayerManager *agglayermanager.Agglayermanager) error {
	bridgeAddr, err := agglayerManager.BridgeAddress(nil)
	if err != nil {
		return fmt.Errorf("failed sanity check for RollupManager(%s) SC. Err: %w", rollupManagerAddr.String(), err)
	}
	log.Infof("sanity check RollupManager(%s) SC OK. Bridge address: %s", rollupManagerAddr.String(), bridgeAddr.String())
	return nil
}

func checkSMCIsGlobalExitRoot(globalExitRootAddr common.Address,
	gerContract *agglayerger.Agglayerger) error {
	depositCount, err := gerContract.DepositCount(nil)
	if err != nil {
		return fmt.Errorf("failed sanity check for GlobalExitRoot(%s) SC. Err: %w", globalExitRootAddr.String(), err)
	}
	log.Infof("sanity check GlobalExitRoot (%s) SC OK. DepositCount: %v", globalExitRootAddr.String(), depositCount)
	return nil
}

func sanityCheckContracts(globalExitRoot, rollupManager common.Address,
	gerContract *agglayerger.Agglayerger,
	rollupManagerContract *agglayermanager.Agglayermanager) error {
	errGER := checkSMCIsGlobalExitRoot(globalExitRoot, gerContract)
	errRollup := checkSMCIsRollupManager(rollupManager, rollupManagerContract)
	if errGER != nil || errRollup != nil {
		err := fmt.Errorf("sanityCheckContracts: fails sanity check contracts. ErrGER: %w, ErrRollup: %w", errGER, errRollup)
		log.Error(err)
		return err
	}
	return nil
}

func createContracts(client aggkittypes.BaseEthereumClienter, globalExitRoot, rollupManager common.Address) (
	*agglayerger.Agglayerger,
	*agglayermanager.Agglayermanager,
	error) {
	gerContract, err := agglayerger.NewAgglayerger(globalExitRoot, client)
	if err != nil {
		return nil, nil, err
	}

	rollupManagerContract, err := agglayermanager.NewAgglayermanager(rollupManager, client)
	if err != nil {
		return nil, nil, err
	}
	return gerContract, rollupManagerContract, nil
}

func buildAppender(client aggkittypes.BaseEthereumClienter, globalExitRoot,
	rollupManager common.Address, flags CreationFlags) (sync.LogAppenderMap, error) {
	ger, rm, err := createContracts(client, globalExitRoot, rollupManager)
	if err != nil {
		err := fmt.Errorf("buildAppender: fails contracts creation. Err:%w", err)
		log.Error(err)
		return nil, err
	}

	if flags&FlagAllowWrongContractsAddrs == 0 {
		err = sanityCheckContracts(globalExitRoot, rollupManager, ger, rm)
		if err != nil {
			return nil, fmt.Errorf("buildAppender: fails sanity check contracts. Err:%w", err)
		}
	}

	appender := make(sync.LogAppenderMap)
	appender[initL1InfoRootMapSignature] = func(b *sync.EVMBlock, l types.Log) error {
		init, err := ger.ParseInitL1InfoRootMap(l)
		if err != nil {
			return fmt.Errorf(
				"error parsing log %+v using ger.ParseInitL1InfoRootMap: %w",
				l, err,
			)
		}
		b.Events = append(b.Events, Event{InitL1InfoRootMap: &InitL1InfoRootMap{
			LeafCount:         init.LeafCount,
			CurrentL1InfoRoot: init.CurrentL1InfoRoot,
		}})

		return nil
	}
	appender[updateL1InfoTreeSignatureV1] = func(b *sync.EVMBlock, l types.Log) error {
		l1InfoTreeUpdate, err := ger.ParseUpdateL1InfoTree(l)
		if err != nil {
			return fmt.Errorf(
				"error parsing log %+v using ger.ParseUpdateL1InfoTree: %w",
				l, err,
			)
		}
		b.Events = append(b.Events, Event{UpdateL1InfoTree: &UpdateL1InfoTree{
			BlockPosition:   uint64(l.Index),
			MainnetExitRoot: l1InfoTreeUpdate.MainnetExitRoot,
			RollupExitRoot:  l1InfoTreeUpdate.RollupExitRoot,
			ParentHash:      b.ParentHash,
			Timestamp:       b.Timestamp,
		}})

		return nil
	}
	appender[updateL1InfoTreeSignatureV2] = func(b *sync.EVMBlock, l types.Log) error {
		l1InfoTreeUpdateV2, err := ger.ParseUpdateL1InfoTreeV2(l)
		if err != nil {
			return fmt.Errorf(
				"error parsing log %+v using ger.ParseUpdateL1InfoTreeV2: %w",
				l, err,
			)
		}
		b.Events = append(b.Events, Event{UpdateL1InfoTreeV2: &UpdateL1InfoTreeV2{
			CurrentL1InfoRoot: l1InfoTreeUpdateV2.CurrentL1InfoRoot,
			LeafCount:         l1InfoTreeUpdateV2.LeafCount,
			Blockhash:         common.BytesToHash(l1InfoTreeUpdateV2.Blockhash.Bytes()),
			MinTimestamp:      l1InfoTreeUpdateV2.MinTimestamp,
		}})

		return nil
	}
	appender[verifyBatchesTrustedAggregatorSignature] = func(b *sync.EVMBlock, l types.Log) error {
		verifyBatches, err := rm.ParseVerifyBatchesTrustedAggregator(l)
		if err != nil {
			return fmt.Errorf(
				"error parsing log %+v using rm.ParseVerifyBatches: %w",
				l, err,
			)
		}
		txHash := l.TxHash
		blockTimestamp := b.Timestamp
		b.Events = append(b.Events, Event{VerifyBatches: &VerifyBatches{
			BlockPosition:  uint64(l.Index),
			RollupID:       verifyBatches.RollupID,
			NumBatch:       verifyBatches.NumBatch,
			StateRoot:      verifyBatches.StateRoot,
			ExitRoot:       verifyBatches.ExitRoot,
			Aggregator:     verifyBatches.Aggregator,
			TxHash:         &txHash,
			BlockTimestamp: &blockTimestamp,
		}})

		return nil
	}

	return appender, nil
}
