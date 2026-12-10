package bridgeservicefinder

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/config/types"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
)

const (
	// DefaultBridgeServicePort is the bridge REST service port substituted into a trusted-sequencer
	// URL when it is used as source #3. It matches the repo's default bridge REST Port (config/default.go).
	DefaultBridgeServicePort = 5577

	// MetadataBridgeServiceURLKey is the aggchainMetadata mapping key holding the bridge service URL
	// (source #2). Live AggchainMetadataSet events are matched on keccak256 of this string.
	MetadataBridgeServiceURLKey = "BRIDGE_SERVICE_URL"

	// DefaultBlockFinality is the default finality tag bounding the event-scan upper block.
	DefaultBlockFinality = "FinalizedBlock"
	// DefaultBlockChunkSize is the default number of blocks scanned per FilterLogs request.
	DefaultBlockChunkSize = uint64(10_000)
	// DefaultHealthCheckPath is the default HTTP path probed to assert a bridge service is alive.
	// The bridge service only registers its health check handler at the root path.
	DefaultHealthCheckPath = "/"
	// DefaultRequireAllHealthyOnStart controls whether Start fails if any resolved service is
	// unreachable during initial cache construction. Default is false: record the unhealthy state
	// but keep the entry so live updates can heal it.
	DefaultRequireAllHealthyOnStart = false

	// DefaultAutoRegisterNewNetworks is the TOML default of Config.AutoRegisterNewNetworks: true,
	// i.e. networks attached after Start are served live (the behavior before this flag existed).
	// NOTE: this is the *TOML* default (see proxy/config/default.go and config/default.go); the Go
	// zero value of the field is false, so code constructing Config literally must set it.
	DefaultAutoRegisterNewNetworks = true
)

var (
	// DefaultPollInterval is the default period between event-scan iterations.
	DefaultPollInterval = types.Duration{Duration: 30 * time.Second} //nolint:mnd
	// DefaultHealthCheckTimeout is the default per-probe timeout for the health check HTTP request.
	DefaultHealthCheckTimeout = types.Duration{Duration: 5 * time.Second} //nolint:mnd
)

