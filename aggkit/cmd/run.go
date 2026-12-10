package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayergerl2"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayermanager"
	"github.com/0xPolygon/zkevm-ethtx-manager/ethtxmanager"
	ethtxlog "github.com/0xPolygon/zkevm-ethtx-manager/log"
	"github.com/agglayer/aggkit/aggkit"
	"github.com/agglayer/aggkit/aggkit/agglayer"
	"github.com/agglayer/aggkit/aggkit/aggoracle"
	"github.com/agglayer/aggkit/aggkit/aggsender"
	aggsendercfg "github.com/agglayer/aggkit/aggkit/aggsender/config"
	"github.com/agglayer/aggkit/aggkit/aggsender/flows"
	"github.com/agglayer/aggkit/aggkit/aggsender/prover"
	"github.com/agglayer/aggkit/aggkit/aggsender/query"
	aggsendertypes "github.com/agglayer/aggkit/aggkit/aggsender/types"
	"github.com/agglayer/aggkit/aggkit/aggsender/validator"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	"github.com/agglayer/aggkit/aggkit/claimsync"
	claimsyncstorage "github.com/agglayer/aggkit/aggkit/claimsync/storage"
	claimsynctypes "github.com/agglayer/aggkit/aggkit/claimsync/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/config"
	configtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/etherman"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	ethermanquierier "github.com/agglayer/aggkit/aggkit/etherman/querier"
	"github.com/agglayer/aggkit/aggkit/l1infotreesync"
	"github.com/agglayer/aggkit/aggkit/l2gersync"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/metrics"
	"github.com/agglayer/aggkit/aggkit/multidownloader"
	"github.com/agglayer/aggkit/aggkit/pprof"
	"github.com/agglayer/aggkit/aggkit/prometheus"
	"github.com/agglayer/aggkit/aggkit/reorgdetector"
	aggkitsync "github.com/agglayer/aggkit/aggkit/sync"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/urfave/cli/v2"
)

const (
	MainnetID = uint32(0)
)

