package bridgesync

import (
	"context"
	"fmt"
	"math/big"
	"path"
	"strings"
	"testing"

	"github.com/agglayer/aggkit/aggkit/bridgesync/migrations"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/russross/meddler"
	"github.com/stretchr/testify/require"
)

var (
	// txnSenderTestUser is the EOA that sends the bridge transactions, directly or through a contract
	txnSenderTestUser = common.HexToAddress("0xE34aaF64b29273B7D567FCFc40544c014EEe9970")
	// txnSenderTestContract is an intermediate contract that calls bridgeAsset (e.g. a Vault Bridge token)
	txnSenderTestContract = common.HexToAddress("0x5FbDB2315678afecb367f032d93F642f64180aa3")
	// txnSenderTestOther is another EOA
	txnSenderTestOther = common.HexToAddress("0x70997970C51812dc3A010C7d01b50e0d17dc79C8")
)

// newTxnSenderTestProcessor returns a processor on a migrated database with these bridges:
//
//	deposit_count  txn_sender  from_address  destination_network
//	0              user        contract      10
//	1              user        NULL          20
//	2              user        user          10
//	3              other       other         10
//	4              other       contract      10
//	5              user        contract      30
func newTxnSenderTestProcessor(t *testing.T) (*processor, []*Bridge) {
	t.Helper()

	addr := func(a common.Address) *common.Address { return &a }
	bridges := []*Bridge{
		{DepositCount: 0, BlockNum: 1, DestinationNetwork: 10, TxnSender: txnSenderTestUser,
			FromAddress: addr(txnSenderTestContract)},
		{DepositCount: 1, BlockNum: 2, DestinationNetwork: 20, TxnSender: txnSenderTestUser,
			FromAddress: nil},
		{DepositCount: 2, BlockNum: 3, DestinationNetwork: 10, TxnSender: txnSenderTestUser,
			FromAddress: addr(txnSenderTestUser)},
		{DepositCount: 3, BlockNum: 4, DestinationNetwork: 10, TxnSender: txnSenderTestOther,
			FromAddress: addr(txnSenderTestOther)},
		{DepositCount: 4, BlockNum: 5, DestinationNetwork: 10, TxnSender: txnSenderTestOther,
			FromAddress: addr(txnSenderTestContract)},
		{DepositCount: 5, BlockNum: 6, DestinationNetwork: 30, TxnSender: txnSenderTestUser,
			FromAddress: addr(txnSenderTestContract)},
	}
	for _, b := range bridges {
		b.Amount = big.NewInt(1)
	}

	dbPath := path.Join(t.TempDir(), "bridgesyncTxnSender.sqlite")
	require.NoError(t, migrations.RunMigrations(dbPath))
	p, err := newTestProcessor(dbPath, "bridge-syncer", log.WithFields("bridge-syncer", "txn-sender"), dbQueryTimeout)
	require.NoError(t, err)

	tx, err := p.db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	for _, b := range bridges {
		_, err = tx.Exec(`INSERT INTO block (num) VALUES ($1)`, b.BlockNum)
		require.NoError(t, err)
		require.NoError(t, meddler.Insert(tx, bridgeTableName, b))
	}
	require.NoError(t, tx.Commit())

	return p, bridges
}

func TestGetBridgesPagedTxnSenderFilter(t *testing.T) {
	t.Parallel()

	p, bridges := newTxnSenderTestProcessor(t)
	ptr := func(v uint64) *uint64 { return &v }
	user := txnSenderTestUser.Hex()

	testCases := []struct {
		name            string
		page, pageSize  uint32
		depositCount    *uint64
		networkIDs      []uint32
		fromAddress     string
		txnSender       string
		expectedBridges []*Bridge
		expectedCount   int
		expectedError   string
	}{
		{
			name: "matches every bridge sent by the user, whatever its from_address (contract, NULL or the user)",
			page: 1, pageSize: 10, txnSender: user,
			expectedBridges: []*Bridge{bridges[5], bridges[2], bridges[1], bridges[0]},
			expectedCount:   4,
		},
		{
			name: "lower case input",
			page: 1, pageSize: 10, txnSender: strings.ToLower(user),
			expectedBridges: []*Bridge{bridges[5], bridges[2], bridges[1], bridges[0]},
			expectedCount:   4,
		},
		{
			name: "upper case input",
			page: 1, pageSize: 10, txnSender: "0x" + strings.ToUpper(user[2:]),
			expectedBridges: []*Bridge{bridges[5], bridges[2], bridges[1], bridges[0]},
			expectedCount:   4,
		},
		{
			name: "input without the 0x prefix",
			page: 1, pageSize: 10, txnSender: user[2:],
			expectedBridges: []*Bridge{bridges[5], bridges[2], bridges[1], bridges[0]},
			expectedCount:   4,
		},
		{
			name: "another sender",
			page: 1, pageSize: 10, txnSender: strings.ToLower(txnSenderTestOther.Hex()),
			expectedBridges: []*Bridge{bridges[4], bridges[3]},
			expectedCount:   2,
		},
		{
			name: "the intermediate contract is not the txn_sender of any bridge",
			page: 1, pageSize: 10, txnSender: txnSenderTestContract.Hex(),
			expectedBridges: []*Bridge{},
			expectedCount:   0,
		},
		{
			name: "combined with from_address",
			page: 1, pageSize: 10, txnSender: user, fromAddress: txnSenderTestContract.Hex(),
			expectedBridges: []*Bridge{bridges[5], bridges[0]},
			expectedCount:   2,
		},
		{
			name: "combined with network_ids",
			page: 1, pageSize: 10, txnSender: user, networkIDs: []uint32{10, 20},
			expectedBridges: []*Bridge{bridges[2], bridges[1], bridges[0]},
			expectedCount:   3,
		},
		{
			name: "combined with deposit_count",
			page: 1, pageSize: 10, txnSender: user, depositCount: ptr(1),
			expectedBridges: []*Bridge{bridges[1]},
			expectedCount:   1,
		},
		{
			name: "combined with a deposit_count of another sender",
			page: 1, pageSize: 10, txnSender: user, depositCount: ptr(3),
			expectedBridges: []*Bridge{},
			expectedCount:   0,
		},
		{
			name: "combined with every other filter",
			page: 1, pageSize: 10, txnSender: user, fromAddress: txnSenderTestContract.Hex(),
			networkIDs: []uint32{10, 30}, depositCount: ptr(0),
			expectedBridges: []*Bridge{bridges[0]},
			expectedCount:   1,
		},
		{
			name: "first page",
			page: 1, pageSize: 3, txnSender: user,
			expectedBridges: []*Bridge{bridges[5], bridges[2], bridges[1]},
			expectedCount:   4,
		},
		{
			name: "second page counts every matching bridge, not only the page",
			page: 2, pageSize: 3, txnSender: user,
			expectedBridges: []*Bridge{bridges[0]},
			expectedCount:   4,
		},
		{
			name: "empty txn_sender does not filter",
			page: 1, pageSize: 10, txnSender: "",
			expectedBridges: []*Bridge{bridges[5], bridges[4], bridges[3], bridges[2], bridges[1], bridges[0]},
			expectedCount:   6,
		},
		{
			name: "malformed txn_sender is rejected instead of ignored",
			page: 1, pageSize: 10, txnSender: "not-an-address",
			expectedError: "invalid txn sender",
		},
		{
			name: "malformed txn_sender is rejected even with a valid from_address",
			page: 1, pageSize: 10, txnSender: "0x1234", fromAddress: user,
			expectedError: "invalid txn sender",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result, count, err := p.GetBridgesPaged(context.Background(), tc.page, tc.pageSize,
				tc.depositCount, tc.networkIDs, tc.fromAddress, tc.txnSender)
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expectedBridges, result)
			require.Equal(t, tc.expectedCount, count)
		})
	}
}

