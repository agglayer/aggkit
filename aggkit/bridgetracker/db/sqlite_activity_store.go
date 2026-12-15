package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	bridgeservicetypes "github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgetracker"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/db/migrations"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/finality"
	"github.com/agglayer/aggkit/aggkit/bridgetracker/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	aggkitdb "github.com/agglayer/aggkit/aggkit/db"
	"github.com/ethereum/go-ethereum/common"
	"github.com/russross/meddler"
)

// defaultMaxActivityAddresses mirrors bridgetracker.DefaultMaxActivityAddresses; kept in sync by
// hand, same reasoning as defaultMaxTrackedBridges
const defaultMaxActivityAddresses = 100_000

// activitySchemaVersion is the version of the Go shapes serialized into activity_address.
// scan_state and activity_bridge.data. Bumped whenever either shape changes in a way that
// would break decoding an older row — see trackedBridgeSchemaVersion's doc for the same idea
// applied to tracked_bridge; a stale row here is reset/discarded rather than decoded, exactly
// the same reasoning. A change of the SQL keys alone is not one: bridgetracker0010 added the
// owner's lookup_kind to both tables' keys and carried every row over as a "from" row, with the
// JSON shapes unchanged, so it kept this version and every cache written before it
const activitySchemaVersion = 1

// networkScanState is one network's entry in activity_address.scan_state: the last scan error
// for it, if any, so it survives across refreshes without touching bridges already cached from
// a previous successful scan of that same network (mirrors upsert's per-bridge failure
// handling, just for a whole network's scan). It is only ever updated on a failure — there is
// no reliable "this network just succeeded" signal from ActivityBridgeScanner.BridgesFrom today
// (it reports failed networks via ActivityWarning, but not which of the rest were actually
// attempted vs skipped), so LastErrorAt can go stale once a network recovers; treat it as "last
// known failure", not "current health"
type networkScanState struct {
	LastError   string `json:"last_error"`
	LastErrorAt int64  `json:"last_error_at"`
}

// activityAddressRow is the activity_address row shape (see migrations/bridgetracker0002.sql,
// bridgetracker0003.sql, bridgetracker0010.sql): one row per owner (see domain.ActivityOwner),
// keyed by (LookupKind, FromAddress)
type activityAddressRow struct {
	// LookupKind is the owner's domain.ActivityLookupKind: "from" or "txn_sender"
	LookupKind string `meddler:"lookup_kind"`
	// FromAddress is the owner's address: the from_address looked up for kind "from", the
	// txn_sender looked up for kind "txn_sender" (the column keeps its historical name)
	FromAddress   string `meddler:"from_address"`
	SchemaVersion int    `meddler:"schema_version"`
	UpdatedAt     int64  `meddler:"updated_at"`
	LastAccess    int64  `meddler:"last_access"`
	ScanState     []byte `meddler:"scan_state"`
	// IncludeTracking is the sticky includeTracking flag (see domain.ActivityQuerier.
	// GetActivity's doc): once set, every background refresh enriches still-unclaimed bridges
	// with their tracker snapshot
	IncludeTracking bool `meddler:"include_tracking"`
	// LastWarnings is the JSON-encoded []domain.ActivityWarning the last background refresh
	// reported, or NULL if nothing has refreshed yet or the last refresh reported none. Messages
	// are stored verbatim, backend URLs included, exactly as they were logged: this column is
	// operator-facing, and redaction happens where the value becomes client-facing, when the wire
	// ActivityWarningItem is marshalled (see api.ActivityWarningItem.MarshalJSON)
	LastWarnings []byte `meddler:"last_warnings"`
	// Refreshed is set once RefreshAddress has completed at least once for this address
	// (successful or not) — RegisterAndAwait's ready return value
	Refreshed bool `meddler:"refreshed"`
	// Generation changes every time this row is (re)created from scratch — see registerAddress
	// and RefreshAddress's own doc for why: it lets a refresh started against one registration
	// tell that a later flush_cache + re-register replaced the row out from under it, instead of
	// stamping refreshed=1 (and implicitly signalling readiness) for a registration it never
	// actually refreshed
	Generation int64 `meddler:"generation"`
}

func (row *activityAddressRow) staleSchema() bool {
	return row.SchemaVersion != activitySchemaVersion
}

// decodeScanState unmarshals an activity_address row's scan_state column
func decodeScanState(raw []byte) (map[uint32]networkScanState, error) {
	scanState := make(map[uint32]networkScanState)
	if len(raw) == 0 {
		return scanState, nil
	}
	if err := json.Unmarshal(raw, &scanState); err != nil {
		return nil, fmt.Errorf("decoding activity scan_state: %w", err)
	}
	return scanState, nil
}

// decodeWarnings unmarshals an activity_address row's last_warnings column. Messages are
// returned exactly as stored, backend URLs included - they are operator-facing here (logs, the
// store itself) and are redacted only where they become client-facing, when the wire
// ActivityWarningItem is marshalled (see api.ActivityWarningItem.MarshalJSON).
func decodeWarnings(raw []byte) ([]domain.ActivityWarning, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var warnings []domain.ActivityWarning
	if err := json.Unmarshal(raw, &warnings); err != nil {
		return nil, fmt.Errorf("decoding activity last_warnings: %w", err)
	}
	return warnings, nil
}

// encodeWarnings marshals warnings for storage in last_warnings; an empty/nil slice encodes to
// nil (NULL column) rather than the literal "[]", so an owner that has never had a warning
// and one whose warnings just cleared look identical
func encodeWarnings(warnings []domain.ActivityWarning) ([]byte, error) {
	if len(warnings) == 0 {
		return nil, nil
	}
	return json.Marshal(warnings)
}

// activityBridgeRow is the activity_bridge row shape (see migrations/bridgetracker0002.sql,
// bridgetracker0005.sql, bridgetracker0006.sql, bridgetracker0010.sql). A row is keyed by its owner
// and its bridge: (LookupKind, FromAddress, OriginNetworkID, DepositCount) — see key; GlobalIndex is
// a plain column, since two different bridges can share one (see domain.BridgeKey)
type activityBridgeRow struct {
	GlobalIndex        string `meddler:"global_index"`
	LookupKind         string `meddler:"lookup_kind"`
	FromAddress        string `meddler:"from_address"`
	SchemaVersion      int    `meddler:"schema_version"`
	OriginNetworkID    uint32 `meddler:"origin_network_id"`
	DepositCount       uint32 `meddler:"deposit_count"`
	DestinationNetwork uint32 `meddler:"destination_network"`
	TxHash             string `meddler:"tx_hash"`
	ClaimStatus        string `meddler:"claim_status"`
	TrackerClaimStatus string `meddler:"tracker_claim_status"`
	BlockTimestamp     int64  `meddler:"block_timestamp"`
	CreatedAt          int64  `meddler:"created_at"` // unix nanoseconds, to round-trip time.Time exactly
	UpdatedAt          int64  `meddler:"updated_at"` // unix nanoseconds, to round-trip time.Time exactly
	Data               []byte `meddler:"data"`
	// RevisionHash is domain.HashActivityEntry of the entry this row holds (32 bytes), written
	// together with it; nil for a row written before bridgetracker0005 (see revisionHash)
	RevisionHash []byte `meddler:"revision_hash"`
	// GISort is domain.GlobalIndexSortKey(GlobalIndex): the column GetActivity orders and pages by
	// (see bridgetracker0007.sql)
	GISort string `meddler:"gi_sort"`
}

