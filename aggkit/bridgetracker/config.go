package bridgetracker

import (
	"fmt"
	"slices"
	"time"

	"github.com/agglayer/aggkit/aggkit/agglayer"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/api"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/finality"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/config/types"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
)

// DefaultRetentionPeriod is the default Config.RetentionPeriod (see
// DefaultEngineRetentionPeriod for the semantics; both must stay in sync with the [Tracker]
// section of the proxy's default config)
var DefaultRetentionPeriod = types.Duration{Duration: DefaultEngineRetentionPeriod}

// defaultRegisterResolveTimeoutDuration is the time.Duration backing DefaultRegisterResolveTimeout
const defaultRegisterResolveTimeoutDuration = 3 * time.Second

// DefaultRegisterResolveTimeout is the default Config.RegisterResolveTimeout (must stay in
// sync with the [Tracker] section of the proxy's default config)
var DefaultRegisterResolveTimeout = types.Duration{Duration: defaultRegisterResolveTimeoutDuration}

// DefaultL1BlockFinality is the default Config.L1BlockFinality: an L1 bridge's creating tx is
// only accepted once its receipt reaches this finality, so a reorg cannot leave the tracker
// permanently following an orphaned deposit/block
var DefaultL1BlockFinality = aggkittypes.LatestBlock

// DefaultL2BlockFinality is the default Config.L2BlockFinality: an L2 bridge's creating tx is
// only accepted once its receipt reaches this finality, so a reorg cannot leave the tracker
// permanently following an orphaned deposit/block
var DefaultL2BlockFinality = aggkittypes.LatestBlock

// DefaultFinalizedBlock is the default Config.L1FinalizedBlock / Config.L2FinalizedBlock: the
// block the proxy considers finalized when it has to decide by itself whether a bridge or a claim
// is final (see finality.RPCResolver). It is the only value the reorg guarantee is given for
var DefaultFinalizedBlock = aggkittypes.FinalizedBlock

// DefaultMaxTrackedBridges is the default Config.MaxTrackedBridges: how many distinct bridges
// the in-memory registry accepts before refusing new ones (see registry.go's memoryRegistry).
const DefaultMaxTrackedBridges = 100_000

// DefaultIdleTimeout is the default Config.IdleTimeout (see DefaultEngineIdleTimeout for the
// semantics; both must stay in sync with the [Tracker] section of the proxy's default config)
var DefaultIdleTimeout = types.Duration{Duration: DefaultEngineIdleTimeout}

// DefaultMaxConcurrentResolutions is the default Config.MaxConcurrentResolutions (see
// DefaultEngineMaxConcurrentResolutions for the semantics; both must stay in sync with the
// [Tracker] section of the proxy's default config)
const DefaultMaxConcurrentResolutions = DefaultEngineMaxConcurrentResolutions

// DefaultL2InjectionLookbackBlocks is the default Config.L2InjectionLookbackBlocks (must stay in
// sync with the [Tracker] section of the proxy's default config)
const DefaultL2InjectionLookbackBlocks = 10_000_000

// DefaultActivitySourceBridgeServicePageSize is the default
// Config.ActivitySourceBridgeService.PageSize: the page size used while paging through a
// network's own GET /bridge/v1/bridges scanning for a from_address or a txn_sender (see
// sources.ActivitySource.BridgesFrom).
const DefaultActivitySourceBridgeServicePageSize = uint32(100)

// defaultActivitySourceBridgeServiceTimeoutDuration is the time.Duration backing
// DefaultActivitySourceBridgeServiceTimeout; mirrors bridgeservice/client.DefaultTimeout, the
// hardcoded timeout every aggkit bridge service HTTP client used to fall back to before this
// field existed.
const defaultActivitySourceBridgeServiceTimeoutDuration = 30 * time.Second

// DefaultActivitySourceBridgeServiceTimeout is the default
// Config.ActivitySourceBridgeService.Timeout.
var DefaultActivitySourceBridgeServiceTimeout = types.Duration{
	Duration: defaultActivitySourceBridgeServiceTimeoutDuration,
}

// DefaultActivitySourceBridgeServiceMaxConcurrentNetworkScans is the default
// Config.ActivitySourceBridgeService.MaxConcurrentNetworkScans: how many of the networks
// sources.ActivitySource.BridgesFrom knows about it scans at once.
const DefaultActivitySourceBridgeServiceMaxConcurrentNetworkScans = 10

