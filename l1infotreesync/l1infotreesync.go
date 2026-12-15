package l1infotreesync

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	aggkitcommon "github.com/agglayer/aggkit/common"
	"github.com/agglayer/aggkit/db"
	"github.com/agglayer/aggkit/db/compatibility"
	"github.com/agglayer/aggkit/log"
	"github.com/agglayer/aggkit/multidownloader"
	mdrsync "github.com/agglayer/aggkit/multidownloader/sync"
	mdrtypes "github.com/agglayer/aggkit/multidownloader/types"
	"github.com/agglayer/aggkit/reorgdetector"
	"github.com/agglayer/aggkit/sync"
	"github.com/agglayer/aggkit/tree"
	"github.com/agglayer/aggkit/tree/types"
	aggkittypes "github.com/agglayer/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/gin-gonic/gin"
)

const (
	syncerID           = "l1infotreesync"
	downloadBufferSize = 1000
)

type CreationFlags uint64

const (
	FlagNone                        CreationFlags = 1 << iota // Check for correct contracts addresses
	FlagAllowWrongContractsAddrs                              // Allow to set wrong contracts addresses
	FlagStopOnFinalizedBlockReached                           // Stop syncing when finalized block is reached
)

var (
	ErrNotFound = errors.New("l1infotreesync: not found")
)

type DriverInterface interface {
	Sync(ctx context.Context, firstBlockNumber *uint64)
	GetCompletionPercentage() *float64
}

// BlockFinalityQuerier tells whether the downloader stored a block as finalized
type BlockFinalityQuerier interface {
	// StorageHeaderByNumber returns the stored header of the block and whether it is finalized.
	// The header is nil if the block is not stored
	StorageHeaderByNumber(ctx context.Context,
		number *aggkittypes.BlockNumberFinality) (*aggkittypes.BlockHeader, mdrtypes.FinalizedType, error)
}

type L1InfoTreeSync struct {
	processor *processor
	driver    DriverInterface
	cfg       Config
	// blockFinality is only set when synced through the multidownloader, which is the one
	// that tracks the finality of the blocks
	blockFinality BlockFinalityQuerier
	// reorgDetector is only set for the legacy syncer, which has no finality flag: it tracks (under
	// syncerID) the blocks that were not final when processed
	reorgDetector sync.ReorgDetector
}

type RuntimeData = mdrsync.RuntimeData

func NewReadOnly(
	ctx context.Context,
	dbPath string,
) (*L1InfoTreeSync, error) {
	processor, err := newProcessor(dbPath)
	if err != nil {
		return nil, err
	}
	return &L1InfoTreeSync{
		processor: processor,
		driver:    nil,
	}, nil
}