func (row *activityBridgeRow) staleSchema() bool {
	return row.SchemaVersion != activitySchemaVersion
}

// key is the domain.BridgeKey of the bridge row holds, within its owner (LookupKind, FromAddress)
func (row *activityBridgeRow) key() domain.BridgeKey {
	return domain.BridgeKey{NetworkID: row.OriginNetworkID, DepositCount: row.DepositCount}
}

// activityTrackingSnapshot is the JSON shape of ActivityEntry.Tracking persisted inside
// activityBridgeData.Tracking: TrackingData's own fields are private, so it is decomposed into
// its tx/steps parts exactly like trackedBridgeData does for tracked_bridge, and rebuilt via
// domain.NewTrackingData on read — TrackingData.ID() is not stored, since it is always the
// bridge's own origin network/tx hash/log index, already available as this row's
// OriginNetworkID/TxHash and its Bridge's BlockPos (see domain.BridgeTrackingID)
type activityTrackingSnapshot struct {
	Tx    domain.TrackingBridgeTx
	Steps []domain.BridgeStepPath
}

// activityBridgeData is what activityBridgeRow.Data holds, JSON-encoded: everything
// domain.ActivityEntry needs besides its indexed columns. Unlike before RefreshAddress and
// GetActivity were split into separate calls, Tracking is now persisted here too (see
// activityTrackingSnapshot) — it used to be sourced live from the in-memory result of the very
// same call that computed it, which no longer exists by the time GetActivity runs
//
// BridgeFinal/ClaimFinal/Finalized persist the entry's finality (see domain.ActivityEntry), so a
// restart in the middle of a non-final state resumes exactly where it was: a bridge already seen
// final is still handed to the scanner as final (and so never re-read), and a settled entry is
// never refreshed again. They are absent (false) in a row written before they existed, which
// only means that row is rechecked once more
type activityBridgeData struct {
	Bridge      *bridgeservicetypes.BridgeResponse
	Claim       *bridgeservicetypes.ClaimResponse
	Errors      map[string]string
	Source      domain.ActivitySourceKind
	Tracking    *activityTrackingSnapshot
	BridgeFinal bool `json:",omitempty"`
	ClaimFinal  bool `json:",omitempty"`
	Finalized   bool `json:",omitempty"`
}

// entry decodes row into the domain.ActivityEntry it represents, for use as the cached entry of a
// refresh (see bridgetracker.PlanActivityRefresh) and as GetActivity's result. data.Errors is
// returned exactly as stored, backend URLs included - it is operator-facing here and is redacted
// only where it becomes client-facing, when the wire ActivityItem is marshalled (see
// api.ActivityItem.MarshalJSON)
func (row *activityBridgeRow) entry() (*domain.ActivityEntry, error) {
	var data activityBridgeData
	if err := json.Unmarshal(row.Data, &data); err != nil {
		return nil, fmt.Errorf("decoding activity_bridge row %s of %s:%s: %w", row.key(), row.LookupKind, row.FromAddress,
			err)
	}
	entry := &domain.ActivityEntry{
		Bridge:             data.Bridge,
		BridgeNetworkID:    row.OriginNetworkID,
		Source:             data.Source,
		ClaimStatus:        parseClaimStatus(row.ClaimStatus),
		Claim:              data.Claim,
		TrackerClaimStatus: parseTrackerClaimStatus(row.TrackerClaimStatus),
		BridgeFinal:        data.BridgeFinal,
		ClaimFinal:         data.ClaimFinal,
		Finalized:          data.Finalized,
		Errors:             data.Errors,
		CreatedAt:          time.Unix(0, row.CreatedAt).UTC(),
		UpdatedAt:          time.Unix(0, row.UpdatedAt).UTC(),
	}
	if data.Tracking != nil {
		id := domain.TrackingID{NetworkID: row.OriginNetworkID, TxHash: common.HexToHash(row.TxHash)}
		if data.Bridge != nil {
			id = domain.BridgeTrackingID(row.OriginNetworkID, data.Bridge)
		}
		entry.Tracking = domain.NewTrackingData(id, data.Tracking.Tx, data.Tracking.Steps)
	}
	return entry, nil
}

// parseClaimStatus reverses types.ClaimStatus.String(); an unrecognized value (a row from a
// build that added a status this one doesn't know) falls back to Error rather than silently
// misreporting a bridge as unclaimed
func parseClaimStatus(s string) types.ClaimStatus {
	for _, status := range []types.ClaimStatus{
		types.ClaimStatusUnclaimed, types.ClaimStatusClaimed, types.ClaimStatusError,
	} {
		if status.String() == s {
			return status
		}
	}
	return types.ClaimStatusError
}

// parseTrackerClaimStatus reverses types.TrackerClaimStatus.String() (claimed_finalized
// included, see types.ParseTrackerClaimStatus), with the same unrecognized-value fallback as
// parseClaimStatus
func parseTrackerClaimStatus(s string) types.TrackerClaimStatus {
	status, err := types.ParseTrackerClaimStatus(s)
	if err != nil {
		return types.TrackerClaimStatusError
	}
	return status
}

// revisionHash is the row's contribution to its owner's revision: the stored revision_hash, or
// for a row with none (see backfillRevisionHashes), the hash recomputed from its data
func (row *activityBridgeRow) revisionHash() (domain.ActivityEntryHash, error) {
	var hash domain.ActivityEntryHash
	if len(row.RevisionHash) == len(hash) {
		copy(hash[:], row.RevisionHash)
		return hash, nil
	}
	entry, err := row.entry()
	if err != nil {
		return hash, err
	}
	return domain.HashActivityEntry(entry), nil
}

// revisionBackfillBatch is how many rows backfillRevisionHashes reads and updates per transaction
const revisionBackfillBatch = 500