// DefaultActivitySourceRPCRangeFromBlock is the default Config.ActivitySourceRPC.RangeFromBlock:
// how far back the RPC-based activity fallback (see sources.activityRPCScanner,
// agglayer/aggkit#1837) scans on each network, relative to that network's own latest block.
var DefaultActivitySourceRPCRangeFromBlock = aggkittypes.BlockNumberFinality{Block: aggkittypes.Latest, Offset: -90}

// DefaultActivitySourceRPCRangeToBlock is the default Config.ActivitySourceRPC.RangeToBlock.
var DefaultActivitySourceRPCRangeToBlock = aggkittypes.LatestBlock

// DefaultActivityPollInterval is the default Config.ActivityPollInterval (see
// DefaultActivityEnginePollInterval for the semantics; both must stay in sync with the
// [Tracker] section of the proxy's default config)
var DefaultActivityPollInterval = types.Duration{Duration: DefaultActivityEnginePollInterval}

// defaultActivityRegisterResolveTimeoutDuration is the time.Duration backing
// DefaultActivityRegisterResolveTimeout
const defaultActivityRegisterResolveTimeoutDuration = 10 * time.Second

// DefaultActivityRegisterResolveTimeout is the default Config.ActivityRegisterResolveTimeout
// (must stay in sync with the [Tracker] section of the proxy's default config)
var DefaultActivityRegisterResolveTimeout = types.Duration{Duration: defaultActivityRegisterResolveTimeoutDuration}

// DefaultActivityMaxConcurrentRefreshes is the default Config.ActivityMaxConcurrentRefreshes
// (see DefaultActivityEngineMaxConcurrentRefreshes for the semantics; both must stay in sync
// with the [Tracker] section of the proxy's default config)
const DefaultActivityMaxConcurrentRefreshes = DefaultActivityEngineMaxConcurrentRefreshes

