package e2e

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/test/contracts/multibridgerouter"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"
)

// lookupActivityResponse mirrors api.ActivityResponse with both of its address fields: exactly one
// is set, the one the endpoint looks up (nil: the key is absent).
type lookupActivityResponse struct {
	FromAddress *common.Address     `json:"from_address"`
	TxnSender   *common.Address     `json:"txn_sender"`
	Bridges     []proxyActivityItem `json:"bridges"`
	Count       int                 `json:"count"`
	Revision    string              `json:"revision"`
}

// bridgesOfTx returns the items of the bridges emitted on networkID by tx txHash.
func (r *lookupActivityResponse) bridgesOfTx(networkID uint32, txHash common.Hash) []proxyActivityItem {
	var out []proxyActivityItem
	for _, item := range r.Bridges {
		if item.Bridge != nil && item.BridgeNetworkID == networkID &&
			strings.EqualFold(string(item.Bridge.TxHash), txHash.Hex()) {
			out = append(out, item)
		}
	}
	return out
}

// fetchActivityLookup calls GET /tracker/v1/activity/{lookup}/{addr} on the proxy (lookup "from" or
// "txn_sender"), first page of the largest size, most recent bridges first. It fails while the
// proxy answers 503 (the lookup not refreshed yet).
func fetchActivityLookup(ctx context.Context, lookup string, addr common.Address) (*lookupActivityResponse, error) {
	url := fmt.Sprintf("%s/tracker/v1/activity/%s/%s?page_size=%d", proxyTrackerBaseURL, lookup, addr.Hex(),
		activityMaxPageSize)
	var activity lookupActivityResponse
	if err := getJSON(ctx, url, &activity); err != nil {
		return nil, err
	}
	return &activity, nil
}