// backfillRevisionHashes stores the revision hash of every current-schema activity_bridge row that
// has none: a row written before bridgetracker0005, or any row when bridgetracker0008 dropped the
// hashes of an older scheme. Otherwise GetActivityRevision would decode such a row on every
// request until it is written again — never, for a settled one. Rows are read in key order,
// revisionBackfillBatch at a time, so memory stays bounded; a row whose data cannot be decoded is
// left as it is (and logged): GetActivityRevision reports it as it always did
func backfillRevisionHashes(sqlDB *sql.DB, logger aggkitcommon.Logger) error {
	type rowKey struct {
		kind, addr            string
		network, depositCount uint32
	}
	var after rowKey
	filled, undecodable := 0, 0
	for {
		var rows []*activityBridgeRow
		if err := meddler.QueryAll(sqlDB, &rows,
			`SELECT * FROM activity_bridge
			  WHERE revision_hash IS NULL AND schema_version = ?
			    AND (lookup_kind, from_address, origin_network_id, deposit_count) > (?, ?, ?, ?)
			  ORDER BY lookup_kind, from_address, origin_network_id, deposit_count LIMIT ?`,
			activitySchemaVersion, after.kind, after.addr, after.network, after.depositCount,
			revisionBackfillBatch); err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		tx, err := sqlDB.Begin()
		if err != nil {
			return err
		}
		for _, row := range rows {
			entry, err := row.entry()
			if err != nil {
				undecodable++
				logger.Warnf("activity: cannot compute the revision hash of activity_bridge row %s of %s:%s: %v",
					row.key(), row.LookupKind, row.FromAddress, err)
				continue
			}
			hash := domain.HashActivityEntry(entry)
			if _, err := tx.Exec(`UPDATE activity_bridge SET revision_hash = ?
				WHERE lookup_kind = ? AND from_address = ? AND origin_network_id = ? AND deposit_count = ?
				  AND revision_hash IS NULL`,
				hash[:], row.LookupKind, row.FromAddress, row.OriginNetworkID, row.DepositCount); err != nil {
				_ = tx.Rollback()
				return err
			}
			filled++
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		last := rows[len(rows)-1]
		after = rowKey{
			kind: last.LookupKind, addr: last.FromAddress, network: last.OriginNetworkID, depositCount: last.DepositCount,
		}
	}
	if filled > 0 || undecodable > 0 {
		logger.Infof("activity: stored the revision hash of %d activity_bridge rows (%d undecodable)",
			filled, undecodable)
	}
	return nil
}

// sqliteActivityStore is the SQLite-backed implementation of domain.ActivityRegistry: it
// mirrors bridgetracker's in-memory ActivityCache (same scan/refresh logic against
// scanner/claims/supervised) but persists the per-owner scan state and per-bridge cache to
// SQLite instead of in-process maps, so both survive a restart instead of re-scanning/
// re-checking every bridge's claim state from scratch.
//
// The wait/trigger plumbing behind RegisterAndAwait (waiters, trigger) is, like sqliteRegistry's
// own subscribers/trigger, inherently local to whichever instance holds the blocked
// goroutine/channel: only the cached data itself is persisted.
//
// Safe for concurrent use (every mutation is a self-contained SQL statement; SQLite itself
// serializes writers).
type sqliteActivityStore struct {
	db        *sql.DB
	scanner   domain.ActivityBridgeScanner
	refresher *bridgetracker.ActivityEntryRefresher
	logger    aggkitcommon.Logger

	// now is the clock updated_at/last_access is stamped with, injectable for tests
	now func() time.Time

	// countMu guards numAddresses, the in-memory mirror of activity_address's row count (one row
	// per owner, so it counts owners, not distinct addresses) — mirrors
	// sqliteRegistry.countMu/numEntries
	countMu      sync.Mutex
	numAddresses int

	// trigger carries the owners of freshly registered entries out to ActivityEngine
	// (see Triggers), mirroring sqliteRegistry.trigger
	trigger chan domain.ActivityOwner

	// subMu guards waiters, and also serializes registerAddress's "insert row, then register
	// the caller as a waiter, then signal the trigger" ordering in RegisterAndAwait — so a
	// caller can never miss the notification its own registration provokes
	subMu   sync.Mutex
	waiters map[domain.ActivityOwner]map[chan struct{}]struct{}

	// revisions caches each owner's revision between writes to its rows (see
	// GetActivityRevision); every write path below invalidates it
	revisions *activityRevisionCache
}

// compile-time check: the SQLite adapter fulfils the full port
var _ domain.ActivityRegistry = (*sqliteActivityStore)(nil)

// compile-time check: the SQLite adapter serves the per-owner revision
var _ domain.ActivityRevisionReader = (*sqliteActivityStore)(nil)

// NewSQLiteActivityStore returns a domain.ActivityRegistry backed by a SQLite database at
// dbPath, creating the file and running its migrations if it does not exist yet. dbPath may
// (and typically does) point at the same file bridgetracker/db.NewSQLiteRegistry uses — every
// migration in this package is always applied together, regardless of which store is
// constructed first (see migrations.RunMigrations). resolver decides whether a bridge or claim
// is final (nil: nothing is ever final), exactly as for bridgetracker.NewActivityCache. Idle
// eviction is entirely driven by whoever wires an ActivityEngine over the returned store (see
// ActivityEngineConfig.IdleTimeout, PruneIdle) — this constructor has no idleTimeout of its own
// to fall back to
func NewSQLiteActivityStore(
	dbPath string, scanner domain.ActivityBridgeScanner, claims domain.ActivityClaimChecker,
	supervised domain.SupervisedStore, resolver finality.Resolver, logger aggkitcommon.Logger,
) (domain.ActivityRegistry, error) {
	if err := migrations.RunMigrations(dbPath); err != nil {
		return nil, fmt.Errorf("running bridgetracker migrations on %s: %w", dbPath, err)
	}
	sqlDB, err := aggkitdb.NewSQLiteDB(dbPath)
	if err != nil {
		return nil, fmt.Errorf("opening bridgetracker db %s: %w", dbPath, err)
	}

	var numAddresses int
	if err := sqlDB.QueryRow("SELECT COUNT(*) FROM activity_address").Scan(&numAddresses); err != nil {
		return nil, fmt.Errorf("counting activity_address rows: %w", err)
	}
	if err := backfillRevisionHashes(sqlDB, logger); err != nil {
		return nil, fmt.Errorf("backfilling activity revision hashes: %w", err)
	}

	return &sqliteActivityStore{
		db:           sqlDB,
		scanner:      scanner,
		refresher:    bridgetracker.NewActivityEntryRefresher(claims, supervised, resolver, logger),
		logger:       logger,
		now:          time.Now,
		numAddresses: numAddresses,
		trigger:      make(chan domain.ActivityOwner, triggerBufferSize),
		revisions:    newActivityRevisionCache(),
		waiters:      make(map[domain.ActivityOwner]map[chan struct{}]struct{}),
	}, nil
}

// Close releases the underlying DB connection. Not part of domain.ActivityRegistry: callers
// that construct a sqliteActivityStore via NewSQLiteActivityStore own the returned value's
// lifetime
func (s *sqliteActivityStore) Close() error {
	return s.db.Close()
}

// contextQuerier is what contextDB runs statements on: a *sql.DB, or a *sql.Conn holding a read
// transaction (see readSnapshot)
type contextQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// contextDB is the meddler.DB of a *sql.DB (or *sql.Conn) that runs every statement under ctx, so
// a cancelled ctx (a client gone away) stops the query and returns context.Canceled
type contextDB struct {
	ctx context.Context //nolint:containedctx // bound to one call, never stored past it
	db  contextQuerier
}

func (c contextDB) Exec(query string, args ...any) (sql.Result, error) {
	return c.db.ExecContext(c.ctx, query, args...)
}

func (c contextDB) Query(query string, args ...any) (*sql.Rows, error) {
	return c.db.QueryContext(c.ctx, query, args...)
}

func (c contextDB) QueryRow(query string, args ...any) *sql.Row {
	return c.db.QueryRowContext(c.ctx, query, args...)
}

// readSnapshot runs read on one connection inside a deferred read transaction: every statement
// read runs sees the same snapshot of the database (SQLite in WAL mode keeps a read transaction's
// snapshot from its first read until it ends), whatever is committed meanwhile, without taking the
// write lock — a refresh writing at the same time is neither blocked nor seen. The transaction is
// opened explicitly (BEGIN DEFERRED): sql.DB.BeginTx would open it IMMEDIATE (the _txlock of
// aggkitdb.NewSQLiteDB), taking the write lock for a read. It is always rolled back (nothing is
// written), also when ctx is cancelled, so the connection goes back to the pool with no
// transaction open
func (s *sqliteActivityStore) readSnapshot(ctx context.Context, read func(q contextQuerier) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return err
	}
	readErr := read(conn)
	if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil {
		// never hand back to the pool a connection that may still hold the transaction
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		if readErr == nil {
			readErr = fmt.Errorf("ending read transaction: %w", err)
		}
	}
	return readErr
}

