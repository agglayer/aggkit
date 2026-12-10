package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/agglayer/aggkit/aggkit"
	"github.com/agglayer/aggkit/aggkit/agglayer"
	"github.com/agglayer/aggkit/aggkit/bridgeservicefinder"
	"github.com/agglayer/aggkit/aggkit/bridgetracker"
	bridgetrackerdb "github.com/agglayer/aggkit/aggkit/bridgetracker/db"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/finality"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/sources"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/etherman"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/metrics"
	"github.com/agglayer/aggkit/aggkit/prometheus"
	"github.com/agglayer/aggkit/aggkit/proxy"
	proxyconfig "github.com/agglayer/aggkit/aggkit/proxy/config"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/urfave/cli/v2"
)

func start(cliCtx *cli.Context) error {
	// Validate components first before loading configuration
	components := cliCtx.StringSlice(proxyconfig.FlagComponents)
	if err := proxyconfig.ValidateComponents(components); err != nil {
		return err
	}

	cfg, err := proxyconfig.Load(cliCtx)
	if err != nil {
		return err
	}

	// Fingerprint of the effective configuration, exposed by the tracker health endpoint
	configSHA1, err := proxyconfig.SHA1(cfg)
	if err != nil {
		return err
	}

	if err := cfg.L1RPC.Validate(); err != nil {
		return fmt.Errorf("invalid L1RPC config: %w", err)
	}

	// Validated here, with the rest of the configuration, so an invalid [Proxy] section stops the
	// binary before any component starts
	if slices.Contains(components, proxyconfig.PROXY) {
		if err := cfg.Proxy.Validate(); err != nil {
			return fmt.Errorf("invalid Proxy config: %w", err)
		}
	}

	log.Init(cfg.Log)

	switch cfg.Log.Environment {
	case log.EnvironmentDevelopment:
		aggkit.PrintVersion(os.Stdout)
		log.Info("Starting " + appName)
	case log.EnvironmentProduction:
		log.Infof("Starting %s: %s", appName, aggkit.GetVersion().Brief())
	}

	log.Debugf("Components to run: %v", components)

	// Create a cancellable context for graceful shutdown
	ctx, cancel := context.WithCancel(cliCtx.Context)
	defer cancel()

	l1Client := runL1Client(ctx, cfg.L1RPC)

	// The finder serves the per-network bridge service URL / JSON-RPC endpoint and is shared by
	// every component of this binary.
	finder := runBridgeServiceFinder(ctx, cfg.BridgeServiceFinder, l1Client)

	if cfg.Prometheus.Enabled {
		prometheus.Init()
		go metrics.StartPrometheusHTTPServer(cfg.Prometheus)
	} else {
		log.Info("Prometheus metrics server is disabled")
	}

	// Shared REST/WS server: every component registers its routes on it before Start
	restServer := proxy.NewRESTServer(cfg.REST, log.WithFields("module", "rest"))

	for _, component := range components {
		switch component {
		case proxyconfig.PROXY:
			runProxy(ctx, cfg, finder, restServer)
		case proxyconfig.TRACKER:
			runTracker(ctx, cfg, finder, configSHA1, l1Client, restServer)
		}
	}

	// No-op if no component registered routes
	if err := restServer.Start(ctx); err != nil {
		return err
	}

	waitSignal()

	return nil
}

