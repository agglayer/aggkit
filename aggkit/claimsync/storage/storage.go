package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/agglayer/aggkit/aggkit/claimsync/storage/migrations"
	claimsynctypes "github.com/agglayer/aggkit/aggkit/claimsync/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/db"
	"github.com/agglayer/aggkit/aggkit/db/compatibility"
	dbtypes "github.com/agglayer/aggkit/aggkit/db/types"
	aggsync "github.com/agglayer/aggkit/aggkit/sync"
	treetypes "github.com/agglayer/aggkit/aggkit/tree/types"
	"github.com/ethereum/go-ethereum/common"
	sqlite "github.com/mattn/go-sqlite3"
	"github.com/russross/meddler"
)

var _ claimsynctypes.ClaimStorager = (*claimStorage)(nil)

// blockRecord is the meddler-tagged struct for the block table.
type blockRecord struct {
	Num  uint64 `meddler:"num"`
	Hash string `meddler:"hash"`
}

const (
	// claimColumnsSQL is the list of all claim columns
	claimColumnsSQL = `block_num,
		block_pos,
		tx_hash,
		global_index,
		origin_network,
		origin_address,
		destination_address,
		amount,
		proof_local_exit_root,
		proof_rollup_exit_root,
		mainnet_exit_root,
		rollup_exit_root,
		global_exit_root,
		destination_network,
		metadata,
		is_message,
		block_timestamp,
		type`

	// compactedClaimsSelectSQL is the SELECT clause for compacted claims
	// It combines metadata from the oldest claim with proofs and exit roots from the newest claim
	compactedClaimsSelectSQL = `
		o.block_num,
		o.block_pos,
		o.tx_hash,
		o.global_index,
		o.origin_network,
		o.origin_address,
		o.destination_address,
		o.amount,
		n.proof_local_exit_root,
		n.proof_rollup_exit_root,
		n.mainnet_exit_root,
		n.rollup_exit_root,
		n.global_exit_root,
		o.destination_network,
		o.metadata,
		o.is_message,
		o.block_timestamp,
		o.type`

	// claimsByGERSQL is the query used by GetClaimsByGER. Each claim is joined with the hash of its
	// block, read in the same statement (see claimWithBlockHash). The claim columns are unambiguous
	// (block only has num and hash), the rest of the statement qualifies them anyway.
	claimsByGERSQL = "SELECT " + claimColumnsSQL + ", " + blockHashColumnSQL +
		" FROM claim c LEFT JOIN block b ON b.num = c.block_num" +
		" WHERE c.global_exit_root = $1 AND c.type = $2" +
		" ORDER BY c.block_num ASC, c.block_pos ASC"

	// blockHashColumnSQL is the block_hash column of the queries that join a claim with its block
	// (aliased b): empty when the block is missing or has no hash
	blockHashColumnSQL = "COALESCE(b.hash, '') AS block_hash"
)

// claimWithBlockHash is the read model of a claim row joined with the hash of its block. It can't be
// claimsynctypes.Claim itself: meddler.Insert writes every meddler-tagged field and block_hash is not a
// column of the claim table, and meddler doesn't flatten embedded structs. It has exactly the fields of
// claimsynctypes.Claim, in the same order, so that claimsynctypes.Claim(row) compiles only while both
// match.
type claimWithBlockHash struct {
	BlockNum            uint64                   `meddler:"block_num"`
	BlockPos            uint64                   `meddler:"block_pos"`
	TxHash              common.Hash              `meddler:"tx_hash,hash"`
	GlobalIndex         *big.Int                 `meddler:"global_index,bigint"`
	OriginNetwork       uint32                   `meddler:"origin_network"`
	OriginAddress       common.Address           `meddler:"origin_address"`
	DestinationAddress  common.Address           `meddler:"destination_address"`
	Amount              *big.Int                 `meddler:"amount,bigint"`
	ProofLocalExitRoot  treetypes.Proof          `meddler:"proof_local_exit_root,merkleproof"`
	ProofRollupExitRoot treetypes.Proof          `meddler:"proof_rollup_exit_root,merkleproof"`
	MainnetExitRoot     common.Hash              `meddler:"mainnet_exit_root,hash"`
	RollupExitRoot      common.Hash              `meddler:"rollup_exit_root,hash"`
	GlobalExitRoot      common.Hash              `meddler:"global_exit_root,hash"`
	DestinationNetwork  uint32                   `meddler:"destination_network"`
	Metadata            []byte                   `meddler:"metadata"`
	IsMessage           bool                     `meddler:"is_message"`
	BlockTimestamp      uint64                   `meddler:"block_timestamp"`
	Type                claimsynctypes.ClaimType `meddler:"type"`
	BlockHash           common.Hash              `meddler:"block_hash,hash"`
}

