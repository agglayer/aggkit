package bridgeservicefinder

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayermanager"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/log"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
)

// moduleName is the log field value identifying this package's log lines.
const moduleName = "bridgeservicefinder"

var (
	// ErrNilRollupManagerQuerier is returned by New when no rollup-manager querier is available and
	// none could be constructed from the config (missing RollupManagerAddr / eth client).
	ErrNilRollupManagerQuerier = errors.New("rollup manager querier is required")
	// ErrServicesUnhealthyOnStart is returned by Start when Config.RequireAllHealthyOnStart is true
	// and at least one resolved bridge service was unreachable during initial cache construction.
	ErrServicesUnhealthyOnStart = errors.New("one or more resolved bridge services were unreachable at start")
)

// Options carries the injectable dependencies for New. Any nil field is replaced by a default
// implementation built from cfg (and, where needed, the shared eth client). Injecting these is how
// tests substitute mocks for the rollup-manager querier, per-rollup reader factory, health checker
// and log filterer without touching real RPC.
type Options struct {
	// EthClient is the shared L1 eth client used to build the default rollup-manager querier, the
	// default per-rollup reader factory and the default log filterer. It may be nil only if all of
	// RollupManager, ReaderFactory and LogFilterer are supplied explicitly.
	EthClient aggkittypes.BaseEthereumClienter
	// RollupManager enumerates the attached rollups. Defaults to the agglayermanager binding bound
	// to Config.RollupManagerAddr using EthClient.
	RollupManager RollupManagerQuerier
	// ReaderFactory builds a per-rollup contract reader. Defaults to newContractReader.
	ReaderFactory RollupContractReaderFactory
	// HealthChecker probes resolved URLs. Defaults to the HTTP /health checker built from cfg.
	HealthChecker HealthChecker
	// HTTPClient is passed to the default HealthChecker. Defaults to a client with the configured
	// health-check timeout. Ignored when HealthChecker is supplied.
	HTTPClient *http.Client
	// LogFilterer is the eth-client surface the event listener uses. Stored now for the later live-
	// update step; not exercised by Start's initial cache build. Defaults to EthClient.
	LogFilterer LogFilterer
	// Logger is the logger used by the finder. Defaults to log.WithFields("module", moduleName).
	Logger aggkitcommon.Logger
}

// finder is the concrete Finder. It holds the resolved dependencies, the config, and the
// networkID -> URL cache. See doc.go for the full design.
type finder struct {
	cfg           Config
	logger        aggkitcommon.Logger
	rollupManager RollupManagerQuerier
	readerFactory RollupContractReaderFactory
	healthChecker HealthChecker
	logFilterer   LogFilterer
	ethClient     aggkittypes.BaseEthereumClienter
	resolver      *resolver
	cache         *cache

	// addrToNetworkID maps each watched rollup contract address to its networkID. It is populated at
	// Start from the enumeration and is the routing table the event listener uses to apply
	// an incoming log to the correct cache entry.
	addrToNetworkID map[common.Address]uint32

	// filter is built from Config.IgnoreNetworkIDs / Config.AllowNetworkIDs. Networks it excludes are
	// skipped entirely during enumeration (see buildInitialCache) and live discovery (see listener's
	// discoverRollup).
	filter networkFilter

	// bridgeAddrMu guards defaultBridgeAddr
	bridgeAddrMu sync.Mutex
	// defaultBridgeAddr caches the rollup manager's own BridgeAddress() once resolved (see
	// BridgeAddress): nil until the first call needs it. It is an immutable constructor parameter of
	// the rollup manager, so once resolved it is cached forever — never re-read or invalidated.
	defaultBridgeAddr *common.Address
}

// networkFilter decides which networkIDs are excluded from resolution, built from
// Config.IgnoreNetworkIDs (blacklist) or Config.AllowNetworkIDs (whitelist). newNetworkFilter
// guarantees at most one of the two is set.
type networkFilter struct {
	ignore map[uint32]struct{}
	// allow is nil when no allowlist is configured (every network not in ignore is permitted).
	allow map[uint32]struct{}
}