func start(cliCtx *cli.Context) error {
	// Validate components first before loading configuration
	components := cliCtx.StringSlice(config.FlagComponents)
	if err := aggkitcommon.ValidateComponents(components); err != nil {
		return err
	}

	cfg, err := config.Load(cliCtx)
	if err != nil {
		return err
	}

	// Validate the downloader selections using only the configuration and the active components,
	// before opening any network connection: an invalid selector or an unsatisfiable selection (for
	// example an active L1 syncer that selected the multidownloader while it is disabled) must abort
	// startup without dialing L1 or L2.
	if err := validateDownloaderSelections(*cfg, components); err != nil {
		return err
	}

	if err := cfg.L1NetworkConfig.Validate(); err != nil {
		return fmt.Errorf("invalid L1 network config: %w", err)
	}

	if err := cfg.Common.L2RPC.Validate(); err != nil {
		return fmt.Errorf("invalid L2 RPC config: %w", err)
	}

	log.Init(cfg.Log)

	switch cfg.Log.Environment {
	case log.EnvironmentDevelopment:
		aggkit.PrintVersion(os.Stdout)
		log.Info("Starting application")
	case log.EnvironmentProduction:
		logVersion()
	}

	if cfg.Prometheus.Enabled {
		prometheus.Init()
	}
	log.Debugf("Components to run: %v", components)
	l1Client := runL1ClientIfNeeded(cliCtx.Context, cfg.L1NetworkConfig.RPC)
	l2Client := runL2ClientIfNeeded(cliCtx.Context, components, cfg.Common.L2RPC)
	// Reorg detectors are started synchronously (see runReorgDetectorL1IfNeeded): Start loads the
	// tracked headers and installs the subscription channels in one shot, so it must run before any
	// syncer constructor subscribes. Starting it asynchronously races with Subscribe and
	// loadTrackedHeaders would otherwise replace the channels the constructors just registered.
	reorgDetectorL1, err := runReorgDetectorL1IfNeeded(cliCtx.Context, components, l1Client, &cfg.ReorgDetectorL1)
	if err != nil {
		return err
	}

	reorgDetectorL2, err := runReorgDetectorL2IfNeeded(cliCtx.Context, components, l2Client, &cfg.ReorgDetectorL2)
	if err != nil {
		return err
	}
	l1MultiDownloader, err := runL1MultiDownloaderIfNeeded(
		components, l1Client, cfg.L1Multidownloader, cfg.BridgeL1Sync, cfg.ClaimL1Sync)
	if err != nil {
		return fmt.Errorf("failed to create L1MultiDownloader: %w", err)
	}

	rollupDataQuerier, err := createRollupDataQuerier(cliCtx.Context, components, cfg.L1NetworkConfig, l1Client)
	if err != nil {
		return fmt.Errorf("failed to create rollup data querier: %w", err)
	}

	// Create a cancellable context for graceful shutdown
	ctx, cancel := context.WithCancel(cliCtx.Context)
	defer cancel()

	// Create WaitGroup for backfill goroutines synchronization
	var backfillWg sync.WaitGroup

	// Every L1 syncer is built and registered with the shared multidownloader first, then the
	// (multidownloader-independent) L2 syncers run, then the multidownloader is initialized and
	// started, and only then the L1 consumers and the txn_sender backfill start. Initializing the
	// multidownloader before the L1 constructors would fail with "cannot add new syncer config after
	// initialization"; starting the L1 consumers (or the backfill) before the multidownloader would
	// race with initialization.
	var (
		l1InfoTreeSync *l1infotreesync.L1InfoTreeSync
		l1ClaimSync    *claimsync.ClaimSync
		l1BridgeSync   *bridgesync.BridgeSync
		l2ClaimSync    *claimsync.ClaimSync
		l2BridgeSync   *bridgesync.BridgeSync
		l2GERSync      *l2gersync.L2GERSync
		initialLER     *common.Hash
	)
	err = bootL1Syncers(l1MultiDownloader != nil, l1BootHooks{
		buildL1Syncers: func() error {
			l1InfoTreeSync = runL1InfoTreeSyncerIfNeeded(ctx, components, *cfg, reorgDetectorL1,
				l1Client, l1MultiDownloader)

			if isNeeded([]string{aggkitcommon.BRIDGE, aggkitcommon.L1BRIDGESYNC}, components) {
				runImportFromBridgeSyncerIfNeeded(
					ctx, cfg.BridgeL1Sync.DBPath, cfg.ClaimL1Sync.DBPath, claimsynctypes.L1ClaimSyncer)
			}

			l1ClaimSync = runClaimSyncL1IfNeeded(
				ctx, components, cfg.ClaimL1Sync, reorgDetectorL1, l1Client, MainnetID, l1MultiDownloader)

			l1BridgeSync = runBridgeSyncL1IfNeeded(ctx, components, cfg.BridgeL1Sync, reorgDetectorL1,
				l1Client, MainnetID, l1MultiDownloader)
			return nil
		},
		buildL2Syncers: func() error {
			var lerr error
			initialLER, lerr = GetInitialLER(cfg.L2NetworkConfig.InitialLER,
				cfg.AggSender.RollupCreationBlockL1, rollupDataQuerier)
			if lerr != nil {
				return fmt.Errorf("failed to get initial local exit root: %w", lerr)
			}
			log.Infof("Initial Local Exit Root (LER): %s", initialLER.Hex())

			if isNeeded([]string{
				aggkitcommon.AGGSENDER, aggkitcommon.AGGSENDERVALIDATOR, aggkitcommon.AGGCHAINPROOFGEN,
				aggkitcommon.BRIDGE, aggkitcommon.L2CLAIMSYNC, aggkitcommon.L2BRIDGESYNC}, components) {
				runImportFromBridgeSyncerIfNeeded(
					ctx, cfg.BridgeL2Sync.DBPath, cfg.ClaimL2Sync.DBPath, claimsynctypes.L2ClaimSyncer)
			}

			l2ClaimSync = runClaimSyncL2IfNeeded(
				ctx, components, cfg.ClaimL2Sync, reorgDetectorL2, l2Client, rollupDataQuerier.RollupID)

			l2BridgeSync = runBridgeSyncL2IfNeeded(ctx, components, cfg.BridgeL2Sync, reorgDetectorL2,
				l2Client, rollupDataQuerier.RollupID, *initialLER, &backfillWg)
			l2GERSync = runL2GERSyncIfNeeded(
				ctx, components, cfg.L2GERSync, reorgDetectorL2, l2Client, l1InfoTreeSync, l1Client,
			)
			return nil
		},
		initMD: func() error {
			log.Info("starting L1 MultiDownloader...")
			if merr := l1MultiDownloader.Initialize(ctx); merr != nil {
				return fmt.Errorf("failed to initialize L1 MultiDownloader: %w", merr)
			}
			return nil
		},
		startMD: func() error {
			go func() {
				if merr := l1MultiDownloader.Start(ctx); merr != nil {
					log.Fatalf("l1MultiDownloader stopped: %v", merr)
				}
			}()
			return nil
		},
		startL1Consumers: func() error {
			startL1ConsumersIfNeeded(ctx, components, *cfg, l1Client, l1MultiDownloader,
				l1InfoTreeSync, l1ClaimSync, l1BridgeSync, &backfillWg)
			return nil
		},
	})
	if err != nil {
		return err
	}

	committeeQuerier := runAggsenderMultisigCommitteeIfNeeded(components, cfg.L1NetworkConfig.RollupAddr, l1Client,
		&cfg.AggSender.CommitteeOverride)

	// Check if any bridge-related component is present and start bridge service once
	hasBridgeComponent := false
	for _, component := range components {
		if component == aggkitcommon.BRIDGE ||
			component == aggkitcommon.L1BRIDGESYNC ||
			component == aggkitcommon.L2BRIDGESYNC {
			hasBridgeComponent = true
			break
		}
	}

	// Create shared HTTP servers. Servers are only started when at least one component has
	// registered routes on them.
	publicServer := aggkitcommon.NewHTTPServer(cfg.PublicREST, log.WithFields("module", "public-api"))
	adminServer := aggkitcommon.NewHTTPServer(cfg.AdminREST, log.WithFields("module", "admin-api"))
	routes := newRESTRoutes(publicServer.Engine(), adminServer.Engine(), len(components) > 0)
	var bridgeHealth healthRoutesRegisterer

	if hasBridgeComponent && (l1BridgeSync != nil || l2BridgeSync != nil) {
		// Resolved from the concrete pointers (not the interfaces passed below) so a component
		// that isn't running on this instance can't be mistaken for a non-nil interface wrapping
		// a nil pointer.
		var l2GERSyncMode string
		if l2GERSync != nil {
			l2GERSyncMode = string(l2GERSync.SyncMode())
		}
		runningComponents := runningBridgeComponents{
			L1InfoTreeSync: l1InfoTreeSync != nil,
			BridgeL1Sync:   l1BridgeSync != nil,
			BridgeL2Sync:   l2BridgeSync != nil,
			L2GERSync:      l2GERSync != nil,
		}

		b := createBridgeService(
			cfg,
			l2GERSyncMode,
			rollupDataQuerier.RollupID,
			runningComponents,
			rollupDataQuerier,
			l1InfoTreeSync,
			l2GERSync,
			l1BridgeSync,
			l2BridgeSync,
			l1ClaimSync,
			l2ClaimSync,
			l1Client,
			l2Client,
		)
		routes.addPublic(b)
		bridgeHealth = b
		log.Info("Bridge service routes registered")
	}
	if l1InfoTreeSync != nil {
		routes.addPublic(l1InfoTreeSync)
	}
	if l1ClaimSync != nil {
		routes.addPublic(l1ClaimSync)
	}
	if l2ClaimSync != nil {
		routes.addPublic(l2ClaimSync)
	}
	if l1MultiDownloader != nil {
		routes.addMultidownloader(l1MultiDownloader, cfg.L1Multidownloader.DeveloperMode)
	}
	for _, component := range components {
		switch component {
		case aggkitcommon.AGGORACLE:
			aggOracle := createAggoracle(ctx, *cfg, l1Client, l2Client, l1InfoTreeSync)
			go aggOracle.Start(ctx)
		case aggkitcommon.AGGSENDER:
			aggsender, err := createAggSender(
				ctx,
				cfg.AggSender,
				l1Client,
				l1InfoTreeSync,
				l2BridgeSync,
				l2ClaimSync,
				l2Client,
				rollupDataQuerier,
				committeeQuerier,
				*initialLER,
			)
			if err != nil {
				return fmt.Errorf("failed to create AggSender: %w", err)
			}
			routes.addAggsender(aggsender, cfg.AggSender.EnableRPC)

			go aggsender.Start(ctx)
		case aggkitcommon.AGGCHAINPROOFGEN:
			aggchainProofGen, err := createAggchainProofGen(
				ctx,
				cfg.AggchainProofGen,
				l1Client,
				l2Client,
				l1InfoTreeSync,
				l2BridgeSync,
				l2ClaimSync,
			)
			if err != nil {
				return fmt.Errorf("failed to create AggchainProofGen: %w", err)
			}

			routes.addDeveloperAdminAPI(aggchainProofGen, cfg.AggchainProofGen.DeveloperMode)
		case aggkitcommon.AGGSENDERVALIDATOR:
			aggsenderValidator, err := createAggSenderValidator(
				ctx,
				cfg.Validator,
				l1InfoTreeSync,
				l2BridgeSync,
				l2ClaimSync,
				l1Client,
				l2Client,
				rollupDataQuerier,
				committeeQuerier,
				*initialLER,
			)
			if err != nil {
				return fmt.Errorf("failed to create AggSenderValidator: %w", err)
			}
			go aggsenderValidator.Start(ctx)
		}
	}
	routes.registerHealth(bridgeHealth)

	// Start binds the listener synchronously, so a failure (e.g. port already
	// in use) aborts startup instead of leaving the process running without its API.
	if routes.publicHasRoutes {
		if err := publicServer.Start(ctx); err != nil {
			return fmt.Errorf("failed to start public-api server: %w", err)
		}
		log.Infof("Public API listening on %s", cfg.PublicREST.Address())
	}
	if routes.adminHasRoutes {
		if !cfg.AdminREST.HostIsLoopback() {
			log.Warnf("AdminREST listens on %s, which is reachable from other machines. "+
				"The admin API has no access control of its own: restrict access at the network or "+
				"proxy level, or set [AdminREST] Host to a loopback address.", cfg.AdminREST.Address())
		}
		if err := adminServer.Start(ctx); err != nil {
			return fmt.Errorf("failed to start admin-api server: %w", err)
		}
		log.Infof("Admin API listening on %s", cfg.AdminREST.Address())
	}

	if cfg.Prometheus.Enabled {
		go metrics.StartPrometheusHTTPServer(cfg.Prometheus)
	} else {
		log.Info("Prometheus metrics server is disabled")
	}

	if cfg.Profiling.ProfilingEnabled {
		go pprof.StartProfilingHTTPServer(ctx, cfg.Profiling)
	}

	waitSignal([]context.CancelFunc{cancel}, &backfillWg)

	return nil
}