// toClaims converts the rows read with claimWithBlockHash to claims
func toClaims(rows []*claimWithBlockHash) []*claimsynctypes.Claim {
	claims := make([]*claimsynctypes.Claim, len(rows))
	for i, row := range rows {
		claim := claimsynctypes.Claim(*row)
		claims[i] = &claim
	}
	return claims
}

type claimStorage struct {
	database       *sql.DB
	compatStore    compatibility.CompatibilityDataStorager[aggsync.RuntimeData]
	log            aggkitcommon.Logger
	dbQueryTimeout time.Duration
}

// NewStandalone opens (or creates) the SQLite database at dbPath, runs all pending migrations,
// and returns a ready-to-use Storage along with the underlying *sql.DB
// (needed by the processor for transaction management).
func NewStandalone(logger aggkitcommon.Logger, dbPath string, ownerName string,
	dbQueryTimeout time.Duration) (claimsynctypes.ClaimStorager, error) {
	database, err := db.NewSQLiteDB(dbPath)
	if err != nil {
		return nil, fmt.Errorf("claimsync storage: failed to open SQLite DB at %s: %w", dbPath, err)
	}

	if err := migrations.RunMigrations(logger, database); err != nil {
		database.Close()
		return nil, fmt.Errorf("claimsync storage: failed to run migrations: %w", err)
	}

	return &claimStorage{
		database: database,
		compatStore: compatibility.NewKeyValueToCompatibilityStorage[aggsync.RuntimeData](
			db.NewKeyValueStorage(database), ownerName),
		log:            logger,
		dbQueryTimeout: dbQueryTimeout,
	}, nil
}

// New creates a Storage using the provided sql.DB, so it can share
func New(
	logger aggkitcommon.Logger, database *sql.DB, ownerName string, dbQueryTimeout time.Duration,
) (claimsynctypes.ClaimStorager, error) {
	return &claimStorage{
		database: database,
		compatStore: compatibility.NewKeyValueToCompatibilityStorage[aggsync.RuntimeData](
			db.NewKeyValueStorage(database), ownerName),
		log:            logger,
		dbQueryTimeout: dbQueryTimeout,
	}, nil
}

// NewTx implements claimsynctypes.ClaimStorager.
func (s *claimStorage) NewTx(ctx context.Context) (dbtypes.Txer, error) {
	return db.NewTx(ctx, s.database)
}

// GetCompatibilityData implements claimsynctypes.ClaimStorager.
func (s *claimStorage) GetCompatibilityData(
	ctx context.Context, tx dbtypes.Querier,
) (bool, aggsync.RuntimeData, error) {
	return s.compatStore.GetCompatibilityData(ctx, tx)
}

// SetCompatibilityData implements claimsynctypes.ClaimStorager.
func (s *claimStorage) SetCompatibilityData(ctx context.Context, tx dbtypes.Querier, data aggsync.RuntimeData) error {
	return s.compatStore.SetCompatibilityData(ctx, tx, data)
}

// getQuerier returns tx if non-nil, otherwise falls back to the default DB connection.
func (s *claimStorage) getQuerier(tx dbtypes.Querier) dbtypes.Querier {
	if tx != nil {
		return tx
	}
	return s.database
}