// ownerKey is the (lookup_kind, from_address) pair owner's rows are stored under
func ownerKey(owner domain.ActivityOwner) (kind, addr string) {
	return string(owner.Kind), owner.Address.Hex()
}

// selectAddressRow returns owner's row, or db.ErrNotFound if there is none
func (s *sqliteActivityStore) selectAddressRow(owner domain.ActivityOwner) (*activityAddressRow, error) {
	return s.selectAddressRowContext(context.Background(), owner)
}

// selectAddressRowContext is selectAddressRow under ctx
func (s *sqliteActivityStore) selectAddressRowContext(
	ctx context.Context, owner domain.ActivityOwner,
) (*activityAddressRow, error) {
	kind, addr := ownerKey(owner)
	var row activityAddressRow
	err := meddler.QueryRow(contextDB{ctx: ctx, db: s.db}, &row,
		"SELECT * FROM activity_address WHERE lookup_kind = ? AND from_address = ?", kind, addr)
	if err != nil {
		return nil, aggkitdb.ReturnErrNotFound(err)
	}
	return &row, nil
}

// registerAddress ensures owner has a current-schema activity_address row, stamping last_access
// with now: creates one if missing or stale-schema (subject to defaultMaxActivityAddresses,
// only for a genuinely new owner — a stale-schema row already counted), or otherwise just
// touches last_access. created reports whether this call is the one that (re)registered it, so
// RegisterAndAwait knows whether to wake ActivityEngine and wait for a refresh
func (s *sqliteActivityStore) registerAddress(owner domain.ActivityOwner, now time.Time) (created bool, err error) {
	kind, addr := ownerKey(owner)
	row, err := s.selectAddressRow(owner)
	if err != nil && !errors.Is(err, aggkitdb.ErrNotFound) {
		return false, err
	}
	isNew := errors.Is(err, aggkitdb.ErrNotFound)
	if !isNew && !row.staleSchema() {
		_, err = s.db.Exec("UPDATE activity_address SET last_access = ? WHERE lookup_kind = ? AND from_address = ?",
			now.Unix(), kind, addr)
		return false, err
	}

	emptyScanState, merr := json.Marshal(map[uint32]networkScanState{})
	if merr != nil {
		return false, merr
	}
	// generation changes on every (re)creation of this row (see activityAddressRow.Generation's
	// doc); a nanosecond timestamp is unique enough between any two registrations of the same
	// address without needing a shared counter or an extra round trip
	generation := now.UnixNano()

	if !isNew {
		// A stale-schema row already exists and already counts toward numAddresses: overwrite
		// it in place, no capacity check or count bookkeeping involved. This is still a genuine
		// (re)registration — created must be true, exactly like the isNew INSERT path below, so
		// RegisterAndAwait wakes ActivityEngine and waits for the resulting refresh instead of
		// answering not-ready with nothing scheduled to change that
		_, err = s.db.Exec(
			`UPDATE activity_address SET
				schema_version = ?, updated_at = ?, last_access = ?, scan_state = ?,
				include_tracking = 0, last_warnings = NULL, refreshed = 0, generation = ?
			 WHERE lookup_kind = ? AND from_address = ?`,
			activitySchemaVersion, now.Unix(), now.Unix(), emptyScanState, generation, kind, addr,
		)
		return true, err
	}

	// isNew: reserve a capacity slot and insert under countMu, so two concurrent
	// registerAddress calls racing on the very same brand-new owner can't both observe
	// aggkitdb.ErrNotFound above and both increment numAddresses — a plain INSERT ((lookup_kind,
	// from_address) is the primary key) means only the call that actually creates the row
	// succeeds; the loser falls through to the race check below instead of double-counting
	// (mirrors sqliteRegistry.create's same race)
	s.countMu.Lock()
	if s.numAddresses >= defaultMaxActivityAddresses {
		s.countMu.Unlock()
		return false, domain.ErrActivityRegistryFull
	}
	_, insertErr := s.db.Exec(
		`INSERT INTO activity_address
			(lookup_kind, from_address, schema_version, updated_at, last_access, scan_state, include_tracking,
			 last_warnings, refreshed, generation)
		 VALUES (?, ?, ?, ?, ?, ?, 0, NULL, 0, ?)`,
		kind, addr, activitySchemaVersion, now.Unix(), now.Unix(), emptyScanState, generation,
	)
	if insertErr == nil {
		s.numAddresses++
		s.countMu.Unlock()
		return true, nil
	}
	s.countMu.Unlock()

	// Lost the race against a concurrent registerAddress for the same owner, or hit a genuine
	// DB error: either way, check whether the row exists now before deciding which
	if _, selErr := s.selectAddressRow(owner); selErr != nil {
		return false, fmt.Errorf("registering activity owner %s: %w", owner, insertErr)
	}
	return false, nil
}