func createAggchainProofGen(
	ctx context.Context,
	cfg prover.Config,
	l1Client aggkittypes.BaseEthereumClienter,
	l2Client aggkittypes.BaseEthereumClienter,
	l1InfoTreeSync *l1infotreesync.L1InfoTreeSync,
	l2Syncer *bridgesync.BridgeSync,
	l2ClaimSync claimsynctypes.ClaimSyncer,
) (*prover.AggchainProofGenerationTool, error) {
	logger := log.WithFields("module", aggkitcommon.AGGCHAINPROOFGEN)

	aggchainProofGen, err := prover.NewAggchainProofGenerationTool(
		ctx,
		logger,
		cfg,
		l1Client,
		l2Client,
		l2Syncer,
		l2ClaimSync,
		l1InfoTreeSync,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create AggchainProofGenerationTool: %w", err)
	}

	return aggchainProofGen, nil
}

func createAggSenderValidator(ctx context.Context,
	cfg validator.Config,
	l1InfoTreeSync *l1infotreesync.L1InfoTreeSync,
	l2BridgeSyncer *bridgesync.BridgeSync,
	l2ClaimSyncer claimsynctypes.ClaimSyncer,
	l1Client aggkittypes.BaseEthereumClienter,
	l2Client aggkittypes.BaseEthereumClienter,
	rollupDataQuerier *ethermanquierier.RollupDataQuerier,
	committeeQuerier aggsendertypes.MultisigQuerier,
	initialLER common.Hash,
) (*aggsender.AggsenderValidator, error) {
	mode, err := committeeQuerier.ResolveAutoMode(cfg.Mode)
	if err != nil {
		return nil, err
	}
	// Override configuration with the resolved mode
	if cfg.Mode != mode {
		log.Infof("aggsenderValidator mode from %s to %s", cfg.Mode, mode)
		cfg.Mode = mode
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid aggsender validator config: %w", err)
	}

	logger := log.WithFields("module", aggkitcommon.AGGSENDERVALIDATOR)
	agglayerClient, err := agglayer.NewAgglayerClient(cfg.AgglayerClient, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create agglayer grpc client: %w", err)
	}

	aggchainFEPQuerier, err := query.NewAggchainFEPQuerier(
		logger,
		cfg.Mode,
		cfg.FEPConfig.SovereignRollupAddr,
		l1Client,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create AggchainFEPQuerier: %w", err)
	}

	certQuerier := query.NewCertificateQuerier(
		l2BridgeSyncer,
		l2ClaimSyncer,
		aggchainFEPQuerier,
		agglayerClient,
		initialLER,
	)

	flow, flowParams, err := flows.NewVerifierFlow(
		ctx,
		cfg,
		logger,
		l1Client,
		l2Client,
		l1InfoTreeSync,
		l2BridgeSyncer,
		l2ClaimSyncer,
		rollupDataQuerier,
		committeeQuerier,
		initialLER,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create verifier flow: %w", err)
	}
	l2OriginNetwork := l2BridgeSyncer.OriginNetwork()

	nextBlockQuerier := query.NewSetInitialBlockToClaimSyncer(
		certQuerier,
		agglayerClient,
		l2OriginNetwork,
		logger)

	return aggsender.NewAggsenderValidator(
		ctx, logger, cfg,
		l2ClaimSyncer,
		flow,
		flowParams.L1InfoTreeDataQuerier,
		agglayerClient,
		certQuerier,
		aggchainFEPQuerier,
		flowParams.InitialLER,
		flowParams.Signer,
		nextBlockQuerier,
		committeeQuerier,
	)
}

func createAggSender(
	ctx context.Context,
	cfg aggsendercfg.Config,
	l1EthClient aggkittypes.BaseEthereumClienter,
	l1InfoTreeSync aggsendertypes.L1InfoTreeSyncer,
	l2Syncer aggsendertypes.L2BridgeSyncer,
	claimSyncer claimsynctypes.ClaimSyncer,
	l2Client aggkittypes.BaseEthereumClienter,
	rollupDataQuerier aggsendertypes.RollupDataQuerier,
	committeeQuerier aggsendertypes.MultisigQuerier,
	initialLER common.Hash,
) (*aggsender.AggSender, error) {
	logger := log.WithFields("module", aggkitcommon.AGGSENDER)

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid aggsender config: %w", err)
	}

	agglayerClient, err := agglayer.NewAgglayerClient(cfg.AgglayerClient, logger)
	if err != nil {
		return nil, fmt.Errorf("failed to create agglayer grpc client: %w", err)
	}

	aggsender, err := aggsender.New(ctx, logger, cfg, agglayerClient,
		l1InfoTreeSync, l2Syncer, claimSyncer, l1EthClient, l2Client, rollupDataQuerier, committeeQuerier, initialLER)
	if err != nil {
		return nil, fmt.Errorf("failed to create AggSender: %w", err)
	}

	return aggsender, nil
}

func createAggoracle(
	ctx context.Context,
	cfg config.Config,
	l1Client aggkittypes.BaseEthereumClienter,
	l2Client aggkittypes.BaseEthereumClienter,
	l1InfoTreeSyncer aggoracle.L1InfoTreeSyncer,
) *aggoracle.AggOracle {
	logger := log.WithFields("module", aggkitcommon.AGGORACLE)

	var sender aggoracle.ChainSender
	switch cfg.AggOracle.TargetChainType {
	case aggoracle.EVMChain:
		cfg.AggOracle.EVMSender.EthTxManager.Log = ethtxlog.Config{
			Environment: ethtxlog.LogEnvironment(cfg.Log.Environment),
			Level:       cfg.Log.Level,
			Outputs:     cfg.Log.Outputs,
		}
		ethTxManager, err := ethtxmanager.New(cfg.AggOracle.EVMSender.EthTxManager)
		if err != nil {
			log.Fatal(err)
		}

		l2GERManagerAddr := cfg.AggOracle.EVMSender.GlobalExitRootL2Addr
		logger.Infof("AggOracle sender address: %s | GER contract address on L2: %s",
			ethTxManager.From().Hex(),
			l2GERManagerAddr.Hex(),
		)
		go ethTxManager.Start()

		l2GERManager, err := agglayergerl2.NewAgglayergerl2(
			l2GERManagerAddr, l2Client)
		if err != nil {
			log.Fatalf("failed to create binding for GER L2 manager (SC address: %s): %w", l2GERManagerAddr, err)
		}

		// The mode (direct, committee v1, committee v2 or auto) is selected by AggOracle.Mode
		sender, err = aggoracle.NewEVMChainSender(
			ctx,
			logger,
			cfg.AggOracle,
			l2Client,
			l2GERManager,
			ethTxManager,
		)
		if err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatalf(
			"Unsupported chaintype %s. Supported values: %v",
			cfg.AggOracle.TargetChainType, aggoracle.SupportedChainTypes,
		)
	}
	aggOracle, err := aggoracle.New(
		logger,
		sender,
		l1Client,
		l1InfoTreeSyncer,
		cfg.AggOracle.WaitPeriodNextGER.Duration,
	)
	if err != nil {
		logger.Fatal(err)
	}

	return aggOracle
}