// InsertBlock inserts a block row using meddler.
// It is idempotent: if the block already exists (PRIMARY KEY / UNIQUE constraint
// violation on block.num) with the same hash, the insert is treated as a successful
// no-op. This guards against the startup race where the L2ClaimSyncer auto-start
// goroutine and the aggsender's SetClaimSyncerNextRequiredBlock loop both bootstrap
// the same block. A hash mismatch is not a benign duplicate and is returned as an error.
func (s *claimStorage) InsertBlock(
	_ context.Context, tx dbtypes.Querier, blockNum uint64, blockHash common.Hash,
) error {
	querier := s.getQuerier(tx)
	if err := meddler.Insert(querier, "block", &blockRecord{Num: blockNum, Hash: blockHash.Hex()}); err != nil {
		if sqliteErr, ok := db.SQLiteErr(err); ok && sqliteErr.Code == sqlite.ErrConstraint {
			// Block already inserted by a concurrent bootstrap; make sure it is the same block.
			existing := &blockRecord{}
			if getErr := meddler.QueryRow(
				querier, existing, `SELECT num, hash FROM block WHERE num = $1;`, blockNum,
			); getErr != nil {
				return fmt.Errorf("InsertBlock %d: get existing block after constraint violation: %w", blockNum, getErr)
			}
			if existing.Hash != blockHash.Hex() {
				return fmt.Errorf("InsertBlock %d: block already exists with different hash (existing: %s, new: %s)",
					blockNum, existing.Hash, blockHash.Hex())
			}
			return nil
		}
		return fmt.Errorf("InsertBlock %d: %w", blockNum, err)
	}
	return nil
}

// InsertClaim persists a claim. The referenced block must already exist.
func (s *claimStorage) InsertClaim(_ context.Context, tx dbtypes.Querier, claim claimsynctypes.Claim) error {
	if err := meddler.Insert(s.getQuerier(tx), "claim", &claim); err != nil {
		return fmt.Errorf("InsertClaim (block %d, pos %d): %w", claim.BlockNum, claim.BlockPos, err)
	}
	return nil
}

// InsertUnsetClaim persists an unset claim. The referenced block must already exist.
func (s *claimStorage) InsertUnsetClaim(_ context.Context, tx dbtypes.Querier, u claimsynctypes.UnsetClaim) error {
	if err := meddler.Insert(s.getQuerier(tx), "unset_claim", &u); err != nil {
		return fmt.Errorf("InsertUnsetClaim (block %d, pos %d): %w", u.BlockNum, u.BlockPos, err)
	}
	return nil
}

// InsertSetClaim persists a set claim. The referenced block must already exist.
func (s *claimStorage) InsertSetClaim(_ context.Context, tx dbtypes.Querier, sc claimsynctypes.SetClaim) error {
	if err := meddler.Insert(s.getQuerier(tx), "set_claim", &sc); err != nil {
		return fmt.Errorf("InsertSetClaim (block %d, pos %d): %w", sc.BlockNum, sc.BlockPos, err)
	}
	return nil
}

// GetClaims returns claims in [fromBlock, toBlock] using compaction logic:
// claims with an unset_claim are returned uncompacted; others are compacted
// (oldest metadata + newest proofs per global_index).
func (s *claimStorage) GetClaims(
	ctx context.Context, tx dbtypes.Querier, fromBlock, toBlock uint64,
) ([]claimsynctypes.Claim, error) {
	return s.getClaims(ctx, tx, fromBlock, toBlock, 0)
}

// GetClaimsWithLimit behaves like GetClaims but returns at most limit claims (the oldest ones).
// A limit of zero means no limit.
func (s *claimStorage) GetClaimsWithLimit(
	ctx context.Context, tx dbtypes.Querier, fromBlock, toBlock, limit uint64,
) ([]claimsynctypes.Claim, error) {
	return s.getClaims(ctx, tx, fromBlock, toBlock, limit)
}

