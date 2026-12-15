package config

// DefaultValues is the default configuration
const DefaultValues = `
[Log]
Environment = "development" # "production" or "development"
Level = "info"
Outputs = ["stderr"]

[L1RPC]
URL = "http://localhost:8545"
Mode = "basic"
RetryMode = "backoff"
MaxRetries = 5
InitialBackoff = "2s"
MaxBackoff = "10s"
BackoffMultiplier = 2.0
HashFromJSON = true
BatchBlockHeaderRetrieval = true

# Settings of the JSON-RPC clients of every L2 network. The URL of each network is resolved by
# the bridge service finder (BridgeServiceFinder.RPCURLs), so it is not set here
[L2RPC]
Mode = "basic"
RetryMode = "backoff"
MaxRetries = 5
InitialBackoff = "2s"
MaxBackoff = "10s"
BackoffMultiplier = 2.0
HashFromJSON = true
BatchBlockHeaderRetrieval = true

[BridgeServiceFinder]
RollupManagerAddr = "0x0000000000000000000000000000000000000000"
BlockFinality = "FinalizedBlock"
PollInterval = "30s"
BlockChunkSize = 10000
HealthCheckPath = "/"
HealthCheckTimeout = "5s"
RequireAllHealthyOnStart = false
AutoRegisterNewNetworks = true
IgnoreNetworkIDs = []
AllowNetworkIDs = []

[BridgeServiceFinder.BridgeURLs]

[BridgeServiceFinder.RPCURLs]

# Extra HTTP headers sent on every request to a network's bridge service, for one that sits behind
# an authenticating reverse proxy. The values are secrets. See docs/bridgetracker.md
[BridgeServiceFinder.BridgeHeaders]

# Per-network override of HealthCheckPath
[BridgeServiceFinder.HealthCheckPaths]

[BridgeServiceFinder.BridgeAddress]

# Limits of the requests the PROXY component forwards to the bridge services. Without them a
# backend that accepts a request and never answers holds the request (and its connections) for as
# long as the client stays connected. A request over a limit is answered 504 (or, if its response
# already started, its connection is aborted).
[Proxy]
# UpstreamResponseHeaderTimeout: how long to wait, once the request is sent to a bridge service, for
# its response headers. Keep it below [REST] WriteTimeout. 0 disables it.
UpstreamResponseHeaderTimeout = "30s"
# UpstreamRequestTimeout: total budget of a proxied request, from connecting to the last byte of the
# response body (so it also bounds a backend that stalls halfway through its answer). Keep it below
# [REST] WriteTimeout, and above the slowest legitimate bridge service response. 0 disables it.
UpstreamRequestTimeout = "2m"
# UpstreamMaxConnsPerHost: maximum connections (idle, dialing and in use) to each bridge service;
# more requests wait for a free one, up to UpstreamRequestTimeout. Up to this many idle ones are kept for
# reuse. 0 means no limit.
UpstreamMaxConnsPerHost = 256

[REST]
Host = "0.0.0.0"
Port = 8080
ReadTimeout = "5m"
WriteTimeout = "5m"
MaxRequestsPerIPAndSecond = 0

[REST.CORS]
# Disabled by default: enable it if a browser-based frontend on a different
# origin needs to call this REST server directly.
Enabled = false
# Empty denies every origin once Enabled is true; use ["*"] to allow any origin.
AllowedOrigins = []
AllowedMethods = ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"]
AllowedHeaders = ["*"]
AllowCredentials = false
MaxAge = "12h"

[Prometheus]
# Exposes the tracker's metrics (bridgetracker_cache_size_bytes, bridgetracker_alive_trackers,
# bridgetracker_alive_activities) at http://Host:Port/metrics. Enabled by default, like aggkit's.
# Set Enabled = false to not open the metrics port.
Enabled = true
Host = "localhost"
Port = 9091

[Tracker]
# DBPath: SQLite file the supervised-bridges registry persists to, so an already-resolved
# bridge survives a restart instead of being re-resolved from scratch. Empty (the default)
# keeps the in-memory adapter, exactly as before this field existed.
#
# Opt in deliberately, not by pointing this at a shared/world-writable directory like /tmp: the
# filename is fixed, so any other local user able to write there could pre-create or symlink it
# before this binary starts. Point it at a path under this binary's own data directory instead.
#
# Pruning/retention (RetentionPeriod, IdleTimeout, MaxTrackedBridges below) is also currently a
# no-op on the SQLite-backed adapter — see bridgetracker/db.sqliteRegistry.PruneTerminal/
# PruneIdle — so tracked_bridge/activity_bridge grow unboundedly for as long as this is set,
# until the DB-side retention policy is implemented (agglayer/aggkit#1822).
DBPath = ""

# RetentionPeriod: how long a terminal bridge (finished, or failed to ever resolve) stays
# queryable before the tracker forgets it; a later request for the same tx re-registers it and
# tracking restarts from scratch. Only enforced by the default in-memory adapter — see DBPath.
RetentionPeriod = "10m"

# IdleTimeout: how long a bridge -- terminal or still active -- stays supervised once nobody has
# read it (REST poll) and it has no active WebSocket subscriber. Unlike RetentionPeriod, this
# applies regardless of status, so a bridge that never resolves and that nobody is watching does
# not stay in memory forever. Only enforced by the default in-memory adapter -- see DBPath.
IdleTimeout = "30m"

# ActivityIdleTimeout: how long an address's activity cache (GET /activity/from/{address} or
# GET /activity/txn_sender/{address}, each lookup aged on its own) stays supervised with no request
# for it, before being forgotten entirely -- same idea as IdleTimeout, a separate knob because it
# governs a different cache.
ActivityIdleTimeout = "30m"

# ActivityPollInterval: how often the activity engine refreshes every supervised address (of both
# activity endpoints) in the background, independent of any incoming request.
ActivityPollInterval = "30s"

# MetricsSampleInterval: how often the Prometheus gauges (bridgetracker_cache_size_bytes,
# bridgetracker_alive_trackers, bridgetracker_alive_activities) are refreshed. Only used when
# [Prometheus] is enabled.
MetricsSampleInterval = "15s"

# ActivityRegisterResolveTimeout: how long the first request for a freshly registered address
# (on either activity endpoint) waits for the activity engine's immediate refresh attempt before
# answering, so it has a shot at real data instead of an empty result; a lookup of an
# already-registered address never waits.
ActivityRegisterResolveTimeout = "10s"

# ActivityMaxConcurrentRefreshes: how many supervised addresses (an address watched on both
# activity endpoints counts twice) the activity engine's poll tick refreshes at once -- each
# refresh is a full multi-network scan, so this is kept lower than MaxConcurrentResolutions.
ActivityMaxConcurrentRefreshes = 10

# RegisterResolveTimeout: how long the first request for a freshly registered tx waits for the
# engine's immediate resolution attempt before answering, so it has a shot at real progress
# instead of the bare "registered" state; a lookup of an already-registered tx never waits.
RegisterResolveTimeout = "3s"

# ClaimStateTTL: how long the tracker reuses a bridge's claim state (isClaimed() on the
# destination bridge contract) before asking again. The activity refresh always asks on-chain and
# writes its result into the same shared state, which also makes the tracker re-evaluate a bridge
# whose claim state changed right away.
ClaimStateTTL = "10s"

# DeveloperMode: enables the developer-mode features of the tracker API. Today that is the
# flush_cache=true query parameter (tx status, its WebSocket and activity endpoints), a debugging
# aid that discards the cached state behind the request. Keep it false in production: the
# parameter is then ignored and the request is served from the cache.
DeveloperMode = false

# L1BlockFinality / L2BlockFinality: the finality a bridge's creating tx receipt must reach on
# L1/L2 before the tracker accepts it, so a later reorg cannot leave it permanently following an
# orphaned deposit (a resolved bridge is never re-checked).
L1BlockFinality = "LatestBlock"
L2BlockFinality = "LatestBlock"

# L1FinalizedBlock / L2FinalizedBlock: the block the proxy considers finalized on L1/L2, i.e. a
# bridge or claim mined in a block at or below it is final. Only used when the bridge service does
# not say whether an entry is final (block_finalized omitted: bridge service older than #1921,
# block stored without hash, syncer unavailable or mid-reorg...): the proxy then looks up the
# receipt of the entry's tx and checks it is in the reported block and that block is at or below
# this one. An explicit block_finalized from the bridge service always wins over it.
# Separate from L1BlockFinality / L2BlockFinality above, which only decide when a receipt is
# accepted. Accepts "FinalizedBlock", "SafeBlock" or "LatestBlock/-N".
#
# NOT RECOMMENDED: anything other than "FinalizedBlock". The guarantee that a final bridge or claim
# is never reorged out is only given for the "finalized" tag (it is given at another level, not by
# the proxy); the proxy logs a warning at startup for any other value.
L1FinalizedBlock = "FinalizedBlock"
L2FinalizedBlock = "FinalizedBlock"

# FinalizedBlockByNetwork (optional): overrides L1FinalizedBlock / L2FinalizedBlock for the listed
# networks (networkID = block), e.g. an L2 whose RPC does not serve the "finalized" tag. Same
# recommendation: do not use anything but "FinalizedBlock". Example, in its own table:
#   [Tracker.FinalizedBlockByNetwork]
#   3 = "SafeBlock"

# MaxTrackedBridges: caps the supervised list (in-memory or SQLite-backed, see DBPath); a
# request beyond it fails instead of registering the bridge -- reaching the cap never evicts an
# existing entry to make room. On the default in-memory adapter, RetentionPeriod and IdleTimeout
# keep the registry under it during normal operation; the SQLite-backed adapter does not yet
# evict anything (see DBPath), so the cap is effectively permanent there once reached.
MaxTrackedBridges = 100000

# L2InjectionLookbackBlocks: how many blocks the L2GlobalExitRootAddress fallback scans backwards
# from the destination network's head before giving up, instead of continuing all the way back
# to genesis.
L2InjectionLookbackBlocks = 10000000

# MaxConcurrentResolutions: how many active bridges the engine's poll tick resolves at once --
# independent of MaxTrackedBridges, which bounds the registry's size, not how much of it is in
# flight during a single tick.
MaxConcurrentResolutions = 50

[Tracker.ActivitySourceBridgeService]
# PageSize: page size used while paging through a network's own GET /bridge/v1/bridges scanning
# for a given from_address or txn_sender.
PageSize = 100

# MaxConcurrentNetworkScans: how many networks an activity refresh (GET /activity/from/{address},
# GET /activity/txn_sender/{address}) scans at once -- each one, in turn, queries this
# bridge-service source and the RPC fallback concurrently, so the actual number of in-flight calls
# is up to twice this.
MaxConcurrentNetworkScans = 10

[Tracker.ActivitySourceRPC]
# Enabled: when true, the activity endpoints additionally scan each network's own bridge
# contract directly via RPC over [RangeFromBlock, RangeToBlock], in parallel with
# ActivitySourceBridgeService, and merge in whatever bridges that bridge service has not indexed
# yet -- a safety net for a bridge just submitted while the bridge service is lagging or
# resyncing (agglayer/aggkit#1837). false disables the fallback entirely (bridge-service-only,
# today's behavior).
Enabled = true

# RangeFromBlock / RangeToBlock: the block-range window this source scans on each network,
# expressed as a block finality with an optional offset (see L1BlockFinality above).
# "LatestBlock/-90" means "90 blocks behind that network's own latest block" -- wide enough to
# cover a bridge submitted a few minutes ago, narrow enough that the eth_getLogs call stays cheap
# on every poll. Widen the offset for slower-blocktime networks, narrow it for high-throughput
# ones.
RangeFromBlock = "LatestBlock/-90"
RangeToBlock = "LatestBlock"

[Tracker.AgglayerClient]
Cached = true
[Tracker.AgglayerClient.ConfigurationCache]
TTL = "1s"
Capacity = 100
# The tracker only ever reads agglayer state -- it must never be able to submit a certificate.
SendCertificate = "forbidden"
GetCertificateHeader = "cached"
GetEpochConfiguration = "cached"
GetLatestPendingCertificateHeader = "cached"
GetNetworkInfo = "cached"
[Tracker.AgglayerClient.GRPC]
#URL = "https://agglayer-dev.polygon.technology"
UseTLS = false
MinConnectTimeout = "5s"
RequestTimeout = "300s"

[Tracker.AgglayerClient.GRPC.Retry]
InitialBackoff = "1s"
MaxBackoff = "10s"
BackoffMultiplier = 2.0
MaxAttempts = 20
`
