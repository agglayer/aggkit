package claimer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/agglayer/aggkit/log"
	exitcertificate "github.com/agglayer/aggkit/tools/exit_certificate"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
)

// inheritPendingBridges gives the run a claimer starts with, when it comes from the archive layout without
// step-pending-l2-bridges.json (a delta run never has one), the pending pre-certificate bridges follow mode
// would hold had it started on the last earlier run of the same source that has the file and followed up to
// this one: that run's list, filtered by carryPending through every run after it (each of their
// certificates may cover some of them), this one included. /health says where the list comes from
// (RunInfo.PendingBridgesFromHeight), as in follow mode.
//
// It walks back one height at a time reading only manifests; it then downloads the pending bridges of the
// run found and, of every run in between, the certificate and local exit tree carryPending needs, into a
// temporary directory of cfg.RunDataDir removed on return. No earlier run with the file (the walk stops at
// the first height not archived, or at height 0) leaves the run without pending bridges, as before.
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
	for h := from + 1; h < ref.Height && len(pending) > 0; h++ {
		if pending, err = carryThroughArchivedRun(ctx, store, ref.Base.Run(ref.NetworkID, h), tmp, pending,
			logger); err != nil {
			return fmt.Errorf("pending bridges of the run of height %d through the run of height %d: %w", from, h, err)
		}
	}
	if len(pending) > 0 {
		if pending, err = carryPending(pending, run.claimer); err != nil {
			return err
		}
	}
	if len(pending) == 0 {
		logger.Infof("the %d pending pre-certificate bridges of the run of height %d are all covered by the "+
			"certificates after it: serving none", loaded, from)
		return nil
	}
	run.claimer.WithPendingBridges(pending)
	if run.info != nil {
		run.info.PendingBridgesFromHeight = &from
	}
	logger.Infof("the run of height %d has no %s: serving %d of the %d pending pre-certificate bridges of the "+
		"run of height %d (the others are covered by the certificates in between)",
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

// carryThroughArchivedRun applies carryPending to pending for the run archived at loc, as follow mode does
// when it switches to it: it downloads the run (certificate and local exit tree) into tmp, and removes it.
func carryThroughArchivedRun(
	ctx context.Context, store runarchive.ObjectStore, loc runarchive.Location, tmp string,
	pending []exitcertificate.PendingBridge, logger *log.Logger,
) ([]exitcertificate.PendingBridge, error) {
	files, err := fetchRun(ctx, store, loc, tmp, logger)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.RemoveAll(files.Dir); err != nil {
			logger.Warnf("remove %s: %v", files.Dir, err)
		}
	}()
	if files.PendingBridges != "" {
		// lastRunWithPendingBridges stops at the last run with the file: none in between has it.
		return nil, fmt.Errorf("%s has %s", loc, exitcertificate.FileStepPendingBridges)
	}
	cert, err := LoadCertificate(files.Certificate)
	if err != nil {
		return nil, err
	}
	tree, err := OpenLocalExitTree(ctx, files.LocalExitTreeDB, logger)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := tree.Close(); err != nil {
			logger.Warnf("closing local exit tree: %v", err)
		}
	}()
	return carryPending(pending, &Claimer{cert: cert, localTree: tree})
}
