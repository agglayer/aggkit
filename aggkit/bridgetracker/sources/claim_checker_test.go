package sources

import (
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// TestClaimStateSharedByActivityAndTracker pins the wiring of the claim state shared by the
// activity endpoint and the tracker (agglayer/aggkit#2020): both call isClaimed() through the same
// cache with the same key; every activity check is an on-chain call, and the tracker reads its
// result within the TTL without one. The change the activity sees is notified to the tracker,
// with the sender of the bridge
func TestClaimStateSharedByActivityAndTracker(t *testing.T) {
	destAddr := common.HexToAddress("0xdead")
	lister := fakeNetworkLister{bridgeAddrs: map[uint32]common.Address{2: destAddr}}
	stub := &stubClaimChecker{claimed: false}
	checkers := newContractClaimCheckers(lister, StaticClients{2: nil})
	rpcCalls := 0
	checkers.newContract = func(common.Address, aggkittypes.BaseEthereumClienter) (claimChecker, error) {
		return countingClaimChecker{stub: stub, calls: &rpcCalls}, nil
	}
	states := newClaimStateCacheOver(checkers, time.Hour)
	changes := states.Subscribe(bridgetracker.ClaimStateOriginTracker)

	source, err := NewActivitySource(lister, StaticClients{2: nil}, testLogger,
		bridgetracker.ActivitySourceBridgeServiceConfig{}, bridgetracker.ActivitySourceRPCConfig{}, states)
	require.NoError(t, err)
	tracker := NewClaimChecker(states)

	scanned := &domain.ScannedBridge{Bridge: bridgeResponse(99, 2, 9, testFromAddress, 1), NetworkID: 5}
	info := &bridgetracker.BridgeInfo{NetworkID: 5, DestinationNetwork: 2, DepositCount: 9}

	claimed, err := tracker.IsClaimed(t.Context(), info)
	require.NoError(t, err)
	require.False(t, claimed)
	require.Equal(t, 1, rpcCalls)

	stub.claimed = true
	claimed, err = source.IsClaimed(t.Context(), scanned)
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, 2, rpcCalls, "the activity always asks on-chain")
	require.Equal(t, uint32(9), stub.lastLeafIndex)
	require.Equal(t, uint32(5), stub.lastSourceNetwork)

	change := <-changes
	require.True(t, change.Claimed)
	require.Equal(t, ClaimStateKeyOf(2, 5, 9), change.Key)
	require.Equal(t, common.HexToAddress(testFromAddress), change.FromAddress)

	claimed, err = tracker.IsClaimed(t.Context(), info)
	require.NoError(t, err)
	require.True(t, claimed, "the tracker serves the activity's result")
	require.Equal(t, 2, rpcCalls, "within the TTL: no RPC")
}

// countingClaimChecker wraps a stubClaimChecker counting its calls
type countingClaimChecker struct {
	stub  *stubClaimChecker
	calls *int
}

func (c countingClaimChecker) IsClaimed(opts *bind.CallOpts, leafIndex, sourceBridgeNetwork uint32) (bool, error) {
	*c.calls++
	return c.stub.IsClaimed(opts, leafIndex, sourceBridgeNetwork)
}
