// Package sources implements the driven fact ports of the bridge tracker engine
// (bridgetracker.BridgeEventSource, GERSource, LERSource, ClaimSource, CertificateSource) over
// the real backends: the per-network JSON-RPC endpoints and the aggkit bridge service REST API,
// both resolved per network through the bridgeservicefinder.
//
// Current coverage: L1 -> L2 bridges, plus L2-originated ones (see certificate.go for how
// CertificateSource matches a bridge to its covering certificate). NotImplementedCertificateSource
// is kept as the simpler stub for callers that have not wired an agglayer client yet.
package sources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgeservice/client"
	"github.com/agglayer/aggkit/aggkit/bridgeservicefinder"
	"github.com/agglayer/aggkit/aggkit/bridgetracker"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/etherman"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
)

// NetworkURLResolver is the slice of the bridgeservicefinder.Finder the sources need: the
// per-network bridge service / JSON-RPC endpoints
type NetworkURLResolver interface {
	GetURL(networkID uint32) (bridgeservicefinder.NetworkURLs, error)
}

// EthClientResolver resolves the JSON-RPC client of a network
type EthClientResolver interface {
	RPCClientFor(ctx context.Context, networkID uint32) (aggkittypes.BaseEthereumClienter, error)
}

// StaticClients is a fixed networkID -> client EthClientResolver (e.g. {0: the proxy's L1
// client}). The map never changes at runtime, so a network absent from it resolves to a
// permanent bridgetracker.ErrSourceUnavailable, not retried by the engine
type StaticClients map[uint32]aggkittypes.BaseEthereumClienter

// RPCClientFor implements EthClientResolver
func (s StaticClients) RPCClientFor(_ context.Context, networkID uint32) (aggkittypes.BaseEthereumClienter, error) {
	c, ok := s[networkID]
	if !ok {
		return nil, fmt.Errorf("%w: no JSON-RPC client configured for network %d",
			bridgetracker.ErrSourceUnavailable, networkID)
	}
	return c, nil
}

// FinderClients is an EthClientResolver that resolves each network's JSON-RPC endpoint
// through the bridgeservicefinder and dials (and caches, keyed by URL) one client per
// endpoint. Overrides pin specific networks to pre-built clients — e.g. {0: the binary's L1
// client, which carries its own retry configuration} — and are never asked to the finder.
//
// Unlike StaticClients, a network the finder cannot resolve is a transient failure (no
// bridgetracker.ErrSourceUnavailable): the finder discovers rollups live, so the engine
// keeps retrying until the network appears or the bridge exhausts its timeout
type FinderClients struct {
	finder    NetworkURLResolver
	overrides StaticClients

	mu      sync.Mutex
	clients map[string]aggkittypes.BaseEthereumClienter
	// dial builds the client of one URL, injectable for tests
	dial func(ctx context.Context, url string) (aggkittypes.BaseEthereumClienter, error)
}

// NewFinderClients returns a FinderClients resolving per-network JSON-RPC endpoints through
// finder, with overrides (may be nil) taking precedence. Every dialed client is built from
// rpcCfg (mode, retry policy, HashFromJSON...) with its URL replaced by the resolved one
func NewFinderClients(
	logger aggkitcommon.Logger, finder NetworkURLResolver, overrides StaticClients,
	rpcCfg ethermanconfig.RPCClientConfig,
) *FinderClients {
	return &FinderClients{
		finder:    finder,
		overrides: overrides,
		clients:   make(map[string]aggkittypes.BaseEthereumClienter),
		dial: func(ctx context.Context, url string) (aggkittypes.BaseEthereumClienter, error) {
			cfg := rpcCfg
			cfg.URL = url
			return etherman.NewRPCClient(ctx, logger, cfg)
		},
	}
}

