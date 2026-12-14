package migrations

import (
	"database/sql"
	"fmt"
	"path"
	"testing"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/db"
	"github.com/stretchr/testify/require"
)

// migrationIndex is the position of id in all()
func migrationIndex(t *testing.T, id string) int {
	t.Helper()
	for i, m := range all() {
		if m.ID == id {
			return i
		}
	}
	t.Fatalf("unknown migration %s", id)
	return -1
}

// openMigratedUpTo returns a DB at a fresh path with every migration before id applied
func openMigratedUpTo(t *testing.T, id string) (string, *sql.DB) {
	t.Helper()
	dbPath := path.Join(t.TempDir(), "bridgetracker.sqlite")
	require.NoError(t, db.RunMigrations(dbPath, all()[:migrationIndex(t, id)]))
	sqlDB, err := db.NewSQLiteDB(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	return dbPath, sqlDB
}

const (
	addrA = "0x000000000000000000000000000000000000000A"
	addrB = "0x000000000000000000000000000000000000000B"
)

func insertAddress(t *testing.T, sqlDB *sql.DB, addr string) {
	t.Helper()
	_, err := sqlDB.Exec(`INSERT INTO activity_address (from_address, schema_version, updated_at, last_access,
		scan_state) VALUES (?, 1, 0, 0, '{}')`, addr)
	require.NoError(t, err)
}

// insertOldBridgeRow inserts an activity_bridge row in the pre-0006 shape (PRIMARY KEY global_index)
func insertOldBridgeRow(t *testing.T, sqlDB *sql.DB, globalIndex, addr string, network uint32, data string,
	revisionHash []byte) {
	t.Helper()
	_, err := sqlDB.Exec(`INSERT INTO activity_bridge (global_index, from_address, schema_version,
		origin_network_id, destination_network, tx_hash, claim_status, tracker_claim_status, block_timestamp,
		created_at, updated_at, data, revision_hash) VALUES (?, ?, 1, ?, 2, '0xtx', 'unclaimed', 'pending', 10,
		20, 30, ?, ?)`, globalIndex, addr, network, []byte(data), revisionHash)
	require.NoError(t, err)
}

type migratedRow struct {
	globalIndex, fromAddress string
	network, depositCount    uint32
	createdAt                int64
	data, revisionHash       []byte
}

func migratedRows(t *testing.T, sqlDB *sql.DB) []migratedRow {
	t.Helper()
	rows, err := sqlDB.Query(`SELECT global_index, from_address, origin_network_id, deposit_count, created_at,
		data, revision_hash FROM activity_bridge ORDER BY from_address, origin_network_id, deposit_count`)
	require.NoError(t, err)
	defer rows.Close()
	var out []migratedRow
	for rows.Next() {
		var r migratedRow
		require.NoError(t, rows.Scan(&r.globalIndex, &r.fromAddress, &r.network, &r.depositCount, &r.createdAt,
			&r.data, &r.revisionHash))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

func indexNames(t *testing.T, sqlDB *sql.DB) []string {
	t.Helper()
	rows, err := sqlDB.Query(
		"SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'activity_bridge' AND sql IS NOT NULL")
	require.NoError(t, err)
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	return names
}

func requireNoForeignKeyViolations(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	rows, err := sqlDB.Query("PRAGMA foreign_key_check")
	require.NoError(t, err)
	defer rows.Close()
	require.False(t, rows.Next(), "foreign_key_check reports violations")
	require.NoError(t, rows.Err())
}

// TestMigration0006RekeysActivityBridgePerOwner seeds activity_bridge rows in the old
// PRIMARY KEY (global_index) shape, upgrades, and checks every keyable row survives with its
// columns (revision_hash included) and a backfilled deposit_count, unkeyable rows are dropped, the
// new key admits what the old one could not, and the foreign key,
// cascade and indexes still hold
func TestMigration0006RekeysActivityBridgePerOwner(t *testing.T) {
	dbPath, sqlDB := openMigratedUpTo(t, "bridgetracker0006")
	insertAddress(t, sqlDB, addrA)
	insertAddress(t, sqlDB, addrB)
	hash := make([]byte, 32)
	hash[31] = 7
	insertOldBridgeRow(t, sqlDB, "7", addrA, 0, `{"Bridge":{"deposit_count":7,"global_index":"7"}}`, hash)
	insertOldBridgeRow(t, sqlDB, "4294967298", addrB, 2, `{"Bridge":{"deposit_count":2}}`, nil)
	insertOldBridgeRow(t, sqlDB, "8", addrA, 0, `not json`, nil)                  // cannot be keyed: dropped
	insertOldBridgeRow(t, sqlDB, "9", addrA, 0, `{"Bridge":{"amount":"1"}}`, nil) // no deposit_count: dropped
	require.NoError(t, sqlDB.Close())

	require.NoError(t, db.RunMigrations(dbPath, all()[:migrationIndex(t, "bridgetracker0006")+1]))
	sqlDB, err := db.NewSQLiteDB(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	rows := migratedRows(t, sqlDB)
	require.Len(t, rows, 2)
	require.Equal(t, migratedRow{
		globalIndex: "7", fromAddress: addrA, network: 0, depositCount: 7, createdAt: 20,
		data: []byte(`{"Bridge":{"deposit_count":7,"global_index":"7"}}`), revisionHash: hash,
	}, rows[0])
	require.Equal(t, uint32(2), rows[1].depositCount)
	require.Nil(t, rows[1].revisionHash, "a NULL revision_hash stays NULL (recomputed from data on read)")
	requireNoForeignKeyViolations(t, sqlDB)
	require.ElementsMatch(t,
		[]string{"idx_activity_bridge_from_address_status", "idx_activity_bridge_from_address_timestamp"},
		indexNames(t, sqlDB))

	insert := func(globalIndex, addr string, network, depositCount uint32) error {
		_, err := sqlDB.Exec(`INSERT INTO activity_bridge (global_index, from_address, schema_version,
			origin_network_id, deposit_count, destination_network, tx_hash, claim_status, tracker_claim_status,
			block_timestamp, created_at, updated_at, data) VALUES (?, ?, 1, ?, ?, 1, '0x', 'unclaimed', 'pending',
			0, 0, 0, '{}')`, globalIndex, addr, network, depositCount)
		return err
	}
	require.NoError(t, insert("7", addrB, 0, 7), "another address can hold the same bridge")
	require.NoError(t, insert("7", addrA, 1, 7), "the legacy collision: same global index, another network")
	require.Error(t, insert("7", addrA, 0, 7), "one row per owner and bridge")
	require.Error(t, insert("1", "0xunknown", 0, 1), "the foreign key to activity_address still holds")

	_, err = sqlDB.Exec("DELETE FROM activity_address WHERE from_address = ?", addrA)
	require.NoError(t, err)
	for _, row := range migratedRows(t, sqlDB) {
		require.Equal(t, addrB, row.fromAddress, "deleting A cascades to A's rows only")
	}
}

// TestMigration0006Down goes back to PRIMARY KEY (global_index): rows whose global index is unique
// are kept, rows the old key cannot hold (a global index shared by two rows) are dropped
func TestMigration0006Down(t *testing.T) {
	dbPath := path.Join(t.TempDir(), "bridgetracker.sqlite")
	require.NoError(t, RunMigrations(dbPath))
	sqlDB, err := db.NewSQLiteDB(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	insertAddress(t, sqlDB, addrA)
	insertAddress(t, sqlDB, addrB)
	for _, row := range []struct {
		globalIndex, addr     string
		network, depositCount uint32
	}{{"7", addrA, 0, 7}, {"7", addrB, 0, 7}, {"7", addrA, 1, 7}, {"5", addrA, 0, 5}} {
		_, err := sqlDB.Exec(`INSERT INTO activity_bridge (global_index, from_address, schema_version,
			origin_network_id, deposit_count, destination_network, tx_hash, claim_status, tracker_claim_status,
			block_timestamp, created_at, updated_at, data) VALUES (?, ?, 1, ?, ?, 1, '0x', 'unclaimed', 'pending',
			0, 0, 0, '{}')`, row.globalIndex, row.addr, row.network, row.depositCount)
		require.NoError(t, err)
	}

	require.NoError(t, db.RunMigrationsDown(dbPath, all(), nil, len(all())-migrationIndex(t, "bridgetracker0006")))

	var globalIndexes []string
	rows, err := sqlDB.Query("SELECT global_index FROM activity_bridge")
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var gi string
		require.NoError(t, rows.Scan(&gi))
		globalIndexes = append(globalIndexes, gi)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"5"}, globalIndexes)
	_, err = sqlDB.Exec("SELECT deposit_count FROM activity_bridge")
	require.Error(t, err, "the column is gone")
}

// TestMigration0007BackfillsGlobalIndexSortKey verifies existing rows get the same gi_sort the
// store writes (domain.GlobalIndexSortKey) and the page index is created
func TestMigration0007BackfillsGlobalIndexSortKey(t *testing.T) {
	dbPath, sqlDB := openMigratedUpTo(t, "bridgetracker0007")
	insertAddress(t, sqlDB, addrA)
	globalIndexes := []string{"7", "007", "0", "18446744073709551616", "36893488147419103231", "not a number"}
	for i, gi := range globalIndexes {
		_, err := sqlDB.Exec(`INSERT INTO activity_bridge (global_index, from_address, schema_version,
			origin_network_id, deposit_count, destination_network, tx_hash, claim_status, tracker_claim_status,
			block_timestamp, created_at, updated_at, data) VALUES (?, ?, 1, 0, ?, 1, '0x', 'unclaimed', 'pending',
			0, 0, 0, '{}')`, gi, addrA, i)
		require.NoError(t, err)
	}
	require.NoError(t, sqlDB.Close())

	require.NoError(t, RunMigrations(dbPath))
	sqlDB, err := db.NewSQLiteDB(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	for _, gi := range globalIndexes {
		var giSort string
		require.NoError(t, sqlDB.QueryRow("SELECT gi_sort FROM activity_bridge WHERE global_index = ?", gi).
			Scan(&giSort))
		require.Len(t, giSort, domain.GlobalIndexSortWidth)
		require.Equal(t, domain.GlobalIndexSortKey(bridgeservicetypes.BigIntString(gi)), giSort, gi)
	}
	require.Contains(t, indexNames(t, sqlDB), "idx_activity_bridge_page")
	requireNoForeignKeyViolations(t, sqlDB)
}

// TestMigration0008DropsV1RevisionHashes verifies every stored revision hash (v1 scheme) is
// dropped, for the store to recompute it with the current one, and that going down drops them too
func TestMigration0008DropsV1RevisionHashes(t *testing.T) {
	dbPath, sqlDB := openMigratedUpTo(t, "bridgetracker0008")
	insertAddress(t, sqlDB, addrA)
	for i := range 3 {
		_, err := sqlDB.Exec(`INSERT INTO activity_bridge (global_index, from_address, schema_version,
			origin_network_id, deposit_count, destination_network, tx_hash, claim_status, tracker_claim_status,
			block_timestamp, created_at, updated_at, data, revision_hash) VALUES (?, ?, 1, 0, ?, 1, '0x', 'unclaimed',
			'pending', 0, 0, 0, '{}', ?)`, fmt.Sprint(i), addrA, i, make([]byte, 32))
		require.NoError(t, err)
	}
	countHashes := func() int {
		var n int
		require.NoError(t, sqlDB.QueryRow("SELECT COUNT(*) FROM activity_bridge WHERE revision_hash IS NOT NULL").
			Scan(&n))
		return n
	}
	require.Equal(t, 3, countHashes())

	require.NoError(t, RunMigrations(dbPath))
	require.Zero(t, countHashes())
	var rows int
	require.NoError(t, sqlDB.QueryRow("SELECT COUNT(*) FROM activity_bridge").Scan(&rows))
	require.Equal(t, 3, rows, "only the hashes are dropped")

	_, err := sqlDB.Exec("UPDATE activity_bridge SET revision_hash = x'01'")
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsDown(dbPath, all(), nil, len(all())-migrationIndex(t, "bridgetracker0008")))
	require.Zero(t, countHashes())
}

// TestGetUpTo checks GetUpTo cuts the list at lastID and fails loudly on an unknown ID instead of
// returning every migration
func TestGetUpTo(t *testing.T) {
	got := GetUpTo("bridgetracker0005")
	require.Len(t, got, migrationIndex(t, "bridgetracker0005")+1)
	require.Equal(t, "bridgetracker0005", got[len(got)-1].ID)
	require.Equal(t, all(), GetUpTo(all()[len(all())-1].ID))
	require.Panics(t, func() { GetUpTo("bridgetracker0005 ") })
	require.Panics(t, func() { GetUpTo("bridgetracker9999") })
}

// indexColumns is the ordered column list of every index of table (auto-indexes of the primary key
// excluded), by index name
func indexColumns(t *testing.T, sqlDB *sql.DB, table string) map[string][]string {
	t.Helper()
	rows, err := sqlDB.Query(
		"SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND sql IS NOT NULL", table)
	require.NoError(t, err)
	var names []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		names = append(names, name)
	}
	require.NoError(t, rows.Err())
	require.NoError(t, rows.Close())

	out := make(map[string][]string, len(names))
	for _, name := range names {
		cols, err := sqlDB.Query("SELECT name FROM pragma_index_info(?) ORDER BY seqno", name)
		require.NoError(t, err)
		for cols.Next() {
			var col string
			require.NoError(t, cols.Scan(&col))
			out[name] = append(out[name], col)
		}
		require.NoError(t, cols.Err())
		require.NoError(t, cols.Close())
	}
	return out
}

// activityAddressV9 is an activity_address row with every column of the pre-0010 schema
type activityAddressV9 struct {
	addr                                   string
	schemaVersion                          int
	updatedAt, lastAccess                  int64
	scanState, lastWarnings                []byte
	includeTracking, refreshed, generation int64
}

// activityBridgeV9 is an activity_bridge row with every column of the pre-0010 schema
type activityBridgeV9 struct {
	globalIndex, addr                               string
	network, depositCount, destinationNetwork       uint32
	txHash, claimStatus, trackerClaimStatus, giSort string
	blockTimestamp, createdAt, updatedAt            int64
	data, revisionHash                              []byte
}

func insertAddressV9(t *testing.T, sqlDB *sql.DB, r activityAddressV9) {
	t.Helper()
	_, err := sqlDB.Exec(`INSERT INTO activity_address (from_address, schema_version, updated_at, last_access,
		scan_state, include_tracking, last_warnings, refreshed, generation) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.addr, r.schemaVersion, r.updatedAt, r.lastAccess, r.scanState, r.includeTracking, r.lastWarnings,
		r.refreshed, r.generation)
	require.NoError(t, err)
}

func insertBridgeV9(t *testing.T, sqlDB *sql.DB, r activityBridgeV9) {
	t.Helper()
	_, err := sqlDB.Exec(`INSERT INTO activity_bridge (global_index, from_address, schema_version,
		origin_network_id, deposit_count, destination_network, tx_hash, claim_status, tracker_claim_status,
		block_timestamp, created_at, updated_at, data, revision_hash, gi_sort)
		VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.globalIndex, r.addr, r.network, r.depositCount, r.destinationNetwork, r.txHash, r.claimStatus,
		r.trackerClaimStatus, r.blockTimestamp, r.createdAt, r.updatedAt, r.data, r.revisionHash, r.giSort)
	require.NoError(t, err)
}

// addressRowsOfKind reads every activity_address row of kind ("" for the pre-0010 schema)
func addressRowsOfKind(t *testing.T, sqlDB *sql.DB, kind string) []activityAddressV9 {
	t.Helper()
	query := `SELECT from_address, schema_version, updated_at, last_access, scan_state, include_tracking,
		last_warnings, refreshed, generation FROM activity_address`
	var args []any
	if kind != "" {
		query += " WHERE lookup_kind = ?"
		args = append(args, kind)
	}
	rows, err := sqlDB.Query(query+" ORDER BY from_address", args...)
	require.NoError(t, err)
	defer rows.Close()
	var out []activityAddressV9
	for rows.Next() {
		var r activityAddressV9
		require.NoError(t, rows.Scan(&r.addr, &r.schemaVersion, &r.updatedAt, &r.lastAccess, &r.scanState,
			&r.includeTracking, &r.lastWarnings, &r.refreshed, &r.generation))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// bridgeRowsOfKind reads every activity_bridge row of kind ("" for the pre-0010 schema)
func bridgeRowsOfKind(t *testing.T, sqlDB *sql.DB, kind string) []activityBridgeV9 {
	t.Helper()
	query := `SELECT global_index, from_address, origin_network_id, deposit_count, destination_network, tx_hash,
		claim_status, tracker_claim_status, gi_sort, block_timestamp, created_at, updated_at, data, revision_hash
		FROM activity_bridge`
	var args []any
	if kind != "" {
		query += " WHERE lookup_kind = ?"
		args = append(args, kind)
	}
	rows, err := sqlDB.Query(query+" ORDER BY from_address, origin_network_id, deposit_count", args...)
	require.NoError(t, err)
	defer rows.Close()
	var out []activityBridgeV9
	for rows.Next() {
		var r activityBridgeV9
		require.NoError(t, rows.Scan(&r.globalIndex, &r.addr, &r.network, &r.depositCount, &r.destinationNetwork,
			&r.txHash, &r.claimStatus, &r.trackerClaimStatus, &r.giSort, &r.blockTimestamp, &r.createdAt,
			&r.updatedAt, &r.data, &r.revisionHash))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// v9Fixture is the pre-0010 content TestMigration0010AddsLookupKind seeds: two addresses with
// every column set to a non-default value, and their bridges
func v9Fixture() ([]activityAddressV9, []activityBridgeV9) {
	hash := make([]byte, 32)
	hash[0] = 9
	addresses := []activityAddressV9{
		{addr: addrA, schemaVersion: 1, updatedAt: 11, lastAccess: 12, scanState: []byte(`{"1":{"last_error":"x"}}`),
			lastWarnings: []byte(`[{"NetworkID":1,"Message":"down"}]`), includeTracking: 1, refreshed: 1, generation: 13},
		{addr: addrB, schemaVersion: 1, updatedAt: 21, lastAccess: 22, scanState: []byte(`{}`), generation: 23},
	}
	bridges := []activityBridgeV9{
		{globalIndex: "7", addr: addrA, network: 0, depositCount: 7, destinationNetwork: 1, txHash: "0xa7",
			claimStatus: "claimed", trackerClaimStatus: "claimed_finalized", giSort: "0007", blockTimestamp: 1,
			createdAt: 2, updatedAt: 3, data: []byte(`{"Bridge":{"deposit_count":7}}`), revisionHash: hash},
		{globalIndex: "8", addr: addrA, network: 1, depositCount: 8, destinationNetwork: 0, txHash: "0xa8",
			claimStatus: "unclaimed", trackerClaimStatus: "pending", giSort: "0008", blockTimestamp: 4,
			createdAt: 5, updatedAt: 6, data: []byte(`{}`)},
		{globalIndex: "7", addr: addrB, network: 0, depositCount: 7, destinationNetwork: 1, txHash: "0xb7",
			claimStatus: "unclaimed", trackerClaimStatus: "readyToClaim", giSort: "0007", blockTimestamp: 7,
			createdAt: 8, updatedAt: 9, data: []byte(`{}`), revisionHash: hash},
	}
	return addresses, bridges
}

// TestMigration0010AddsLookupKind seeds every column of activity_address/activity_bridge in the
// pre-0010 shape, upgrades, and checks every row survives unchanged as a "from" row, the indexes are
// all there with lookup_kind leading, the foreign key and its cascade work per (lookup_kind,
// from_address), and the new key admits the same address and bridge under the "txn_sender" kind
func TestMigration0010AddsLookupKind(t *testing.T) {
	dbPath, sqlDB := openMigratedUpTo(t, "bridgetracker0010")
	addresses, bridges := v9Fixture()
	for _, r := range addresses {
		insertAddressV9(t, sqlDB, r)
	}
	for _, r := range bridges {
		insertBridgeV9(t, sqlDB, r)
	}
	require.NoError(t, sqlDB.Close())

	require.NoError(t, db.RunMigrations(dbPath, all()[:migrationIndex(t, "bridgetracker0010")+1]))
	sqlDB, err := db.NewSQLiteDB(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	require.Equal(t, addresses, addressRowsOfKind(t, sqlDB, "from"), "every address row is now a from lookup")
	require.Equal(t, bridges, bridgeRowsOfKind(t, sqlDB, "from"), "every bridge row is now a from lookup")
	require.Empty(t, addressRowsOfKind(t, sqlDB, "txn_sender"))
	requireNoForeignKeyViolations(t, sqlDB)
	require.Equal(t, map[string][]string{
		"idx_activity_bridge_from_address_status":    {"lookup_kind", "from_address", "tracker_claim_status"},
		"idx_activity_bridge_from_address_timestamp": {"lookup_kind", "from_address", "block_timestamp"},
		"idx_activity_bridge_page": {"lookup_kind", "from_address", "created_at", "gi_sort", "origin_network_id",
			"deposit_count", "schema_version", "tracker_claim_status"},
	}, indexColumns(t, sqlDB, "activity_bridge"))
	require.Equal(t, map[string][]string{"idx_activity_address_last_access": {"last_access"}},
		indexColumns(t, sqlDB, "activity_address"))
	var leftovers int
	require.NoError(t, sqlDB.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'activity_%_0009'").Scan(&leftovers))
	require.Zero(t, leftovers, "the renamed old tables are gone")

	insertAddress := func(kind, addr string) error {
		_, err := sqlDB.Exec(`INSERT INTO activity_address (lookup_kind, from_address, schema_version, updated_at,
			last_access, scan_state) VALUES (?, ?, 1, 0, 0, '{}')`, kind, addr)
		return err
	}
	insertBridge := func(kind, addr string, depositCount uint32) error {
		_, err := sqlDB.Exec(`INSERT INTO activity_bridge (global_index, lookup_kind, from_address, schema_version,
			origin_network_id, deposit_count, destination_network, tx_hash, claim_status, tracker_claim_status,
			block_timestamp, created_at, updated_at, data) VALUES ('7', ?, ?, 1, 0, ?, 1, '0x', 'unclaimed',
			'pending', 0, 0, 0, '{}')`, kind, addr, depositCount)
		return err
	}
	require.Error(t, insertAddress("from", addrA), "one row per lookup kind and address")
	require.NoError(t, insertAddress("txn_sender", addrA), "the same address under the other lookup kind")
	require.NoError(t, insertBridge("txn_sender", addrA, 7), "the same bridge under the other lookup kind")
	require.Error(t, insertBridge("txn_sender", addrA, 7), "one row per owner and bridge")
	require.Error(t, insertBridge("txn_sender", addrB, 1), "the foreign key covers the lookup kind too")
	requireNoForeignKeyViolations(t, sqlDB)

	_, err = sqlDB.Exec("DELETE FROM activity_address WHERE lookup_kind = 'txn_sender' AND from_address = ?", addrA)
	require.NoError(t, err)
	require.Empty(t, bridgeRowsOfKind(t, sqlDB, "txn_sender"), "deleting an owner cascades to its own rows")
	require.Equal(t, bridges, bridgeRowsOfKind(t, sqlDB, "from"), "and only to its own rows")
	_, err = sqlDB.Exec("DELETE FROM activity_address WHERE lookup_kind = 'from' AND from_address = ?", addrA)
	require.NoError(t, err)
	require.Equal(t, bridges[2:], bridgeRowsOfKind(t, sqlDB, "from"))
}

// TestMigration0010Down goes back to one lookup per address: the "from" rows are kept with every
// column, the "txn_sender" ones are dropped, and the previous indexes and foreign key are back
func TestMigration0010Down(t *testing.T) {
	dbPath, sqlDB := openMigratedUpTo(t, "bridgetracker0010")
	addresses, bridges := v9Fixture()
	for _, r := range addresses {
		insertAddressV9(t, sqlDB, r)
	}
	for _, r := range bridges {
		insertBridgeV9(t, sqlDB, r)
	}
	require.NoError(t, db.RunMigrations(dbPath, all()[:migrationIndex(t, "bridgetracker0010")+1]))
	_, err := sqlDB.Exec(`INSERT INTO activity_address (lookup_kind, from_address, schema_version, updated_at,
		last_access, scan_state) VALUES ('txn_sender', ?, 1, 0, 0, '{}')`, addrA)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`INSERT INTO activity_bridge (global_index, lookup_kind, from_address, schema_version,
		origin_network_id, deposit_count, destination_network, tx_hash, claim_status, tracker_claim_status,
		block_timestamp, created_at, updated_at, data) VALUES ('7', 'txn_sender', ?, 1, 0, 7, 1, '0x', 'unclaimed',
		'pending', 0, 0, 0, '{}')`, addrA)
	require.NoError(t, err)

	require.NoError(t, db.RunMigrationsDown(dbPath, all(), nil, len(all())-migrationIndex(t, "bridgetracker0010")))

	require.Equal(t, addresses, addressRowsOfKind(t, sqlDB, ""), "only the from rows are kept, unchanged")
	require.Equal(t, bridges, bridgeRowsOfKind(t, sqlDB, ""))
	_, err = sqlDB.Exec("SELECT lookup_kind FROM activity_address")
	require.Error(t, err, "the column is gone")
	requireNoForeignKeyViolations(t, sqlDB)
	require.Equal(t, map[string][]string{
		"idx_activity_bridge_from_address_status":    {"from_address", "tracker_claim_status"},
		"idx_activity_bridge_from_address_timestamp": {"from_address", "block_timestamp"},
		"idx_activity_bridge_page": {"from_address", "created_at", "gi_sort", "origin_network_id", "deposit_count",
			"schema_version", "tracker_claim_status"},
	}, indexColumns(t, sqlDB, "activity_bridge"))
	_, err = sqlDB.Exec("DELETE FROM activity_address WHERE from_address = ?", addrA)
	require.NoError(t, err)
	require.Equal(t, bridges[2:], bridgeRowsOfKind(t, sqlDB, ""), "the cascade on from_address is back")
}
