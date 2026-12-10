package exit_certificate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	agglayertypes "github.com/agglayer/aggkit/agglayer/types"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive/mocks"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// snapshotDir records every entry under dir: its mode, size, modification time and content hash. Two equal
// snapshots mean the directory was left byte-for-byte unchanged.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := info.Mode().String()
		if !d.IsDir() {
			content, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(content)
			entry += " " + info.ModTime().String() + " " + hex.EncodeToString(sum[:])
		}
		snap[rel] = entry
		return nil
	}))
	return snap
}

// dryRunTestRun writes a settled run inside a parent directory the test owns, so it can check that nothing
// (archive cache, temp dirs) appears next to the output dir either. It returns the parent and the config of
// a dry-run upload with two meta files.
func dryRunTestRun(t *testing.T) (string, *Config) {
	t.Helper()
	src, _ := writePreviousRun(t, fileSignedCertificate, 3, nil)
	parent := t.TempDir()
	dir := filepath.Join(parent, "output")
	require.NoError(t, os.CopyFS(dir, os.DirFS(src)))
	// A WAL with frames: the real upload checkpoints it (changing the dir), the dry run must not.
	require.NoError(t, os.WriteFile(filepath.Join(dir, fileStepGLiteDB+"-wal"), []byte("pending frames"), 0o600))

	metaDir := filepath.Join(parent, "meta")
	require.NoError(t, os.MkdirAll(metaDir, 0o755))
	notes := filepath.Join(metaDir, "notes.md")
	require.NoError(t, os.WriteFile(notes, []byte("# run notes"), 0o600))
	return parent, &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
		OutputDir: dir, ArchiveURI: testArchiveURI, ArchiveMetaFiles: []string{notes}, DryRun: true,
	}}
}

// TestDryRunUploadWritesNothing: a dry-run upload of a run the real upload would accept succeeds, never
// calls ObjectStore.Create (the mock has no expectation for it) and leaves the output dir, and what is
// around it, exactly as it was.
func TestDryRunUploadWritesNothing(t *testing.T) {
	t.Parallel()
	parent, cfg := dryRunTestRun(t)
	before := snapshotDir(t, parent)

	loc, err := runarchive.ParseURI(testRunURI)
	require.NoError(t, err)
	store := mocks.NewObjectStore(t)
	store.EXPECT().NewReader(mock.Anything, loc.ObjectName(runarchive.ManifestFile)).
		Return(nil, runarchive.ErrObjectNotExist).Once()
	var checked []string
	store.EXPECT().Attrs(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, name string) (runarchive.ObjectAttrs, error) {
			checked = append(checked, name)
			return runarchive.ObjectAttrs{}, runarchive.ErrObjectNotExist
		})
	store.EXPECT().CanCreateObjects(mock.Anything).Return(true, nil).Once()
	open := func(context.Context, string) (runarchive.ObjectStore, func() error, error) {
		return store, func() error { return nil }, nil
	}

	require.NoError(t, runUpload(context.Background(), cfg, open))

	require.Equal(t, before, snapshotDir(t, parent), "the output dir and its surroundings are untouched")
	require.NoFileExists(t, filepath.Join(cfg.Options.OutputDir, runarchive.ManifestFile))
	require.NoDirExists(t, filepath.Join(cfg.Options.OutputDir, dirMetaFiles))
	require.NoDirExists(t, ArchiveCacheDir(cfg.Options))
	// Every file of the run was looked up in the archive, the meta file under the path it would be copied to.
	require.ElementsMatch(t, []string{
		loc.ObjectName(fileSignedCertificate + ".zst"), loc.ObjectName(fileStepWaitResult + ".zst"),
		loc.ObjectName(fileStepGLiteDB + ".zst"), loc.ObjectName(dirMetaFiles + "/notes.md.zst"),
	}, checked)
}