func (s *claimStorage) getClaims(
	ctx context.Context, tx dbtypes.Querier, fromBlock, toBlock, limit uint64,
) ([]claimsynctypes.Claim, error) {
	limitClause := ""
	args := []any{fromBlock, toBlock}
	if limit > 0 {
		limitClause = "LIMIT $3"
		args = append(args, limit)
	}
	query := fmt.Sprintf(`
	WITH all_claims_ranked AS (
		SELECT
			*,
			ROW_NUMBER() OVER (PARTITION BY global_index ORDER BY block_num ASC, block_pos ASC) AS rn_oldest_global,
			ROW_NUMBER() OVER (PARTITION BY global_index ORDER BY block_num DESC, block_pos DESC) AS rn_newest_global
		FROM claim
		WHERE global_index IN (SELECT global_index FROM claim WHERE block_num >= $1 AND block_num <= $2)
	),
	claims_in_range AS (
		SELECT * FROM all_claims_ranked WHERE block_num >= $1 AND block_num <= $2
	),
	claims_with_unset AS (
		SELECT c.%s
		FROM claims_in_range c
		WHERE EXISTS (SELECT 1 FROM unset_claim uc WHERE uc.global_index = c.global_index)
	),
	compactable_claims AS (
		SELECT %s
		FROM claims_in_range o
		JOIN claims_in_range n ON o.global_index = n.global_index AND n.rn_newest_global = 1
		WHERE o.rn_oldest_global = 1
		AND NOT EXISTS (SELECT 1 FROM unset_claim uc WHERE uc.global_index = o.global_index)
	)
	SELECT * FROM claims_with_unset
	UNION ALL
	SELECT * FROM compactable_claims
	ORDER BY block_num ASC, block_pos ASC
	%s;
	`, claimColumnsSQL, compactedClaimsSelectSQL, limitClause)

	// Create a context with database timeout
	dbCtx, cancel := s.withDatabaseTimeout(ctx)
	defer cancel()

	rows, err := s.getQuerier(tx).QueryContext(dbCtx, query, args...)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []claimsynctypes.Claim{}, nil
		}
		return nil, fmt.Errorf("GetClaims [%d, %d]: %w", fromBlock, toBlock, err)
	}
	defer rows.Close()

	return scanClaims(rows)
}

// GetClaimsByGlobalIndex returns claims for the given global index using compaction logic.
func (s *claimStorage) GetClaimsByGlobalIndex(
	ctx context.Context, tx dbtypes.Querier, globalIndex *big.Int,
) ([]claimsynctypes.Claim, error) {
	if globalIndex == nil {
		return nil, errors.New("GetClaimsByGlobalIndex: globalIndex cannot be nil")
	}

	query := fmt.Sprintf(`
	WITH all_claims_for_index AS (
		SELECT
			*,
			ROW_NUMBER() OVER (ORDER BY block_num ASC, block_pos ASC) AS rn_oldest,
			ROW_NUMBER() OVER (ORDER BY block_num DESC, block_pos DESC) AS rn_newest
		FROM claim
		WHERE global_index = $1
	),
	claims_with_unset AS (
		SELECT c.%s
		FROM all_claims_for_index c
		WHERE EXISTS (SELECT 1 FROM unset_claim uc WHERE uc.global_index = $1)
	),
	compactable_claims AS (
		SELECT %s
		FROM all_claims_for_index o
		JOIN all_claims_for_index n ON n.rn_newest = 1
		WHERE o.rn_oldest = 1
		AND NOT EXISTS (SELECT 1 FROM unset_claim uc WHERE uc.global_index = $1)
	)
	SELECT * FROM claims_with_unset
	UNION ALL
	SELECT * FROM compactable_claims
	ORDER BY block_num ASC, block_pos ASC;
	`, claimColumnsSQL, compactedClaimsSelectSQL)

	dbCtx, cancel := s.withDatabaseTimeout(ctx)
	defer cancel()

	rows, err := s.getQuerier(tx).QueryContext(dbCtx, query, globalIndex.String())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []claimsynctypes.Claim{}, nil
		}
		return nil, fmt.Errorf("GetClaimsByGlobalIndex %s: %w", globalIndex.String(), err)
	}
	defer rows.Close()

	return scanClaims(rows)
}

// GetFirstProcessedBlock returns the lowest block number stored.
// Returns (0, false, nil) if there are no blocks on DB.
func (s *claimStorage) GetFirstProcessedBlock(ctx context.Context, tx dbtypes.Querier) (uint64, bool, error) {
	dbCtx, cancel := s.withDatabaseTimeout(ctx)
	defer cancel()

	var num uint64
	err := s.getQuerier(tx).QueryRowContext(dbCtx, `SELECT num FROM block ORDER BY num ASC LIMIT 1`).Scan(&num)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}

	return num, err == nil, err
}