func logVersion() {
	log.Infow("Starting application",
		// version is already logged by default
		"gitRevision", aggkit.GitRev,
		"gitBranch", aggkit.GitBranch,
		"goVersion", runtime.Version(),
		"built", aggkit.BuildDate,
		"os/arch", fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
	)
}

func waitSignal(cancelFuncs []context.CancelFunc, wg *sync.WaitGroup) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)

	for sig := range signals {
		switch sig {
		case os.Interrupt, os.Kill:
			log.Info("terminating application gracefully...")

			exitStatus := 0
			for _, cancel := range cancelFuncs {
				cancel()
			}

			// Wait for all backfill goroutines to complete
			if wg != nil {
				log.Info("waiting for backfill processes to complete...")
				wg.Wait()
				log.Info("all backfill processes completed")
			}

			os.Exit(exitStatus)
		}
	}
}

func newReorgDetector(
	cfg *reorgdetector.Config,
	client aggkittypes.BaseEthereumClienter,
	network reorgdetector.Network,
) *reorgdetector.ReorgDetector {
	rd, err := reorgdetector.New(client, *cfg, network)
	if err != nil {
		log.Fatal(err)
	}

	return rd
}

func isNeeded(casesWhereNeeded, actualCases []string) bool {
	for _, actualCase := range actualCases {
		if slices.Contains(casesWhereNeeded, actualCase) {
			return true
		}
	}

	return false
}

func l1InfoTreeMustRun(components []string) bool {
	return isNeeded([]string{
		aggkitcommon.AGGORACLE, aggkitcommon.AGGSENDER, aggkitcommon.AGGSENDERVALIDATOR,
		aggkitcommon.BRIDGE, aggkitcommon.L1INFOTREESYNC,
		aggkitcommon.L2GERSYNC, aggkitcommon.AGGCHAINPROOFGEN}, components)
}

// l1BridgeSyncMustRun reports whether the L1 bridge syncer is active.
func l1BridgeSyncMustRun(components []string) bool {
	return isNeeded([]string{aggkitcommon.BRIDGE, aggkitcommon.L1BRIDGESYNC}, components)
}

// l1ClaimSyncMustRun reports whether the standalone L1 claim syncer is active. It shares the exact
// activation set of the L1 bridge syncer: no dedicated L1CLAIMSYNC component exists.
func l1ClaimSyncMustRun(components []string) bool {
	return isNeeded([]string{aggkitcommon.BRIDGE, aggkitcommon.L1BRIDGESYNC}, components)
}

// l2BridgeSyncMustRun reports whether the L2 bridge syncer is active.
func l2BridgeSyncMustRun(components []string) bool {
	return isNeeded([]string{
		aggkitcommon.BRIDGE,
		aggkitcommon.AGGSENDER,
		aggkitcommon.AGGCHAINPROOFGEN,
		aggkitcommon.L2BRIDGESYNC,
		aggkitcommon.AGGSENDERVALIDATOR}, components)
}

// l2ClaimSyncMustRun reports whether the standalone L2 claim syncer is active.
func l2ClaimSyncMustRun(components []string) bool {
	return isNeeded([]string{
		aggkitcommon.AGGSENDER,
		aggkitcommon.AGGSENDERVALIDATOR,
		aggkitcommon.AGGCHAINPROOFGEN,
		aggkitcommon.BRIDGE,
		aggkitcommon.L2CLAIMSYNC}, components)
}

// l1MultidownloaderRequiredByActiveConsumer reports whether an active L1 syncer explicitly selected
// the shared multidownloader. It intentionally ignores the L1 info tree syncer, which keeps its
// historical behaviour and falls back to the legacy downloader when the service is disabled.
func l1MultidownloaderRequiredByActiveConsumer(
	components []string,
	bridgeCfg bridgesync.Config,
	claimCfg claimsync.ConfigStandalone,
) bool {
	if l1BridgeSyncMustRun(components) && bridgeCfg.Downloader.IsMultidownloader() {
		return true
	}
	if l1ClaimSyncMustRun(components) && claimCfg.Downloader.IsMultidownloader() {
		return true
	}
	return false
}

// l1MultidownloaderIsNeeded reports whether the shared L1 multidownloader must be constructed. It is
// needed when the L1 info tree syncer runs (it uses the multidownloader whenever available) or when an
// active L1 bridge/claim syncer explicitly selected it.
func l1MultidownloaderIsNeeded(
	components []string,
	bridgeCfg bridgesync.Config,
	claimCfg claimsync.ConfigStandalone,
) bool {
	if l1InfoTreeMustRun(components) {
		return true
	}
	return l1MultidownloaderRequiredByActiveConsumer(components, bridgeCfg, claimCfg)
}

// validateDownloaderSelections checks the downloader selectors using only the loaded configuration and
// the active components. It performs no network I/O, so an invalid or unsatisfiable selection aborts
// startup before any client is dialed. Selector types are always validated, while availability and the
// per-section restrictions only apply to sections that are actually active: an unused section may keep
// any valid selector.
func validateDownloaderSelections(cfg config.Config, components []string) error {
	selectors := []struct {
		name string
		d    configtypes.Downloader
	}{
		{"BridgeL1Sync.Downloader", cfg.BridgeL1Sync.Downloader},
		{"ClaimL1Sync.Downloader", cfg.ClaimL1Sync.Downloader},
		{"BridgeL2Sync.Downloader", cfg.BridgeL2Sync.Downloader},
		{"ClaimL2Sync.Downloader", cfg.ClaimL2Sync.Downloader},
	}
	for _, selector := range selectors {
		if err := selector.d.Validate(); err != nil {
			return fmt.Errorf("%s: %w", selector.name, err)
		}
	}

	// The shared multidownloader is L1-only: an active L2 section that explicitly selected it is a
	// configuration error.
	if l2BridgeSyncMustRun(components) && cfg.BridgeL2Sync.Downloader.IsMultidownloader() {
		return fmt.Errorf("BridgeL2Sync.Downloader=%q is not supported: "+
			"the shared multidownloader is only available for L1 syncers", cfg.BridgeL2Sync.Downloader)
	}
	if l2ClaimSyncMustRun(components) && cfg.ClaimL2Sync.Downloader.IsMultidownloader() {
		return fmt.Errorf("ClaimL2Sync.Downloader=%q is not supported: "+
			"the shared multidownloader is only available for L1 syncers", cfg.ClaimL2Sync.Downloader)
	}

	// An active L1 section that explicitly selected the multidownloader requires it to be enabled.
	// There is no silent fallback to the legacy downloader.
	if !cfg.L1Multidownloader.Enabled {
		if l1BridgeSyncMustRun(components) && cfg.BridgeL1Sync.Downloader.IsMultidownloader() {
			return fmt.Errorf("BridgeL1Sync.Downloader=%q requires L1Multidownloader.Enabled=true",
				cfg.BridgeL1Sync.Downloader)
		}
		if l1ClaimSyncMustRun(components) && cfg.ClaimL1Sync.Downloader.IsMultidownloader() {
			return fmt.Errorf("ClaimL1Sync.Downloader=%q requires L1Multidownloader.Enabled=true",
				cfg.ClaimL1Sync.Downloader)
		}
	}

	return nil
}