// Config holds the configuration of the bridge tracker service. Only the mapstructure-tagged
// fields come from the configuration file; the rest are wired programmatically by the binary
// (see proxy/cmd)
type Config struct {
	// RetentionPeriod is how long a terminal bridge (Finished, or failed to ever resolve)
	// stays queryable before the tracker forgets it. Clients polling or subscribed observe
	// the terminal TrackingStatus during this window; once forgotten, a new request for the
	// same tx re-registers it and tracking restarts from scratch — the retry path for a tx
	// the tracker gave up on
	RetentionPeriod types.Duration `mapstructure:"RetentionPeriod"`

	// IdleTimeout is how long a bridge — terminal or still active — stays in the registry once
	// nobody has read it (no Get/GetAndAwait) and it has no active WebSocket subscriber. Unlike
	// RetentionPeriod, this applies regardless of TrackingStatus: a bridge that never resolves
	// and that nobody is polling or subscribed to would otherwise stay supervised (and in
	// memory) forever. A value <= 0 falls back to DefaultIdleTimeout
	IdleTimeout types.Duration `mapstructure:"IdleTimeout"`

	// RegisterResolveTimeout is how long the GetTxStatus endpoint waits, the first time a tx is
	// registered, for the tracking engine's immediate resolution attempt (triggered right away
	// instead of on the next poll tick, see Registry.GetAndAwait) to produce an update before
	// answering. A value <= 0 disables the wait: the first response is always the bare
	// Registered snapshot, exactly as before this field existed. Looking up an already-registered
	// tx never waits, regardless of this setting.
	RegisterResolveTimeout types.Duration `mapstructure:"RegisterResolveTimeout"`

	// L1BlockFinality is the finality level a bridge's creating tx receipt must reach on L1
	// (network 0) before the tracker accepts it (see sources.BridgeEventSource): accepting
	// a receipt from a block that later gets reorged out would otherwise leave the tracker
	// permanently following an orphaned deposit count/block, since a resolved bridge is never
	// re-checked (see TrackingBridgeTx.IsDone)
	L1BlockFinality aggkittypes.BlockNumberFinality `jsonschema:"enum=PendingBlock,enum=LatestBlock,enum=SafeBlock,enum=FinalizedBlock,enum=EarliestBlock" mapstructure:"L1BlockFinality"` //nolint:lll

	// L2BlockFinality is the finality level a bridge's creating tx receipt must reach on any
	// L2 (non-zero network) before the tracker accepts it; see L1BlockFinality for the reasoning
	L2BlockFinality aggkittypes.BlockNumberFinality `jsonschema:"enum=PendingBlock,enum=LatestBlock,enum=SafeBlock,enum=FinalizedBlock,enum=EarliestBlock" mapstructure:"L2BlockFinality"` //nolint:lll

	// L1FinalizedBlock is the block the proxy considers finalized on L1 (network 0): a bridge or
	// claim mined in a block at or below it is final. It is only used when the bridge service does
	// not say whether an entry is final (block_finalized omitted); an explicit value always wins
	// (see finality.RPCResolver). Accepts FinalizedBlock, SafeBlock or LatestBlock/-N; empty falls
	// back to DefaultFinalizedBlock.
	//
	// It is NOT L1BlockFinality, which only decides when a receipt is accepted. Using anything
	// other than the plain `finalized` tag is not recommended: the guarantee that a final entry
	// is not reorged out is only given for it (it is given at another level, not by the proxy)
	L1FinalizedBlock aggkittypes.BlockNumberFinality `jsonschema:"enum=FinalizedBlock,enum=SafeBlock,enum=LatestBlock" mapstructure:"L1FinalizedBlock"` //nolint:lll

	// L2FinalizedBlock is L1FinalizedBlock for any L2 (non-zero network)
	L2FinalizedBlock aggkittypes.BlockNumberFinality `jsonschema:"enum=FinalizedBlock,enum=SafeBlock,enum=LatestBlock" mapstructure:"L2FinalizedBlock"` //nolint:lll

	// FinalizedBlockByNetwork overrides L1FinalizedBlock / L2FinalizedBlock for the networks it
	// lists (networkID -> block), e.g. an L2 whose RPC does not serve the `finalized` tag. A
	// network absent from this map (the default, empty map) uses L1FinalizedBlock (network 0) or
	// L2FinalizedBlock. Same recommendation as L1FinalizedBlock: do not use anything but
	// FinalizedBlock
	FinalizedBlockByNetwork map[uint32]aggkittypes.BlockNumberFinality `mapstructure:"FinalizedBlockByNetwork"`

	// BridgeAddrs is the static networkID -> canonical bridge contract address override used
	// to reject a BridgeEvent log emitted by a contract other than the origin network's real
	// bridge (see sources.BridgeEventSource). A network absent from this map (the default,
	// empty map) falls back to resolving its canonical bridge address through the bridge
	// service finder — there is no permissive fallback that matches logs on the event
	// signature alone.
	BridgeAddrs map[uint32]common.Address `mapstructure:"BridgeAddrs"`

	// L1GlobalExitRootAddress is the L1 GlobalExitRoot contract address (see sources.GERSource)
	L1GlobalExitRootAddress common.Address `mapstructure:"L1GlobalExitRootAddress"`

	// L2GlobalExitRootAddress is the static networkID -> GlobalExitRootManagerL2 contract address
	// map used as a fallback when a destination network's bridge-service instance does not
	// report the L2 block a covering GER was actually injected at (see sources.GERSource,
	// WaitingGERInjection's InjectedGERResult.L2InjectedGER): for a network present here, the
	// tracker scans that network's own L2 for the UpdateHashChainValue event instead of leaving
	// L2InjectedGER absent. A network absent from this map (the default, empty map) never gets
	// this fallback attempted — no different from before it existed
	L2GlobalExitRootAddress map[uint32]common.Address `mapstructure:"L2GlobalExitRootAddress"`

	// L2InjectionLookbackBlocks bounds how many blocks the L2GlobalExitRootAddress fallback (see
	// sources.GERSource.findL2InjectionBlockBackwards) scans backwards from the destination
	// network's head before giving up, instead of continuing all the way back to genesis: on a
	// network whose fallback never finds the event (e.g. a wrong L2GlobalExitRootAddress entry,
	// or a GER injected before the contract even existed there), an unbounded scan would walk the
	// entire chain history in bridgeservicefinder.DefaultBlockChunkSize-sized eth_getLogs calls
	// every time. A value <= 0 falls back to DefaultL2InjectionLookbackBlocks.
	L2InjectionLookbackBlocks uint64 `mapstructure:"L2InjectionLookbackBlocks"`

	// MaxTrackedBridges bounds how many distinct bridges the registry (see Registry) accepts at
	// once; a request that would exceed it fails instead of registering the bridge — reaching
	// the cap never evicts an existing entry to make room. On the default in-memory adapter,
	// RetentionPeriod and IdleTimeout are what keep the registry under it during normal
	// operation; the SQLite-backed adapter (see DBPath) does not evict anything yet, so once
	// reached there the cap is effectively permanent until the process restarts. A value <= 0
	// falls back to DefaultMaxTrackedBridges. Only meaningful to the binary wiring Registry
	// from it — ignored when Registry is set to a custom implementation.
	MaxTrackedBridges int `mapstructure:"MaxTrackedBridges"`

	// MaxConcurrentResolutions bounds how many active bridges the engine's poll tick resolves at
	// once (see EngineConfig.MaxConcurrentResolutions) — independent of MaxTrackedBridges, which
	// bounds the registry's size, not how much of it is in flight during a single tick. A value
	// <= 0 falls back to DefaultMaxConcurrentResolutions.
	MaxConcurrentResolutions int `mapstructure:"MaxConcurrentResolutions"`

	// ClaimStateTTL is how long the tracker reuses a bridge's claim state (isClaimed() on the
	// destination bridge contract) before asking again, see ClaimStateCache. The activity
	// endpoint's refresh always asks on-chain and writes its result into the same cache, so the
	// tracker never serves a value older than the latest one either engine has seen. A value <= 0
	// falls back to DefaultClaimStateTTL.
	ClaimStateTTL types.Duration `mapstructure:"ClaimStateTTL"`

	// DBPath is the SQLite file the supervised-bridges registry persists to (see
	// bridgetracker/db.NewSQLiteRegistry). Empty (the default) keeps the in-memory adapter
	// (NewMemoryRegistry): state does not survive a restart, exactly as before this field
	// existed. Setting it makes the binary construct a SQLite-backed registry instead, so
	// already-resolved bridges don't need re-resolving — and every bridge-service/agglayer call
	// behind that — after a restart. Only meaningful to the binary wiring Registry from it;
	// ignored once Registry is set.
	DBPath string `mapstructure:"DBPath"`

	// AgglayerClient configures the client used to query the agglayer for a bridge's covering
	// certificate and that certificate's current status (see sources.CertificateSource)
	AgglayerClient agglayer.ClientConfig `mapstructure:"AgglayerClient"`

	Logger aggkitcommon.Logger `mapstructure:"-"`

	// ConfigSHA1 is the sha1sum (hex) of the configuration the binary was started with,
	// exposed by the health endpoint to check that all instances behind a proxy run the
	// same configuration
	ConfigSHA1 string `mapstructure:"-"`

	// Registry is the supervised-bridges subsystem to use. Leave nil to get the in-memory
	// adapter (single instance); inject a shared-store implementation so several tracker
	// instances behind a proxy answer for any registered tx
	Registry SupervisedRegistry `mapstructure:"-"`

	// CORS mirrors the proxy's REST.CORS: it governs which origins may open a WebSocket
	// connection to this tracker's endpoints (see aggkitcommon.CORSConfig.OriginAllowed for
	// why WebSocket needs its own check instead of reusing the REST CORS headers). Wired
	// programmatically from REST.CORS by the binary, not read directly from [Tracker].
	CORS aggkitcommon.CORSConfig `mapstructure:"-"`

	// ActivityScanner and ActivityClaims wire the optional GET /activity/from/{from_address} and
	// GET /activity/txn_sender/{txn_sender} endpoints (see ActivityCache): ActivityScanner scans
	// every configured bridge service for the bridges of an address (by from_address or by
	// txn_sender, see domain.ActivityOwner), ActivityClaims resolves each one's claim state. Both
	// are wired programmatically by the binary (see sources.ActivitySource, which implements
	// both); leaving either nil leaves both endpoints unregistered entirely.
	ActivityScanner ActivityBridgeScanner `mapstructure:"-"`
	ActivityClaims  ActivityClaimChecker  `mapstructure:"-"`

	// ActivityFinality decides whether a bridge or claim the activity endpoint serves is final
	// (see ActivityEntryRefresher, finality.Resolver): an entry settles — claimed_finalized,
	// finalized, never refreshed again — only once both blocks are final. Wired
	// programmatically by the binary; nil means nothing is ever final.
	ActivityFinality finality.Resolver `mapstructure:"-"`

	// Activity, when set, is used as the activity endpoint's ActivityRegistry as-is instead of
	// building an in-memory ActivityCache from ActivityScanner/ActivityClaims — the same
	// override pattern as Registry, so a caller can plug in a persisted implementation (see
	// bridgetracker/db.NewSQLiteActivityStore, which itself still needs ActivityScanner/
	// ActivityClaims — it takes them directly as constructor arguments, not through this
	// Config). ActivityScanner/ActivityClaims/ActivityIdleTimeout are ignored once this is set.
	Activity ActivityRegistry `mapstructure:"-"`

	// ActivityIdleTimeout is how long an activity owner (an address on one of the activity
	// endpoints, see domain.ActivityOwner) stays supervised (see ActivityCache,
	// ActivityEngine.PruneIdle) with no request for it on that endpoint, before being forgotten
	// entirely (bridges, claim state, everything cached for it). Same semantics
	// as IdleTimeout, a separate knob because it governs a different cache. A value <= 0 falls
	// back to DefaultIdleTimeout.
	ActivityIdleTimeout types.Duration `mapstructure:"ActivityIdleTimeout"`

	// ActivityPollInterval is the period between the activity engine's background refresh
	// rounds over every supervised owner, of both activity endpoints (see ActivityEngine, ActivityEngineConfig.
	// PollInterval). A value <= 0 falls back to DefaultActivityPollInterval.
	ActivityPollInterval types.Duration `mapstructure:"ActivityPollInterval"`

	// MetricsSampleInterval is how often the Prometheus gauges (cache size, alive trackers/
	// activities) are refreshed (see BridgeTracker.StartMetricsSampler). Only used when the
	// proxy's [Prometheus] section is enabled. A value <= 0 falls back to
	// DefaultMetricsSampleInterval.
	MetricsSampleInterval types.Duration `mapstructure:"MetricsSampleInterval"`

	// ActivityRegisterResolveTimeout is how long the activity endpoints wait, the first time an
	// owner is registered, for the activity engine's immediate refresh attempt
	// (triggered right away instead of on the next poll tick, see ActivitySupervisedStore.
	// RegisterAndAwait) to complete before answering. A value <= 0 disables the wait: the first
	// response is always whatever is cached so far (possibly empty). Looking up an
	// already-registered owner never waits, regardless of this setting.
	ActivityRegisterResolveTimeout types.Duration `mapstructure:"ActivityRegisterResolveTimeout"`

	// DeveloperMode enables the developer-mode features of the tracker API: today, the
	// flush_cache=true query parameter of the tx status endpoint, its WebSocket counterpart and
	// the activity endpoint, a debugging aid that discards the cached state behind the request.
	// False (the default, and the value for any production deployment) makes those endpoints
	// ignore the parameter: the request is served from the cache as if it had not been sent
	DeveloperMode bool `mapstructure:"DeveloperMode"`

	// ClaimStates is the claim state shared by the tracker engine and the activity endpoint (see
	// ClaimStateCache). Optional: set, the tracker endpoints' flush_cache (developer mode) also
	// makes the next claim check of the flushed bridge go on-chain
	ClaimStates *ClaimStateCache `mapstructure:"-"`

	// ActivityMaxConcurrentRefreshes bounds how many supervised owners the activity engine's
	// poll tick refreshes at once (see ActivityEngineConfig.MaxConcurrentRefreshes). A value
	// <= 0 falls back to DefaultActivityMaxConcurrentRefreshes.
	ActivityMaxConcurrentRefreshes int `mapstructure:"ActivityMaxConcurrentRefreshes"`

	// BridgeAddressResolver wires the optional GET /bridge-address[/{network_id}] endpoint: it
	// resolves the bridge contract address for one network, or every network it currently
	// knows about. Wired programmatically by the binary (bridgeservicefinder.Finder satisfies
	// this port directly); leaving it nil leaves the endpoint unregistered entirely.
	BridgeAddressResolver BridgeAddressResolver `mapstructure:"-"`

	// ActivitySourceBridgeService configures the bridge-service-backed ActivityBridgeScanner —
	// the existing GET /bridge/v1/bridges-based source behind both activity endpoints (see
	// sources.ActivitySource.BridgesFrom's REST path).
	ActivitySourceBridgeService ActivitySourceBridgeServiceConfig `mapstructure:"ActivitySourceBridgeService"`

	// ActivitySourceRPC configures the RPC-based fallback ActivityBridgeScanner (see
	// sources.activityRPCScanner, agglayer/aggkit#1837): a safety net that scans each network's
	// own bridge contract directly via RPC, in parallel with ActivitySourceBridgeService, for
	// bridges that service has not indexed yet. It never calls debug_traceTransaction, so it
	// works against any standard JSON-RPC endpoint (the debug namespace is not required); the
	// trade-off is that on GET /activity/from/{from_address} an Asset bridge routed through an
	// intermediate contract (not sent directly to the bridge contract) is not resolved by this
	// fallback and is silently skipped — it still shows up once ActivitySourceBridgeService's own
	// indexer (which does trace) catches up with it. GET /activity/txn_sender/{txn_sender} matches
	// tx.from, which needs no trace, so it does find such a bridge.
	ActivitySourceRPC ActivitySourceRPCConfig `mapstructure:"ActivitySourceRPC"`

	// PendingNetworksLister exposes the bridge service finder's not-yet-activated networks on the
	// health endpoint. Wired programmatically by the binary; nil is valid (the field is omitted)
	PendingNetworksLister api.PendingNetworksLister `mapstructure:"-"`
}