// TestDryRunUploadThenRealUpload: the dry run does not mark the dir as uploaded, so the real upload that
// follows still copies the meta files and archives exactly what was planned; a dry run after it reports the
// run as already archived.
func TestDryRunUploadThenRealUpload(t *testing.T) {
	t.Parallel()
	_, cfg := dryRunTestRun(t)
	require.NoError(t, os.Remove(filepath.Join(cfg.Options.OutputDir, fileStepGLiteDB+"-wal")))
	cfg.Options.ArchiveCacheDir = t.TempDir()
	objs := &archivetest.Objects{}
	open := archivetest.Opener(t, objs)

	require.NoError(t, runUpload(context.Background(), cfg, open))
	require.Empty(t, objs.Creates)
	require.Empty(t, objs.Data)

	cfg.Options.DryRun = false
	require.NoError(t, runUpload(context.Background(), cfg, open))
	loc, err := runarchive.ParseURI(testRunURI)
	require.NoError(t, err)
	_, ok := objs.Get(loc.ObjectName(dirMetaFiles + "/notes.md.zst"))
	require.True(t, ok, "the meta files were still copied and archived by the real upload")
	creates := len(objs.Creates)

	cfg.Options.DryRun = true
	before := snapshotDir(t, cfg.Options.OutputDir)
	require.NoError(t, runUpload(context.Background(), cfg, open))
	require.Len(t, objs.Creates, creates)
	require.Equal(t, before, snapshotDir(t, cfg.Options.OutputDir))
}

// TestDryRunUploadFailsWhereUploadWould: same errors as the real upload, and still nothing written.
func TestDryRunUploadFailsWhereUploadWould(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc, err := runarchive.ParseURI(testRunURI)
	require.NoError(t, err)

	// check runs the dry-run upload and verifies that, whatever it returned, it wrote nothing.
	check := func(t *testing.T, cfg *Config, parent string, objs *archivetest.Objects) error {
		t.Helper()
		before, creates, objects := snapshotDir(t, parent), len(objs.Creates), len(objs.Data)
		err := runUpload(ctx, cfg, archivetest.Opener(t, objs))
		require.Equal(t, before, snapshotDir(t, parent))
		require.Len(t, objs.Creates, creates)
		require.Len(t, objs.Data, objects)
		return err
	}

	t.Run("another run at the same height", func(t *testing.T) {
		t.Parallel()
		objs := &archivetest.Objects{}
		first, _ := writePreviousRun(t, fileSignedCertificate, 2, nil)
		require.NoError(t, runUpload(ctx, &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
			OutputDir: first, ArchiveURI: testArchiveURI, ArchiveCacheDir: t.TempDir(),
		}}, archivetest.Opener(t, objs)))

		parent, cfg := dryRunTestRun(t)
		require.ErrorIs(t, check(t, cfg, parent, objs), runarchive.ErrRunExists)
	})

	t.Run("object conflict", func(t *testing.T) {
		t.Parallel()
		name := loc.ObjectName(fileStepWaitResult + ".zst")
		objs := &archivetest.Objects{
			Data:     map[string][]byte{name: []byte("other")},
			Metadata: map[string]map[string]string{name: {runarchive.MetadataSourceSHA256: "other"}},
		}
		parent, cfg := dryRunTestRun(t)
		require.ErrorIs(t, check(t, cfg, parent, objs), runarchive.ErrObjectConflict)
	})

	t.Run("no permission to create objects", func(t *testing.T) {
		t.Parallel()
		parent, cfg := dryRunTestRun(t)
		err := check(t, cfg, parent, &archivetest.Objects{DenyCreate: true})
		require.ErrorIs(t, err, runarchive.ErrNoCreatePermission)
		require.ErrorContains(t, err, testRunURI)
	})

	t.Run("a store that cannot tell the permission is only a warning", func(t *testing.T) {
		t.Parallel()
		parent, cfg := dryRunTestRun(t)
		require.NoError(t, check(t, cfg, parent, &archivetest.Objects{CanCreateErr: errors.New("not supported")}))
	})

	t.Run("not settled", func(t *testing.T) {
		t.Parallel()
		parent, cfg := dryRunTestRun(t)
		require.NoError(t, saveJSON(cfg.Options.OutputDir, fileStepWaitResult,
			&StepWaitResult{FinalStatus: agglayertypes.InError}))
		require.ErrorContains(t, check(t, cfg, parent, &archivetest.Objects{}), "archives a settled run only")

		require.NoError(t, os.Remove(filepath.Join(cfg.Options.OutputDir, fileStepWaitResult)))
		require.ErrorContains(t, check(t, cfg, parent, &archivetest.Objects{}), "archives a settled run only")
	})

	t.Run("certificate rebuilt after the settlement", func(t *testing.T) {
		t.Parallel()
		parent, cfg := dryRunTestRun(t)
		require.NoError(t, saveJSON(cfg.Options.OutputDir, fileStepWaitResult,
			&StepWaitResult{FinalStatus: agglayertypes.Settled}))
		require.ErrorContains(t, check(t, cfg, parent, &archivetest.Objects{}), "was it rebuilt after")
	})

	t.Run("no archiveURI", func(t *testing.T) {
		t.Parallel()
		parent, cfg := dryRunTestRun(t)
		cfg.Options.ArchiveURI = ""
		require.ErrorContains(t, check(t, cfg, parent, &archivetest.Objects{}), "requires options.archiveURI")
	})

	t.Run("missing meta file", func(t *testing.T) {
		t.Parallel()
		parent, cfg := dryRunTestRun(t)
		cfg.Options.ArchiveMetaFiles = []string{filepath.Join(parent, "nope.md")}
		err := check(t, cfg, parent, &archivetest.Objects{})
		require.ErrorContains(t, err, "options.archiveMetaFiles: meta file")
		require.ErrorIs(t, err, fs.ErrNotExist)
	})
}