// newNetworkFilter builds the filter from cfg, returning ErrConflictingNetworkFilters if both
// Config.IgnoreNetworkIDs and Config.AllowNetworkIDs are non-empty.
func newNetworkFilter(cfg Config) (networkFilter, error) {
	if len(cfg.IgnoreNetworkIDs) > 0 && len(cfg.AllowNetworkIDs) > 0 {
		return networkFilter{}, ErrConflictingNetworkFilters
	}

	f := networkFilter{ignore: buildNetworkSet(cfg.IgnoreNetworkIDs)}
	if len(cfg.AllowNetworkIDs) > 0 {
		f.allow = buildNetworkSet(cfg.AllowNetworkIDs)
	}

	return f, nil
}

// excluded reports whether networkID must be left out of resolution entirely.
func (n networkFilter) excluded(networkID uint32) bool {
	if n.allow != nil {
		_, allowed := n.allow[networkID]
		return !allowed
	}

	_, ignored := n.ignore[networkID]

	return ignored
}

// active reports whether any network can be excluded at all.
func (n networkFilter) active() bool {
	return len(n.ignore) > 0 || n.allow != nil
}

// buildNetworkSet turns a list of networkIDs into a set for O(1) membership checks.
func buildNetworkSet(ids []uint32) map[uint32]struct{} {
	set := make(map[uint32]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}

	return set
}

// New constructs a bridge service finder from cfg and the injectable dependencies in opts. Any
// dependency left nil in opts is built with a default implementation derived from cfg (which
// requires opts.EthClient to be set). It validates that a rollup-manager querier is available and
// applies Config defaults for unset fields.
func New(cfg Config, opts Options) (Finder, error) {
	cfg = applyConfigDefaults(cfg)

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	filter, err := newNetworkFilter(cfg)
	if err != nil {
		return nil, err
	}

	logger := opts.Logger
	if logger == nil {
		logger = log.WithFields("module", moduleName)
	}

	rollupManager := opts.RollupManager
	if rollupManager == nil {
		if opts.EthClient == nil {
			return nil, ErrNilRollupManagerQuerier
		}

		mgr, err := agglayermanager.NewAgglayermanagerCaller(cfg.RollupManagerAddr, opts.EthClient)
		if err != nil {
			return nil, fmt.Errorf("failed to bind rollup manager at %s: %w", cfg.RollupManagerAddr, err)
		}

		rollupManager = mgr
	}

	readerFactory := opts.ReaderFactory
	if readerFactory == nil {
		readerFactory = newContractReader
	}

	healthChecker := opts.HealthChecker
	if healthChecker == nil {
		healthChecker = newHTTPHealthChecker(opts.HTTPClient, cfg, logger)
	}

	for _, networkID := range sortedNetworkIDs(cfg.BridgeHeaders) {
		headers := cfg.BridgeHeaders[networkID]
		if len(headers) == 0 {
			continue
		}
		// names only: the values are secrets
		logger.Infof("network %d: sending HTTP headers %v to its bridge service", networkID, headers.Names())
		if !strings.HasPrefix(strings.ToLower(cfg.BridgeURLs[networkID]), "https://") {
			logger.Warnf("network %d: BridgeHeaders are sent to a bridge service URL that is not HTTPS, "+
				"so their values travel in clear text", networkID)
		}
	}

	logFilterer := opts.LogFilterer
	if logFilterer == nil {
		logFilterer = opts.EthClient
	}

	return &finder{
		cfg:             cfg,
		logger:          logger,
		rollupManager:   rollupManager,
		readerFactory:   readerFactory,
		healthChecker:   healthChecker,
		logFilterer:     logFilterer,
		ethClient:       opts.EthClient,
		resolver:        newResolver(cfg.BridgeURLs, cfg.RPCURLs, DefaultBridgeServicePort),
		cache:           newCache(),
		addrToNetworkID: make(map[common.Address]uint32),
		filter:          filter,
	}, nil
}

// applyConfigDefaults returns cfg with every unset field replaced by its Default* value.
func applyConfigDefaults(cfg Config) Config {
	if cfg.BlockFinality.IsEmpty() {
		if bf, err := aggkittypes.NewBlockNumberFinality(DefaultBlockFinality); err == nil {
			cfg.BlockFinality = *bf
		}
	}

	if cfg.PollInterval.Duration == 0 {
		cfg.PollInterval = DefaultPollInterval
	}

	if cfg.BlockChunkSize == 0 {
		cfg.BlockChunkSize = DefaultBlockChunkSize
	}

	if cfg.HealthCheckPath == "" {
		cfg.HealthCheckPath = DefaultHealthCheckPath
	}

	if cfg.HealthCheckTimeout.Duration == 0 {
		cfg.HealthCheckTimeout = DefaultHealthCheckTimeout
	}

	return cfg
}