// l1BootHooks bundles the ordered steps of the L1 syncer lifecycle. The indirection keeps the startup
// ordering explicit and lets it be unit-tested without real clients: every L1 syncer must be
// built/registered before the shared multidownloader is initialized, and no L1 consumer may start
// before the multidownloader does.
type l1BootHooks struct {
	// buildL1Syncers constructs and registers every L1 syncer. It must not start them.
	buildL1Syncers func() error
	// buildL2Syncers constructs and starts the L2 syncers, which are independent of the L1
	// multidownloader. It may be nil.
	buildL2Syncers func() error
	// initMD initializes the shared L1 multidownloader.
	initMD func() error
	// startMD starts the shared L1 multidownloader.
	startMD func() error
	// startL1Consumers starts the already built L1 syncers and the txn_sender backfill.
	startL1Consumers func() error
}

// bootL1Syncers runs the L1 syncer lifecycle in the only order that is safe with the shared
// multidownloader: build/register every L1 syncer, run the (independent) L2 syncers, initialize and
// start the multidownloader, then start the L1 consumers and the txn_sender backfill. Starting an L1
// consumer before Initialize fails with "cannot add new syncer config after initialization"; starting
// the multidownloader after the constructors would race with the reorg-detector subscriptions.
func bootL1Syncers(hasMD bool, hooks l1BootHooks) error {
	if err := hooks.buildL1Syncers(); err != nil {
		return err
	}
	if hooks.buildL2Syncers != nil {
		if err := hooks.buildL2Syncers(); err != nil {
			return err
		}
	}
	if hasMD {
		if err := hooks.initMD(); err != nil {
			return err
		}
		if err := hooks.startMD(); err != nil {
			return err
		}
	}
	return hooks.startL1Consumers()
}

// startL1ConsumersIfNeeded starts the L1 syncers that were built earlier and, for the L1 bridge
// syncer, kicks off the asynchronous txn_sender backfill. It must only be called after the shared L1
// multidownloader has been initialized and started, so that every syncer was registered before the
// multidownloader moved to its running state and the backfill never reads through it prematurely.
func startL1ConsumersIfNeeded(
	ctx context.Context,
	components []string,
	cfg config.Config,
	l1Client aggkittypes.EthClienter,
	l1MultiDownloader *multidownloader.EVMMultidownloader,
	l1InfoTreeSync *l1infotreesync.L1InfoTreeSync,
	l1ClaimSync *claimsync.ClaimSync,
	l1BridgeSync *bridgesync.BridgeSync,
	wg *sync.WaitGroup,
) {
	if l1InfoTreeSync != nil {
		log.Info("starting L1 Info Tree Syncer...")
		go l1InfoTreeSync.Start(ctx)
	}
	if l1ClaimSync != nil {
		log.Infof("Starting ClaimSyncL1 (autoStart=%s)", cfg.ClaimL1Sync.AutoStart.String())
		go l1ClaimSync.Start(ctx)
	}
	if l1BridgeSync != nil {
		// The txn_sender backfill resolves transactions through the same shared provider the bridge
		// syncer uses when the multidownloader is selected, so no direct eth_getTransactionByHash
		// lookup happens in that mode. The same multidownloader is also passed as the download
		// backend so the backfill reads the canonical bridge logs through it (never a direct RPC
		// FilterLogs). A nil provider/backend keeps the legacy behaviour.
		var provider aggkittypes.TransactionProvider
		var backend aggkittypes.MultiDownloaderLegacy
		if cfg.BridgeL1Sync.Downloader.IsMultidownloader() && l1MultiDownloader != nil {
			provider = l1MultiDownloader
			backend = l1MultiDownloader
		}

		// Run txn_sender backfilling in a separate goroutine
		wg.Add(1)
		go func() {
			logger := log.WithFields("module", "tx-sender-backfill-"+bridgesync.L1BridgeSyncer.String())
			if err := runTxnSenderBackfill(ctx, cfg.BridgeL1Sync, l1Client, components,
				bridgesync.L1BridgeSyncer, logger, wg, provider, backend); err != nil {
				logger.Errorf("txn_sender backfilling failed: %v", err)
				// Don't fail the entire process, just log the error and continue
			}
		}()
		go l1BridgeSync.Start(ctx)
	}
}

func runL1InfoTreeSyncerIfNeeded(
	ctx context.Context,
	components []string,
	cfg config.Config,
	reorgDetectorL1 aggkitsync.ReorgDetector,
	l1EthClient aggkittypes.BaseEthereumClienter,
	l1MultiDownloader *multidownloader.EVMMultidownloader,
) *l1infotreesync.L1InfoTreeSync {
	if !l1InfoTreeMustRun(components) {
		return nil
	}
	var l1InfoTreeSync *l1infotreesync.L1InfoTreeSync
	var err error
	if l1MultiDownloader != nil {
		log.Info("L1 Info Tree Syncer using MultiDownloader based implementation")
		l1InfoTreeSync, err = l1infotreesync.NewMultidownloadBased(
			ctx,
			cfg.L1InfoTreeSync,
			l1MultiDownloader,
			l1infotreesync.FlagNone,
		)
	} else {
		log.Info("L1 Info Tree Syncer using legacy sync implementation")
		l1Client := aggkitsync.NewAdapterEthClientToMultidownloader(l1EthClient)
		l1InfoTreeSync, err = l1infotreesync.NewLegacy(
			ctx,
			cfg.L1InfoTreeSync,
			l1Client,
			reorgDetectorL1,
			l1infotreesync.FlagNone,
		)
	}
	if err != nil {
		log.Fatal(err)
	}
	return l1InfoTreeSync
}

func runL1ClientIfNeeded(ctx context.Context,
	rpcClientCfg ethermanconfig.RPCClientConfig) aggkittypes.EthClienter {
	// Always is required because is used to create a L1InfoTreeDataQuerier
	log.Debugf("dialing L1 client at: %s", aggkitcommon.URLSchemeHost(rpcClientCfg.URL))

	if rpcClientCfg.Mode != ethermanconfig.RPCModeBasic {
		log.Fatalf("only basic RPC mode is supported for L1 client, got: %s", rpcClientCfg.Mode)
	}
	logger := log.WithFields("module", "l1client")
	ethClient, err := etherman.NewRPCClient(ctx, logger, rpcClientCfg)
	if err != nil {
		log.Fatalf("failed to create client for L1 using URL: %s. Err:%v", aggkitcommon.URLSchemeHost(rpcClientCfg.URL), err)
	}

	return ethClient
}

