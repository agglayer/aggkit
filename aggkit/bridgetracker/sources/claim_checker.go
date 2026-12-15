package sources

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayerbridgel2"
	"github.com/agglayer/aggkit/aggkit/bridgetracker"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
)

// claimChecker is the minimal bridge contract surface needed to check a bridge's on-chain claim
// state; *agglayerbridgel2.Agglayerbridgel2 satisfies it. Neither ActivitySource (the activity
// endpoint) nor ClaimChecker (the tracker engine) calls it directly: both go through the
// bridgetracker.ClaimStateCache they share (see NewClaimStateCache), whose on-chain call is
// contractClaimCheckers.isClaimed
type claimChecker interface {
	IsClaimed(opts *bind.CallOpts, leafIndex uint32, sourceBridgeNetwork uint32) (bool, error)
}

// contractClaimCheckers resolves and caches, per destination network, the claim-checking
// contract binding used to call isClaimed() on-chain. Factored out of ActivitySource so
// ClaimChecker (below) reuses the same binding/cache logic instead of duplicating it
type contractClaimCheckers struct {
	finder     NetworkLister
	ethClients EthClientResolver
	// newContract builds the claim-checking contract binding for a destination network,
	// injectable for tests. Defaults to agglayerbridgel2.NewAgglayerbridgel2
	newContract func(addr common.Address, c aggkittypes.BaseEthereumClienter) (claimChecker, error)

	mu        sync.Mutex
	contracts map[uint32]claimChecker // destination networkID -> bound contract, built lazily
}

// newContractClaimCheckers returns a contractClaimCheckers resolving bridge contract
// addresses/clients through finder/ethClients
func newContractClaimCheckers(finder NetworkLister, ethClients EthClientResolver) *contractClaimCheckers {
	return &contractClaimCheckers{
		finder:     finder,
		ethClients: ethClients,
		newContract: func(addr common.Address, c aggkittypes.BaseEthereumClienter) (claimChecker, error) {
			return agglayerbridgel2.NewAgglayerbridgel2(addr, c)
		},
		contracts: make(map[uint32]claimChecker),
	}
}

// isClaimed calls isClaimed() on destinationNetwork's bridge contract, for the leaf identified
// by depositCount within sourceNetworkID's exit tree
func (c *contractClaimCheckers) isClaimed(
	ctx context.Context, destinationNetwork, depositCount, sourceNetworkID uint32,
) (bool, error) {
	contract, err := c.claimCheckerFor(ctx, destinationNetwork)
	if err != nil {
		return false, err
	}
	return contract.IsClaimed(&bind.CallOpts{Context: ctx}, depositCount, sourceNetworkID)
}

// claimCheckerFor returns (building and caching if necessary) the claim-checking contract
// binding for the given destination network
func (c *contractClaimCheckers) claimCheckerFor(ctx context.Context, networkID uint32) (claimChecker, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if cc, ok := c.contracts[networkID]; ok {
		return cc, nil
	}

	addr, err := c.finder.BridgeAddress(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("resolving bridge contract address for network %d: %w", networkID, err)
	}
	rpcClient, err := c.ethClients.RPCClientFor(ctx, networkID)
	if err != nil {
		return nil, fmt.Errorf("resolving JSON-RPC client for network %d: %w", networkID, err)
	}
	contract, err := c.newContract(addr, rpcClient)
	if err != nil {
		return nil, fmt.Errorf("binding bridge contract %s on network %d: %w", addr, networkID, err)
	}

	c.contracts[networkID] = contract
	return contract, nil
}

// NewClaimStateCache returns the bridgetracker.ClaimStateCache shared by the tracker
// (ClaimChecker) and the activity endpoint (ActivitySource): its on-chain call is isClaimed() on
// the destination bridge contract, resolved through finder/ethClients. ttl <= 0 falls back to
// bridgetracker.DefaultClaimStateTTL
func NewClaimStateCache(
	finder NetworkLister, ethClients EthClientResolver, ttl time.Duration,
) *bridgetracker.ClaimStateCache {
	return newClaimStateCacheOver(newContractClaimCheckers(finder, ethClients), ttl)
}

// newClaimStateCacheOver returns a ClaimStateCache whose on-chain call goes through checkers
func newClaimStateCacheOver(checkers *contractClaimCheckers, ttl time.Duration) *bridgetracker.ClaimStateCache {
	return bridgetracker.NewClaimStateCache(ttl,
		func(ctx context.Context, key bridgetracker.ClaimStateKey) (bool, error) {
			return checkers.isClaimed(ctx, key.DestinationNetwork, key.DepositCount, key.SourceNetwork)
		})
}

// ClaimChecker implements bridgetracker.ClaimChecker for the tracker engine (StepWaitingClaim,
// the claimed-bridge check of ResolveSteps, ReverifySteps): whether a bridge has been claimed on
// its destination network, per isClaimed() on the destination bridge contract, read through the
// shared bridgetracker.ClaimStateCache (a value checked less than its TTL ago is reused)
type ClaimChecker struct {
	states *bridgetracker.ClaimStateCache
}

// NewClaimChecker returns a ClaimChecker reading through states (see NewClaimStateCache)
func NewClaimChecker(states *bridgetracker.ClaimStateCache) *ClaimChecker {
	return &ClaimChecker{states: states}
}

// IsClaimed implements bridgetracker.ClaimChecker through bridgetracker.ClaimStateCache.IsClaimed.
// The on-chain sourceBridgeNetwork argument is bridge.NetworkID — the network the bridge-creating
// tx was actually sent to
func (c *ClaimChecker) IsClaimed(ctx context.Context, bridge *bridgetracker.BridgeInfo) (bool, error) {
	return c.states.IsClaimed(ctx, ClaimStateKeyOf(bridge.DestinationNetwork, bridge.NetworkID, bridge.DepositCount))
}

// ClaimStateKeyOf builds the bridgetracker.ClaimStateKey of the bridge with depositCount in
// sourceNetwork's exit tree, claimed on destinationNetwork
func ClaimStateKeyOf(destinationNetwork, sourceNetwork, depositCount uint32) bridgetracker.ClaimStateKey {
	return bridgetracker.ClaimStateKey{
		DestinationNetwork: destinationNetwork, SourceNetwork: sourceNetwork, DepositCount: depositCount,
	}
}