// ActivitySourceBridgeServiceConfig is [Tracker.ActivitySourceBridgeService].
type ActivitySourceBridgeServiceConfig struct {
	// PageSize is the page size used while paging through a network's own
	// GET /bridge/v1/bridges scanning for a from_address or a txn_sender (see scanBridgeService).
	// A value <= 0 falls back to DefaultActivitySourceBridgeServicePageSize.
	PageSize uint32 `mapstructure:"PageSize"`

	// Timeout bounds every individual HTTP call this source makes to a network's aggkit bridge
	// service (GetBridges, GetClaims, GetSyncStatus, GetL1InfoTreeIndex,
	// GetInjectedL1InfoLeaf — see bridgeservice/client.Client) — not an overall activity refresh
	// itself, which can still issue several such calls per bridge (see scanBridgeService,
	// ActivityEntryRefresher.Refresh). A value <= 0 falls back to
	// DefaultActivitySourceBridgeServiceTimeout.
	Timeout types.Duration `mapstructure:"Timeout"`

	// MaxConcurrentNetworkScans bounds how many networks sources.ActivitySource.BridgesFrom
	// scans at once — each one, in turn, queries this bridge-service source and the RPC
	// fallback (see ActivitySourceRPC) concurrently, so the actual number of in-flight calls is
	// up to twice this. Networks beyond the limit simply wait their turn instead of every
	// configured network being dialed at once, regardless of how many there are. A value <= 0
	// falls back to DefaultActivitySourceBridgeServiceMaxConcurrentNetworkScans.
	MaxConcurrentNetworkScans int `mapstructure:"MaxConcurrentNetworkScans"`
}

