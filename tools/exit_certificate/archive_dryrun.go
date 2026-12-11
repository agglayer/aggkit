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
// real upload would do and reports it, writing nothing but a copy of the redacted parameters:
//
//   - the archive is only read (the manifest of the location, the attributes of every object of the run and
//     the permission to create objects): ObjectStore.Create is never called;
//   - the output dir is left as it was but for one file, exit-certificate-parameters.toml (the redacted
//     parameters the real upload would archive, written by runUpload so they can be inspected; it is not a
//     file of the run). Everything else is byte-for-byte untouched: no archive-manifest.json (its local
//     copy marks the dir as already uploaded), no copy of options.archiveMetaFiles into metafiles/
//     (planMetaFiles goes through what copyMetaFiles would do, and they are hashed from their source paths,
//     under the path they would get), no WAL checkpoint of the SQLite databases (a database with a
//     non-empty WAL is hashed from a checkpointed copy made in the system temp dir, see
//     checkpointedCopies), and no upload temp dir in the archive cache.
//
// The parameters of the run are part of the plan: the redacted TOML the real upload would archive is logged
// whole and left in the output dir (it is what would become public in the archive, so the operator can read
// it first), and its object is checked like the others.
//
// It fails where the real upload would: runarchive.ErrRunExists, runarchive.ErrObjectConflict, and
// runarchive.ErrNoCreatePermission when the store says these credentials cannot create objects. When it
// cannot work out what the real upload would hash, it fails with ErrDryRunInconclusive.
func dryRunUpload(
	ctx context.Context, cfg *Config, open archiveOpener, loc runarchive.Location, mode string,
	wait *StepWaitResult, header *certificateHeader, params *runarchive.Parameters,
) error {
	dir := cfg.Options.OutputDir
	log.Infof("DRY RUN: planning the upload of %s into %s, nothing will be written", dir, loc)

	files, sources, err := dryRunUploadFiles(cfg)
	if err != nil {
		return err
	}
	sources, removeCopies, err := checkpointedCopies(ctx, dir, files, sources)
	defer removeCopies()
	if err != nil {
		return err
	}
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

	plan, err := runarchive.PlanUpload(ctx, store, loc, dir, files, sources, ArchiveDataVersion, info, params)
	if plan != nil {
		logUploadPlan(dir, loc, plan)
	}
	if err != nil {
		// The plan did not get to say what the archive would hold: these are the parameters of this run.
		log.Info(dryRunParametersReport(loc, params.Data, nil, true))
		return fmt.Errorf("step %s: %w", stepUpload, err)
	}
	// The parameters shown, and left in the output dir, are the ones the archive would hold after the real
	// upload: those of this run, unless the archive already has other ones, which it keeps.
	archived, same, err := syncLocalParameters(ctx, store, loc, dir, plan.Manifest, params)
	if err != nil {
		return fmt.Errorf("step %s: %w", stepUpload, err)
	}
	log.Info(dryRunParametersReport(loc, archived, plan.Manifest.Parameters, same))
	if plan.AlreadyComplete {
		log.Infof("DRY RUN: %s already holds this run (same files): the real upload would upload nothing", loc)
	} else {
		created := len(plan.ToUpload)
		if plan.Parameters == runarchive.ParametersToUpload {
			created++
		}
		log.Infof("DRY RUN: the real upload would create %d objects and %s in %s (%d already archived)",
			created, runarchive.ManifestFile, loc, len(plan.Reused))
	}
	log.Infof("DRY RUN: nothing was written to %s, and %s is untouched (no %s, no %s/ copy) but for %s",
		loc, dir, runarchive.ManifestFile, dirMetaFiles, runarchive.ParametersFile)
	log.Info("STEP UPLOAD dry run complete")
	return nil
}