// TestActivityTxnSender is GET /tracker/v1/activity/txn_sender/{txn_sender} on a real chain, with a
// bridge sent through an intermediate contract: the L1 EOA calls a router contract
// (test/contracts/multibridgerouter), which calls bridgeAsset twice, so both bridges have the
// router as from_address and the EOA as txn_sender. The proxy must:
//   - list both bridges under /activity/txn_sender/{EOA}, whose body carries txn_sender and no
//     from_address;
//   - not list them under /activity/from/{EOA} (that lookup only sees the EOA's direct bridges),
//     whose body still carries from_address and no txn_sender;
//   - keep listing them under /activity/from/{router}.
//
// Needs aggkit-proxy-001 and bridge services that support the txn_sender filter of
// GET /bridge/v1/bridges.
func TestActivityTxnSender(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping E2E test in short mode")
	}
	require.NotNil(t, testEnv, "testEnv must be set by TestMain")

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	require.NoError(t, waitForTrackerReady(ctx), "tracker health check never succeeded")

	l1Opts := *testEnv.L1.Transactor
	eoa := l1Opts.From
	routerAddr, deployTx, router, err := multibridgerouter.DeployMultibridgerouter(&l1Opts, testEnv.Clients.L1)
	require.NoError(t, err, "deploy MultiBridgeRouter failed")
	_, err = bind.WaitMined(ctx, testEnv.Clients.L1, deployTx)
	require.NoError(t, err, "wait for MultiBridgeRouter deployment failed")
	t.Logf("EOA %s, router contract %s", eoa.Hex(), routerAddr.Hex())

	amountA, amountB := big.NewInt(1_000_000_000_000_000), big.NewInt(2_000_000_000_000_000)
	l1Opts.Value = new(big.Int).Add(amountA, amountB)
	bridgeTx, err := router.BridgeTwice(&l1Opts, testEnv.L1.Contracts.BridgeAddress,
		testEnv.L2.NetworkID, testEnv.L2.Transactor.From, amountA,
		testEnv.L2.NetworkID, testEnv.L2.Transactor.From, amountB)
	l1Opts.Value = nil
	require.NoError(t, err, "router bridgeTwice failed")
	receipt, err := bind.WaitMined(ctx, testEnv.Clients.L1, bridgeTx)
	require.NoError(t, err, "wait for bridgeTwice tx failed")
	require.Equal(t, ethtypes.ReceiptStatusSuccessful, receipt.Status)
	txHash := bridgeTx.Hash()
	t.Logf("bridge tx through the router: %s (block %d)", txHash.Hex(), receipt.BlockNumber.Uint64())

	const l1NetworkID = 0
	const wantBridges = 2

	t.Run("txn_sender lists the bridges sent through the router", func(t *testing.T) {
		var activity *lookupActivityResponse
		err := pollWithBackoff(ctx, 3*time.Minute, backoffInitial, backoffMax, "txn_sender activity of the EOA",
			func() (bool, error) {
				data, ferr := fetchActivityLookup(ctx, "txn_sender", eoa)
				if ferr != nil {
					return false, nil //nolint:nilerr // 503 while the lookup is registered, keep polling
				}
				activity = data
				// the bridge service's version, with from_address traced (the RPC fallback has none)
				for _, item := range data.bridgesOfTx(l1NetworkID, txHash) {
					if item.Bridge.FromAddress == nil {
						return false, nil
					}
				}
				return len(data.bridgesOfTx(l1NetworkID, txHash)) == wantBridges, nil
			})
		require.NoError(t, err, "the EOA's txn_sender activity never listed both bridges of the router tx")
		require.NotNil(t, activity.TxnSender)
		require.Equal(t, eoa, *activity.TxnSender, "the body echoes the requested txn_sender")
		require.Nil(t, activity.FromAddress, "the txn_sender endpoint does not report a from_address")
		require.NotEmpty(t, activity.Revision)
		for _, item := range activity.bridgesOfTx(l1NetworkID, txHash) {
			require.True(t, strings.EqualFold(string(item.Bridge.TxnSender), eoa.Hex()),
				"bridge %d: txn_sender %s", item.Bridge.DepositCount, item.Bridge.TxnSender)
			require.True(t, strings.EqualFold(string(*item.Bridge.FromAddress), routerAddr.Hex()),
				"bridge %d: from_address %s is not the router", item.Bridge.DepositCount, *item.Bridge.FromAddress)
		}
		for _, item := range activity.Bridges {
			require.NotNil(t, item.Bridge)
			require.True(t, strings.EqualFold(string(item.Bridge.TxnSender), eoa.Hex()),
				"every bridge listed was signed by the EOA, got %s", item.Bridge.TxnSender)
		}
	})

	t.Run("from_address of the EOA does not list them", func(t *testing.T) {
		var activity *lookupActivityResponse
		err := pollWithBackoff(ctx, 3*time.Minute, backoffInitial, backoffMax, "from activity of the EOA",
			func() (bool, error) {
				data, ferr := fetchActivityLookup(ctx, "from", eoa)
				if ferr != nil {
					return false, nil //nolint:nilerr // 503 while the lookup is registered, keep polling
				}
				activity = data
				return true, nil
			})
		require.NoError(t, err, "the EOA's from_address activity never became ready")
		require.NotNil(t, activity.FromAddress)
		require.Equal(t, eoa, *activity.FromAddress, "the body echoes the requested from_address")
		require.Nil(t, activity.TxnSender, "the from_address endpoint does not report a txn_sender")
		require.Empty(t, activity.bridgesOfTx(l1NetworkID, txHash),
			"a bridge whose from_address is the router is not the EOA's from_address activity")
	})

	t.Run("from_address of the router lists them", func(t *testing.T) {
		err := pollWithBackoff(ctx, 3*time.Minute, backoffInitial, backoffMax, "from activity of the router",
			func() (bool, error) {
				data, ferr := fetchActivityLookup(ctx, "from", routerAddr)
				if ferr != nil {
					return false, nil //nolint:nilerr // 503 while the lookup is registered, keep polling
				}
				return len(data.bridgesOfTx(l1NetworkID, txHash)) == wantBridges, nil
			})
		require.NoError(t, err, "the router's from_address activity never listed both bridges")
	})
}