// runL1Client dials the L1 JSON-RPC endpoint. It is always required: the bridge service finder
// enumerates the rollup manager's networks and polls its events through it.
func runL1Client(ctx context.Context, rpcClientCfg ethermanconfig.RPCClientConfig) aggkittypes.EthClienter {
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

// runBridgeServiceFinder builds and starts the bridge service finder, which resolves and keeps
// fresh the bridge service URL and JSON-RPC endpoint of every network attached to the configured
// rollup manager.
func runBridgeServiceFinder(
	ctx context.Context,
	cfg bridgeservicefinder.Config,
	l1Client aggkittypes.EthClienter,
) bridgeservicefinder.Finder {
	if cfg.RollupManagerAddr == (common.Address{}) {
		log.Fatal("BridgeServiceFinder.RollupManagerAddr is required")
	}

	finder, err := bridgeservicefinder.New(cfg, bridgeservicefinder.Options{EthClient: l1Client})
	if err != nil {
		log.Fatalf("failed to create bridge service finder: %v", err)
	}

	if err := finder.Start(ctx); err != nil {
		log.Fatalf("failed to start bridge service finder: %v", err)
	}

	return finder
}

// runProxy starts the bridge-service proxy component: it routes incoming bridge REST requests to
// the per-network bridge service resolved by the finder.
func runProxy(
	_ context.Context,
	cfg *proxyconfig.Config,
	finder bridgeservicefinder.Finder,
	restServer *proxy.RESTServer,
) {
	proxyCfg := cfg.Proxy // validated by start
	for _, warning := range proxyCfg.Warnings(cfg.REST.WriteTimeout.Duration) {
		log.Warn(warning)
	}
	proxyCfg.Logger = log.WithFields("module", "proxy")

	svc := proxy.New(proxyCfg, finder)
	restServer.Register(svc)
	log.Info("proxy component started")
}

// newTrackerRegistry builds the supervised-bridges registry runTracker wires everything else
// over: SQLite-backed (see bridgetracker.NewSQLiteRegistry) when cfg.DBPath is set, so already-
// resolved bridges survive a restart instead of being re-resolved — and every bridge-service/
// agglayer call behind that re-issued — from scratch; the in-memory adapter otherwise, exactly
// as before DBPath existed. verifier lets the SQLite adapter detect, on reload, a persisted
// bridge whose origin block was since reorged out — see rpcClientsBlockHashVerifier
func newTrackerRegistry(
	cfg bridgetracker.Config, verifier bridgetrackerdb.BlockHashVerifier,
) bridgetracker.SupervisedRegistry {
	if cfg.DBPath == "" {
		return bridgetracker.NewMemoryRegistry(cfg.MaxTrackedBridges)
	}
	registry, err := bridgetrackerdb.NewSQLiteRegistry(cfg.DBPath, cfg.MaxTrackedBridges, cfg.Logger, verifier)
	if err != nil {
		log.Fatalf("failed to create sqlite-backed tracker registry at %s: %v", cfg.DBPath, err)
	}
	return registry
}

// rpcClientsBlockHashVerifier adapts an sources.EthClientResolver into the
// bridgetrackerdb.BlockHashVerifier the SQLite-backed registry needs (see newTrackerRegistry)
type rpcClientsBlockHashVerifier struct {
	clients sources.EthClientResolver
}

// CanonicalBlockHash implements bridgetrackerdb.BlockHashVerifier
func (v rpcClientsBlockHashVerifier) CanonicalBlockHash(
	ctx context.Context, networkID uint32, blockNumber uint64,
) (common.Hash, error) {
	client, err := v.clients.RPCClientFor(ctx, networkID)
	if err != nil {
		return common.Hash{}, err
	}
	result, err := client.RetrieveBlockHeaders(ctx, []uint64{blockNumber}, 1)
	if err != nil {
		return common.Hash{}, err
	}
	if header, ok := result.Headers[blockNumber]; ok {
		return header.Hash, nil
	}
	if err, ok := result.Errors[blockNumber]; ok {
		return common.Hash{}, err
	}
	return common.Hash{}, fmt.Errorf("no header or error reported for block %d on network %d", blockNumber, networkID)
}

// newFinalityResolver builds the finality.Resolver of the tracker: the block the proxy considers
// finalized on each network comes from the [Tracker] L1FinalizedBlock / L2FinalizedBlock /
// FinalizedBlockByNetwork settings (see bridgetracker.Config.FinalizedBlockFor), and every value
// other than the recommended FinalizedBlock is warned about
func newFinalityResolver(cfg bridgetracker.Config, clients sources.EthClientResolver) *finality.RPCResolver {
	for _, warning := range cfg.FinalizedBlockWarnings() {
		log.Warn(warning)
	}
	resolver, err := finality.NewRPCResolver(clients, finality.Config{
		FinalizedBlock: cfg.FinalizedBlockFor,
		Logger:         log.WithFields("module", "bridgetracker-finality"),
	})
	if err != nil {
		log.Fatalf("failed to create block finality resolver: %v", err)
	}
	return resolver
}

// closeOnShutdown closes v once ctx is done, if v implements io.Closer — a no-op for the
// in-memory adapters (bridgetracker.NewMemoryRegistry, a nil trackerCfg.Activity), and for the
// closer's own zero value (a nil interface, e.g. trackerCfg.Activity when DBPath is unset)
func closeOnShutdown(ctx context.Context, v any) {
	closer, ok := v.(io.Closer)
	if !ok {
		return
	}
	go func() {
		<-ctx.Done()
		if err := closer.Close(); err != nil {
			log.Warnf("bridgetracker: closing %T: %v", closer, err)
		}
	}()
}

// runTracker starts the bridge tracker component: the supervised-bridges registry shared by
// the REST/WS handlers and the tracking engine resolving bridge statuses through the
// per-network sources.
func runTracker(
	ctx context.Context,
	cfg *proxyconfig.Config,
	finder bridgeservicefinder.Finder,
	configSHA1 string,
	l1Client aggkittypes.EthClienter,
	restServer *proxy.RESTServer,
) {
	trackerCfg := cfg.Tracker
	if err := trackerCfg.Validate(); err != nil {
		log.Fatalf("invalid tracker config: %v", err)
	}
	// L2RPC is only consumed by the tracker, so it is only validated when the tracker runs
	if err := validateL2RPC(cfg.L2RPC); err != nil {
		log.Fatalf("invalid L2RPC config: %v", err)
	}
	trackerCfg.Logger = log.WithFields("module", "bridgetracker")
	trackerCfg.ConfigSHA1 = configSHA1

	// Per-network JSON-RPC clients resolve through the finder; L1 (network 0) is pinned to
	// the proxy's own L1 client, which carries the configured retry policy. Built before the
	// registry so its SQLite adapter can use it to verify persisted rows on reload (see
	// rpcClientsBlockHashVerifier)
	rpcClients := sources.NewFinderClients(
		log.WithFields("module", "bridgetracker-rpcclients"), finder, sources.StaticClients{0: l1Client}, cfg.L2RPC)

	registry := newTrackerRegistry(trackerCfg, rpcClientsBlockHashVerifier{clients: rpcClients})
	trackerCfg.Registry = registry
	// The tracker's WebSocket endpoint enforces the same origin policy as the REST server it's
	// served alongside (see aggkitcommon.CORSConfig.OriginAllowed for why it can't just reuse
	// the REST CORS headers).
	trackerCfg.CORS = cfg.REST.CORS
	// The health endpoint exposes the networks the finder discovered after startup but did not
	// activate (see BridgeServiceFinder.AutoRegisterNewNetworks); finder satisfies
	// api.PendingNetworksLister directly (PendingNetworks)
	trackerCfg.PendingNetworksLister = finder

	if err := trackerCfg.AgglayerClient.Validate(); err != nil {
		log.Fatalf("invalid agglayer client config: %v", err)
	}
	agglayerClient, err := agglayer.NewAgglayerClient(
		trackerCfg.AgglayerClient, log.WithFields("module", "bridgetracker-agglayerclient"))
	if err != nil {
		log.Fatalf("failed to create agglayer client: %v", err)
	}

	bridgeEvents, err := sources.NewBridgeEventSource(
		rpcClients, trackerCfg.L1BlockFinality, trackerCfg.L2BlockFinality, trackerCfg.BridgeAddrs, finder)
	if err != nil {
		log.Fatalf("failed to create bridge event source: %v", err)
	}
	lerSource, err := sources.NewLERSource(rpcClients, finder)
	if err != nil {
		log.Fatalf("failed to create LER source: %v", err)
	}
	gerSource := sources.NewGERSource(finder, rpcClients, trackerCfg.L1GlobalExitRootAddress,
		trackerCfg.L1BlockFinality, trackerCfg.L2GlobalExitRootAddress, trackerCfg.L2InjectionLookbackBlocks,
		log.WithFields("module", "bridgetracker-gersource"))

	// Decides whether a bridge or claim reported by a bridge service is final (see finality.Resolver):
	// block_finalized when the bridge service sends it, a receipt lookup otherwise. The tracker engine
	// uses it for the finality of the origin bridge and of the claim, which closes a tracking (#1970).
	finalityResolver := newFinalityResolver(trackerCfg, rpcClients)

	// GET /activity/from/{from_address} scans every network the finder knows about (via
	// finder.NetworkIDs) for bridges sent by an address, and resolves their claim state through
	// the same per-network JSON-RPC clients plus the finder's own BridgeAddress resolution
	// (see BridgeServiceFinder.BridgeAddress, distinct from Tracker.BridgeAddrs above)
	//
	// Both the activity endpoint and the tracker engine ask isClaimed() through one shared claim
	// state (agglayer/aggkit#2020): the activity refresh always asks on-chain and writes the result,
	// the tracker reuses it for ClaimStateTTL, and each engine re-evaluates a bridge right away when
	// the other one sees its claim state change
	claimStates := sources.NewClaimStateCache(finder, rpcClients, trackerCfg.ClaimStateTTL.Duration)
	trackerCfg.ClaimStates = claimStates
	activitySource, err := sources.NewActivitySource(
		finder, rpcClients, log.WithFields("module", "bridgetracker-activitysource"),
		trackerCfg.ActivitySourceBridgeService, trackerCfg.ActivitySourceRPC, claimStates)
	if err != nil {
		log.Fatalf("failed to create activity source: %v", err)
	}
	trackerCfg.ActivityScanner = activitySource
	trackerCfg.ActivityClaims = activitySource
	// The activity entries settle (claimed_finalized, finalized) only once the bridge and claim
	// blocks are final, as decided by the finality resolver (agglayer/aggkit#1968, #1969)
	trackerCfg.ActivityFinality = finalityResolver
	// Same DBPath switch as newTrackerRegistry: a SQLite-backed activity store survives a
	// restart instead of re-scanning/re-checking every bridge's claim state from scratch. It
	// shares registry as its supervised store (see bridgetrackerdb.NewSQLiteActivityStore).
	if trackerCfg.DBPath != "" {
		activity, err := bridgetrackerdb.NewSQLiteActivityStore(
			trackerCfg.DBPath, activitySource, activitySource, registry, finalityResolver, trackerCfg.Logger)
		if err != nil {
			log.Fatalf("failed to create sqlite-backed activity store at %s: %v", trackerCfg.DBPath, err)
		}
		trackerCfg.Activity = activity
	}

	// GET /bridge-address[/{network_id}] resolves the bridge contract address of one network,
	// or every network the finder currently knows about; finder satisfies
	// bridgetracker.BridgeAddressResolver directly (NetworkIDs/BridgeAddress)
	trackerCfg.BridgeAddressResolver = finder

	// The SQLite-backed registry/activity store (see newTrackerRegistry) each hold their own
	// *sql.DB and must be closed on shutdown to checkpoint WAL and release the file — neither
	// bridgetracker.SupervisedRegistry nor domain.ActivityQuerier declares Close() itself (the
	// in-memory adapters have nothing to close), so this only fires for the ones that do
	closeOnShutdown(ctx, registry)
	closeOnShutdown(ctx, trackerCfg.Activity)

	tracker := bridgetracker.New(&trackerCfg)

	engine, err := bridgetracker.NewEngine(
		bridgetracker.EngineConfig{
			RetentionPeriod:          trackerCfg.RetentionPeriod.Duration,
			IdleTimeout:              trackerCfg.IdleTimeout.Duration,
			MaxConcurrentResolutions: trackerCfg.MaxConcurrentResolutions,
		},
		log.WithFields("module", "bridgetracker-engine"),
		registry,
		func() bridgetracker.EngineSources {
			// certificateSource also implements domain.SettlementHistorySource (see issue
			// #1817), which WaitL1SettledGERResolver needs when the certificate it is tracking
			// turns out not to be the exact one that first included a bridge
			certificateSource := sources.NewCertificateSource(
				agglayerClient, finder, rpcClients, cfg.BridgeServiceFinder.RollupManagerAddr,
				log.WithFields("module", "bridgetracker-certificatesource"))
			return bridgetracker.EngineSources{
				Bridges:                bridgeEvents,
				Certificates:           certificateSource,
				GERs:                   gerSource,
				WaitingGERUpdateSource: gerSource,
				LERs:                   lerSource,
				ClaimChecker:           sources.NewClaimChecker(claimStates),
				ClaimStateChanges:      claimStates,
				Claims:                 sources.NewClaimSource(finder),
				Settlement: sources.NewSettlementSource(
					rpcClients, trackerCfg.L1BlockFinality, trackerCfg.L1GlobalExitRootAddress),
				SettlementHistory: certificateSource,
				OriginBlocks:      rpcClientsBlockHashVerifier{clients: rpcClients},
				Finality:          finalityResolver,
				InjectedGERs:      gerSource,
			}
		}(),
	)
	if err != nil {
		log.Fatalf("failed to create bridge tracker engine: %v", err)
	}
	engine.Start(ctx)

	// GET /activity/from/{from_address} is backed by its own background engine, mirroring the
	// tracker's own registry+engine pair: it periodically refreshes every supervised
	// from_address instead of scanning inline inside the HTTP request (see ActivityCommand.
	// Execute's RegisterAndAwait call). Only started when the activity endpoint is actually
	// configured (see tracker.Activity()).
	if activity := tracker.Activity(); activity != nil {
		activityEngine, err := bridgetracker.NewActivityEngine(
			bridgetracker.ActivityEngineConfig{
				PollInterval:           trackerCfg.ActivityPollInterval.Duration,
				MaxConcurrentRefreshes: trackerCfg.ActivityMaxConcurrentRefreshes,
				IdleTimeout:            trackerCfg.ActivityIdleTimeout.Duration,
				ClaimStateChanges:      claimStates,
			},
			log.WithFields("module", "bridgetracker-activity-engine"),
			activity,
		)
		if err != nil {
			log.Fatalf("failed to create bridge tracker activity engine: %v", err)
		}
		activityEngine.Start(ctx)
	}

	if cfg.Prometheus.Enabled {
		tracker.StartMetricsSampler(ctx, trackerCfg.MetricsSampleInterval.Duration)
	}

	restServer.Register(tracker.API())
	log.Info("tracker component started")
}

func waitSignal() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	sig := <-signals
	log.Infof("Received signal %s, shutting down %s", sig, appName)
}

// validateL2RPC validates the template config of the L2 clients. Its URL is never used (each
// network's one comes from the finder), and only the basic mode is supported, like for L1
func validateL2RPC(cfg ethermanconfig.RPCClientConfig) error {
	if cfg.Mode != ethermanconfig.RPCModeBasic {
		return fmt.Errorf("only basic RPC mode is supported for L2 clients, got: %s", cfg.Mode)
	}
	cfg.URL = "placeholder"
	return cfg.Validate()
}