// TestDryRunUploadFiles: the planned file list is what copyMetaFiles + CollectFiles would give.
func TestDryRunUploadFiles(t *testing.T) {
	t.Parallel()
	_, cfg := dryRunTestRun(t)
	dir := cfg.Options.OutputDir
	notes := cfg.Options.ArchiveMetaFiles[0]
	// A meta file of an earlier attempt that is no longer listed: the real upload removes it.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, dirMetaFiles), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, dirMetaFiles, "stale.md"), []byte("old"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, dirMetaFiles, "notes.md"), []byte("old notes"), 0o600))
	run := []string{fileSignedCertificate, fileStepGLiteDB, fileStepWaitResult}

	files, sources, err := dryRunUploadFiles(cfg)
	require.NoError(t, err)
	require.ElementsMatch(t, append([]string{dirMetaFiles + "/notes.md"}, run...), files)
	require.IsNonDecreasing(t, files)
	require.Equal(t, map[string]string{dirMetaFiles + "/notes.md": notes}, sources, "hashed from the source")

	// No meta files configured: metafiles/ stays as it is, like in the real upload.
	cfg.Options.ArchiveMetaFiles = nil
	files, sources, err = dryRunUploadFiles(cfg)
	require.NoError(t, err)
	require.ElementsMatch(t, append([]string{dirMetaFiles + "/notes.md", dirMetaFiles + "/stale.md"}, run...), files)
	require.Empty(t, sources)

	// Already uploaded (local manifest copy): the meta files are not copied again.
	cfg.Options.ArchiveMetaFiles = []string{notes}
	require.NoError(t, saveJSON(dir, runarchive.ManifestFile, &runarchive.Manifest{}))
	files, sources, err = dryRunUploadFiles(cfg)
	require.NoError(t, err)
	require.ElementsMatch(t, append([]string{dirMetaFiles + "/notes.md", dirMetaFiles + "/stale.md"}, run...), files)
	require.Empty(t, sources)
}

func TestMissingRunFiles(t *testing.T) {
	t.Parallel()
	full := []string{fileSignedCertificate, fileStepWaitResult, fileStepGLiteDB, FileStepPendingBridges}
	require.Empty(t, missingRunFiles(full))
	require.Empty(t, missingRunFiles(append([]string{fileFullCertificate}, full...)))

	warnings := missingRunFiles(full[:3])
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], FileStepPendingBridges)
	require.Contains(t, warnings[0], "--step pending_claims")

	warnings = missingRunFiles([]string{fileFullCertificate, fileStepWaitResult, FileStepPendingBridges})
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], fileStepGLiteDB)
	require.Contains(t, warnings[0], "options.previousRun")

	require.Len(t, missingRunFiles(nil), 4)
}