func runL2ClientIfNeeded(ctx context.Context,
	components []string, urlRPCL2 ethermanconfig.RPCClientConfig) aggkittypes.EthClienter {
	if !isNeeded([]string{
		aggkitcommon.AGGORACLE,
		aggkitcommon.BRIDGE,
		aggkitcommon.AGGSENDER,
		aggkitcommon.AGGSENDERVALIDATOR,
		aggkitcommon.AGGCHAINPROOFGEN,
		aggkitcommon.L2BRIDGESYNC,
		aggkitcommon.L2GERSYNC,
		aggkitcommon.L2CLAIMSYNC}, components) {
		return nil
	}
	logger := log.WithFields("module", "l2client")
	l2Client, err := etherman.NewRPCClient(ctx, logger, urlRPCL2)
	if err != nil {
		log.Fatalf("failed to create client for L2 using URL: %s. Err:%v", aggkitcommon.URLSchemeHost(urlRPCL2.URL), err)
	}

	return l2Client
}

func runReorgDetectorL1IfNeeded(
	ctx context.Context,
	components []string,
	l1Client aggkittypes.BaseEthereumClienter,
	cfg *reorgdetector.Config,
) (*reorgdetector.ReorgDetector, error) {
	if !isNeeded([]string{
		aggkitcommon.AGGORACLE, aggkitcommon.AGGSENDER, aggkitcommon.AGGSENDERVALIDATOR,
		aggkitcommon.BRIDGE, aggkitcommon.L1BRIDGESYNC, aggkitcommon.L1INFOTREESYNC,
		aggkitcommon.L2GERSYNC, aggkitcommon.AGGCHAINPROOFGEN},
		components) {
		return nil, nil
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid ReorgDetectorL1 config: %w", err)
	}

	rd := newReorgDetector(cfg, l1Client, reorgdetector.L1)
	// Start is called synchronously: it loads the tracked headers and installs the subscription
	// channels, which must be in place before any syncer constructor subscribes. Starting it from a
	// goroutine races with Subscribe, and loadTrackedHeaders would replace the channels that the
	// constructors registered. Start itself only loads state synchronously and then spawns the
	// polling goroutine, so this call returns quickly.
	if err := rd.Start(ctx); err != nil {
		return nil, fmt.Errorf("failed to start ReorgDetectorL1: %w", err)
	}

	return rd, nil
}

func runL1MultiDownloaderIfNeeded(
	components []string,
	l1Client aggkittypes.EthClienter,
	cfg multidownloader.Config,
	bridgeCfg bridgesync.Config,
	claimCfg claimsync.ConfigStandalone,
) (*multidownloader.EVMMultidownloader, error) {
	// The requirements are the same as L1Client
	if l1Client == nil {
		return nil, nil
	}
	// No active component needs the multidownloader: neither an L1 consumer explicitly selected it
	// nor does the L1 info tree syncer run.
	if !l1MultidownloaderIsNeeded(components, bridgeCfg, claimCfg) {
		log.Infof("L1 MultiDownloader not going to run because components: %v", components)
		return nil, nil
	}
	// Enabling is required only when an active consumer explicitly selected the multidownloader.
	// The L1 info tree syncer keeps its historical behaviour and silently falls back to the legacy
	// downloader when the service is disabled.
	if !cfg.Enabled {
		if l1MultidownloaderRequiredByActiveConsumer(components, bridgeCfg, claimCfg) {
			return nil, fmt.Errorf(
				"L1 MultiDownloader is required by an active L1 syncer (Downloader=%q) "+
					"but L1Multidownloader.Enabled=false", configtypes.Multidownloader)
		}
		log.Warnf("L1 MultiDownloader is disabled, don't creating the service.")
		return nil, nil
	}
	logger := log.WithFields("module", "L1MultiDownloader")

	downloader, err := multidownloader.NewEVMMultidownloader(
		logger,
		cfg,
		"l1",
		l1Client, // ethClient
		l1Client, // rpcClient
		nil,      // storage (created inside the multidownloader if nil)
		nil,      // blockNotifierManager (created inside the multidownloader if nil)
		nil,      // reorgProcessor (created inside the multidownloader if nil)
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create L1 MultiDownloader: %w", err)
	}
	return downloader, nil
}

func runReorgDetectorL2IfNeeded(
	ctx context.Context,
	components []string,
	l2Client aggkittypes.BaseEthereumClienter,
	cfg *reorgdetector.Config,
) (*reorgdetector.ReorgDetector, error) {
	if !isNeeded([]string{
		aggkitcommon.AGGORACLE,
		aggkitcommon.BRIDGE,
		aggkitcommon.AGGSENDER,
		aggkitcommon.AGGSENDERVALIDATOR,
		aggkitcommon.AGGCHAINPROOFGEN,
		aggkitcommon.L2BRIDGESYNC,
		aggkitcommon.L2GERSYNC,
		aggkitcommon.L2CLAIMSYNC}, components) {
		return nil, nil
	}
	rd := newReorgDetector(cfg, l2Client, reorgdetector.L2)
	// See runReorgDetectorL1IfNeeded: Start must run before the constructors subscribe.
	if err := rd.Start(ctx); err != nil {
		return nil, fmt.Errorf("failed to start ReorgDetectorL2: %w", err)
	}

	return rd, nil
}

func runL2GERSyncIfNeeded(
	ctx context.Context,
	components []string,
	cfg l2gersync.Config,
	reorgDetectorL2 *reorgdetector.ReorgDetector,
	l2Client aggkittypes.BaseEthereumClienter,
	l1InfoTreeSync *l1infotreesync.L1InfoTreeSync,
	l1Client aggkittypes.BaseEthereumClienter,
) *l2gersync.L2GERSync {
	if !isNeeded([]string{aggkitcommon.BRIDGE, aggkitcommon.L2GERSYNC}, components) {
		return nil
	}
	l2GERSync, err := l2gersync.New(
		ctx,
		cfg,
		reorgDetectorL2,
		l2Client,
		l1InfoTreeSync,
		l1Client,
	)
	if err != nil {
		log.Fatalf("error creating l2GERSync: %s", err)
	}

	go l2GERSync.Start(ctx)

	return l2GERSync
}

func resolveL1BridgeConfig(cfg *bridgesync.Config, components []string, logprefix string) {
	hasBridgeComponent := isNeeded([]string{aggkitcommon.BRIDGE}, components)

	cfg.SyncFromInBridges.Resolve(hasBridgeComponent)

	for _, line := range cfg.ResolvedString() {
		log.Info(logprefix+"BridgeConfig Resolved: ", line)
	}
}

func GetInitialLER(
	initialLEROverride *common.Hash,
	rollupCreationBlockL1 uint64,
	rollupDataQuerier *ethermanquierier.RollupDataQuerier) (*common.Hash, error) {
	if initialLEROverride != nil {
		return initialLEROverride, nil
	}
	if rollupDataQuerier == nil {
		return nil, nil
	}
	lerQuery := query.NewLERDataQuerier(rollupCreationBlockL1, rollupDataQuerier)
	ler, err := lerQuery.GetInitialLocalExitRoot()
	return &ler, err
}

