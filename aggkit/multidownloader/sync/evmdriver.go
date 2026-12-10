package multidownloader

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/db/compatibility"
	mdrsynctypes "github.com/agglayer/aggkit/aggkit/multidownloader/sync/types"
	mdrtypes "github.com/agglayer/aggkit/aggkit/multidownloader/types"
	aggkitsync "github.com/agglayer/aggkit/aggkit/sync"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
)

type EVMDriver struct {
	processor            mdrsynctypes.ProcessorInterface
	downloader           mdrsynctypes.DownloaderInterface
	syncerConfig         aggkittypes.SyncerConfig
	rh                   *aggkitsync.RetryHandler
	logger               aggkitcommon.Logger
	compatibilityChecker compatibility.CompatibilityChecker
	// This mutext protect to:
	// - syncBlockChunkSize, because it can be updated dynamically by the user and read by the sync loop
	// - completionPercentage, because it can be updated by the downloader and read by the sync loop and by the API server
	mutex              sync.Mutex
	syncBlockChunkSize uint64
	// It's the percentage of completion of the download, it can be used to estimate the progress of the sync
	// can be nil is there are no information yet
	// 0 -> 0%, 100, -> 100%
	completionPercentage *float64
	// waitForFirstBlock is set when Sync is called without a first block number (lazy mode): the
	// driver doesn't start downloading until the processor has a processed block, that is
	// created by SyncNextBlock
	waitForFirstBlock atomic.Bool
	// bootstrapMutex serializes the calls to SyncNextBlock
	bootstrapMutex sync.Mutex
}

func NewEVMDriver(
	logger aggkitcommon.Logger,
	processor mdrsynctypes.ProcessorInterface,
	downloader mdrsynctypes.DownloaderInterface,
	syncerConfig aggkittypes.SyncerConfig,
	syncBlockChunkSize uint64,
	rh *aggkitsync.RetryHandler,
	compatibilityChecker compatibility.CompatibilityChecker,
) *EVMDriver {
	return &EVMDriver{
		processor:            processor,
		downloader:           downloader,
		syncerConfig:         syncerConfig,
		syncBlockChunkSize:   syncBlockChunkSize,
		rh:                   rh,
		logger:               logger,
		compatibilityChecker: compatibilityChecker,
	}
}
func (d *EVMDriver) checkFirstBlockNumberParams(firstBlockNumber *uint64) error {
	if firstBlockNumber == nil {
		// Lazy mode: the starting point is set by SyncNextBlock
		return nil
	}
	if *firstBlockNumber != d.syncerConfig.FromBlock {
		return fmt.Errorf("multidownloader doesnt support firstBlockNumber different than FromBlock, got %d, expected %d",
			*firstBlockNumber, d.syncerConfig.FromBlock)
	}
	return nil
}

// Sync runs the synchronization loop until the context is done.
//   - firstBlockNumber != nil: it must be equal to syncerConfig.FromBlock, the syncer starts from it
//     if there are no processed blocks.
//   - firstBlockNumber == nil (lazy mode): if there are no processed blocks the syncer waits until
//     SyncNextBlock creates the starting point, and continues from the block after it.
func (d *EVMDriver) Sync(ctx context.Context, firstBlockNumber *uint64) {
	if err := d.checkFirstBlockNumberParams(firstBlockNumber); err != nil {
		d.logger.Fatalf("error in firstBlockNumber parameter: %v", err)
	}
	d.waitForFirstBlock.Store(firstBlockNumber == nil)
	attempts := 0
	for {
		if ctx.Err() != nil {
			d.logger.Info("context cancelled")
			return
		}
		if err := d.syncStep(ctx); err != nil {
			attempts++
			d.logger.Error("error during syncing ", err)
			d.rh.Handle(ctx, "Sync", attempts)
			continue
		}
		attempts = 0
	}
}