// Start builds the initial networkID -> URL cache for all attached networks, probes each resolved
// service via /health, and (in a later step) launches the finality-based event-polling loop. It
// blocks until the initial cache is built or ctx is cancelled.
//
// Behaviour on failure to resolve or reach a service:
//
//   - A network for which no source yields a URL (ErrNoSourceAvailable) is skipped: no cache entry
//     is created and GetURL will later return ErrURLNotFound for it. Enumeration continues.
//   - A resolved URL that fails its /health probe is still cached with healthy=false so a later
//     on-chain update can heal it. Whether Start returns ErrServicesUnhealthyOnStart in that case is
//     governed by Config.RequireAllHealthyOnStart (default false: record and continue).
//   - A genuine (non-fall-through) resolution error for a network is logged and that network is
//     skipped; it does not abort the whole enumeration.
func (f *finder) Start(ctx context.Context) error {
	if err := f.buildInitialCache(ctx); err != nil {
		return err
	}
	listNetworksStr := ""
	for networkID := range f.cache.entries {
		listNetworksStr += fmt.Sprintf("%d, ", networkID)
	}
	f.logger.Info("Resolved network entries: " + listNetworksStr)
	unhealthy := f.probeAll(ctx)
	if unhealthy > 0 && f.cfg.RequireAllHealthyOnStart {
		return fmt.Errorf("%w: %d unreachable", ErrServicesUnhealthyOnStart, unhealthy)
	}

	// Launch the finality-based event-polling loop. The listener is built here (not in New) because
	// it needs the addrToNetworkID routing table, which is only populated by buildInitialCache above.
	// It also watches the rollup manager for newly created rollups so networks attached after Start
	// are discovered live (no restart required), hence it is given the reader factory and eth client.
	// It runs in the background until ctx is done and shuts down cleanly on ctx.Done().
	lst, err := newListener(
		ctx, f.logger, f.logFilterer, f.healthChecker, f.resolver, f.cache, f.addrToNetworkID,
		f.cfg.RollupManagerAddr, f.readerFactory, f.ethClient, f.cfg)
	if err != nil {
		return fmt.Errorf("failed to build event listener: %w", err)
	}

	go lst.run(ctx)

	return nil
}

// buildInitialCache enumerates rollups 1..RollupCount(), resolves each network's URLs and installs
// a cache entry (source-tagged, healthy defaults to false and is set by probeAll). Config-only
// networks (e.g. network 0 / L1) present in Config.BridgeURLs are also installed, together with
// their Config.RPCURLs override if any. Networks with no source are skipped. Networks listed in
// Config.IgnoreNetworkIDs are excluded entirely: no on-chain read is attempted for them and no
// cache entry is installed even if a config override is present, so GetURL later reports
// ErrNetworkDisabled for them instead of any information (see GetURL).
func (f *finder) buildInitialCache(ctx context.Context) error {
	// Seed config-only entries first (including network 0 / L1) so they are served even if they are
	// not among the enumerated rollups. Enumeration re-installs an enumerated network's entry with
	// the same config bridge URL enriched with its JSON-RPC endpoint, so ordering is harmless.
	for networkID, url := range f.cfg.BridgeURLs {
		if url == "" {
			continue
		}

		if f.filter.excluded(networkID) {
			continue
		}

		f.cache.set(networkID, cacheEntry{
			url: url, jsonRPCURL: f.cfg.RPCURLs[networkID], source: SourceConfig})
	}

	count, err := f.rollupManager.RollupCount(&bind.CallOpts{Context: ctx})
	if err != nil {
		return fmt.Errorf("failed to read rollup count: %w", err)
	}

	f.logger.Infof("enumerating %d rollups from rollup manager %s", count, f.cfg.RollupManagerAddr)

	for rollupID := uint32(1); rollupID <= count; rollupID++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		if f.filter.excluded(rollupID) {
			f.logger.Infof(
				"network %d is excluded by IgnoreNetworkIDs/AllowNetworkIDs, skipping on-chain resolution", rollupID)
			continue
		}

		if err := f.resolveNetwork(ctx, rollupID); err != nil {
			return fmt.Errorf("failed to build initial cache for network %d: %w", rollupID, err)
		}
	}

	return nil
}

