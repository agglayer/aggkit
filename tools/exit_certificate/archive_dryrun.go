package exit_certificate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/agglayer/aggkit/log"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
)

// dryRunUpload is `--dry-run --step upload`, called by runUpload once the run passed the pre-upload checks
// (settled, certificate tied to the settlement, location from the certificate height). It works out what the
// real upload would do and reports it, writing nothing:
//
//   - the archive is only read (the manifest of the location, the attributes of every object of the run and
//     the permission to create objects): ObjectStore.Create is never called;
//   - the output dir is left byte-for-byte as it was: no archive-manifest.json (its local copy marks the dir
//     as already uploaded), no copy of options.archiveMetaFiles into metafiles/ (they are hashed from their
//     source paths, under the path they would get), no WAL checkpoint of the SQLite databases, and no upload
//     temp dir in the archive cache.
//
// It fails where the real upload would: runarchive.ErrRunExists, runarchive.ErrObjectConflict, and
// runarchive.ErrNoCreatePermission when the store says these credentials cannot create objects.
func dryRunUpload(
	ctx context.Context, cfg *Config, open archiveOpener, loc runarchive.Location, mode string,
	wait *StepWaitResult, header *certificateHeader,
) error {
	dir := cfg.Options.OutputDir
	log.Infof("DRY RUN: planning the upload of %s into %s, nothing will be written", dir, loc)

	files, sources, err := dryRunUploadFiles(cfg)
	if err != nil {
		return err
	}
	warnPendingSQLiteWAL(dir, files)
	for _, warning := range missingRunFiles(files) {
		log.Warnf("⚠️  %s", warning)
	}

	info, err := uploadManifestInfo(cfg, mode, wait, header)
	if err != nil {
		return err
	}
	store, closeStore, err := open(ctx, loc.Bucket)
	if err != nil {
		return fmt.Errorf("open the archive of options.archiveURI: %w", err)
	}
	defer func() {
		if err := closeStore(); err != nil {
			log.Warnf("close archive store: %v", err)
		}
	}()

	plan, err := runarchive.PlanUpload(ctx, store, loc, dir, files, sources, ArchiveDataVersion, info)
	if plan != nil {
		logUploadPlan(dir, loc, plan)
	}
	if err != nil {
		return fmt.Errorf("step %s: %w", stepUpload, err)
	}
	if plan.AlreadyComplete {
		log.Infof("DRY RUN: %s already holds this run (same files): the real upload would upload nothing", loc)
	} else {
		log.Infof("DRY RUN: the real upload would create %d objects and %s in %s (%d already archived)",
			len(plan.ToUpload), runarchive.ManifestFile, loc, len(plan.Reused))
	}
	log.Infof("DRY RUN: nothing was written to %s, and %s is untouched (no %s, no %s/ copy)",
		loc, dir, runarchive.ManifestFile, dirMetaFiles)
	log.Info("STEP UPLOAD dry run complete")
	return nil
}

// dryRunUploadFiles lists the files the real upload would archive, without copying the meta files: the
// output dir as it is, except that metafiles/ is replaced by what copyMetaFiles would leave there (one
// metafiles/<basename> per options.archiveMetaFiles entry, nothing else). sources maps each of those to the
// file it would be copied from. As in the real upload, a dir already uploaded (local manifest copy) keeps
// the metafiles/ it has.
func dryRunUploadFiles(cfg *Config) (files []string, sources map[string]string, err error) {
	dir := cfg.Options.OutputDir
	files, err = runarchive.CollectFiles(dir, uploadSkip(cfg))
	if err != nil {
		return nil, nil, err
	}
	metaFiles := cfg.Options.ArchiveMetaFiles
	if fileExists(filepath.Join(dir, runarchive.ManifestFile)) {
		if len(metaFiles) > 0 {
			log.Warnf("⚠️  %s was already archived: options.archiveMetaFiles are not copied again", dir)
		}
		return files, nil, nil
	}
	if len(metaFiles) == 0 {
		return files, nil, nil
	}

	files = slices.DeleteFunc(files, func(rel string) bool { return strings.HasPrefix(rel, dirMetaFiles+"/") })
	sources = make(map[string]string, len(metaFiles))
	for _, src := range metaFiles {
		if err := checkMetaFile(src); err != nil {
			return nil, nil, fmt.Errorf("options.archiveMetaFiles: %w", err)
		}
		rel := dirMetaFiles + "/" + filepath.Base(filepath.Clean(src))
		if runarchive.IsTransientFile(rel) { // copied, but never archived (see runarchive.CollectFiles)
			continue
		}
		log.Infof("DRY RUN: meta file %s not copied to %s, hashed where it is",
			src, filepath.Join(dir, filepath.FromSlash(rel)))
		files = append(files, rel)
		sources[rel] = src
	}
	sort.Strings(files)
	return files, sources, nil
}