// SyncNextBlock downloads and processes the given blockNum as a bootstrap step: it creates the
// starting point of a syncer that runs in lazy mode (see Sync).
// It requires that no block has been processed yet, otherwise it returns
// aggkitsync.ErrAlreadyBootstrapped, that callers may safely ignore.
// It waits until the multidownloader has the block available or the context is done.
func (d *EVMDriver) SyncNextBlock(ctx context.Context, blockNum uint64) error {
	d.bootstrapMutex.Lock()
	defer d.bootstrapMutex.Unlock()

	lastBlockHeader, err := d.processor.GetLastProcessedBlockHeader(ctx)
	if err != nil {
		return fmt.Errorf("SyncNextBlock: getting last processed block: %w", err)
	}
	if lastBlockHeader != nil {
		return aggkitsync.ErrAlreadyBootstrapped
	}
	// The downloader returns the blocks after the given header. A zero hash marks it as a
	// header that must not be checked for reorgs
	syncerConfig := d.syncerConfig
	var previousBlockHeader *aggkittypes.BlockHeader
	if blockNum > 0 {
		previousBlockHeader = &aggkittypes.BlockHeader{Number: blockNum - 1, Hash: aggkitcommon.ZeroHash}
	} else {
		syncerConfig.FromBlock = 0
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		blocks, err := d.downloader.DownloadNextBlocks(ctx, previousBlockHeader, 1, syncerConfig)
		if errors.Is(err, ErrLogsNotAvailable) {
			d.logger.Debugf("SyncNextBlock: block %d is not available yet, waiting", blockNum)
			if !d.wait(ctx, d.rh.RetryAfterErrorPeriod) {
				return ctx.Err()
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("SyncNextBlock: downloading block %d: %w", blockNum, err)
		}
		if blocks == nil || len(blocks.Data) != 1 || blocks.Data[0].Num != blockNum {
			return fmt.Errorf("SyncNextBlock: unexpected download result for block %d", blockNum)
		}
		if err := d.processor.ProcessBlocks(ctx, blocks); err != nil {
			return fmt.Errorf("SyncNextBlock: processing block %d: %w", blockNum, err)
		}
		return nil
	}
}

// wait waits the given period, it returns false if the context is done before
func (d *EVMDriver) wait(ctx context.Context, period time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(period):
		return true
	}
}

func (d *EVMDriver) syncStep(ctx context.Context) error {
	if d.compatibilityChecker != nil {
		if err := d.compatibilityChecker.Check(ctx, nil); err != nil {
			err := fmt.Errorf("Multidownloader_EVMDriver: error checking compatibility data between downloader (runtime)"+
				" and processor (db): %w", err)
			return err
		}
		d.compatibilityChecker = nil // only check once
	}

	lastBlockHeader, err := d.processor.GetLastProcessedBlockHeader(ctx)
	if err != nil {
		return fmt.Errorf("Multidownloader_EVMDriver: error getting last processed block from processor: %w", err)
	}
	if lastBlockHeader == nil && d.waitForFirstBlock.Load() {
		d.logger.Debugf("Multidownloader_EVMDriver: no processed blocks found, waiting %s for the starting point",
			d.rh.RetryAfterErrorPeriod)
		d.wait(ctx, d.rh.RetryAfterErrorPeriod)
		return nil
	}
	d.logger.Debugf("Multidownloader_EVMDriver: starting sync from last processed block: %s", lastBlockHeader.Brief())
	blocks, err := d.downloader.DownloadNextBlocks(ctx,
		lastBlockHeader,
		d.syncBlockChunkSize,
		d.syncerConfig)

	if err != nil {
		switch {
		case mdrtypes.IsReorgedError(err):
			if reorgErr := d.handleReorg(ctx, mdrtypes.CastReorgedError(err)); reorgErr != nil {
				return fmt.Errorf("Multidownloader_EVMDriver: error handling reorg: %w", reorgErr)
			}
			// Reorg processed
			return nil
		case errors.Is(err, ErrLogsNotAvailable):
			d.logger.Debug("Multidownloader_EVMDriver: no logs available yet, waiting to retry")
			return nil
		case errors.Is(err, aggkittypes.ErrTransactionInclusionMismatch):
			// The downloaded logs are stale: their block was reorged away and the multidownloader
			// has not replaced it yet. It is not a failure of this syncer, wait and download again
			d.logger.Warnf("Multidownloader_EVMDriver: stale logs downloaded, waiting %s to retry: %v",
				d.rh.RetryAfterErrorPeriod, err)
			d.wait(ctx, d.rh.RetryAfterErrorPeriod)
			return nil
		default:
			return fmt.Errorf("Multidownloader_EVMDriver: error downloading blocks: %w", err)
		}
	}
	if err = d.processBlocks(ctx, blocks); err != nil {
		return fmt.Errorf("Multidownloader_EVMDriver: error processing blocks: %w", err)
	}
	if blocks != nil {
		LastProcessedBlock := blocks.Data.LastBlock()
		d.logger.Debugf("Multidownloader_EVMDriver: processed %d blocks, percent %.2f%% complete. LastBlock: %s",
			len(blocks.Data), blocks.CompletionPercentage, LastProcessedBlock.Brief())
	}
	return nil
}