// Config holds the configuration for the bridge service finder.
//
// Defaults for each field are defined as the Default* constants in this file; wiring them into the
// global config defaults (config/default.go) is done in a later step.
type Config struct {
	// RollupManagerAddr is the address of the RollupManager / AgglayerManager contract on L1 from which
	// the set of attached networks (rollups 1..RollupCount) is enumerated.
	RollupManagerAddr common.Address `mapstructure:"RollupManagerAddr"`

	// BridgeURLs is the highest-priority (SourceConfig) static override map from networkID to bridge
	// service URL. Any networkID present here is served verbatim and is never overwritten by on-chain
	// events. This is also the only way to provide a bridge URL for network 0 (L1), which is not
	// enumerated on-chain.
	BridgeURLs map[uint32]string `mapstructure:"BridgeURLs"`

	// RPCURLs is the static override map from networkID to the network's JSON-RPC endpoint, with the
	// same semantics as BridgeURLs: any networkID present here is served verbatim and is never
	// overwritten by on-chain events (a live SetTrustedSequencerURL no longer refreshes it). Networks
	// absent from this map get their JSON-RPC endpoint from the rollup's trustedSequencerURL.
	RPCURLs map[uint32]string `mapstructure:"RPCURLs"`

	// BridgeAddress is the static override map from networkID to bridge contract address, consulted
	// by Finder.BridgeAddress in priority order: BridgeAddress[networkID], then BridgeAddress[0]
	// (which doubles as the default for every network without its own entry — typically the shared
	// L1 bridge address), then finally the rollup manager's own on-chain BridgeAddress() if neither
	// is set. Only networks whose bridge contract differs from that default need their own entry.
	BridgeAddress map[uint32]common.Address `mapstructure:"BridgeAddress"`

	// BlockFinality is the finality level used to bound the upper block of each event scan, so the
	// finder does not react to logs that may still be reorged away. See aggkittypes.BlockNumberFinality.
	BlockFinality aggkittypes.BlockNumberFinality `jsonschema:"enum=PendingBlock,enum=LatestBlock,enum=SafeBlock,enum=FinalizedBlock,enum=EarliestBlock" mapstructure:"BlockFinality"` //nolint:lll

	// PollInterval is the period between event-scan iterations of the listener loop.
	PollInterval types.Duration `mapstructure:"PollInterval"`

	// BlockChunkSize is the maximum number of blocks queried per FilterLogs request while scanning.
	BlockChunkSize uint64 `mapstructure:"BlockChunkSize"`

	// BridgeHeaders maps a networkID to the extra HTTP headers sent on EVERY request made to that
	// network's bridge service (the health probe, the bridge service client of the tracker and the
	// requests the proxy forwards), for a bridge service that sits behind an authenticating reverse
	// proxy, e.g. 1 = { "X-API-Key" = "..." }. They are never sent to another network's bridge
	// service. A network without an entry gets no extra header.
	//
	// The values are secrets: they are masked wherever the config is printed or serialized (see
	// aggkitcommon.HTTPHeaders), so they do not take part in the config fingerprint either. Header
	// names are case-insensitive and sent in their canonical form (http.CanonicalHeaderKey).
	//
	// A network listed here MUST have its bridge service URL pinned in BridgeURLs: the headers are
	// only ever sent to that URL, never to a URL resolved on-chain, which whoever controls the
	// rollup's contracts could point anywhere. See Validate for the rest of the rules.
	BridgeHeaders map[uint32]aggkitcommon.HTTPHeaders `mapstructure:"BridgeHeaders"`

	// HealthCheckPath is the HTTP path appended to a resolved bridge service URL to probe liveness.
	HealthCheckPath string `mapstructure:"HealthCheckPath"`

	// HealthCheckPaths overrides HealthCheckPath for single networks (networkID -> path, which must
	// start with "/"), for a bridge service whose HealthCheckPath does not answer 2xx, e.g. one
	// served by a reverse proxy that does not route "/". A network without an entry is probed on
	// HealthCheckPath. The probe carries the network's BridgeHeaders, and the network is only
	// recorded healthy if it answers 2xx. As for any network, an unhealthy one is still resolved by
	// GetURL unless RequireAllHealthyOnStart makes Start fail (see the health gating rule in doc.go).
	HealthCheckPaths map[uint32]string `mapstructure:"HealthCheckPaths"`

	// HealthCheckTimeout is the timeout applied to each health-check HTTP request.
	HealthCheckTimeout types.Duration `mapstructure:"HealthCheckTimeout"`

	// RequireAllHealthyOnStart, when true, makes Start return an error if any resolved bridge service
	// is unreachable during initial cache construction. When false, unreachable services are cached
	// with healthy=false and may be healed by a later on-chain update per the health-gating rule.
	RequireAllHealthyOnStart bool `mapstructure:"RequireAllHealthyOnStart"`

	// AutoRegisterNewNetworks controls whether networks that appear after Start are served.
	// When true (the TOML default) a rollup attached to the rollup manager after Start, or a
	// Start-enumerated network that announces its first bridge service URL after Start, is
	// resolved and served immediately. When false the served set is frozen at Start: such networks
	// are recorded as pending (see Finder.PendingNetworks), logged once at Warn and never served
	// until the process is restarted or the network is added to BridgeURLs/RPCURLs. URL refreshes
	// of already-served networks are unaffected in both modes.
	//
	// Beware the bool zero value: applyConfigDefaults cannot tell "false" from "unset", so the
	// default lives in the TOML defaults only. A Config built in Go must set this explicitly.
	AutoRegisterNewNetworks bool `mapstructure:"AutoRegisterNewNetworks"`

	// IgnoreNetworkIDs lists networkIDs (rollupIDs) that are entirely excluded from resolution:
	// buildInitialCache skips them during enumeration (no RollupIDToRollupData call, no contract
	// reads, no health probe) and never installs a cache entry for them even if a Config.BridgeURLs /
	// Config.RPCURLs override is set, and the live listener skips them when a rollup-manager
	// lifecycle event announces them. GetURL returns ErrNetworkDisabled for a networkID listed here,
	// never any cached or config-overridden information. This is meant for known "dead" networks
	// (e.g. decommissioned or unreachable test rollups) whose on-chain reads and health-check
	// timeouts would otherwise slow down startup and event processing for no benefit.
	IgnoreNetworkIDs []uint32 `mapstructure:"IgnoreNetworkIDs"`

	// AllowNetworkIDs is the whitelist counterpart of IgnoreNetworkIDs: when non-empty, ONLY the
	// listed networkIDs (rollupIDs) are resolved and every other network is excluded exactly as if
	// it were in IgnoreNetworkIDs (same enumeration/live-discovery skipping, same ErrNetworkDisabled
	// from GetURL). It still combines with AutoRegisterNewNetworks, which lets an operator list a
	// networkID before that network is attached to the rollup manager. Network 0 (L1) is a regular
	// entry: list 0 to keep serving the L1 bridge service from BridgeURLs. An empty list disables the
	// allowlist (every network is permitted). It is mutually exclusive with IgnoreNetworkIDs: New
	// returns ErrConflictingNetworkFilters if both are set.
	AllowNetworkIDs []uint32 `mapstructure:"AllowNetworkIDs"`
}