// ActivitySourceRPCConfig is [Tracker.ActivitySourceRPC].
type ActivitySourceRPCConfig struct {
	// Enabled turns the RPC-based fallback on: both activity endpoints additionally
	// scans each network's own bridge contract directly via RPC over
	// [RangeFromBlock, RangeToBlock], in parallel with ActivitySourceBridgeService, merging in
	// whatever bridges that bridge service has not indexed yet. false keeps today's
	// bridge-service-only behavior.
	Enabled bool `mapstructure:"Enabled"`

	// RangeFromBlock is the lower bound of the RPC scan window, e.g. "LatestBlock/-90" (last 90
	// blocks) or "FinalizedBlock". A value <= 0/empty falls back to
	// DefaultActivitySourceRPCRangeFromBlock. Ignored when Enabled is false.
	RangeFromBlock aggkittypes.BlockNumberFinality `jsonschema:"enum=LatestBlock,enum=SafeBlock,enum=FinalizedBlock,enum=PendingBlock" mapstructure:"RangeFromBlock"` //nolint:lll

	// RangeToBlock is the upper bound of the RPC scan window, typically "LatestBlock". Ignored
	// when Enabled is false.
	RangeToBlock aggkittypes.BlockNumberFinality `jsonschema:"enum=LatestBlock,enum=SafeBlock,enum=FinalizedBlock,enum=PendingBlock" mapstructure:"RangeToBlock"` //nolint:lll
}