// dryRunParametersReport is what the dry run prints about the parameters of the run: the redacted TOML the
// archive would hold after the real upload, whole (data, also left in the output dir), and where it comes
// from. same says whether they are the parameters of this run; when they are not, the archive already has
// other ones (entry: a run already complete there, or the object of an earlier partial upload) and the real
// upload keeps them. data is nil when the archived run has none (a version 1 manifest).
func dryRunParametersReport(
	loc runarchive.Location, data []byte, entry *runarchive.ParametersEntry, same bool,
) string {
	name := loc.ObjectName(runarchive.ParametersFile)
	switch {
	case same && entry == nil: // not planned
		return fmt.Sprintf("DRY RUN: parameters of this run, as the real upload would archive them as %s "+
			"(redacted, %d bytes):\n%s", name, len(data), data)
	case same:
		return fmt.Sprintf("DRY RUN: parameters the real upload would archive as %s (redacted, %d bytes, from the "+
			"%s file with sha256 %s):\n%s", name, len(data), entry.SourceFormat, entry.SourceSHA256, data)
	case entry == nil:
		return fmt.Sprintf("DRY RUN: the run archived at %s has no parameters (manifest version 1) and the real "+
			"upload would add none: no %s is left in the output dir", loc, runarchive.ParametersFile)
	default:
		return fmt.Sprintf("DRY RUN: %s already holds other parameters than the ones of this run, and the real "+
			"upload would keep them (the archive is write-once). These are the archived ones (redacted, %d bytes, "+
			"sha256 %s, from a %s file with sha256 %s):\n%s", name, len(data), entry.SHA256, entry.SourceFormat,
			entry.SourceSHA256, data)
	}
}