// TestGetBridgesPagedTxnSenderQueryPlan checks with EXPLAIN QUERY PLAN, on a migrated database,
// which index SQLite picks for the queries GetBridgesPaged runs with a txn_sender filter. aggkit
// never runs ANALYZE, so these are the planner's default heuristics (see bridgesync0016.sql):
//   - txn_sender alone, or with network_ids or deposit_count: both the count and the page are a
//     SEARCH on idx_bridge_txn_sender; the page then sorts only the matching rows by deposit_count
//     (TEMP B-TREE), as the index does not hold deposit_count.
//   - txn_sender and from_address: the planner prefers the from_address expression index
//     idx_bridge_from_address_upper, which is an equality SEARCH as well; txn_sender is then
//     checked on the rows found through it.
//
// In no case is the bridge table scanned.
func TestGetBridgesPagedTxnSenderQueryPlan(t *testing.T) {
	t.Parallel()

	p, _ := newTxnSenderTestProcessor(t)
	depositCount := uint64(1)
	user := strings.ToLower(txnSenderTestUser.Hex())

	testCases := []struct {
		name         string
		depositCount *uint64
		networkIDs   []uint32
		fromAddress  string
		// expectedIndex is the index both the count and the page query must SEARCH
		expectedIndex string
	}{
		{
			name:          "txn_sender alone",
			expectedIndex: "idx_bridge_txn_sender",
		},
		{
			name:          "txn_sender and network_ids",
			networkIDs:    []uint32{10, 20},
			expectedIndex: "idx_bridge_txn_sender",
		},
		{
			name:          "txn_sender and deposit_count",
			depositCount:  &depositCount,
			expectedIndex: "idx_bridge_txn_sender",
		},
		{
			name:          "txn_sender and from_address",
			fromAddress:   txnSenderTestContract.Hex(),
			expectedIndex: "idx_bridge_from_address_upper",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			where, args := p.buildBridgesFilterClause(tc.depositCount, tc.networkIDs, tc.fromAddress, user)

			// the same statements as GetTotalNumberOfRecordsWithParams and queryPagedWithBlockHash
			countPlan := bridgesQueryPlan(t, p, "SELECT COUNT(*) AS count FROM "+bridgeTableName+where, args...)
			nextParam := len(args) + 1
			pageQuery := fmt.Sprintf("%s%s%s %s ORDER BY deposit_count DESC LIMIT $%d OFFSET $%d",
				blockHashSelectSQL, bridgeTableName, blockHashJoinSQL, where, nextParam, nextParam+1)
			pagePlan := bridgesQueryPlan(t, p, pageQuery, append(args, 10, 0)...)
			t.Logf("%s: count plan: %s", tc.name, countPlan)
			t.Logf("%s: page plan: %s", tc.name, pagePlan)

			require.Contains(t, countPlan, "SEARCH bridge USING")
			require.Contains(t, countPlan, tc.expectedIndex)
			require.NotContains(t, countPlan, "SCAN")
			require.Contains(t, pagePlan, "SEARCH t USING INDEX "+tc.expectedIndex)
			require.NotContains(t, pagePlan, "SCAN")
		})
	}
}

func bridgesQueryPlan(t *testing.T, p *processor, query string, args ...any) string {
	t.Helper()

	rows, err := p.db.Query("EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err)
	defer rows.Close()

	var details []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &notUsed, &detail))
		details = append(details, detail)
	}
	require.NoError(t, rows.Err())

	return strings.Join(details, "; ")
}