func runBridgeSyncL1IfNeeded(
	ctx context.Context,
	components []string,
	cfg bridgesync.Config,
	reorgDetectorL1 bridgesync.ReorgDetector,
	l1Client aggkittypes.EthClienter,
	rollupID uint32,
	l1MultiDownloader *multidownloader.EVMMultidownloader,
) *bridgesync.BridgeSync {
	if !l1BridgeSyncMustRun(components) {
		return nil
	}

	if err := cfg.Validate(); err != nil {
		log.Fatalf("invalid BridgeL1Sync config: %v", err)
	}

	resolveL1BridgeConfig(&cfg, components, "L1")

	// Constructed but not started here: the syncer must be registered with the shared
	// multidownloader before it is initialized, so the caller starts it after the multidownloader is
	// up (see startL1ConsumersIfNeeded / bootL1Syncers).
	var (
		bridgeSyncL1 *bridgesync.BridgeSync
		err          error
	)
	if cfg.Downloader.IsMultidownloader() {
		if l1MultiDownloader == nil {
			log.Fatalf("BridgeL1Sync.Downloader=%q requires the L1 MultiDownloader but it is not available",
				cfg.Downloader)
		}
		// The syncer relies on the multidownloader to detect the reorgs, not on the L1 reorg detector
		stopLegacyReorgTracking(reorgDetectorL1, bridgesync.L1BridgeSyncer.String())
		// The multidownloader is passed both as the downloader backend and as the transaction
		// provider it implements, so the syncer resolves transaction senders through the shared
		// service instead of a direct eth_getTransactionByHash.
		bridgeSyncL1, err = bridgesync.NewL1WithDownloader(
			ctx, cfg, l1Client, rollupID, l1MultiDownloader, l1MultiDownloader)
	} else {
		bridgeSyncL1, err = bridgesync.NewL1(
			ctx,
			cfg,
			reorgDetectorL1,
			l1Client,
			rollupID,
		)
	}
	if err != nil {
		log.Fatalf("error creating bridgeSyncL1: %s", err)
	}

	return bridgeSyncL1
}

// legacyReorgUnsubscriber is implemented by the legacy reorg detector
type legacyReorgUnsubscriber interface {
	Unsubscribe(id string) error
}

// stopLegacyReorgTracking removes the syncer from the legacy reorg detector. A syncer that is synced
// through the multidownloader relies on it to detect the reorgs, but if it ran before with the legacy
// downloader the reorg detector can still have tracked blocks of it, and a reorg of one of them would
// be notified to a subscription that nobody reads, which blocks the reorg detector.
func stopLegacyReorgTracking(reorgDetector any, syncerID string) {
	unsubscriber, ok := reorgDetector.(legacyReorgUnsubscriber)
	if !ok {
		return
	}
	if err := unsubscriber.Unsubscribe(syncerID); err != nil {
		log.Fatalf("error removing %s from the L1 reorg detector: %v", syncerID, err)
	}
}

func runClaimSyncL1IfNeeded(
	ctx context.Context,
	components []string,
	cfg claimsync.ConfigStandalone,
	reorgDetectorL1 bridgesync.ReorgDetector,
	l1Client aggkittypes.EthClienter,
	rollupID uint32,
	l1MultiDownloader *multidownloader.EVMMultidownloader,
) *claimsync.ClaimSync {
	if !l1ClaimSyncMustRun(components) {
		return nil
	}
	if err := cfg.Validate(); err != nil {
		log.Fatalf("invalid ClaimL1Sync config: %v", err)
	}

	cfg.AutoStart.Resolve(l1ClaimSyncMustRun(components))

	// Constructed but not started here, see runBridgeSyncL1IfNeeded.
	var (
		res *claimsync.ClaimSync
		err error
	)
	if cfg.Downloader.IsMultidownloader() {
		if l1MultiDownloader == nil {
			log.Fatalf("ClaimL1Sync.Downloader=%q requires the L1 MultiDownloader but it is not available",
				cfg.Downloader)
		}
		// The syncer relies on the multidownloader to detect the reorgs, not on the L1 reorg detector
		stopLegacyReorgTracking(reorgDetectorL1, claimsynctypes.L1ClaimSyncer.String())
		res, err = claimsync.NewStandaloneClaimSyncWithDownloader(
			ctx, cfg, l1Client, claimsynctypes.L1ClaimSyncer, rollupID, l1MultiDownloader)
	} else {
		res, err = claimsync.NewStandaloneClaimSync(
			ctx,
			cfg,
			reorgDetectorL1,
			l1Client,
			claimsynctypes.L1ClaimSyncer,
			rollupID,
		)
	}
	if err != nil {
		log.Fatalf("error creating ClaimSyncL1: %s", err)
	}
	return res
}

func runBridgeSyncL2IfNeeded(
	ctx context.Context,
	components []string,
	cfg bridgesync.Config,
	reorgDetectorL2 *reorgdetector.ReorgDetector,
	l2Client aggkittypes.EthClienter,
	rollupID uint32,
	initialLER common.Hash,
	wg *sync.WaitGroup,
) *bridgesync.BridgeSync {
	fullClaimsNeeded := l2BridgeSyncMustRun(components)

	if !fullClaimsNeeded {
		// no bridge sync needed
		return nil
	}

	// The shared multidownloader is L1-only. Rejecting it here as well as in the early validation
	// keeps the restriction attached to the constructor.
	if cfg.Downloader.IsMultidownloader() {
		log.Fatalf("BridgeL2Sync.Downloader=%q is not supported: the shared multidownloader "+
			"is only available for L1 syncers", cfg.Downloader)
	}

	// Resolve SyncFromInBridges mode based on components
	resolveL1BridgeConfig(&cfg, components, "L2")

	bridgeSyncL2, err := bridgesync.NewL2(
		ctx,
		cfg,
		reorgDetectorL2,
		l2Client,
		rollupID,
		fullClaimsNeeded,
		initialLER,
	)
	if err != nil {
		log.Fatalf("error creating bridgeSyncL2: %s", err)
	}

	// Run txn_sender backfilling in a separate goroutine
	wg.Add(1)
	go func() {
		logger := log.WithFields("module", "tx-sender-backfill-"+bridgesync.L2BridgeSyncer.String())
		err := runTxnSenderBackfill(
			ctx, cfg, l2Client, components, bridgesync.L2BridgeSyncer, logger, wg, nil, nil)
		if err != nil {
			logger.Errorf("txn_sender backfilling failed: %v", err)
			// Don't fail the entire process, just log the error and continue
		}
	}()
	log.Infof("Starting BridgeSyncL2 with SyncFromInBridges: %t",
		*cfg.SyncFromInBridges.Resolved)
	go bridgeSyncL2.Start(ctx)
	return bridgeSyncL2
}

func runClaimSyncL2IfNeeded(
	ctx context.Context,
	components []string,
	cfg claimsync.ConfigStandalone,
	reorgDetectorL2 *reorgdetector.ReorgDetector,
	l2Client aggkittypes.EthClienter,
	originNetwork uint32,
) *claimsync.ClaimSync {
	if !l2ClaimSyncMustRun(components) {
		return nil
	}

	// The shared multidownloader is L1-only. Rejecting it here as well as in the early validation
	// keeps the restriction attached to the constructor.
	if cfg.Downloader.IsMultidownloader() {
		log.Fatalf("ClaimL2Sync.Downloader=%q is not supported: the shared multidownloader "+
			"is only available for L1 syncers", cfg.Downloader)
	}

	cfg.AutoStart.Resolve(isNeeded([]string{aggkitcommon.BRIDGE, aggkitcommon.L2BRIDGESYNC}, components))

	res, err := claimsync.NewStandaloneClaimSync(
		ctx,
		cfg,
		reorgDetectorL2,
		l2Client,
		claimsynctypes.L2ClaimSyncer,
		originNetwork,
	)
	if err != nil {
		log.Fatalf("error creating ClaimSyncL2: %s", err)
	}

	log.Infof("Starting ClaimSyncL2 (autoStart=%t)", *cfg.AutoStart.Resolved)
	go res.Start(ctx)
	return res
}