// Validate checks if the ActivitySourceRPCConfig is valid
func (c *ActivitySourceRPCConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if err := c.RangeFromBlock.Validate(); err != nil {
		return fmt.Errorf("[Tracker.ActivitySourceRPC].RangeFromBlock: %w", err)
	}
	if err := c.RangeToBlock.Validate(); err != nil {
		return fmt.Errorf("[Tracker.ActivitySourceRPC].RangeToBlock: %w", err)
	}
	return nil
}

// Validate checks if the configuration is valid
func (c *Config) Validate() error {
	if c.L1GlobalExitRootAddress == (common.Address{}) {
		return fmt.Errorf("[Tracker].L1GlobalExitRootAddress is not set (zero address): " +
			"the L1 GlobalExitRoot contract address is required for L1->L2 bridge tracking to work")
	}
	if err := c.ActivitySourceRPC.Validate(); err != nil {
		return err
	}
	if err := c.validateFinalizedBlocks(); err != nil {
		return err
	}
	return nil
}

// FinalizedBlockFor returns the block the proxy considers finalized on networkID (see
// L1FinalizedBlock): its FinalizedBlockByNetwork entry if any, else L1FinalizedBlock for L1
// (network 0) or L2FinalizedBlock for any other network, else DefaultFinalizedBlock for a value
// left empty
func (c *Config) FinalizedBlockFor(networkID uint32) aggkittypes.BlockNumberFinality {
	if f, ok := c.FinalizedBlockByNetwork[networkID]; ok && !f.IsEmpty() {
		return f
	}
	f := c.L2FinalizedBlock
	if networkID == l1NetworkID {
		f = c.L1FinalizedBlock
	}
	if f.IsEmpty() {
		return DefaultFinalizedBlock
	}
	return f
}

