package claimer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/agglayer/aggkit/aggkit/log"
	exitcertificate "github.com/agglayer/aggkit/aggkit/tools/exit_certificate"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
)

// inheritPendingBridges gives the run a claimer starts with, when it comes from the archive layout without
// step-pending-l2-bridges.json (a delta run never has one), the pending pre-certificate bridges follow mode
// would hold had it started on the last earlier run of the same source that has the file and followed up to
// this one: that run's list, filtered once by carryPending against this run. /health says where the list
// comes from (RunInfo.PendingBridgesFromHeight), as in follow mode.
//
// One carryPending is enough: every run of a source serves the full certificate, so its first deposit count
// (certificateFirstDepositCount: leaf count minus the certificate's exits) is the same at every height, and
// filtering through each run in between gives the same list.
//
// It walks back one height at a time reading only manifests, then downloads only the pending bridges of the
// run found, into a temporary directory of cfg.RunDataDir removed on return. No earlier run with the file
// (the walk stops at the first height not archived, or at height 0) leaves the run without pending bridges,
// as before.
func inheritPendingBridges(
	ctx context.Context, cfg *Config, run *servedRun, open archiveOpener, logger *log.Logger,
) error {
	if run.files == nil || run.files.Source == nil || run.files.PendingBridges != "" {
		return nil
	}
	ref, err := cfg.runRef()
	if err != nil {
		return err
	}
	if !ref.InLayout {
		logger.Warnf("the run served has no %s and runSource is not in the archive layout "+
			"(<base>/<networkID>/<height>): no earlier run to take the pending pre-certificate bridges from",
			exitcertificate.FileStepPendingBridges)
		return nil
	}
	store, closeStore, err := open(ctx, ref.Base.Bucket)
	if err != nil {
		return fmt.Errorf("open the archive of runSource: %w", err)
	}
	defer func() {
		if err := closeStore(); err != nil {
			logger.Warnf("close archive store: %v", err)
		}
	}()

	from, found, err := lastRunWithPendingBridges(ctx, store, ref, logger)
	if err != nil || !found {
		return err
	}
	tmp, err := os.MkdirTemp(cfg.RunDataDir, ".pending-bridges-")
	if err != nil {
		return fmt.Errorf("pending bridges of earlier runs: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(tmp); err != nil {
			logger.Warnf("remove %s: %v", tmp, err)
		}
	}()

	pending, err := downloadPendingBridges(ctx, store, ref.Base.Run(ref.NetworkID, from), tmp)
	if err != nil {
		return err
	}
	loaded := len(pending)
	if len(pending) > 0 {
		if pending, err = carryPending(pending, run.claimer); err != nil {
			return err
		}
	}
	if len(pending) == 0 {
		logger.Infof("the %d pending pre-certificate bridges of the run of height %d are all covered by the "+
			"certificate of the run served: serving none", loaded, from)
		return nil
	}
	run.claimer.WithPendingBridges(pending)
	if run.info != nil {
		run.info.PendingBridgesFromHeight = &from
	}
	logger.Infof("the run of height %d has no %s: serving %d of the %d pending pre-certificate bridges of the "+
		"run of height %d (the others are covered by the certificate of the run served)",
		ref.Height, exitcertificate.FileStepPendingBridges, len(pending), loaded, from)
	return nil
}

// lastRunWithPendingBridges returns the height of the last run archived before ref with
// step-pending-l2-bridges.json, reading manifests from ref.Height-1 down. It reports false when it reaches a
// height that is not archived (or height 0) first.
func lastRunWithPendingBridges(
	ctx context.Context, store runarchive.ObjectStore, ref *runRef, logger *log.Logger,
) (uint64, bool, error) {
	for h := ref.Height; h > 0; {
		h--
		loc := ref.Base.Run(ref.NetworkID, h)
		manifest, err := runarchive.ReadManifest(ctx, store, loc)
		switch {
		case errors.Is(err, runarchive.ErrIncompleteRun):
			logger.Infof("the run of height %d has no %s and no run archived between %s and it has one: serving "+
				"no pending pre-certificate bridges", ref.Height, exitcertificate.FileStepPendingBridges, loc)
			return 0, false, nil
		case err != nil:
			return 0, false, fmt.Errorf("look for the pending bridges of earlier runs: %w", err)
		}
		if _, ok := manifest.File(exitcertificate.FileStepPendingBridges); ok {
			return h, true, nil
		}
	}
	logger.Infof("no run archived before height %d has %s: serving no pending pre-certificate bridges",
		ref.Height, exitcertificate.FileStepPendingBridges)
	return 0, false, nil
}

// downloadPendingBridges downloads and parses step-pending-l2-bridges.json of the run archived at loc.
func downloadPendingBridges(
	ctx context.Context, store runarchive.ObjectStore, loc runarchive.Location, tmp string,
) ([]exitcertificate.PendingBridge, error) {
	dir := runarchive.CacheDir(tmp, loc)
	_, err := runarchive.Download(ctx, store, loc, dir, func(m *runarchive.Manifest) ([]string, error) {
		if err := runarchive.CheckDataVersion(m, SupportedDataVersions); err != nil {
			return nil, err
		}
		return []string{exitcertificate.FileStepPendingBridges}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("download the pending bridges of %s: %w", loc, err)
	}
	return LoadPendingBridges(filepath.Join(dir, exitcertificate.FileStepPendingBridges))
}
