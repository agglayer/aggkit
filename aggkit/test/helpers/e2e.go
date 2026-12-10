package helpers

import (
	"context"
	"math/big"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayerbridge"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayerger"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayergerl2"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayermanager"
	"github.com/agglayer/aggkit/aggkit/aggoracle"
	"github.com/agglayer/aggkit/aggkit/aggoracle/chaingersender"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	bridgesynctypes "github.com/agglayer/aggkit/aggkit/bridgesync/types"
	cfgtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/etherman"
	"github.com/agglayer/aggkit/aggkit/l1infotreesync"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/multidownloader"
	"github.com/agglayer/aggkit/aggkit/reorgdetector"
	aggkitsync "github.com/agglayer/aggkit/aggkit/sync"
	"github.com/agglayer/aggkit/aggkit/test/contracts/proxy"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient/simulated"
	"github.com/stretchr/testify/require"
)

const (
	rollupID              = uint32(1)
	syncBlockChunkSize    = 10
	defaultDBQueryTimeout = 60 * time.Second
	// TODO: Set to true when multidownloader is integrated in the E2E tests
	useMultidownloaderForTest = false
)

type L2GERManagerContractType int

const (
	SovereignChainL2GERContract L2GERManagerContractType = iota
	LegacyL2GERContract
)

// CommonEnvironment contains common setup results used in both L1 and L2 network setups.
type CommonEnvironment struct {
	SimBackend     *simulated.Backend
	GERAddr        common.Address
	BridgeContract *agglayerbridge.Agglayerbridge
	BridgeAddr     common.Address
	Auth           *bind.TransactOpts
	ReorgDetector  *reorgdetector.ReorgDetector
	BridgeSync     *bridgesync.BridgeSync
}

// L1Environment contains simulated setup for L1 network.
type L1Environment struct {
	CommonEnvironment
	GERContract             *agglayerger.Agglayerger
	AgglayerManagerContract *agglayermanager.Agglayermanager
	InfoTreeSync            *l1infotreesync.L1InfoTreeSync
}

// L2Environment contains simulated setup for L2 network.
type L2Environment struct {
	CommonEnvironment
	GERManagerSovereignSC *agglayergerl2.Agglayergerl2
	GERManagerLegacySC    *agglayerger.Agglayerger
	AggoracleSender       aggoracle.ChainSender
	EthTxManagerMock      *EthTxManager
}

type EnvironmentConfig struct {
	L1RPCClient      aggkittypes.RPCClienter
	L2RPCClient      aggkittypes.RPCClienter
	L2GERManagerType L2GERManagerContractType
}

func DefaultEnvironmentConfig(l2GERManagerType L2GERManagerContractType) *EnvironmentConfig {
	return &EnvironmentConfig{
		L1RPCClient:      nil, // &aggkittypes.NoopRPCClient{},
		L2RPCClient:      nil, // &aggkittypes.NoopRPCClient{},
		L2GERManagerType: l2GERManagerType,
	}
}

// NewSimulatedEVMEnvironment creates a new simulated environment with EVM L1 and L2 chains.
func NewSimulatedEVMEnvironment(t *testing.T, cfg *EnvironmentConfig) (*L1Environment, *L2Environment) {
	t.Helper()

	// Setup L1
	l1Setup := L1Setup(t, cfg)

	// Setup L2 EVM
	l2Setup := L2Setup(t, cfg, l1Setup)

	return l1Setup, l2Setup
}

// helperShutdownTimeout bounds how long Shutdown waits for the tracked services to observe
// cancellation. On timeout the owning test is failed instead of the wait being ignored.
const helperShutdownTimeout = 30 * time.Second

// helperLifecycle owns the background services started by L1Setup and L2Setup so they can be
// stopped and joined before the temporary directories backing their databases are removed.
//
// Without this a service keeps polling a SQLite file that t.TempDir has already deleted,
// exhausts its retry budget and calls log.Fatalf from a goroutine, killing the whole test binary.
type helperLifecycle struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// newHelperLifecycle derives a cancellable context from the test context. t.Context is canceled
// just before Cleanup functions run, so cancellation reaches the services before any temporary
// directory is removed.
func newHelperLifecycle(t *testing.T) *helperLifecycle {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	return &helperLifecycle{ctx: ctx, cancel: cancel}
}