// GetLastProcessedBlock returns the highest block number stored.
// Returns (0, false, nil) if there are no blocks on DB.
func (s *claimStorage) GetLastProcessedBlock(ctx context.Context, tx dbtypes.Querier) (uint64, bool, error) {
	dbCtx, cancel := s.withDatabaseTimeout(ctx)
	defer cancel()

	var num uint64
	err := s.getQuerier(tx).QueryRowContext(dbCtx, `SELECT num FROM block ORDER BY num DESC LIMIT 1`).Scan(&num)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}

	return num, err == nil, err
}

// GetClaimsByGER returns all DetailedClaimEvent claims with the given global exit root,
// ordered by block_num/block_pos ascending. If the claim table does not exist (e.g. L1
// processor), returns nil, nil gracefully.
func (p *claimStorage) GetClaimsByGER(
	ctx context.Context, tx dbtypes.Querier, globalExitRoot common.Hash,
) ([]*claimsynctypes.Claim, error) {
	dbCtx, cancel := p.withDatabaseTimeout(ctx)
	defer cancel()

	rows, err := p.getQuerier(tx).QueryContext(
		dbCtx, claimsByGERSQL, globalExitRoot.Hex(), claimsynctypes.DetailedClaimEvent)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil, nil
		}
		return nil, fmt.Errorf("GetClaimsByGER: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			p.log.Errorf("error closing rows: %v", cerr)
		}
	}()

	claimRows := []*claimWithBlockHash{}
	if err = meddler.ScanAll(rows, &claimRows); err != nil {
		return nil, fmt.Errorf("GetClaimsByGER: scan: %w", err)
	}
	return toClaims(claimRows), nil
}

// GetBlockHash returns the hash stored for the given block. found is false if the block is not
// stored or it has no hash.
func (s *claimStorage) GetBlockHash(ctx context.Context, tx dbtypes.Querier,
	blockNum uint64) (hash common.Hash, found bool, err error) {
	dbCtx, cancel := s.withDatabaseTimeout(ctx)
	defer cancel()

	var hashStr sql.NullString
	err = s.getQuerier(tx).QueryRowContext(dbCtx, `SELECT hash FROM block WHERE num = $1`, blockNum).Scan(&hashStr)
	if errors.Is(err, sql.ErrNoRows) {
		return common.Hash{}, false, nil
	}
	if err != nil {
		return common.Hash{}, false, fmt.Errorf("GetBlockHash %d: %w", blockNum, err)
	}
	if !hashStr.Valid || hashStr.String == "" {
		return common.Hash{}, false, nil
	}
	return common.HexToHash(hashStr.String), true, nil
}

// DeleteBlocksFrom deletes all blocks with num >= firstBlock and returns the count deleted.
// Cascade constraints automatically remove associated claims, unset_claims and set_claims.
func (s *claimStorage) DeleteBlocksFrom(ctx context.Context, tx dbtypes.Querier, firstBlock uint64) (int64, error) {
	dbCtx, cancel := s.withDatabaseTimeout(ctx)
	defer cancel()

	res, err := s.getQuerier(tx).ExecContext(dbCtx, `DELETE FROM block WHERE num >= $1`, firstBlock)
	if err != nil {
		return 0, fmt.Errorf("DeleteBlocksFrom %d: %w", firstBlock, err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func scanClaims(rows *sql.Rows) ([]claimsynctypes.Claim, error) {
	var ptrs []*claimsynctypes.Claim
	if err := meddler.ScanAll(rows, &ptrs); err != nil {
		return nil, fmt.Errorf("scanClaims: %w", err)
	}

	iface := db.SlicePtrsToSlice(ptrs)
	claims, ok := iface.([]claimsynctypes.Claim)
	if !ok {
		return nil, errors.New("scanClaims: type assertion from []*Claim to []Claim failed")
	}

	return claims, nil
}

// buildNetworkIDsFilter builds SQL filter for the given network IDs
func buildNetworkIDsFilter(networkIDs []uint32, networkIDColumn string) string {
	placeholders := make([]string, len(networkIDs))
	for i, id := range networkIDs {
		placeholders[i] = fmt.Sprintf("%d", id)
	}
	return fmt.Sprintf("%s IN (%s)", networkIDColumn, strings.Join(placeholders, ", "))
}

func (p *claimStorage) withDatabaseTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, p.dbQueryTimeout)
}