// RegisterAndAwait implements domain.ActivitySupervisedStore. On an already-registered owner
// it behaves like a plain touch: no trigger, no wait, ready reports its current refreshed
// column. On a newly registered owner it wakes ActivityEngine (see signalTrigger/Triggers)
// and waits up to timeout for that first refresh to complete, reporting whether it actually did
// (ready) or timeout elapsed first with nothing to show yet. includeTracking, when true, sets
// the sticky include_tracking flag before signalling the trigger — not just on a later
// GetActivity call — so even the very first triggered refresh (the one a caller with timeout > 0
// blocks on) already enriches tracking, instead of the flag only taking effect on the refresh
// after that
func (s *sqliteActivityStore) RegisterAndAwait(
	owner domain.ActivityOwner, includeTracking bool, timeout time.Duration,
) (bool, error) {
	if !owner.Kind.Valid() {
		return false, fmt.Errorf("registering activity owner %s: unknown lookup kind %q", owner, owner.Kind)
	}
	created, err := s.registerAddress(owner, s.now())
	if err != nil {
		if errors.Is(err, domain.ErrActivityRegistryFull) {
			return false, err
		}
		return false, fmt.Errorf("registering activity owner %s: %w", owner, err)
	}
	if includeTracking {
		if err := s.setIncludeTracking(context.Background(), owner); err != nil {
			return false, fmt.Errorf("setting include_tracking for %s: %w", owner, err)
		}
	}
	if !created {
		return s.isRefreshed(owner), nil
	}
	if timeout <= 0 {
		s.signalTrigger(owner)
		return false, nil
	}

	s.subMu.Lock()
	ch := make(chan struct{})
	s.addWaiterLocked(owner, ch)
	s.subMu.Unlock()
	s.signalTrigger(owner)

	defer s.removeWaiter(owner, ch)

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	}
	return s.isRefreshed(owner), nil
}

// isRefreshed reports whether owner's row currently has its refreshed column set; false for a
// missing row (defensive — should not happen given the caller always just registered it)
func (s *sqliteActivityStore) isRefreshed(owner domain.ActivityOwner) bool {
	row, err := s.selectAddressRow(owner)
	if err != nil {
		return false
	}
	return row.Refreshed
}

// addWaiterLocked registers ch as a waiter for owner's next refresh. Callers must hold subMu
func (s *sqliteActivityStore) addWaiterLocked(owner domain.ActivityOwner, ch chan struct{}) {
	waiters, ok := s.waiters[owner]
	if !ok {
		waiters = make(map[chan struct{}]struct{})
		s.waiters[owner] = waiters
	}
	waiters[ch] = struct{}{}
}

// removeWaiter unregisters ch, dropping owner's waiter set entirely once empty
func (s *sqliteActivityStore) removeWaiter(owner domain.ActivityOwner, ch chan struct{}) {
	s.subMu.Lock()
	defer s.subMu.Unlock()

	waiters, ok := s.waiters[owner]
	if !ok {
		return
	}
	delete(waiters, ch)
	if len(waiters) == 0 {
		delete(s.waiters, owner)
	}
}

// notifyWaiters wakes every RegisterAndAwait call currently blocked on owner
func (s *sqliteActivityStore) notifyWaiters(owner domain.ActivityOwner) {
	s.subMu.Lock()
	defer s.subMu.Unlock()

	for ch := range s.waiters[owner] {
		close(ch)
	}
	delete(s.waiters, owner)
}

// markRefreshed stamps owner's activity_address row as having completed at least one background
// refresh (successful or not) — read back by RegisterAndAwait/isRefreshed to decide whether the
// address is ready to answer, or the client should be told to retry later (see
// activityCommand.Execute's 503 + Retry-After). generation must be whatever RefreshAddress read
// from the row before doing any work: the UPDATE only takes effect if the row is still on that
// same generation, so a refresh started against one registration can never stamp refreshed=1 for
// a *later* registration of the same address that replaced it mid-flight (flush_cache + re-
// register, or a stale-schema reset — see registerAddress/activityAddressRow.Generation) — that
// later registration gets its own, separate refresh and its own generation-gated markRefreshed
// call. A no-op if the row is missing or already on a different generation; a write failure is
// logged, not propagated, same as registerAddress's own best-effort bookkeeping writes
func (s *sqliteActivityStore) markRefreshed(owner domain.ActivityOwner, generation int64) {
	kind, addr := ownerKey(owner)
	if _, err := s.db.Exec(
		"UPDATE activity_address SET refreshed = 1 WHERE lookup_kind = ? AND from_address = ? AND generation = ?",
		kind, addr, generation,
	); err != nil {
		s.logger.Warnf("bridgetracker: marking activity owner %s refreshed: %v", owner, err)
	}
}

// setIncludeTracking sets owner's sticky include_tracking flag, if not already set — used both by
// RegisterAndAwait (so even the very first triggered refresh sees it) and GetActivity (for a
// caller that only asks for tracking on a later request)
func (s *sqliteActivityStore) setIncludeTracking(ctx context.Context, owner domain.ActivityOwner) error {
	kind, addr := ownerKey(owner)
	_, err := s.db.ExecContext(ctx,
		`UPDATE activity_address SET include_tracking = 1
		  WHERE lookup_kind = ? AND from_address = ? AND include_tracking = 0`, kind, addr,
	)
	return err
}

// signalTrigger notifies ActivityEngine that owner was just registered. It never blocks:
// a full buffer just means this owner waits for the next regular poll tick like before
func (s *sqliteActivityStore) signalTrigger(owner domain.ActivityOwner) {
	select {
	case s.trigger <- owner:
	default:
	}
}

// Triggers implements domain.ActivityTriggerable
func (s *sqliteActivityStore) Triggers() <-chan domain.ActivityOwner {
	return s.trigger
}

// GetActiveAddresses implements domain.ActivitySupervisedStore: every currently supervised
// owner, of both lookup kinds, for ActivityEngine's poll tick to iterate
func (s *sqliteActivityStore) GetActiveAddresses() ([]domain.ActivityOwner, error) {
	rows, err := s.db.Query("SELECT lookup_kind, from_address FROM activity_address")
	if err != nil {
		return nil, fmt.Errorf("listing active activity owners: %w", err)
	}
	defer rows.Close()

	var owners []domain.ActivityOwner
	for rows.Next() {
		var kind, addr string
		if err := rows.Scan(&kind, &addr); err != nil {
			return nil, fmt.Errorf("scanning activity_address row: %w", err)
		}
		owners = append(owners, domain.ActivityOwner{
			Kind: domain.ActivityLookupKind(kind), Address: common.HexToAddress(addr),
		})
	}
	return owners, rows.Err()
}