func (d *EVMDriver) processBlocks(ctx context.Context, data *mdrsynctypes.DownloadResult) error {
	if data == nil || len(data.Data) == 0 {
		return nil
	}

	err := d.withRetry(ctx, "processBlocks", func() error {
		return d.processor.ProcessBlocks(ctx, data)
	})
	if errors.Is(err, aggkitsync.ErrInconsistentState) {
		// The processor halted while processing this in-memory batch (nothing was persisted:
		// the processing tx rolled back). Retrying the same batch can never succeed, most likely
		// it was built from an undetected L1 tip reorg. Discard it and reset the processor to its
		// last committed block (a zero-row purge that unhalts it), then propagate the error so the
		// Sync loop backs off and re-downloads the range from the last committed block.
		firstBlock := data.Data[0].Num
		d.logger.Errorf("processor halted while processing in-memory batch [%d..%d], most likely built from "+
			"an undetected L1 tip reorg: %v. Discarding the batch and resetting the processor to its last "+
			"committed block; the range will be re-downloaded", firstBlock, data.Data.LastBlock().Num, err)
		if reorgErr := d.processor.Reorg(ctx, firstBlock); reorgErr != nil {
			return fmt.Errorf("recovering from inconsistent state: processor.Reorg(%d) failed: %w "+
				"(original error: %v)", firstBlock, reorgErr, err)
		}
		return err
	}
	// If no error update percentage
	if err == nil {
		d.setCompletionPercentage(data.CompletionPercentage)
	}
	return err
}

func (d *EVMDriver) handleReorg(ctx context.Context, err *mdrtypes.ReorgedError) error {
	d.logger.Warnf("reorg detected: %s", err.Error())
	return d.withRetry(ctx, "handleReorg", func() error {
		return d.processor.Reorg(ctx, err.BlockRangeReorged.FromBlock)
	})
}

// withRetry is a helper wrapper function that invokes the fn callback on failed attempts.
// It aborts (returning the error) if fn reports an inconsistent state: a halted processor can
// never succeed on the same input, so retrying is pointless — the caller must recover instead.
func (d *EVMDriver) withRetry(ctx context.Context, opName string, fn func() error) error {
	attempts := 0
	for {
		select {
		case <-ctx.Done():
			d.logger.Warnf("context canceled during %s", opName)
			return nil
		default:
			err := fn()
			if err != nil {
				if errors.Is(err, aggkitsync.ErrInconsistentState) {
					d.logger.Errorf("%s returned inconsistent-state, aborting retries: %v", opName, err)
					return err
				}
				attempts++
				d.logger.Errorf("error during %s (attempt %d): %v", opName, attempts, err)
				d.rh.Handle(ctx, opName, attempts)
			} else {
				return nil
			}
		}
	}
}

func (d *EVMDriver) GetCompletionPercentage() *float64 {
	d.mutex.Lock()
	defer d.mutex.Unlock()
	// This is done to copy the value avoid passing internal
	// pointer.
	if d.completionPercentage == nil {
		return nil
	}
	percent := *d.completionPercentage
	return &percent
}

func (d *EVMDriver) setCompletionPercentage(percent float64) {
	d.mutex.Lock()
	defer d.mutex.Unlock()
	d.completionPercentage = &percent
}