// l1NetworkID is the network id of L1 (mainnet), see FinalizedBlockFor
const l1NetworkID = uint32(0)

// FinalizedBlockWarnings returns one message per configured finalized-block setting that is not
// the plain FinalizedBlock tag, which is not recommended (see L1FinalizedBlock): the binary logs
// them at startup
func (c *Config) FinalizedBlockWarnings() []string {
	var warnings []string
	check := func(name string, f aggkittypes.BlockNumberFinality) {
		if f.IsEmpty() || f.Equal(DefaultFinalizedBlock) {
			return
		}
		warnings = append(warnings, fmt.Sprintf(
			"%s = %q: using anything but %q to decide if a bridge or claim is final is not recommended, "+
				"the reorg guarantee is only given for the %s tag",
			name, f.String(), DefaultFinalizedBlock.String(), DefaultFinalizedBlock.String()))
	}
	check("[Tracker].L1FinalizedBlock", c.L1FinalizedBlock)
	check("[Tracker].L2FinalizedBlock", c.L2FinalizedBlock)
	networkIDs := make([]uint32, 0, len(c.FinalizedBlockByNetwork))
	for networkID := range c.FinalizedBlockByNetwork {
		networkIDs = append(networkIDs, networkID)
	}
	slices.Sort(networkIDs)
	for _, networkID := range networkIDs {
		check(fmt.Sprintf("[Tracker.FinalizedBlockByNetwork].%d", networkID), c.FinalizedBlockByNetwork[networkID])
	}
	return warnings
}

// validateFinalizedBlocks checks L1FinalizedBlock, L2FinalizedBlock and FinalizedBlockByNetwork
func (c *Config) validateFinalizedBlocks() error {
	if err := validateFinalizedBlock(c.L1FinalizedBlock); err != nil {
		return fmt.Errorf("[Tracker].L1FinalizedBlock: %w", err)
	}
	if err := validateFinalizedBlock(c.L2FinalizedBlock); err != nil {
		return fmt.Errorf("[Tracker].L2FinalizedBlock: %w", err)
	}
	for networkID, f := range c.FinalizedBlockByNetwork {
		if f.IsEmpty() {
			return fmt.Errorf("[Tracker.FinalizedBlockByNetwork].%d: empty block", networkID)
		}
		if err := validateFinalizedBlock(f); err != nil {
			return fmt.Errorf("[Tracker.FinalizedBlockByNetwork].%d: %w", networkID, err)
		}
	}
	return nil
}

// validateFinalizedBlock checks one finalized-block setting: FinalizedBlock, SafeBlock or
// LatestBlock with an optional offset. A fixed block number and PendingBlock make no sense as the
// block below which everything is final. An empty value is valid (it means the default)
func validateFinalizedBlock(f aggkittypes.BlockNumberFinality) error {
	if f.IsEmpty() {
		return nil
	}
	if err := f.Validate(); err != nil {
		return err
	}
	if f.Block == aggkittypes.Pending {
		return fmt.Errorf("%s cannot be used: use FinalizedBlock, SafeBlock or LatestBlock/-N", f.String())
	}
	return nil
}