// RPCClientFor implements EthClientResolver. URLs are re-resolved on every call (the finder
// refreshes them from on-chain events); the cache only avoids re-dialing a stable URL
func (f *FinderClients) RPCClientFor(ctx context.Context, networkID uint32) (aggkittypes.BaseEthereumClienter, error) {
	if c, ok := f.overrides[networkID]; ok {
		return c, nil
	}

	urls, err := f.finder.GetURL(networkID)
	if err != nil {
		return nil, fmt.Errorf("resolving JSON-RPC URL for network %d: %w", networkID, err)
	}
	if urls.JSONRPCURL == "" {
		return nil, fmt.Errorf("no JSON-RPC URL resolved for network %d", networkID)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if c, ok := f.clients[urls.JSONRPCURL]; ok {
		return c, nil
	}
	c, err := f.dial(ctx, urls.JSONRPCURL)
	if err != nil {
		return nil, fmt.Errorf("dialing JSON-RPC client of network %d at %s: %w",
			networkID, urls.JSONRPCURL, err)
	}
	f.clients[urls.JSONRPCURL] = c
	return c, nil
}

// bridgeServiceClients resolves and caches one bridge service REST client per network and
// resolved base URL. URLs are re-resolved on every call (the finder refreshes them from on-chain events);
// the cache only avoids rebuilding http.Clients for a stable URL
type bridgeServiceClients struct {
	finder NetworkURLResolver
	// timeout is the per-request timeout every built client.Client is given (see
	// aggkitBridgeClientFor); <= 0 leaves it at client.Client's own hardcoded
	// client.DefaultTimeout, exactly as before this field existed
	timeout time.Duration

	mu      sync.Mutex
	clients map[bridgeServiceClientKey]*client.Client
}

// bridgeServiceClientKey identifies a cached client. The network is part of it because a client
// carries the HTTP headers of its network (bridgeservicefinder.NetworkURLs.BridgeHeaders), which
// must never be sent to another network's bridge service, even one resolved to the same URL
type bridgeServiceClientKey struct {
	networkID uint32
	url       string
}

func newBridgeServiceClients(finder NetworkURLResolver, timeout time.Duration) *bridgeServiceClients {
	return &bridgeServiceClients{
		finder:  finder,
		timeout: timeout,
		clients: make(map[bridgeServiceClientKey]*client.Client),
	}
}

// aggkitBridgeClientFor returns the aggkit bridge service client of the given network
func (b *bridgeServiceClients) aggkitBridgeClientFor(networkID uint32) (*client.Client, error) {
	urls, err := b.finder.GetURL(networkID)
	if err != nil {
		return nil, fmt.Errorf("resolving bridge service URL for network %d: %w", networkID, err)
	}
	if urls.BridgeURL == "" {
		return nil, fmt.Errorf("no bridge service URL resolved for network %d", networkID)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	key := bridgeServiceClientKey{networkID: networkID, url: urls.BridgeURL}
	if c, ok := b.clients[key]; ok {
		return c, nil
	}
	c := client.New(client.Config{BaseURL: urls.BridgeURL, Timeout: b.timeout, Headers: urls.BridgeHeaders})
	b.clients[key] = c
	return c, nil
}

// l1InfoTreeIndexClientFor returns the bridge-service client that must be queried for GET
// /bridge/v1/l1-info-tree-index for a bridge originated on originNetwork and destined for
// destinationNetwork (see bridgeservice.L1InfoTreeIndexForBridgeHandler): the endpoint only ever
// accepts network_id == mainnet or network_id == the queried instance's own network, and mainnet
// has no bridge-service deployment of its own — bridgeservicefinder.GetURL(0) fails unless a
// network-0 URL was explicitly configured. So a mainnet-originated bridge (originNetwork ==
// MainnetNetworkID) is queried on destinationNetwork's own (resolvable) instance instead, which
// still answers for network_id=0 since every instance embeds mainnet's own bridgesync; any other
// bridge is queried on its own origin's instance, self-queried with network_id == originNetwork
func (b *bridgeServiceClients) l1InfoTreeIndexClientFor(
	originNetwork, destinationNetwork uint32,
) (*client.Client, error) {
	queryNetwork := originNetwork
	if queryNetwork == MainnetNetworkID {
		queryNetwork = destinationNetwork
	}
	return b.aggkitBridgeClientFor(queryNetwork)
}

// blockTimestamp resolves a block's timestamp off its hash: logs only carry BlockNumber, not
// the block's own timestamp
func blockTimestamp(
	ctx context.Context, client aggkittypes.BaseEthereumClienter, blockHash common.Hash,
) (uint64, error) {
	header, err := client.HeaderByHash(ctx, blockHash)
	if err != nil {
		return 0, fmt.Errorf("fetching header of block %s: %w", blockHash, err)
	}
	return header.Time, nil
}

// blockTimestampAtNumber is blockTimestamp for a block already known by number rather than
// hash — a single, cheap RPC call, unlike findL2InjectionBlockBackwards's own log-scanning
// fallback (see InjectedGERAtIndex, which uses this one when the bridge-service already reports
// the L2 injection block number but not yet its own timestamp)
func blockTimestampAtNumber(
	ctx context.Context, client aggkittypes.BaseEthereumClienter, blockNumber uint64,
) (uint64, error) {
	header, err := client.CustomHeaderByNumber(ctx, aggkittypes.NewBlockNumber(blockNumber))
	if err != nil {
		return 0, fmt.Errorf("fetching header of block %d: %w", blockNumber, err)
	}
	return header.Time, nil
}

// isNotFound reports whether a bridge service error means "the resource does not exist
// (yet)" as opposed to a transient failure. Besides the typed client.ErrNotFound (HTTP 404),
// the l1-info-tree-index and injected-l1-info-leaf endpoints currently answer 500 with a
// "not found" message while the bridge is not covered / the leaf not injected, so the
// message is also matched.
// TODO: make those endpoints answer 404 so the string match can be dropped
func isNotFound(err error) bool {
	return err != nil &&
		(errors.Is(err, client.ErrNotFound) || strings.Contains(err.Error(), "not found"))
}

// NotImplementedCertificateSource stubs bridgetracker.CertificateSource until the agglayer
// adapter lands: every call errors, so L2-originated bridges keep being retried by the
// engine without ever advancing past the certificate steps
type NotImplementedCertificateSource struct{}

// CertificateFor implements bridgetracker.CertificateSource
func (NotImplementedCertificateSource) CertificateFor(
	_ context.Context, _ *bridgetracker.BridgeInfo,
) (*types.CertificateInclusionData, error) {
	return nil, errors.New("certificate source not implemented yet (L2-originated bridges are not supported)")
}