// ErrInvalidConfig is returned by Config.Validate (and so by New) for an invalid configuration.
var ErrInvalidConfig = errors.New("bridgeservicefinder: invalid config")

// Validate checks the settings that cannot be told right from wrong by their type alone:
//
//   - BridgeHeaders: every header must be valid (see aggkitcommon.HTTPHeaders.Validate: a valid
//     header name, used once, with a non-empty value free of control characters), and its network
//     must have a bridge service URL in BridgeURLs.
//   - HealthCheckPaths: every path must start with "/".
//
// Errors never include a header value.
func (c Config) Validate() error {
	for _, networkID := range sortedNetworkIDs(c.BridgeHeaders) {
		headers := c.BridgeHeaders[networkID]
		if len(headers) == 0 {
			continue
		}
		if err := headers.Validate(); err != nil {
			return fmt.Errorf("%w: BridgeHeaders of network %d: %w", ErrInvalidConfig, networkID, err)
		}
		if c.BridgeURLs[networkID] == "" {
			return fmt.Errorf("%w: BridgeHeaders of network %d: the network has no BridgeURLs entry "+
				"(headers are only sent to a bridge service URL set in the config)", ErrInvalidConfig, networkID)
		}
	}
	for _, networkID := range sortedNetworkIDs(c.HealthCheckPaths) {
		if path := c.HealthCheckPaths[networkID]; !strings.HasPrefix(path, "/") {
			return fmt.Errorf("%w: HealthCheckPaths of network %d: %q does not start with \"/\"",
				ErrInvalidConfig, networkID, path)
		}
	}
	return nil
}

// healthCheckPathFor returns the path probed for networkID: its HealthCheckPaths entry, or
// HealthCheckPath.
func (c Config) healthCheckPathFor(networkID uint32) string {
	if path, ok := c.HealthCheckPaths[networkID]; ok && path != "" {
		return path
	}
	return c.HealthCheckPath
}

// bridgeHeadersFor returns the headers to send to the bridge service of networkID reachable at
// bridgeURL: the network's BridgeHeaders, but only when bridgeURL is the URL BridgeURLs sets for
// it. Any other URL (one resolved on-chain) gets none, so the secrets only ever go to the URL the
// operator chose. The returned map is shared: callers must not modify it.
func (c Config) bridgeHeadersFor(networkID uint32, bridgeURL string) aggkitcommon.HTTPHeaders {
	headers := c.BridgeHeaders[networkID]
	if len(headers) == 0 || bridgeURL == "" || c.BridgeURLs[networkID] != bridgeURL {
		return nil
	}
	return headers
}

// sortedNetworkIDs returns the keys of m in ascending order, so validation reports the same error
// for the same config.
func sortedNetworkIDs[V any](m map[uint32]V) []uint32 {
	ids := make([]uint32, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}