// New creates a L1 Info tree syncer that syncs the L1 info tree and the rollup exit tree
func NewMultidownloadBased(
	ctx context.Context,
	cfg Config,
	l1Multidownloader *multidownloader.EVMMultidownloader,
	flags CreationFlags,
) (*L1InfoTreeSync, error) {
	processor, err := newProcessor(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	rh := &sync.RetryHandler{
		RetryAfterErrorPeriod:      cfg.RetryAfterErrorPeriod.Duration,
		MaxRetryAttemptsAfterError: cfg.MaxRetryAttemptsAfterError,
	}

	appender, err := buildAppender(l1Multidownloader.EthClient(), cfg.GlobalExitRootAddr, cfg.RollupManagerAddr, flags)
	if err != nil {
		return nil, err
	}
	addressesToQuery := []common.Address{cfg.GlobalExitRootAddr, cfg.RollupManagerAddr}
	syncerConfig := aggkittypes.SyncerConfig{
		SyncerID:          "l1infotreesync",
		ContractAddresses: addressesToQuery,
		FromBlock:         cfg.InitialBlock,
		ToBlock:           cfg.BlockFinality,
	}
	err = l1Multidownloader.RegisterSyncer(syncerConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to register l1infotreesync in multidownloader: %w", err)
	}
	logger := log.WithFields("syncer", syncerID)
	// TODO: move the durations to config file (mdrsync.NewEVMDownloader)
	logger.Infof("Creating L1InfoTreeSync with WaitForNewBlocksPeriod: %s, RetryAfterErrorPeriod: %s",
		cfg.WaitForNewBlocksPeriod.String(),
		cfg.RetryAfterErrorPeriod.String(),
	)
	downloader := mdrsync.NewEVMDownloader(
		l1Multidownloader,
		logger,
		rh,
		appender,
		cfg.RetryAfterErrorPeriod.Duration,
		cfg.WaitForNewBlocksPeriod.Duration,
	)

	compatibilityChecker := compatibility.NewCompatibilityCheck(
		cfg.RequireStorageContentCompatibility,
		func(ctx context.Context) (RuntimeData, error) {
			chainID, err := downloader.ChainID(ctx)
			if err != nil {
				return RuntimeData{}, err
			}
			return RuntimeData{
				ChainID:   chainID,
				Addresses: addressesToQuery,
			}, nil
		},
		compatibility.NewKeyValueToCompatibilityStorage[RuntimeData](
			db.NewKeyValueStorage(processor.getDB()),
			aggkitcommon.L1INFOTREESYNC,
		))

	driver := mdrsync.NewEVMDriver(logger, processor, downloader, syncerConfig,
		cfg.SyncBlockChunkSize, rh, compatibilityChecker)
	if err != nil {
		return nil, err
	}
	return &L1InfoTreeSync{
		processor:     processor,
		driver:        driver,
		cfg:           cfg,
		blockFinality: l1Multidownloader,
	}, nil
}

// NewLegacy creates a L1 Info tree syncer that syncs the L1 info tree and the rollup exit tree
func NewLegacy(
	ctx context.Context,
	cfg Config,
	l1Client aggkittypes.MultiDownloaderLegacy,
	reorgDetector sync.ReorgDetector,
	flags CreationFlags,
) (*L1InfoTreeSync, error) {
	processor, err := newProcessor(cfg.DBPath)
	if err != nil {
		return nil, err
	}

	rh := &sync.RetryHandler{
		RetryAfterErrorPeriod:      cfg.RetryAfterErrorPeriod.Duration,
		MaxRetryAttemptsAfterError: cfg.MaxRetryAttemptsAfterError,
	}

	appender, err := buildAppender(l1Client.EthClient(), cfg.GlobalExitRootAddr, cfg.RollupManagerAddr, flags)
	if err != nil {
		return nil, err
	}
	addressesToQuery := []common.Address{cfg.GlobalExitRootAddr, cfg.RollupManagerAddr}
	err = l1Client.RegisterSyncer(
		aggkittypes.SyncerConfig{
			SyncerID:          "l1infotreesync",
			ContractAddresses: addressesToQuery,
			FromBlock:         cfg.InitialBlock,
			ToBlock:           cfg.BlockFinality,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to register l1infotreesync in multidownloader: %w", err)
	}

	downloader, err := sync.NewEVMDownloader(
		"l1infotreesync",
		l1Client,
		cfg.SyncBlockChunkSize,
		cfg.BlockFinality,
		cfg.WaitForNewBlocksPeriod.Duration,
		appender,
		addressesToQuery,
		rh,
		reorgDetector.GetFinalizedBlockType(),
		reorgDetector, // reorgDetector
		syncerID,      // reorgDetectorID
	)
	if err != nil {
		return nil, err
	}
	if flags&FlagStopOnFinalizedBlockReached != 0 {
		downloader.SetStopOnFinalizedBlockReachedFlag()
	}
	compatibilityChecker := compatibility.NewCompatibilityCheck(
		cfg.RequireStorageContentCompatibility,
		downloader.RuntimeData,
		compatibility.NewKeyValueToCompatibilityStorage[sync.RuntimeData](
			db.NewKeyValueStorage(processor.getDB()),
			aggkitcommon.L1INFOTREESYNC,
		))

	driver, err := sync.NewEVMDriver(reorgDetector, processor, downloader, syncerID,
		downloadBufferSize, rh, compatibilityChecker)
	if err != nil {
		return nil, err
	}

	return &L1InfoTreeSync{
		processor:     processor,
		driver:        driver,
		cfg:           cfg,
		reorgDetector: reorgDetector,
	}, nil
}

// IsBlockFinalized reports whether the block with the given number and hash, as read from this syncer,
// is finalized, i.e. it can no longer be reorged.
// With the multidownloader, it is the IsFinal flag the multidownloader stores, which is only set once the
// block was validated; the stored header must have the given hash.
// The legacy syncer has no such flag, but the reorg detector tracks every block that was not final when
// processed and only stops tracking it once its hash was checked against the canonical chain and it is
// below the finalized block. So a processed block with the given hash that is no longer tracked is
// finalized.
// In both modes the hash is required: the multidownloader stores one block per number, so without the hash
// of the block the caller read, the flag could belong to the block that replaced it after a reorg.
// found is false when it can't be determined: no hash was given (e.g. rows written before the block table
// had a hash), the block is not stored (or not with that hash), or the syncer is read-only.
func (d *L1InfoTreeSync) IsBlockFinalized(ctx context.Context, blockNum uint64,
	blockHash common.Hash) (finalized, found bool, err error) {
	if blockHash == (common.Hash{}) {
		return false, false, nil
	}

	switch {
	case d.blockFinality != nil:
		header, isFinal, err := d.blockFinality.StorageHeaderByNumber(ctx, aggkittypes.NewBlockNumber(blockNum))
		if err != nil {
			return false, false, fmt.Errorf("l1infotreesync: failed to get block %d finality: %w", blockNum, err)
		}
		if header == nil || header.Hash != blockHash {
			return false, false, nil
		}
		return isFinal, true, nil
	case d.reorgDetector != nil:
		return d.isBlockFinalizedLegacy(ctx, blockNum, blockHash)
	default:
		return false, false, nil
	}
}

func (d *L1InfoTreeSync) isBlockFinalizedLegacy(ctx context.Context, blockNum uint64,
	blockHash common.Hash) (finalized, found bool, err error) {
	if d.processor.isHalted() {
		return false, false, sync.ErrInconsistentState
	}

	return reorgdetector.IsBlockFinalized(ctx, d.reorgDetector, syncerID, blockNum, blockHash,
		d.processor.getBlockHash)
}

// Finality returns the block finality this syncer syncs up to (its own BlockFinality config).
// It is intentionally independent of the reorg-safety finality of the L1 multidownloader it may
// run on. A read-only instance (NewReadOnly) has no config and returns the zero value.
func (d *L1InfoTreeSync) Finality() aggkittypes.BlockNumberFinality {
	return d.cfg.BlockFinality
}

func (d *L1InfoTreeSync) GetCompletionPercentage() *float64 {
	return d.driver.GetCompletionPercentage()
}

// RegisterRoutes registers the L1 info tree API routes on router.
func (a *L1InfoTreeSync) RegisterRoutes(router gin.IRouter) {
	logger := log.WithFields("module", "l1infotreesync-api")
	NewL1InfoTreeSyncAPI(logger, a).RegisterRoutes(router)
}

// Start starts the synchronization process
func (s *L1InfoTreeSync) Start(ctx context.Context) {
	s.processor.log.Info("starting l1infotreesync")
	s.driver.Sync(ctx, &s.cfg.InitialBlock)
}

// GetRollupExitTreeMerkleProof creates a merkle proof for the rollup exit tree
func (s *L1InfoTreeSync) GetRollupExitTreeMerkleProof(
	ctx context.Context,
	networkID uint32,
	root common.Hash,
) (types.Proof, error) {
	if s.processor.isHalted() {
		return types.Proof{}, sync.ErrInconsistentState
	}
	if networkID == 0 {
		return tree.EmptyProof, nil
	}

	return s.processor.rollupExitTree.GetProof(ctx, networkID-1, root)
}

func translateError(err error) error {
	if errors.Is(err, db.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// GetLatestL1InfoLeafUntilBlock returns the most recent L1InfoTreeLeaf that occurred before or at blockNum.
// If the blockNum has not been processed yet the error ErrBlockNotProcessed will be returned
// It can returns next errors:
// - ErrBlockNotProcessed,
// - ErrNotFound
func (s *L1InfoTreeSync) GetLatestL1InfoLeafUntilBlock(ctx context.Context, blockNum uint64) (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	leaf, err := s.processor.GetLatestL1InfoLeafUntilBlock(ctx, &blockNum)
	return leaf, translateError(err)
}

// GetLatestL1InfoLeaf returns the most recent L1InfoTreeLeaf that has been indexed
// It can return the following errors:
// - ErrInconsistentState
// - ErrNotFound
func (s *L1InfoTreeSync) GetLatestL1InfoLeaf(ctx context.Context) (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	leaf, err := s.processor.GetLatestL1InfoLeafUntilBlock(ctx, nil)
	return leaf, translateError(err)
}

// GetLatestL1InfoGER returns the most recent Global Exit Root that has been indexed
// It can return the following errors:
// - ErrInconsistentState
// - ErrNotFound
func (s *L1InfoTreeSync) GetLatestL1InfoGER(ctx context.Context) (common.Hash, error) {
	if s.processor.isHalted() {
		return common.Hash{}, sync.ErrInconsistentState
	}
	ger, err := s.processor.GetLatestL1InfoGER(ctx)
	return ger, translateError(err)
}

// GetInfoByIndex returns the value of a leaf (not the hash) of the L1 info tree
func (s *L1InfoTreeSync) GetInfoByIndex(ctx context.Context, index uint32) (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	// the leaf and the hash of its block are read in the same statement, so the hash can't be the one of
	// a block that replaced the leaf's block after a reorg
	return s.processor.getInfoByIndexWithBlockHash(ctx, index)
}

// GetL1InfoTreeRootByIndex returns the root of the L1 info tree at the moment the leaf with the given index was added
func (s *L1InfoTreeSync) GetL1InfoTreeRootByIndex(ctx context.Context, index uint32) (types.Root, error) {
	if s.processor.isHalted() {
		return types.Root{}, sync.ErrInconsistentState
	}
	return s.processor.l1InfoTree.GetRootByIndex(ctx, index)
}

// GetLastRollupExitRoot return the last rollup exit root processed
func (s *L1InfoTreeSync) GetLastRollupExitRoot(ctx context.Context) (types.Root, error) {
	if s.processor.isHalted() {
		return types.Root{}, sync.ErrInconsistentState
	}
	return s.processor.rollupExitTree.GetLastRoot(s.processor.db)
}

// GetLastL1InfoTreeRoot return the last root and index processed from the L1 Info tree
func (s *L1InfoTreeSync) GetLastL1InfoTreeRoot(ctx context.Context) (types.Root, error) {
	if s.processor.isHalted() {
		return types.Root{}, sync.ErrInconsistentState
	}
	return s.processor.l1InfoTree.GetLastRoot(s.processor.db)
}

// GetLastProcessedBlock return the last processed block
func (s *L1InfoTreeSync) GetLastProcessedBlock(ctx context.Context) (uint64, error) {
	if s.processor.isHalted() {
		return 0, sync.ErrInconsistentState
	}
	num, _, err := s.processor.GetLastProcessedBlock(ctx)
	return num, err
}

// IsActive returns true if the syncer is active (not halted)
func (s *L1InfoTreeSync) IsActive(ctx context.Context) bool {
	return !s.processor.isHalted()
}

func (s *L1InfoTreeSync) GetLocalExitRoot(
	ctx context.Context, networkID uint32, rollupExitRoot common.Hash,
) (common.Hash, error) {
	if s.processor.isHalted() {
		return common.Hash{}, sync.ErrInconsistentState
	}
	if networkID == 0 {
		return common.Hash{}, errors.New("network 0 is not a rollup, and it's not part of the rollup exit tree")
	}

	return s.processor.rollupExitTree.GetLeaf(s.processor.db, networkID-1, rollupExitRoot)
}

func (s *L1InfoTreeSync) GetLastVerifiedBatches(rollupID uint32) (*VerifyBatches, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetLastVerifiedBatches(rollupID)
}

func (s *L1InfoTreeSync) GetFirstVerifiedBatches(rollupID uint32) (*VerifyBatches, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetFirstVerifiedBatches(rollupID)
}

func (s *L1InfoTreeSync) GetFirstVerifiedBatchesAfterBlock(rollupID uint32, blockNum uint64) (*VerifyBatches, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetFirstVerifiedBatchesAfterBlock(rollupID, blockNum)
}

// GetVerifiedBatchesPaged returns a page of rollupID's verify_batches rows, most recent
// settlement first, and the total row count. See processor.GetVerifiedBatchesPaged.
func (s *L1InfoTreeSync) GetVerifiedBatchesPaged(
	rollupID, pageNumber, pageSize uint32,
) ([]*VerifiedBatchWithBlockHash, int, error) {
	if s.processor.isHalted() {
		return nil, 0, sync.ErrInconsistentState
	}
	return s.processor.GetVerifiedBatchesPaged(rollupID, pageNumber, pageSize)
}

func (s *L1InfoTreeSync) GetFirstL1InfoWithRollupExitRoot(rollupExitRoot common.Hash) (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetFirstL1InfoWithRollupExitRoot(rollupExitRoot)
}

func (s *L1InfoTreeSync) GetLastInfo() (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetLastInfo()
}

func (s *L1InfoTreeSync) GetFirstInfo() (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetFirstInfo()
}

func (s *L1InfoTreeSync) GetInfoByRoot(root common.Hash) (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetInfoByRoot(root)
}

func (s *L1InfoTreeSync) GetFirstInfoAfterBlock(blockNum uint64) (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetFirstInfoAfterBlock(blockNum)
}

func (s *L1InfoTreeSync) GetInfoByGlobalExitRoot(ger common.Hash) (*L1InfoTreeLeaf, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetInfoByGlobalExitRoot(ger)
}

// GetL1InfoTreeMerkleProofFromIndexToRoot creates a merkle proof for the L1 Info tree
func (s *L1InfoTreeSync) GetL1InfoTreeMerkleProofFromIndexToRoot(
	ctx context.Context, index uint32, root common.Hash,
) (types.Proof, error) {
	if s.processor.isHalted() {
		return types.Proof{}, sync.ErrInconsistentState
	}
	return s.processor.l1InfoTree.GetProof(ctx, index, root)
}

// GetInitL1InfoRootMap returns the initial L1 info root map, nil if no root map has been set
func (s *L1InfoTreeSync) GetInitL1InfoRootMap(ctx context.Context) (*L1InfoTreeInitial, error) {
	if s.processor.isHalted() {
		return nil, sync.ErrInconsistentState
	}
	return s.processor.GetInitL1InfoRootMap(nil)
}

// GetProcessedBlockUntil returns the last block processed before the given block number or
// the exact block num and hash associated to given block if it was processed
func (s *L1InfoTreeSync) GetProcessedBlockUntil(ctx context.Context, blockNum uint64) (uint64, common.Hash, error) {
	if s.processor.isHalted() {
		return 0, common.Hash{}, sync.ErrInconsistentState
	}
	return s.processor.GetProcessedBlockUntil(ctx, blockNum)
}

// IsUpToDate checks if the L1InfoTreeSync is up to date with the finalized L1 blocks
func (s *L1InfoTreeSync) IsUpToDate(ctx context.Context, l1Client aggkittypes.BaseEthereumClienter) (bool, error) {
	if s.processor.isHalted() {
		return false, sync.ErrInconsistentState
	}

	lastProcessedBlock, _, err := s.processor.GetLastProcessedBlock(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to get last processed block: %w", err)
	}

	finalizedBlock, err := l1Client.HeaderByNumber(ctx, big.NewInt(int64(rpc.FinalizedBlockNumber)))
	if err != nil {
		return false, fmt.Errorf("failed to get the latest finalized L1 block: %w", err)
	}

	return lastProcessedBlock >= finalizedBlock.Number.Uint64(), nil
}

// SubscribeToGERReorg allows subscribers to receive notifications when GERs are removed due to reorgs.
// The returned channel will receive GERReorgEvent instances containing information about the reorged block
// and all affected L1InfoTreeLeaf entries. An event is published only after the reorg is committed and only
// if it removed at least one l1info_leaf row.
//
// Delivery never blocks the syncer: each subscriber has a buffer of aggkitcommon.DefaultSubscriberBufferSize
// events and, if it does not read fast enough, the oldest undelivered events are dropped.
//
// Parameters:
//   - subscriberName: A unique identifier for the subscriber (used for logging and debugging)
//
// Returns:
//   - A receive-only channel that will receive GERReorgEvent notifications
//
// Example usage:
//
//	reorgCh := l1InfoTreeSync.SubscribeToGERReorg("aggsender")
//	go func() {
//	    for event := range reorgCh {
//	        log.Infof("Received reorg affecting %d GERs from block %d",
//	            len(event.ReorgedLeaves), event.FirstReorgedBlock)
//	        // Handle the reorg event
//	    }
//	}()
func (s *L1InfoTreeSync) SubscribeToGERReorg(subscriberName string) <-chan GERReorgEvent {
	return s.processor.gerReorgNotifier.Subscribe(subscriberName)
}