// resolveNetwork resolves a single rollupID (== networkID), building its contract reader, running
// the priority resolver and installing the resulting cache entry (bridge URL + JSON-RPC endpoint).
// Networks whose bridge URL is config-overridden but whose JSON-RPC is not are still inspected
// on-chain so their JSON-RPC endpoint (the raw trustedSequencerURL) can be served alongside the
// config bridge URL, and their contract address is registered so later SetTrustedSequencerURL
// events keep that endpoint fresh. A network with BOTH overrides is fully terminal and skips
// on-chain inspection entirely.
//
// Error handling distinguishes two cases so a genuinely broken environment fails loudly instead of
// degrading silently:
//
//   - A hard failure (an RPC/transport error reading the rollup's data, a reader-construction error,
//     or a genuine resolution error) is returned so Start aborts. These indicate we could not even
//     inspect the network, which is not the same as the network simply not exposing a bridge service.
//     Exception: a network covered by a config override never aborts Start on such a failure - its
//     bridge URL is served from config and only the JSON-RPC endpoint is lost (logged as a warning),
//     preserving the pre-existing guarantee that config overrides work without on-chain access.
//   - A benign "no source available" outcome (ErrNoSourceAvailable) is logged and skipped, returning
//     nil: the network is left without a cache entry but its address stays in the routing table so a
//     later on-chain URL event can still populate it.
func (f *finder) resolveNetwork(ctx context.Context, rollupID uint32) error {
	configBridgeURL := f.cfg.BridgeURLs[rollupID]
	configRPCURL := f.cfg.RPCURLs[rollupID]

	// Fully config-covered networks need no on-chain inspection at all: both URLs are terminal.
	if configBridgeURL != "" && configRPCURL != "" {
		f.cache.set(rollupID, cacheEntry{url: configBridgeURL, jsonRPCURL: configRPCURL, source: SourceConfig})
		f.logger.Debugf("network %d fully resolved from config: bridge %s, json-rpc %s",
			rollupID, configBridgeURL, configRPCURL)

		return nil
	}

	installConfigFallback := func(reason string, err error) {
		f.logger.Warnf("network %d: %s (%v); serving config bridge url without an on-chain json-rpc endpoint",
			rollupID, reason, err)
		f.cache.set(rollupID, cacheEntry{url: configBridgeURL, jsonRPCURL: configRPCURL, source: SourceConfig})
	}

	data, err := f.rollupManager.RollupIDToRollupData(&bind.CallOpts{Context: ctx}, rollupID)
	if err != nil {
		if configBridgeURL != "" {
			installConfigFallback("failed to read rollup data", err)
			return nil
		}

		return fmt.Errorf("failed to read rollup data for network %d: %w", rollupID, err)
	}

	addr := data.RollupContract
	f.addrToNetworkID[addr] = rollupID

	reader, err := f.readerFactory(addr, f.ethClient)
	if err != nil {
		if configBridgeURL != "" {
			installConfigFallback("failed to build contract reader", err)
			return nil
		}

		return fmt.Errorf("failed to build contract reader for network %d (%s): %w", rollupID, addr, err)
	}

	urls, source, err := f.resolver.resolve(ctx, rollupID, reader)
	if err != nil {
		if errors.Is(err, ErrNoSourceAvailable) {
			f.logger.Warnf("no bridge service url source available for network %d (%s), skipping", rollupID, addr)
			return nil
		}

		return fmt.Errorf("failed to resolve bridge service url for network %d (%s): %w", rollupID, addr, err)
	}

	f.cache.set(rollupID, cacheEntry{url: urls.BridgeURL, jsonRPCURL: urls.JSONRPCURL, source: source})
	f.logger.Infof("network %d resolved bridge service url %s, json-rpc url %s (source=%d)",
		rollupID, urls.BridgeURL, urls.JSONRPCURL, source)

	return nil
}