// startBlocking runs a blocking Start method in a goroutine and tracks it, so waitShutdown only
// returns after that method has observed cancellation and returned. It must only be used for
// Start methods that actually block; a non-blocking one would be marked done immediately and
// joined wrongly.
func (h *helperLifecycle) startBlocking(start func(ctx context.Context)) {
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		start(h.ctx)
	}()
}

// waitShutdown blocks until every tracked service has returned or timeout elapses, reporting
// whether they all stopped.
func (h *helperLifecycle) waitShutdown(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Shutdown cancels the shared context and waits, bounded, for every tracked service to stop. It
// is meant to run from a t.Cleanup callback registered after the temporary directories were
// created, so LIFO ordering stops the services before those directories are removed.
func (h *helperLifecycle) Shutdown(t *testing.T) {
	t.Helper()

	h.cancel()
	if !h.waitShutdown(helperShutdownTimeout) {
		t.Errorf("helper services did not stop within %s", helperShutdownTimeout)
	}
}

// startReorgDetector starts a reorg detector worker.
//
// ReorgDetector.Start is non-blocking: it returns immediately after spawning an internal
// goroutine that watches ctx. The reorgdetector package exposes no Done/Wait hook, so there is
// nothing here to join and it is deliberately not tracked in helperLifecycle.wg (doing so would
// falsely suggest the internal worker had stopped). Cancelling the shared context is the only
// stop signal we can give it. Starting it synchronously at least surfaces its startup errors.
func startReorgDetector(t *testing.T, rd *reorgdetector.ReorgDetector, ctx context.Context) {
	t.Helper()

	require.NoError(t, rd.Start(ctx))
}

// L1Setup creates a new L1 environment.
func L1Setup(t *testing.T, cfg *EnvironmentConfig) *L1Environment {
	t.Helper()

	lifecycle := newHelperLifecycle(t)
	ctx := lifecycle.ctx

	// Simulated L1
	l1Client, authL1,
		gerL1Addr, gerL1Contract,
		bridgeL1Addr, bridgeL1Contract,
		agglayerManagerContract := NewSimulatedL1(t)

	// Reorg detector
	dbPathReorgDetectorL1 := path.Join(t.TempDir(), "ReorgDetectorL1.sqlite")
	l1EthClient := etherman.NewDefaultEthClient(l1Client.Client(), nil, nil)
	rdL1, err := reorgdetector.New(l1EthClient, reorgdetector.Config{
		DBPath:              dbPathReorgDetectorL1,
		CheckReorgsInterval: cfgtypes.Duration{Duration: time.Millisecond * 100},
		FinalizedBlock:      aggkittypes.FinalizedBlock,
	}, reorgdetector.L1)
	require.NoError(t, err)
	startReorgDetector(t, rdL1, ctx)

	// L1 info tree sync
	dbPathL1InfoTreeSync := path.Join(t.TempDir(), "L1InfoTreeSync.sqlite")

	const (
		l1InfoTreeSyncerRetries   = 3
		l1InfoTreeSyncerRetryFreq = time.Millisecond * 100
	)

	l1InfoTreeSyncCfg := l1infotreesync.Config{
		DBPath:                             dbPathL1InfoTreeSync,
		InitialBlock:                       0,
		SyncBlockChunkSize:                 syncBlockChunkSize,
		BlockFinality:                      aggkittypes.LatestBlock,
		GlobalExitRootAddr:                 gerL1Addr,
		RollupManagerAddr:                  common.Address{},
		RetryAfterErrorPeriod:              cfgtypes.NewDuration(l1InfoTreeSyncerRetryFreq),
		MaxRetryAttemptsAfterError:         l1InfoTreeSyncerRetries,
		RequireStorageContentCompatibility: true,
		WaitForNewBlocksPeriod:             cfgtypes.NewDuration(time.Millisecond),
	}

	var multidownloaderClient aggkittypes.MultiDownloaderLegacy
	if useMultidownloaderForTest {
		multidownloaderClient, err = multidownloader.NewEVMMultidownloader(
			log.WithFields("module", "multidownloader"),
			multidownloader.NewConfigDefault("l1", t.TempDir()),
			"testMD",
			l1EthClient,
			nil, // RPC client is not simulated
			nil, // Storage will be created internally
			nil, // blockNotifierManager will be created internally
			nil, // reorgProcessor will be created internally
		)
		require.NoError(t, err)
	} else {
		multidownloaderClient = aggkitsync.NewAdapterEthClientToMultidownloader(l1EthClient)
	}
	l1InfoTreeSync, err := l1infotreesync.NewLegacy(
		ctx,
		l1InfoTreeSyncCfg,
		multidownloaderClient,
		rdL1,
		l1infotreesync.FlagAllowWrongContractsAddrs,
	)
	require.NoError(t, err)

	lifecycle.startBlocking(l1InfoTreeSync.Start)

	const (
		waitForNewBlocksPeriod = time.Millisecond * 10
		originNetwork          = 1
		initialBlock           = 0
		retryPeriod            = time.Millisecond * 30
		retriesCount           = 10
	)

	// Bridge sync
	testClient := NewTestClient(l1Client.Client(), WithRPCClienter(cfg.L1RPCClient))
	dbPathBridgeSyncL1 := path.Join(t.TempDir(), "BridgeSyncL1.sqlite")

	syncFromL1Bridges := cfg.L1RPCClient != nil
	bridgeSyncCfg := bridgesync.Config{
		DBPath:                             dbPathBridgeSyncL1,
		BridgeAddr:                         bridgeL1Addr,
		BlockFinality:                      aggkittypes.LatestBlock,
		SyncBlockChunkSize:                 syncBlockChunkSize,
		InitialBlockNum:                    initialBlock,
		WaitForNewBlocksPeriod:             cfgtypes.NewDuration(waitForNewBlocksPeriod),
		RetryAfterErrorPeriod:              cfgtypes.NewDuration(retryPeriod),
		MaxRetryAttemptsAfterError:         retriesCount,
		RequireStorageContentCompatibility: true,
		DBQueryTimeout:                     cfgtypes.NewDuration(defaultDBQueryTimeout),
	}
	bridgeSyncCfg.SyncFromInBridges.Resolved = &syncFromL1Bridges
	bridgeL1Sync, err := bridgesync.NewL1(ctx, bridgeSyncCfg, rdL1, testClient, originNetwork)
	require.NoError(t, err)

	lifecycle.startBlocking(bridgeL1Sync.Start)

	// Registered after every t.TempDir above. Because cleanups run last in first out, this stops
	// the services and closes the simulated backend before those directories (and the SQLite
	// files inside them) are removed.
	t.Cleanup(func() {
		lifecycle.Shutdown(t)
		if err := l1Client.Close(); err != nil {
			t.Errorf("failed to close L1 simulated backend: %v", err)
		}
	})

	return &L1Environment{
		CommonEnvironment: CommonEnvironment{
			SimBackend:     l1Client,
			GERAddr:        gerL1Addr,
			BridgeContract: bridgeL1Contract,
			BridgeAddr:     bridgeL1Addr,
			Auth:           authL1,
			ReorgDetector:  rdL1,
			BridgeSync:     bridgeL1Sync,
		},
		GERContract:             gerL1Contract,
		AgglayerManagerContract: agglayerManagerContract,
		InfoTreeSync:            l1InfoTreeSync,
	}
}

// L2Setup creates a new L2 environment.
func L2Setup(t *testing.T, cfg *EnvironmentConfig, l1Setup *L1Environment) *L2Environment {
	t.Helper()

	lifecycle := newHelperLifecycle(t)
	ctx := lifecycle.ctx

	var (
		l2Client              *simulated.Backend
		authL2                *bind.TransactOpts
		gerL2Addr             common.Address
		l2GERLegacySC         *agglayerger.Agglayerger
		l2GERSovereignChainSC *agglayergerl2.Agglayergerl2
		bridgeL2Addr          common.Address
		bridgeL2Contract      *agglayerbridge.Agglayerbridge
	)

	switch cfg.L2GERManagerType {
	case LegacyL2GERContract:
		l2Client, authL2, gerL2Addr, l2GERLegacySC,
			bridgeL2Addr, bridgeL2Contract = newSimulatedEVML2LegacyChain(t)

	case SovereignChainL2GERContract:
		l2Client, authL2, gerL2Addr, l2GERSovereignChainSC,
			bridgeL2Addr, bridgeL2Contract = newSimulatedEVML2SovereignChain(t)

	default:
		require.Failf(t, "unknown L2 GER manager type provided", "(l2 ger manager type %d)", int(cfg.L2GERManagerType))
	}

	var (
		sender           aggoracle.ChainSender
		ethTxManagerMock *EthTxManager
		err              error
	)

	if cfg.L2GERManagerType == SovereignChainL2GERContract {
		l2ClientWithMutex := &SimulatedBackendWithMutex{
			Backend: l2Client,
			Mutex:   sync.RWMutex{},
		}
		ethTxManagerMock = NewEthTxManMock(t, l2ClientWithMutex, authL2)
		const (
			gerCheckFrequency     = time.Millisecond * 50
			gerInjectionFrequency = time.Millisecond * 20
		)

		evmSenderCfg := chaingersender.EVMConfig{
			GlobalExitRootL2Addr: gerL2Addr,
			WaitPeriodMonitorTx:  cfgtypes.NewDuration(gerCheckFrequency),
		}
		l2GERManager, err := agglayergerl2.NewAgglayergerl2(
			gerL2Addr, l2Client.Client())
		if err != nil {
			log.Fatalf("failed to create binding for GER L2 manager (SC address: %s): %w", gerL2Addr, err)
		}
		sender, err = chaingersender.NewEVMChainGERSender(
			log.GetDefaultLogger(), evmSenderCfg, l2GERManager, ethTxManagerMock,
		)
		require.NoError(t, err)

		oracle, err := aggoracle.New(
			log.GetDefaultLogger(), sender,
			l1Setup.SimBackend.Client(), l1Setup.InfoTreeSync,
			gerInjectionFrequency,
		)
		require.NoError(t, err)
		lifecycle.startBlocking(oracle.Start)
	}

	// Reorg detector
	dbPathReorgL2 := path.Join(t.TempDir(), "ReorgDetectorL2.sqlite")
	rdL2, err := reorgdetector.New(etherman.NewDefaultEthClient(l2Client.Client(), nil, nil), reorgdetector.Config{
		DBPath:              dbPathReorgL2,
		CheckReorgsInterval: cfgtypes.Duration{Duration: time.Millisecond * 100},
		FinalizedBlock:      aggkittypes.FinalizedBlock,
	},
		reorgdetector.L2,
	)
	require.NoError(t, err)
	startReorgDetector(t, rdL2, ctx)

	// Bridge sync
	dbPathBridgeSyncL2 := path.Join(t.TempDir(), "BridgeSyncL2.sqlite")
	testClient := NewTestClient(l2Client.Client(), WithRPCClienter(cfg.L2RPCClient))

	const (
		waitForNewBlocksPeriod = 10 * time.Millisecond
		originNetwork          = 1
		initialBlock           = 0
		retryPeriod            = 50 * time.Millisecond
		retriesCount           = 100
	)

	bridgeSyncCfg := bridgesync.Config{
		DBPath:                             dbPathBridgeSyncL2,
		BridgeAddr:                         bridgeL2Addr,
		BlockFinality:                      aggkittypes.LatestBlock,
		SyncBlockChunkSize:                 syncBlockChunkSize,
		InitialBlockNum:                    initialBlock,
		WaitForNewBlocksPeriod:             cfgtypes.NewDuration(waitForNewBlocksPeriod),
		RetryAfterErrorPeriod:              cfgtypes.NewDuration(retryPeriod),
		MaxRetryAttemptsAfterError:         retriesCount,
		RequireStorageContentCompatibility: true,
		DBQueryTimeout:                     cfgtypes.NewDuration(defaultDBQueryTimeout),
	}
	bridgeL2Sync, err := bridgesync.NewL2(ctx, bridgeSyncCfg, rdL2, testClient, originNetwork, false, bridgesynctypes.EmptyLER)
	require.NoError(t, err)

	lifecycle.startBlocking(bridgeL2Sync.Start)

	// Registered last: cleanups run in reverse order, so this stops the L2 services and closes
	// the L2 simulated backend before the directories their databases live in are removed.
	t.Cleanup(func() {
		lifecycle.Shutdown(t)
		if err := l2Client.Close(); err != nil {
			t.Errorf("failed to close L2 simulated backend: %v", err)
		}
	})

	l2Setup := &L2Environment{
		CommonEnvironment: CommonEnvironment{
			SimBackend:     l2Client,
			GERAddr:        gerL2Addr,
			BridgeContract: bridgeL2Contract,
			BridgeAddr:     bridgeL2Addr,
			Auth:           authL2,
			ReorgDetector:  rdL2,
			BridgeSync:     bridgeL2Sync,
		},
		GERManagerSovereignSC: l2GERSovereignChainSC,
		GERManagerLegacySC:    l2GERLegacySC,
		AggoracleSender:       sender,
		EthTxManagerMock:      ethTxManagerMock,
	}

	switch cfg.L2GERManagerType {
	case SovereignChainL2GERContract:
		require.NotNil(t, l2Setup.GERManagerSovereignSC)
		require.NotNil(t, l2Setup.AggoracleSender)
	case LegacyL2GERContract:
		require.NotNil(t, l2Setup.GERManagerLegacySC)
	}

	return l2Setup
}

func NewSimulatedL1(t *testing.T) (
	*simulated.Backend,
	*bind.TransactOpts,
	common.Address,
	*agglayerger.Agglayerger,
	common.Address,
	*agglayerbridge.Agglayerbridge,
	*agglayermanager.Agglayermanager,
) {
	t.Helper()

	deployerAuth, err := CreateAccount(big.NewInt(chainID))
	require.NoError(t, err)

	client, setup := NewSimulatedBackend(t, nil, deployerAuth)

	ctx := context.Background()
	nonce, err := client.Client().PendingNonceAt(ctx, setup.DeployerAuth.From)
	require.NoError(t, err)

	// DeployBridge function sends two transactions (bridge and proxy contract deployment)
	calculatedGERAddr := crypto.CreateAddress(setup.DeployerAuth.From, nonce+2)

	err = setup.DeployBridge(client, calculatedGERAddr, 0)
	require.NoError(t, err)

	gerAddr, _, gerContract, err := agglayerger.DeployAgglayerger(
		setup.DeployerAuth, client.Client(),
		setup.UserAuth.From, setup.BridgeProxyAddr)
	require.NoError(t, err)
	client.Commit()

	_, agglayerManagerSC, err := setup.DeployAgglayerManager(
		client, calculatedGERAddr, calculatedGERAddr, setup.BridgeProxyAddr)
	require.NoError(t, err)
	client.Commit()

	require.Equal(t, calculatedGERAddr, gerAddr)

	return client, setup.UserAuth, gerAddr, gerContract,
		setup.BridgeProxyAddr, setup.BridgeProxyContract, agglayerManagerSC
}

func newSimulatedEVML2SovereignChain(t *testing.T) (
	*simulated.Backend,
	*bind.TransactOpts,
	common.Address,
	*agglayergerl2.Agglayergerl2,
	common.Address,
	*agglayerbridge.Agglayerbridge,
) {
	t.Helper()

	deployerAuth, err := CreateAccount(big.NewInt(chainID))
	require.NoError(t, err)

	premineBalance, ok := new(big.Int).SetString(defaultBalance, base10)
	require.True(t, ok)

	const deployedContractsCount = 3
	l2BridgeProxyAddr := crypto.CreateAddress(deployerAuth.From, deployedContractsCount)

	genesisAllocMap := map[common.Address]types.Account{
		l2BridgeProxyAddr: {Balance: premineBalance},
	}
	client, setup := NewSimulatedBackend(
		t,
		genesisAllocMap,
		deployerAuth,
	)

	// Deploy L2 GER manager contract
	gerL2Addr, _, _, err := agglayergerl2.DeployAgglayergerl2(
		setup.DeployerAuth, client.Client(), setup.BridgeProxyAddr)
	require.NoError(t, err)
	client.Commit()

	// Prepare initialize data that are going to be called by the L2 GER proxy contract
	gerL2Abi, err := agglayergerl2.Agglayergerl2MetaData.GetAbi()
	require.NoError(t, err)
	require.NotNil(t, gerL2Abi)

	// The GER updater and the GER remover are the user account
	gerL2InitData, err := gerL2Abi.Pack("initialize", setup.UserAuth.From, setup.UserAuth.From)
	require.NoError(t, err)

	// Deploy L2 GER manager proxy contract
	gerProxyAddr, _, _, err := proxy.DeployProxy(
		setup.DeployerAuth,
		client.Client(),
		gerL2Addr,
		setup.DeployerAuth.From,
		gerL2InitData,
	)
	require.NoError(t, err)
	client.Commit()

	// Create L2 GER manager contract binding
	gerL2Contract, err := agglayergerl2.NewAgglayergerl2(
		gerProxyAddr, client.Client())
	require.NoError(t, err)

	err = setup.DeployBridge(client, gerProxyAddr, rollupID)
	require.NoError(t, err)
	require.Equal(t, l2BridgeProxyAddr, setup.BridgeProxyAddr)

	bridgeGERAddr, err := setup.BridgeProxyContract.GlobalExitRootManager(nil)
	require.NoError(t, err)
	require.Equal(t, gerProxyAddr, bridgeGERAddr)

	return client, setup.UserAuth, gerProxyAddr, gerL2Contract,
		setup.BridgeProxyAddr, setup.BridgeProxyContract
}

// newSimulatedEVML2LegacyChain creates a new simulated L2 environment with legacy GER contract.
// It deploys the PolygonZkEVMGlobalExitRootV2 contract and the PolygonZkEVMBridgeV2 contract.
func newSimulatedEVML2LegacyChain(t *testing.T) (
	*simulated.Backend,
	*bind.TransactOpts,
	common.Address,
	*agglayerger.Agglayerger,
	common.Address,
	*agglayerbridge.Agglayerbridge,
) {
	t.Helper()

	deployerAuth, err := CreateAccount(big.NewInt(chainID))
	require.NoError(t, err)

	premineBalance, ok := new(big.Int).SetString(defaultBalance, base10)
	require.True(t, ok)

	const deployedContractsCount = 3
	l2BridgeProxyAddr := crypto.CreateAddress(deployerAuth.From, deployedContractsCount)

	genesisAllocMap := map[common.Address]types.Account{
		l2BridgeProxyAddr: {Balance: premineBalance},
	}
	client, setup := NewSimulatedBackend(t, genesisAllocMap, deployerAuth)

	// Deploy L2 GER manager contract
	gerL2Addr, _, _, err := agglayerger.DeployAgglayerger(
		setup.DeployerAuth, client.Client(), setup.UserAuth.From, setup.BridgeProxyAddr)
	require.NoError(t, err)
	client.Commit()

	// Prepare initialize data that are going to be called by the L2 GER proxy contract
	gerL2Abi, err := agglayerger.AgglayergerMetaData.GetAbi()
	require.NoError(t, err)
	require.NotNil(t, gerL2Abi)

	gerL2InitData, err := gerL2Abi.Pack("initialize")
	require.NoError(t, err)

	// Deploy L2 GER manager proxy contract
	gerProxyAddr, _, _, err := proxy.DeployProxy(
		setup.DeployerAuth,
		client.Client(),
		gerL2Addr,
		setup.DeployerAuth.From,
		gerL2InitData,
	)
	require.NoError(t, err)
	client.Commit()

	// Create L2 GER manager contract binding
	gerL2Contract, err := agglayerger.NewAgglayerger(
		gerProxyAddr, client.Client())
	require.NoError(t, err)

	err = setup.DeployBridge(client, gerProxyAddr, rollupID)
	require.NoError(t, err)
	require.Equal(t, l2BridgeProxyAddr, setup.BridgeProxyAddr)

	bridgeGERAddr, err := setup.BridgeProxyContract.GlobalExitRootManager(nil)
	require.NoError(t, err)
	require.Equal(t, gerProxyAddr, bridgeGERAddr)

	return client, setup.UserAuth, gerProxyAddr, gerL2Contract, setup.BridgeProxyAddr, setup.BridgeProxyContract
}

func WaitForSyncerToCatchUp(ctx context.Context, t *testing.T, syncer Processorer, client *simulated.Backend) {
	t.Helper()
	for {
		lastBlockNum, err := client.Client().BlockNumber(ctx)
		require.NoError(t, err)
		RequireProcessorUpdated(t, syncer, lastBlockNum, nil)
		time.Sleep(time.Millisecond * 500)
		lastBlockNum2, err := client.Client().BlockNumber(ctx)
		require.NoError(t, err)
		if lastBlockNum == lastBlockNum2 {
			return
		}
	}
}