// dryRunUploadFiles lists the files the real upload would archive, without copying the meta files. It
// follows the order of the real upload: first what copyMetaFiles would do to metafiles/ (planMetaFiles, with
// its errors), then the collection of the output dir, where metafiles/ is not walked but taken from that
// plan: one metafiles/<basename> per options.archiveMetaFiles entry and nothing else, whatever the directory
// holds now. sources maps each of those to the file it would be copied from. As in the real upload, a dir
// already uploaded (local manifest copy) or without meta files configured keeps the metafiles/ it has.
func dryRunUploadFiles(cfg *Config) (files []string, sources map[string]string, err error) {
	dir := cfg.Options.OutputDir
	metaFiles := cfg.Options.ArchiveMetaFiles
	skip := uploadSkip(cfg)
	uploaded := fileExists(filepath.Join(dir, runarchive.ManifestFile))
	if uploaded && len(metaFiles) > 0 {
		log.Warnf("⚠️  %s was already archived: options.archiveMetaFiles are not copied again", dir)
	}
	if uploaded || len(metaFiles) == 0 {
		files, err = runarchive.CollectFiles(dir, skip)
		return files, nil, err
	}

	planned, err := planMetaFiles(cfg.Options)
	if err != nil {
		return nil, nil, err
	}
	files, err = runarchive.CollectFiles(dir, func(rel string, isDir bool) bool {
		// The metafiles directory is not walked: after copyMetaFiles it holds exactly the planned files.
		return (isDir && rel == dirMetaFiles) || skip(rel, isDir)
	})
	if err != nil {
		return nil, nil, err
	}
	if skip(dirMetaFiles, true) {
		return files, nil, nil
	}
	sources = make(map[string]string, len(planned))
	for name, src := range planned {
		rel := dirMetaFiles + "/" + name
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

// checkpointedCopies handles the SQLite databases of the run that still have frames in their WAL. The real
// upload moves them into the main file first (checkpointSQLiteFiles) and archives the result, so the file as
// it is now is not what would be hashed: a plan made from it could say "already archived" or "to upload"
// where the real upload finds another run or a conflicting object, or the other way round. The dry run
// cannot checkpoint the database (it would change the output dir), so it copies the main file and its WAL to
// a new directory in the system temp dir (os.TempDir, i.e. $TMPDIR), checkpoints the copy with the same
// statement, and adds it to sources so PlanUpload hashes the copy.
//
// It returns sources with those entries added and the function that removes the copies (never nil). If a
// copy cannot be made or checkpointed (no room in the temp dir, a temp dir inside the output dir, a damaged
// WAL), the dry run fails with ErrDryRunInconclusive rather than give a verdict it cannot back.
func checkpointedCopies(
	ctx context.Context, dir string, files []string, sources map[string]string,
) (map[string]string, func(), error) {
	tmpRoot := ""
	cleanup := func() {
		if tmpRoot == "" {
			return
		}
		if err := os.RemoveAll(tmpRoot); err != nil {
			log.Warnf("DRY RUN: remove %s: %v", tmpRoot, err)
		}
	}
	for _, rel := range files {
		if _, planned := sources[rel]; planned || !strings.HasSuffix(rel, ".sqlite") {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if info, err := os.Stat(p + "-wal"); err != nil || info.Size() == 0 {
			continue
		}
		inconclusive := func(err error) error {
			return fmt.Errorf("%w: %s has a non-empty WAL, which the real upload checkpoints before hashing the "+
				"database, and a checkpointed copy could not be made in %s (point TMPDIR at a directory outside "+
				"the output dir with room for the database, or close the process that has it open): %w",
				ErrDryRunInconclusive, p, os.TempDir(), err)
		}
		if tmpRoot == "" {
			if isUnderDir(os.TempDir(), dir) {
				return sources, cleanup, inconclusive(
					fmt.Errorf("the temp dir %s is inside the output dir", os.TempDir()))
			}
			root, err := os.MkdirTemp("", "exit-certificate-dry-run-*")
			if err != nil {
				return sources, cleanup, inconclusive(err)
			}
			tmpRoot = root
		}
		log.Warnf("⚠️  DRY RUN: %s has a non-empty WAL (is a process still using it? the real upload fails if the "+
			"database is busy). Hashing a checkpointed copy made in %s; the database itself is not touched", p, tmpRoot)
		copyDir, err := os.MkdirTemp(tmpRoot, "db-*")
		if err != nil {
			return sources, cleanup, inconclusive(err)
		}
		copyPath := filepath.Join(copyDir, filepath.Base(p))
		if err := copyFile(p, copyPath); err != nil {
			return sources, cleanup, inconclusive(err)
		}
		if err := copyFile(p+"-wal", copyPath+"-wal"); err != nil {
			return sources, cleanup, inconclusive(err)
		}
		if err := checkpointSQLite(ctx, copyPath); err != nil {
			return sources, cleanup, inconclusive(fmt.Errorf("checkpoint the copy: %w", err))
		}
		if sources == nil {
			sources = map[string]string{}
		}
		sources[rel] = copyPath
	}
	return sources, cleanup, nil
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
	switch p := m.Parameters; {
	case p != nil && plan.AlreadyComplete:
		log.Infof("  params:   %s (%d bytes, sha256 %s): already archived with the run, not uploaded again",
			p.Path, p.Size, p.SHA256)
	case p != nil:
		log.Infof("  params:   %s (%d bytes uncompressed, sha256 %s, source %s sha256 %s): %s",
			p.Path, p.Size, p.SHA256, p.SourceFormat, p.SourceSHA256, plan.Parameters)
	case plan.AlreadyComplete:
		log.Infof("  params:   none: the run was archived without them (manifest version %d) and stays so", m.Version)
	default: // the plan stopped before looking at the parameters object
		log.Infof("  params:   %s: not checked", runarchive.ParametersFile)
	}
	if plan.CreatePermissionErr != nil {
		log.Warnf("⚠️  DRY RUN: the permission to create objects in %s could not be checked (%v): the real upload "+
			"may still be refused", loc, plan.CreatePermissionErr)
	}
	if raw, err := json.MarshalIndent(m, "", "  "); err == nil {
		log.Debugf("DRY RUN: manifest the real upload would write as %s:\n%s", runarchive.ManifestFile, raw)
	}
}
