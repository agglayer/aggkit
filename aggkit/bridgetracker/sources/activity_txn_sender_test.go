package sources

import (
	"context"
	"testing"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	"github.com/agglayer/aggkit/aggkit/types/mocks"
	"github.com/ethereum/go-ethereum/common"
	gethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Addresses of the txn_sender tests: testEOA signs every transaction, testIntermediary is a
// contract that calls bridgeAsset on its behalf (e.g. a token contract of a vault bridge), so its
// bridges have from_address testIntermediary and txn_sender testEOA
const (
	testEOA          = "0x1111111111111111111111111111111111111111"
	testIntermediary = "0x00000000000000000000000000000000000000c0"
	testOtherSender  = "0x2222222222222222222222222222222222222222"
)

// bridgeWithTxnSender is bridgeResponse with txn_sender set to txnSender
func bridgeWithTxnSender(
	networkID, depositCount uint32, from, txnSender string, globalIndex int64,
) *bridgeservicetypes.BridgeResponse {
	b := bridgeResponse(networkID, 2, depositCount, from, globalIndex)
	b.TxnSender = bridgeservicetypes.Address(txnSender)
	return b
}

// TestActivitySource_BridgesFrom_FiltersByTheOwnersLookupKind verifies a txn_sender lookup sends
// only txn_sender to the bridge service and finds the bridge whose from_address is an intermediate
// contract, while a from_address lookup of the same address still sends only from_address and
// does not find it
func TestActivitySource_BridgesFrom_FiltersByTheOwnersLookupKind(t *testing.T) {
	indirect := bridgeWithTxnSender(1, 0, testIntermediary, testEOA, 1)
	direct := bridgeWithTxnSender(1, 1, testEOA, testEOA, 2)
	other := bridgeWithTxnSender(1, 2, testOtherSender, testOtherSender, 3)
	svc := &fakeActivityBridgeService{}
	svc.setBridges(1, other, direct, indirect)
	source := mustNewActivitySource(t, fakeNetworkLister{networkIDs: []uint32{1}, url: svc.start(t)}, nil, testLogger)
	eoa := common.HexToAddress(testEOA)

	found, _, warnings, err := source.BridgesFrom(t.Context(), domain.TxnSenderOwner(eoa), nil)
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.ElementsMatch(t, []domain.BridgeKey{keyOf(indirect), keyOf(direct)}, scannedKeys(found))
	for _, filter := range svc.requestedFilters() {
		require.Equal(t, bridgesFilter{txnSender: eoa.Hex(), hasTxnSender: true}, filter,
			"a txn_sender lookup sends txn_sender, never from_address")
	}

	svc.mu.Lock()
	svc.filters = nil
	svc.mu.Unlock()
	found, _, warnings, err = source.BridgesFrom(t.Context(), domain.FromOwner(eoa), nil)
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Equal(t, []domain.BridgeKey{keyOf(direct)}, scannedKeys(found),
		"the from_address lookup does not see the bridge sent through the intermediate contract")
	for _, filter := range svc.requestedFilters() {
		require.Equal(t, bridgesFilter{fromAddress: eoa.Hex(), hasFromAddress: true}, filter,
			"a from_address lookup sends from_address, never txn_sender")
	}
}

// TestActivitySource_BridgesFrom_TxnSenderUnsupportedByTheBridgeService verifies a bridge service
// that predates the txn_sender filter (it ignores the parameter and lists every bridge of the
// network) is never read as the owner's activity: the network is reported as a warning, like any
// other bridge-service failure, and nothing of it is returned
func TestActivitySource_BridgesFrom_TxnSenderUnsupportedByTheBridgeService(t *testing.T) {
	svc := &fakeActivityBridgeService{ignoreTxnSender: true}
	svc.setBridges(1, bridgeWithTxnSender(1, 1, testOtherSender, testOtherSender, 2),
		bridgeWithTxnSender(1, 0, testEOA, testEOA, 1))
	source := mustNewActivitySource(t, fakeNetworkLister{networkIDs: []uint32{1}, url: svc.start(t)}, nil, testLogger)

	found, invalidated, warnings, err := source.BridgesFrom(t.Context(),
		domain.TxnSenderOwner(common.HexToAddress(testEOA)), nil)
	require.NoError(t, err)
	require.Empty(t, found)
	require.Empty(t, invalidated)
	require.Len(t, warnings, 1)
	require.Equal(t, uint32(1), warnings[0].NetworkID)
	require.Contains(t, warnings[0].Message, "does not support the txn_sender filter")
	require.Contains(t, warnings[0].Message, "with txn_sender "+common.HexToAddress(testEOA).Hex())
}

// TestActivitySource_BridgesFrom_TxnSenderRPCThenBridgeService pins the hand-over of an indirect
// bridge from the RPC fallback to the bridge service in a txn_sender lookup: the RPC fallback
// finds it first with no from_address (it never traces), then the bridge service lists it with
// its from_address filled in. The second scan returns the bridge service's version under the same
// BridgeKey, as the very same bridge event (not a correction, nothing invalidated), and the
// entry's contribution to the revision does not change
func TestActivitySource_BridgesFrom_TxnSenderRPCThenBridgeService(t *testing.T) {
	indexed := bridgeWithTxnSender(1, 0, testIntermediary, testEOA, 1)
	indexed.BlockNum, indexed.BlockPos = 150, 3
	fromRPC := *indexed
	fromRPC.FromAddress = nil
	svc := &fakeActivityBridgeService{syncStatus: &bridgeservicetypes.SyncStatus{
		L2Info: &bridgeservicetypes.NetworkSyncInfo{IsSynced: true},
	}}
	svc.setBridges(1) // not indexed yet
	lister := fakeNetworkLister{networkIDs: []uint32{1}, url: svc.start(t)}
	rpc := stubRPCScanner{fromBlock: 100, bridges: map[uint32][]*domain.ScannedBridge{
		1: {{Bridge: &fromRPC, NetworkID: 1, Source: domain.ActivitySourceRPC}},
	}}
	source := activitySourceWithRPC(lister, rpc)
	owner := domain.TxnSenderOwner(common.HexToAddress(testEOA))

	found, invalidated, _, err := source.BridgesFrom(t.Context(), owner, nil)
	require.NoError(t, err)
	require.Empty(t, invalidated)
	require.Len(t, found, 1)
	require.Equal(t, domain.ActivitySourceRPC, found[0].Source)
	require.Nil(t, found[0].Bridge.FromAddress, "the RPC fallback does not know the from_address")
	rpcEntry := &domain.ActivityEntry{Bridge: found[0].Bridge, BridgeNetworkID: 1,
		TrackerClaimStatus: types.TrackerClaimStatusPending, Source: found[0].Source}
	known := map[domain.BridgeKey]domain.KnownBridge{keyOf(indexed): knownBridge(&fromRPC, domain.ActivitySourceRPC, false)}

	svc.setBridges(1, indexed) // the bridge service catches up, from_address traced
	found, invalidated, _, err = source.BridgesFrom(t.Context(), owner, known)
	require.NoError(t, err)
	require.Empty(t, invalidated)
	require.Len(t, found, 1)
	require.Equal(t, keyOf(indexed), found[0].Key())
	require.Equal(t, domain.ActivitySourceBridgeService, found[0].Source)
	require.Equal(t, testIntermediary, string(*found[0].Bridge.FromAddress))
	require.True(t, known[keyOf(indexed)].SameBridge(found[0].Bridge),
		"the from_address being filled in is not a different bridge event")
	indexedEntry := &domain.ActivityEntry{Bridge: found[0].Bridge, BridgeNetworkID: 1,
		TrackerClaimStatus: types.TrackerClaimStatusPending, Source: found[0].Source}
	require.Equal(t, domain.HashActivityEntry(rpcEntry), domain.HashActivityEntry(indexedEntry),
		"the revision does not change when the bridge service takes over from the RPC fallback")
}

// scannedKeys is the BridgeKey of every bridge of found
func scannedKeys(found []*domain.ScannedBridge) []domain.BridgeKey {
	keys := make([]domain.BridgeKey, 0, len(found))
	for _, b := range found {
		keys = append(keys, b.Key())
	}
	return keys
}

// expectIndirectTx stubs client's eth_getTransactionByHash CallContext with a transaction signed by
// sender and sent to to, a contract other than the bridge: its depositor can only be resolved by
// tracing, which the RPC fallback never does. Any other call (debug_traceTransaction included) fails
// the test, the mock having no expectation for it
func expectIndirectTx(t *testing.T, client *mocks.EthClienter, sender, to common.Address) {
	t.Helper()
	client.EXPECT().
		CallContext(mock.Anything, mock.Anything, bridgesync.GetTransactionByHashEndpoint, mock.Anything).
		Run(func(_ context.Context, result any, _ string, _ ...any) {
			tx, ok := result.(*bridgesync.Transaction)
			require.True(t, ok)
			tx.FromRaw = sender.Hex()
			tx.To = to.Hex()
		}).
		Return(nil)
}

// TestActivityRPCScanner_BridgesFrom_IndirectBridge verifies the RPC fallback, with no trace call,
// returns an Asset bridge sent through an intermediate contract to a txn_sender lookup of the
// transaction's signer (from_address unknown, txn_sender set), and still drops it for a
// from_address lookup of the same address
func TestActivityRPCScanner_BridgesFrom_IndirectBridge(t *testing.T) {
	eoa, intermediary := common.HexToAddress(testEOA), common.HexToAddress(testIntermediary)
	scan := func(owner domain.ActivityOwner, withTimestamp bool) activityRPCScanResult {
		t.Helper()
		client := mocks.NewEthClienter(t)
		expectRange(client, 100, 200)
		rawLog := bridgeEventLog(t, 1, 7)
		rawLog.TxHash = testTxHash
		client.EXPECT().FilterLogs(mock.Anything, mock.Anything).Return([]gethtypes.Log{*rawLog}, nil)
		expectIndirectTx(t, client, eoa, intermediary)
		if withTimestamp {
			client.EXPECT().HeaderByHash(mock.Anything, testBlockHash).
				Return(&gethtypes.Header{Time: testBlockTimestamp}, nil)
		}
		result, err := newActivityRPCScannerForTest(t, client).BridgesFrom(t.Context(), activityRPCTestNetworkID, owner)
		require.NoError(t, err)
		return result
	}

	result := scan(domain.TxnSenderOwner(eoa), true)
	require.Len(t, result.Bridges, 1)
	b := result.Bridges[0]
	require.Equal(t, domain.ActivitySourceRPC, b.Source)
	require.Nil(t, b.Bridge.FromAddress, "the depositor is unknown without a trace")
	require.Equal(t, eoa.Hex(), string(b.Bridge.TxnSender))
	require.Equal(t, intermediary.Hex(), string(b.Bridge.ToAddress))
	require.Equal(t, uint32(7), b.Bridge.DepositCount)

	require.Empty(t, scan(domain.FromOwner(eoa), false).Bridges,
		"a from_address lookup still drops the indirect bridge")
	require.Empty(t, scan(domain.TxnSenderOwner(intermediary), false).Bridges,
		"the intermediate contract did not sign the transaction")
}