// runImportFromBridgeSyncerIfNeeded migrates claim data from an existing bridgesync
// database into the claimsync database before the syncer starts. It is a no-op when
// bridgeDBPath is empty or the bridge DB contains no claim data.
func runImportFromBridgeSyncerIfNeeded(
	ctx context.Context,
	bridgeDBPath string,
	claimDBPath string,
	syncerID claimsynctypes.ClaimSyncerID,
) {
	if bridgeDBPath == "" {
		return
	}
	logger := log.WithFields("module", "ImportFromBridgeSyncer", "syncerID", syncerID.String())
	status, err := claimsyncstorage.InspectBridgeSyncer(ctx, bridgeDBPath, claimDBPath)
	if err != nil {
		logger.Fatalf("failed to inspect bridge DB: %v", err)
	}
	if err := status.Validate(); err != nil {
		logger.Fatalf("bridge DB migration blocked: %v", err)
	}
	if !status.ShouldMigrate() {
		logger.Infof("no migration needed. %s", status.String())
		return
	}
	logger.Infof("migration from bridgesyncer to claimsyncer needed, starting migration process. %s", status.String())
	if err := claimsyncstorage.ImportDataFromBridgesyncer(ctx, logger, bridgeDBPath, claimDBPath); err != nil {
		logger.Fatalf("failed to import claim data from bridge DB: %v", err)
	}
	if err := claimsyncstorage.ImportKeyValueFromBridgesyncer(
		ctx, bridgeDBPath, claimDBPath, syncerID.String()); err != nil {
		logger.Fatalf("failed to import key_value from bridge DB: %v", err)
	}
	logger.Infof("migration from bridgesyncer to claimsyncer completed successfully")
}

func runAggsenderMultisigCommitteeIfNeeded(
	components []string,
	rollupAddr common.Address,
	l1Client aggkittypes.BaseEthereumClienter,
	cfg *query.CommitteeOverride,
) aggsendertypes.MultisigQuerier {
	if !isNeeded([]string{aggkitcommon.AGGSENDER, aggkitcommon.AGGSENDERVALIDATOR}, components) {
		return nil
	}

	committeeQuerier, err := query.NewBaseMultisigCommitteeQuery(rollupAddr, l1Client, cfg)
	if err != nil {
		log.Fatalf("failed to create ECDSA multisig committee querier (SC address: %s): %s", rollupAddr, err)
	}

	return committeeQuerier
}

// createRollupDataQuerier initializes and returns the rollup data querier if any of the required components
// (AGGORACLE, AGGCHAINPROOFGEN, AGGSENDER, BRIDGE) are needed. The client is configured with
// the provided L1 network configuration and uses default implementations for creating Ethereum
// clients and rollup manager contracts. Returns (nil, nil) if none of the required components are needed.
func createRollupDataQuerier(
	ctx context.Context,
	components []string,
	cfg ethermanconfig.L1NetworkConfig,
	l1Client aggkittypes.BaseEthereumClienter,
) (*ethermanquierier.RollupDataQuerier, error) {
	if !isNeeded([]string{
		aggkitcommon.AGGORACLE,
		aggkitcommon.AGGSENDER,
		aggkitcommon.AGGSENDERVALIDATOR,
		aggkitcommon.AGGCHAINPROOFGEN,
		aggkitcommon.BRIDGE,
		aggkitcommon.L1BRIDGESYNC,
		aggkitcommon.L1INFOTREESYNC,
		aggkitcommon.L2BRIDGESYNC,
		aggkitcommon.L2GERSYNC,
	}, components) {
		return nil, nil
	}
	return ethermanquierier.NewRollupDataQuerier(ctx, cfg, l1Client,
		func(rollupManagerAddr common.Address,
			client aggkittypes.BaseEthereumClienter) (ethermanquierier.RollupManagerContract, error) {
			return agglayermanager.NewAgglayermanager(rollupManagerAddr, client)
		})
}

// runTxnSenderBackfill runs the txn_sender backfilling process
func runTxnSenderBackfill(
	ctx context.Context,
	cfg bridgesync.Config,
	client aggkittypes.EthClienter,
	components []string,
	syncerID bridgesync.BridgeSyncerID,
	logger *log.Logger,
	wg *sync.WaitGroup,
	provider aggkittypes.TransactionProvider,
	backend aggkittypes.MultiDownloaderLegacy,
) error {
	// Only run backfilling if we have a database path configured
	if cfg.DBPath == "" {
		logger.Debug("No database path configured, skipping txn_sender backfilling")
		return nil
	}

	// Defer WaitGroup Done to ensure cleanup on exit
	defer wg.Done()

	logger.Infof("Starting txn_sender backfilling process for %s", syncerID.String())

	// Resolve SyncFromInBridges mode based on components
	hasBridgeComponent := isNeeded([]string{aggkitcommon.BRIDGE}, components)
	syncFromInBridges := cfg.SyncFromInBridges.Resolve(hasBridgeComponent)
	logger.Infof("SyncFromInBridges syncer: %s,  mode: %s, resolved to: %t (BRIDGE component active: %t)",
		syncerID.String(),
		cfg.SyncFromInBridges, syncFromInBridges, hasBridgeComponent)

	// When a transaction provider is given (shared multidownloader selected), the backfill resolves
	// addresses through it instead of a direct eth_getTransactionByHash. The download backend is
	// passed alongside it so the exact original bridge log is read from the shared multidownloader
	// rather than through a direct RPC FilterLogs.
	var opts []bridgesync.BackfillOption
	if provider != nil {
		logger.Infof("txn_sender backfilling for %s will use the shared transaction provider", syncerID.String())
		opts = append(opts, bridgesync.WithTransactionProvider(provider))
	}
	if backend != nil {
		logger.Infof("txn_sender backfilling for %s will read canonical logs from the download backend",
			syncerID.String())
		opts = append(opts, bridgesync.WithDownloadBackend(backend))
	}

	// Create backfill instance
	backfiller, err := bridgesync.NewBackfillTxnSender(
		cfg.DBPath,
		client,
		cfg.BridgeAddr,
		syncFromInBridges,
		logger,
		opts...,
	)
	if err != nil {
		return fmt.Errorf("failed to create backfill instance: %w", err)
	}
	defer backfiller.Close()

	// Run backfilling with the original context to respect parent cancellation
	start := time.Now()
	if err := backfiller.BackfillAll(ctx); err != nil {
		// Check if the error is due to context cancellation
		if ctx.Err() != nil {
			logger.Infof("txn_sender backfilling cancelled: %v", ctx.Err())
			return nil // Don't treat cancellation as an error
		}
		logger.Errorf("txn_sender backfilling failed: %v", err)
		// Don't fail the entire process, just log the error and continue
		return err
	}

	duration := time.Since(start)
	logger.Infof("txn_sender backfilling for %s completed in %v", syncerID.String(), duration)

	return nil
}