// PruneIdle implements domain.ActivitySupervisedStore: it deletes every activity_address (and,
// via ON DELETE CASCADE, its activity_bridge rows) whose last_access is before olderThan,
// returning how many owners were forgotten (each lookup kind of an address is its own row, aged by
// its own last_access). This is the real retention sweep that used to be
// sweepIdle's no-op (see issue #1822) — now driven by ActivityEngine's own poll tick instead of
// a sweep-on-every-request. An owner with an in-flight RegisterAndAwait waiter is never pruned
// even if it is idle by olderThan, mirroring ActivityCache.PruneIdle's own "len(cache.waiters) ==
// 0" guard: without it, a request blocked waiting for a first refresh could have its row deleted
// out from under it (see subMu/waiters), landing RefreshAddress's ErrNotFound no-op and forcing
// the caller to burn its whole timeout before 503ing, instead of the two implementations of the
// same port agreeing on whether a waiter protects a row
func (s *sqliteActivityStore) PruneIdle(olderThan time.Time) (int, error) {
	s.subMu.Lock()
	excluded := make([]domain.ActivityOwner, 0, len(s.waiters))
	for owner := range s.waiters {
		excluded = append(excluded, owner)
	}
	s.subMu.Unlock()

	query := "DELETE FROM activity_address WHERE last_access < ?"
	args := make([]any, 0, 2*len(excluded)+1) // two values (kind, address) per excluded owner
	args = append(args, olderThan.Unix())
	if len(excluded) > 0 {
		query += " AND (lookup_kind, from_address) NOT IN (VALUES " +
			strings.TrimSuffix(strings.Repeat("(?, ?),", len(excluded)), ",") + ")"
		for _, owner := range excluded {
			kind, addr := ownerKey(owner)
			args = append(args, kind, addr)
		}
	}

	res, err := s.db.Exec(query, args...)
	s.revisions.reset() // which owners went is not known: drop every cached revision
	if err != nil {
		return 0, fmt.Errorf("pruning idle activity addresses: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("counting pruned activity addresses: %w", err)
	}
	if affected > 0 {
		s.countMu.Lock()
		s.numAddresses -= int(affected)
		s.countMu.Unlock()
	}
	return int(affected), nil
}

// RefreshAddress implements domain.ActivitySupervisedStore, mirroring ActivityCache.
// RefreshAddress: it scans owner's bridges (new ones plus a fresh read of every non-final
// one, see domain.ActivityBridgeScanner.BridgesFrom), merges the result into the stored rows (see
// bridgetracker.PlanActivityRefresh: corrections overwrite, invalidated non-final entries are
// deleted, every entry not settled yet is rechecked through bridgetracker.ActivityEntryRefresher),
// records the scan's warnings, and finally wakes every RegisterAndAwait call currently blocked on
// owner. A failed scan still rechecks the stored entries (keeping them all) before the error
// is returned. Only ever called by ActivityEngine. A missing owner row (not currently
// registered — e.g. a claim-change nudge for a lookup nobody asked for) is a silent no-op — the
// regular tick already only iterates GetActiveAddresses
func (s *sqliteActivityStore) RefreshAddress(ctx context.Context, owner domain.ActivityOwner) error {
	kind, addr := ownerKey(owner)
	defer s.notifyWaiters(owner)

	addrRow, err := s.selectAddressRow(owner)
	if err != nil {
		if errors.Is(err, aggkitdb.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("loading activity owner %s: %w", owner, err)
	}
	// generation is captured now, before any work: markRefreshed below only takes effect if the
	// row is still on this same generation once the refresh finishes (see its own doc) — a
	// flush_cache + re-register (or a stale-schema reset) racing with this call replaces the row
	// with a new generation, and that later registration's own refresh must be the one to mark it
	// ready, not this one finishing late against data that already predates it
	generation := addrRow.Generation
	defer s.markRefreshed(owner, generation)

	includeTracking := addrRow.IncludeTracking

	cached, err := s.cachedEntries(owner)
	if err != nil {
		return fmt.Errorf("listing cached bridges for %s: %w", owner, err)
	}
	// A stale-schema row is deliberately excluded from known too (see cachedEntries): otherwise
	// the scanner's own dedup would treat it as already seen and never return it again, leaving
	// it neither refreshed nor ever overwritten
	known := make(map[domain.BridgeKey]domain.KnownBridge, len(cached))
	for key, entry := range cached {
		known[key] = bridgetracker.KnownBridgeOf(entry)
	}

	found, invalidated, warnings, scanErr := s.scanner.BridgesFrom(ctx, owner, known)
	if scanErr != nil {
		// nothing the failed scan returned can be trusted: keep every entry, just recheck them
		found, invalidated = nil, nil
	}
	plan := bridgetracker.PlanActivityRefresh(cached, found, invalidated)
	if err := s.forgetBridges(owner, plan.Removed); err != nil {
		return fmt.Errorf("forgetting invalidated bridges for %s: %w", owner, err)
	}
	for _, work := range plan.Items {
		entry := s.refresher.Refresh(ctx, work.Item, work.Existing, includeTracking, s.now())
		if err := s.saveBridgeRow(owner, work.Item, entry); err != nil {
			return err
		}
	}
	if scanErr != nil {
		return fmt.Errorf("scanning bridges of %s: %w", owner, scanErr)
	}

	if err := s.recordScanWarnings(owner, warnings, s.now()); err != nil {
		return fmt.Errorf("recording scan warnings for %s: %w", owner, err)
	}
	lastWarnings, err := encodeWarnings(warnings)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(
		"UPDATE activity_address SET last_warnings = ? WHERE lookup_kind = ? AND from_address = ?",
		lastWarnings, kind, addr,
	); err != nil {
		return fmt.Errorf("recording last_warnings for %s: %w", owner, err)
	}
	return nil
}

// cachedEntries decodes every current-schema activity_bridge row of owner, keyed by
// domain.BridgeKey (stale-schema rows are skipped: they are neither served nor refreshed, only
// overwritten once the scanner reports the bridge again, see activitySchemaVersion)
func (s *sqliteActivityStore) cachedEntries(
	owner domain.ActivityOwner,
) (map[domain.BridgeKey]*domain.ActivityEntry, error) {
	rows, err := s.bridgeRows(owner)
	if err != nil {
		return nil, err
	}
	cached := make(map[domain.BridgeKey]*domain.ActivityEntry, len(rows))
	for _, row := range rows {
		if row.staleSchema() {
			continue
		}
		entry, err := row.entry()
		if err != nil {
			return nil, err
		}
		cached[row.key()] = entry
	}
	return cached, nil
}

// bridgeRows returns every activity_bridge row cached for owner
func (s *sqliteActivityStore) bridgeRows(owner domain.ActivityOwner) ([]*activityBridgeRow, error) {
	kind, addr := ownerKey(owner)
	var rows []*activityBridgeRow
	if err := meddler.QueryAll(s.db, &rows,
		"SELECT * FROM activity_bridge WHERE lookup_kind = ? AND from_address = ?", kind, addr); err != nil {
		return nil, err
	}
	return rows, nil
}

// forgetBridges deletes owner's activity_bridge rows of keys — the invalidated bridges
// bridgetracker.PlanActivityRefresh decided to remove (see RefreshAddress), mirroring
// ActivityCache's own delete-from-cache handling of the same list. Matched by the full primary key
// (lookup kind, address, network, deposit count): a row another owner (another address, or the
// same address under the other lookup kind) holds for the same bridge, or another bridge sharing
// the global index, is never touched
func (s *sqliteActivityStore) forgetBridges(owner domain.ActivityOwner, keys []domain.BridgeKey) error {
	if len(keys) == 0 {
		return nil
	}
	kind, addr := ownerKey(owner)
	s.revisions.invalidate(owner)
	defer s.revisions.invalidate(owner)
	for _, key := range keys {
		if _, err := s.db.Exec(
			`DELETE FROM activity_bridge
			  WHERE lookup_kind = ? AND from_address = ? AND origin_network_id = ? AND deposit_count = ?`,
			kind, addr, key.NetworkID, key.DepositCount,
		); err != nil {
			return fmt.Errorf("forgetting activity_bridge row %s: %w", key, err)
		}
	}
	return nil
}

// FlushActivity implements domain.ActivityQuerier: deleting owner's activity_address row
// cascades to every activity_bridge row cached for it (see the table's ON DELETE CASCADE, on
// (lookup_kind, from_address)), so the next background refresh rescans and rechecks everything
// from scratch, exactly as if owner had never been requested before — mirrors
// ActivityCache.FlushActivity. The same address under the other lookup kind is a different row and
// is not touched. Safe to call for an owner with nothing cached (no-op); a failure is logged, not propagated, same as
// registerAddress/sqliteRegistry's own best-effort bookkeeping writes
func (s *sqliteActivityStore) FlushActivity(owner domain.ActivityOwner) {
	kind, addr := ownerKey(owner)
	s.revisions.invalidate(owner)
	res, err := s.db.Exec("DELETE FROM activity_address WHERE lookup_kind = ? AND from_address = ?", kind, addr)
	s.revisions.forget(owner)
	if err != nil {
		s.logger.Warnf("bridgetracker: flushing activity cache for %s: %v", owner, err)
		return
	}
	affected, err := res.RowsAffected()
	if err != nil || affected == 0 {
		return
	}
	s.countMu.Lock()
	s.numAddresses -= int(affected)
	s.countMu.Unlock()
}

// selectAddressRow's sibling for scan_state updates: recordScanWarnings merges warnings into
// owner's scan_state (see networkScanState); a no-op when warnings is empty, so a fully
// successful scan never rewrites scan_state
func (s *sqliteActivityStore) recordScanWarnings(
	owner domain.ActivityOwner, warnings []domain.ActivityWarning, now time.Time,
) error {
	if len(warnings) == 0 {
		return nil
	}
	row, err := s.selectAddressRow(owner)
	if err != nil {
		return err
	}
	scanState, err := decodeScanState(row.ScanState)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		scanState[w.NetworkID] = networkScanState{LastError: w.Message, LastErrorAt: now.Unix()}
	}
	data, err := json.Marshal(scanState)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		"UPDATE activity_address SET scan_state = ?, updated_at = ? WHERE lookup_kind = ? AND from_address = ?",
		data, now.Unix(), row.LookupKind, row.FromAddress)
	return err
}