// probeAll runs a /health probe against every cached entry, updating each entry's healthy flag, and
// returns the number of entries that were unreachable. A networkID in Config.IgnoreNetworkIDs never
// has a cache entry (buildInitialCache excludes it entirely, including from config-seeding), so this
// ignore check is a defensive no-op kept in case that invariant ever changes.
func (f *finder) probeAll(ctx context.Context) int {
	unhealthy := 0

	f.cache.mu.Lock()
	for networkID, entry := range f.cache.entries {
		if f.filter.excluded(networkID) {
			continue
		}

		healthy := f.healthChecker.IsHealthy(ctx, networkID, entry.url)
		entry.healthy = healthy
		f.cache.entries[networkID] = entry

		if !healthy {
			unhealthy++
			f.logger.Warnf("bridge service for network %d at %s is unreachable at start", networkID, entry.url)
		}
	}
	f.cache.mu.Unlock()

	return unhealthy
}

// GetURL returns the currently cached URLs (bridge service + JSON-RPC endpoint) for networkID, or
// ErrNetworkDisabled if networkID is excluded by Config.IgnoreNetworkIDs / Config.AllowNetworkIDs, or ErrURLNotFound if
// nothing is cached. A disabled network is rejected before the cache is even consulted, so no
// information is ever returned for it — not even a config override (see buildInitialCache). The
// JSONRPCURL field may be empty when that source is unavailable (see NetworkURLs). It reads under
// the cache read lock so it is safe to call concurrently.
func (f *finder) GetURL(networkID uint32) (NetworkURLs, error) {
	if f.filter.excluded(networkID) {
		return NetworkURLs{}, fmt.Errorf("%w: network %d", ErrNetworkDisabled, networkID)
	}

	entry, ok := f.cache.get(networkID)
	if !ok {
		return NetworkURLs{}, fmt.Errorf("%w: network %d", ErrURLNotFound, networkID)
	}

	return NetworkURLs{
		BridgeURL:     entry.url,
		JSONRPCURL:    entry.jsonRPCURL,
		BridgeHeaders: f.cfg.bridgeHeadersFor(networkID, entry.url),
	}, nil
}

// PendingNetworks returns the networks discovered after Start that were not activated because
// Config.AutoRegisterNewNetworks is false, sorted by ascending network id. The slice is a copy and
// is nil when nothing is pending. It reads under the cache read lock, so it is safe to call
// concurrently with the listener goroutine.
func (f *finder) PendingNetworks() []PendingNetwork {
	return f.cache.pendingList()
}

// NetworkIDs returns the networkIDs of every network currently resolved (i.e. every network
// GetURL would presently succeed for). A networkID listed in Config.IgnoreNetworkIDs is filtered
// out even if it somehow still had a cache entry, since GetURL would reject it anyway.
func (f *finder) NetworkIDs() []uint32 {
	ids := f.cache.networkIDs()
	if !f.filter.active() {
		return ids
	}

	filtered := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if f.filter.excluded(id) {
			continue
		}

		filtered = append(filtered, id)
	}

	return filtered
}

// BridgeAddress returns the bridge contract address for networkID, in priority order:
//  1. Config.BridgeAddress[networkID], if set.
//  2. Config.BridgeAddress[0], if set — network 0's override doubles as the default for every
//     other network that has none of its own, since it is typically the shared L1 bridge address.
//  3. The rollup manager's own on-chain BridgeAddress(), resolved once and cached forever (see
//     defaultBridgeAddress) — only reached when neither override above is configured.
func (f *finder) BridgeAddress(ctx context.Context, networkID uint32) (common.Address, error) {
	if addr, ok := f.cfg.BridgeAddress[networkID]; ok {
		return addr, nil
	}
	if addr, ok := f.cfg.BridgeAddress[0]; ok {
		return addr, nil
	}
	return f.defaultBridgeAddress(ctx)
}

// defaultBridgeAddress returns the rollup manager's own BridgeAddress(), resolving it on chain the
// first time it is needed and caching it forever after: it is an immutable constructor parameter
// of the rollup manager, so it can never change once deployed. A transient failure (e.g. a
// transport error) is not cached, so the next call retries the on-chain read.
func (f *finder) defaultBridgeAddress(ctx context.Context) (common.Address, error) {
	f.bridgeAddrMu.Lock()
	defer f.bridgeAddrMu.Unlock()

	if f.defaultBridgeAddr != nil {
		return *f.defaultBridgeAddr, nil
	}

	addr, err := f.rollupManager.BridgeAddress(&bind.CallOpts{Context: ctx})
	if err != nil {
		return common.Address{}, fmt.Errorf("reading rollup manager's bridge address: %w", err)
	}

	f.defaultBridgeAddr = &addr
	return addr, nil
}