// warnPendingSQLiteWAL warns about the SQLite databases of the run with frames still in their WAL: the real
// upload checkpoints them into the main file first (checkpointSQLiteFiles), which the dry run does not do
// because it would change the output dir.
func warnPendingSQLiteWAL(dir string, files []string) {
	for _, rel := range files {
		if !strings.HasSuffix(rel, ".sqlite") {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if info, err := os.Stat(p + "-wal"); err != nil || info.Size() == 0 {
			continue
		}
		log.Warnf("⚠️  DRY RUN: %s has a non-empty WAL. The real upload checkpoints it first (and fails if a "+
			"process still uses the database), so its size and sha256 will differ from this plan", p)
	}
}

// missingRunFiles returns one warning per file a later reader of the archived run expects and the run does
// not have. The archive is write-once and the location is fixed by the certificate height, so they cannot be
// added after the real upload.
func missingRunFiles(files []string) []string {
	var warnings []string
	has := func(name string) bool { return slices.Contains(files, name) }
	if !has(FileStepPendingBridges) {
		warnings = append(warnings, fmt.Sprintf("%s is not in the run: the exit_certificate_claimer will serve no "+
			"pending pre-certificate bridges from it. Run --step pending_claims before the real upload if you want "+
			"it archived", FileStepPendingBridges))
	}
	m := &runarchive.Manifest{Files: make([]runarchive.FileEntry, 0, len(files))}
	for _, rel := range files {
		m.Files = append(m.Files, runarchive.FileEntry{Path: rel})
	}
	for _, name := range previousRunRequiredFiles(m) {
		if !has(name) {
			warnings = append(warnings, fmt.Sprintf(
				"%s is not in the run: once archived it cannot be the options.previousRun of a delta", name))
		}
	}
	return warnings
}

// logUploadPlan reports what the real upload would do: the target, the info of the manifest and every file
// with its size and what would happen to its object. The whole would-be manifest goes to the debug log
// (--verbose); it is never written to a file.
func logUploadPlan(dir string, loc runarchive.Location, plan *runarchive.UploadPlan) {
	m := plan.Manifest
	log.Infof("DRY RUN: upload plan of %s", dir)
	log.Infof("  target:   %s (manifest %s)", loc, loc.ObjectName(runarchive.ManifestFile))
	log.Infof("  manifest: version %d, data version %d, compression %s", m.Version, m.DataVersion, m.Compression)
	keys := make([]string, 0, len(m.Info))
	for k := range m.Info {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		log.Infof("  info:     %s = %s", k, m.Info[k])
	}

	status := func(rel string) string {
		switch {
		case plan.AlreadyComplete || slices.Contains(plan.Reused, rel):
			return "already archived"
		case slices.Contains(plan.Conflicts, rel):
			return "CONFLICT: archived with other content"
		case slices.Contains(plan.ToUpload, rel):
			return "to upload"
		default: // the plan stopped before looking at the objects (e.g. another run at the location)
			return "not checked"
		}
	}
	var total int64
	for _, f := range m.Files {
		total += f.Size
		log.Infof("  file:     %s (%d bytes, sha256 %s): %s", f.Path, f.Size, f.SHA256, status(f.Path))
	}
	log.Infof("  total:    %d files, %d bytes before compression", len(m.Files), total)
	if plan.CreatePermissionErr != nil {
		log.Warnf("⚠️  DRY RUN: the permission to create objects in %s could not be checked (%v): the real upload "+
			"may still be refused", loc, plan.CreatePermissionErr)
	}
	if raw, err := json.MarshalIndent(m, "", "  "); err == nil {
		log.Debugf("DRY RUN: manifest the real upload would write as %s:\n%s", runarchive.ManifestFile, raw)
	}
}