// saveBridgeRow upserts entry as owner's row for item's domain.BridgeKey. The conflict target is the
// whole primary key, owner (lookup kind and address) included, and the update never touches the key
// columns: a refresh of one owner can only ever rewrite that owner's own row for that very bridge,
// never move another owner's row to it (the same address under the other lookup kind included) nor
// overwrite another bridge sharing the global index
func (s *sqliteActivityStore) saveBridgeRow(
	owner domain.ActivityOwner, item *domain.ScannedBridge, entry *domain.ActivityEntry,
) error {
	kind, addr := ownerKey(owner)
	var trackingSnapshot *activityTrackingSnapshot
	if entry.Tracking != nil {
		trackingSnapshot = &activityTrackingSnapshot{
			Tx: entry.Tracking.TrackingBridgeTx(), Steps: entry.Tracking.AllSteps(),
		}
	}
	data, err := json.Marshal(activityBridgeData{
		Bridge: entry.Bridge, Claim: entry.Claim, Errors: entry.Errors, Source: entry.Source,
		Tracking: trackingSnapshot, BridgeFinal: entry.BridgeFinal, ClaimFinal: entry.ClaimFinal,
		Finalized: entry.Finalized,
	})
	if err != nil {
		return err
	}
	revisionHash := domain.HashActivityEntry(entry)

	s.revisions.invalidate(owner)
	defer s.revisions.invalidate(owner)
	_, err = s.db.Exec(
		`INSERT INTO activity_bridge
			(global_index, lookup_kind, from_address, schema_version, origin_network_id, deposit_count,
			 destination_network, tx_hash, claim_status, tracker_claim_status, block_timestamp, created_at, updated_at, data,
			 revision_hash, gi_sort)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (lookup_kind, from_address, origin_network_id, deposit_count) DO UPDATE SET
			global_index = excluded.global_index, gi_sort = excluded.gi_sort, schema_version = excluded.schema_version,
			destination_network = excluded.destination_network,
			tx_hash = excluded.tx_hash, claim_status = excluded.claim_status,
			tracker_claim_status = excluded.tracker_claim_status, block_timestamp = excluded.block_timestamp,
			created_at = excluded.created_at, updated_at = excluded.updated_at, data = excluded.data,
			revision_hash = excluded.revision_hash`,
		string(item.Bridge.GlobalIndex), kind, addr, activitySchemaVersion, item.NetworkID, item.Bridge.DepositCount,
		item.Bridge.DestinationNetwork, string(item.Bridge.TxHash), entry.ClaimStatus.String(),
		entry.TrackerClaimStatus.String(), int64(item.Bridge.BlockTimestamp), entry.CreatedAt.UnixNano(),
		entry.UpdatedAt.UnixNano(), data, revisionHash[:], domain.GlobalIndexSortKey(item.Bridge.GlobalIndex))
	if err != nil {
		return fmt.Errorf("saving activity_bridge row %s of %s: %w", item.Key(), owner, err)
	}
	return nil
}

// activityPageOrder is domain.CompareActivityEntries in SQL: created_at is the exact UnixNano of
// ActivityEntry.CreatedAt and gi_sort the fixed-width domain.GlobalIndexSortKey, so both compare
// exactly as the Go comparator does; the bridge key makes the order total. idx_activity_bridge_page
// (bridgetracker0007.sql) serves it
const activityPageOrder = "created_at DESC, gi_sort DESC, origin_network_id DESC, deposit_count DESC"

// activityFilterClause is the WHERE clause GetActivity reads under: owner's current-schema rows
// (a stale-schema row is neither counted nor served, see activitySchemaVersion) matching filter on
// the tracker_claim_status column — exactly bridgetracker.MatchesActivityFilter, which reads the
// same value: "error" also matches any status this build does not know, since such a row decodes
// as error (see parseTrackerClaimStatus)
func activityFilterClause(owner domain.ActivityOwner, filter types.ActivityFilter) (string, []any) {
	kind, addr := ownerKey(owner)
	where := "lookup_kind = ? AND from_address = ? AND schema_version = ?"
	args := []any{kind, addr, activitySchemaVersion}
	switch filter {
	case types.ActivityFilterClaimed:
		where += " AND tracker_claim_status IN (?, ?)"
		args = append(args, types.TrackerClaimStatusClaimed.String(), types.TrackerClaimStatusClaimedFinalized.String())
	case types.ActivityFilterPending:
		where += " AND tracker_claim_status = ?"
		args = append(args, types.TrackerClaimStatusPending.String())
	case types.ActivityFilterReadyToClaim:
		where += " AND tracker_claim_status = ?"
		args = append(args, types.TrackerClaimStatusReadyToClaim.String())
	case types.ActivityFilterError:
		where += " AND tracker_claim_status NOT IN (?, ?, ?, ?)"
		args = append(args, types.TrackerClaimStatusPending.String(), types.TrackerClaimStatusReadyToClaim.String(),
			types.TrackerClaimStatusClaimed.String(), types.TrackerClaimStatusClaimedFinalized.String())
	case types.ActivityFilterAll:
	}
	return where, args
}

// GetActivity implements domain.ActivityQuerier: a cache-only read of page of whatever the last
// background refresh (see RefreshAddress) computed for owner, filtered per filter, plus the
// total number of matching entries. Filtering, counting, ordering and paging all happen in SQL
// (see activityFilterClause, activityPageOrder, idx_activity_bridge_page): only the page's rows
// are read and JSON-decoded, whatever the owner's history. The count and
// the page are read in one read transaction (see readSnapshot), so they always agree with each
// other even while a refresh writes the owner's rows: the total is the number of entries of the
// very table state the page is cut from. Successive pages are still separate reads (see the
// endpoint's documentation). Every statement runs under ctx: a cancelled ctx returns
// context.Canceled.
// includeTracking additionally sets the sticky include_tracking column for future refreshes — it
// does not itself fetch anything. An owner never registered returns an empty result, not an
// error
func (s *sqliteActivityStore) GetActivity(
	ctx context.Context, owner domain.ActivityOwner, includeTracking bool, filter types.ActivityFilter,
	page domain.ActivityPage,
) ([]*domain.ActivityEntry, int, []domain.ActivityWarning, error) {
	kind, addr := ownerKey(owner)

	addrRow, err := s.selectAddressRowContext(ctx, owner)
	if err != nil {
		if errors.Is(err, aggkitdb.ErrNotFound) {
			return []*domain.ActivityEntry{}, 0, nil, nil
		}
		return nil, 0, nil, fmt.Errorf("loading activity owner %s: %w", owner, err)
	}

	now := s.now()
	if _, err := s.db.ExecContext(ctx,
		"UPDATE activity_address SET last_access = ? WHERE lookup_kind = ? AND from_address = ?", now.Unix(), kind,
		addr,
	); err != nil {
		return nil, 0, nil, fmt.Errorf("touching last_access for %s: %w", owner, err)
	}
	if includeTracking {
		if err := s.setIncludeTracking(ctx, owner); err != nil {
			return nil, 0, nil, fmt.Errorf("setting include_tracking for %s: %w", owner, err)
		}
	}

	warnings, err := decodeWarnings(addrRow.LastWarnings)
	if err != nil {
		return nil, 0, nil, err
	}

	where, args := activityFilterClause(owner, filter)
	var (
		total int
		rows  []*activityBridgeRow
	)
	err = s.readSnapshot(ctx, func(q contextQuerier) error {
		if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM activity_bridge WHERE "+where, args...).
			Scan(&total); err != nil {
			return fmt.Errorf("counting cached bridges for %s: %w", owner, err)
		}
		offset := page.Offset()
		if offset >= uint64(total) || page.PageSize == 0 {
			return nil
		}
		if err := meddler.QueryAll(contextDB{ctx: ctx, db: q}, &rows,
			"SELECT * FROM activity_bridge WHERE "+where+" ORDER BY "+activityPageOrder+" LIMIT ? OFFSET ?",
			append(args, page.PageSize, offset)...); err != nil {
			return fmt.Errorf("listing cached bridges for %s: %w", owner, err)
		}
		return nil
	})
	if err != nil {
		return nil, 0, nil, err
	}
	entries := make([]*domain.ActivityEntry, 0, len(rows))
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, 0, nil, err
		}
		entry, err := row.entry()
		if err != nil {
			return nil, 0, nil, err
		}
		entries = append(entries, entry)
	}
	return entries, total, warnings, nil
}

// GetActivityRevision implements domain.ActivityRevisionReader: the sum (see
// domain.ActivityRevision) of the revision hashes of owner's current-schema rows — exactly
// the entries GetActivity serves, so it is the same value ActivityCache gives for the same
// entries. Computed from the stored rows (no address-level counter is persisted), so it is the
// same after a restart and after the owner's rows are rebuilt. domain.EmptyActivityRevision for
// an owner with nothing stored. Like ActivityCache's, it does not count as an access. Only a row
// with no revision_hash has its data read (and decoded, see revisionHash, backfillRevisionHashes); every
// other row contributes its stored hash without its data being read. Runs under ctx. The result is
// cached until the next write to the owner's rows (see activityRevisionCache): the rows are read
// once per change, not once per request
func (s *sqliteActivityStore) GetActivityRevision(ctx context.Context, owner domain.ActivityOwner) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	kind, addr := ownerKey(owner)
	if revision, ok := s.revisions.get(owner); ok {
		return revision, nil
	}
	gen := s.revisions.begin(owner)
	var rows []*activityBridgeRow
	if err := meddler.QueryAll(contextDB{ctx: ctx, db: s.db}, &rows,
		`SELECT global_index, lookup_kind, from_address, schema_version, origin_network_id, deposit_count,
			destination_network, tx_hash, claim_status, tracker_claim_status, block_timestamp, created_at, updated_at,
			revision_hash, gi_sort, CASE WHEN length(revision_hash) = ? THEN x'' ELSE data END AS data
		 FROM activity_bridge WHERE lookup_kind = ? AND from_address = ? AND schema_version = ?`,
		len(domain.ActivityEntryHash{}), kind, addr, activitySchemaVersion); err != nil {
		return "", fmt.Errorf("listing cached bridges for %s: %w", owner, err)
	}
	var revision domain.ActivityRevision
	for _, row := range rows {
		hash, err := row.revisionHash()
		if err != nil {
			return "", err
		}
		revision = revision.Add(hash)
	}
	s.revisions.store(owner, gen, revision.String())
	return revision.String(), nil
}
