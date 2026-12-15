package exit_certificate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	"github.com/agglayer/aggkit/aggkit/db"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive/mocks"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// snapshotDir records every entry under dir: its mode, size, modification time and content hash. Two equal
// snapshots mean the directory was left byte-for-byte unchanged, but for the local copy of the redacted
// parameters (runarchive.ParametersFile), which is not recorded: it is the one file --step upload writes in
// the output dir even in a dry run (TestDryRunUploadShowsRedactedParameters checks it).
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
		if !d.IsDir() && d.Name() == runarchive.ParametersFile {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := info.Mode().String()
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			entry += " -> " + target
		} else if !d.IsDir() {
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

	metaDir := filepath.Join(parent, "meta")
	require.NoError(t, os.MkdirAll(metaDir, 0o755))
	notes := filepath.Join(metaDir, "notes.md")
	require.NoError(t, os.WriteFile(notes, []byte("# run notes"), 0o600))
	return parent, uploadTestConfig(Options{
		OutputDir: dir, ArchiveURI: testArchiveURI, ArchiveMetaFiles: []string{notes}, DryRun: true,
	})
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
	require.FileExists(t, filepath.Join(cfg.Options.OutputDir, runarchive.ParametersFile), "the one file it writes")
	require.NoFileExists(t, filepath.Join(cfg.Options.OutputDir, runarchive.ManifestFile))
	require.NoDirExists(t, filepath.Join(cfg.Options.OutputDir, dirMetaFiles))
	require.NoDirExists(t, ArchiveCacheDir(cfg.Options))
	// Every file of the run was looked up in the archive, the meta file under the path it would be copied to,
	// and so was the (uncompressed) parameters object.
	require.ElementsMatch(t, []string{
		loc.ObjectName(fileSignedCertificate + ".zst"), loc.ObjectName(fileStepWaitResult + ".zst"),
		loc.ObjectName(fileStepGLiteDB + ".zst"), loc.ObjectName(dirMetaFiles + "/notes.md.zst"),
		loc.ObjectName(runarchive.ParametersFile),
	}, checked)
}

// TestDryRunUploadThenRealUpload: the dry run does not mark the dir as uploaded, so the real upload that
// follows still copies the meta files and archives exactly what was planned; a dry run after it reports the
// run as already archived.
func TestDryRunUploadThenRealUpload(t *testing.T) {
	t.Parallel()
	_, cfg := dryRunTestRun(t)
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
		require.NoError(t, runUpload(ctx, uploadTestConfig(Options{
			OutputDir: first, ArchiveURI: testArchiveURI, ArchiveCacheDir: t.TempDir(),
		}), archivetest.Opener(t, objs)))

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

// testWALDB is the extra SQLite database the WAL tests put in a run.
const testWALDB = "extra.sqlite"

// writeWALDatabase creates (or reopens) the database at path, runs stmt and returns the open writer: its
// frames stay in the -wal file until a checkpoint. Closing the writer checkpoints it.
func writeWALDatabase(t *testing.T, path, stmt string) *sql.DB {
	t.Helper()
	writer, err := db.NewSQLiteDB(path)
	require.NoError(t, err)
	_, err = writer.Exec(stmt)
	require.NoError(t, err)
	wal, err := os.Stat(path + "-wal")
	require.NoError(t, err)
	require.Positive(t, wal.Size())
	return writer
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// TestCheckpointedCopies: a database with a non-empty WAL is hashed from a checkpointed copy, which has the
// very bytes the real upload's checkpoint leaves in the database, and the database is not touched.
func TestCheckpointedCopies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, testWALDB)
	writer := writeWALDatabase(t, path, `CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (42);`)
	defer writer.Close()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "clean.sqlite"), []byte("no wal"), 0o600))
	files := []string{"clean.sqlite", testWALDB, "other.json"}
	before := snapshotDir(t, dir)

	sources, remove, err := checkpointedCopies(context.Background(), dir, files, nil)
	require.NoError(t, err)
	require.Len(t, sources, 1, "only the database with a WAL is copied")
	copyPath := sources[testWALDB]
	require.False(t, isUnderDir(copyPath, dir))
	require.Equal(t, before, snapshotDir(t, dir), "the output dir is untouched")
	require.NotEqual(t, fileSHA256(t, path), fileSHA256(t, copyPath), "the WAL frames are in the copy only")
	planned := fileSHA256(t, copyPath)

	// A file planned from another source (a meta file) is left alone.
	kept, removeKept, err := checkpointedCopies(context.Background(), dir, files, map[string]string{testWALDB: "x"})
	require.NoError(t, err)
	removeKept()
	require.Equal(t, map[string]string{testWALDB: "x"}, kept)

	// The real upload's checkpoint gives the same bytes.
	require.NoError(t, checkpointSQLiteFiles(context.Background(), dir, files))
	require.Equal(t, planned, fileSHA256(t, path))

	remove()
	require.NoFileExists(t, copyPath)
	require.NoDirExists(t, filepath.Dir(filepath.Dir(copyPath)))
}

// TestDryRunUploadWithWALMatchesRealUpload: the archive was made when the database was A; locally it is A
// plus a WAL that a checkpoint turns into B. The real upload checkpoints first and then finds another run
// (complete prefix) or a conflicting object (incomplete prefix); the dry run must say the same, not "already
// archived", and must leave the database and its WAL alone.
func TestDryRunUploadWithWALMatchesRealUpload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc, err := runarchive.ParseURI(testRunURI)
	require.NoError(t, err)

	for _, tc := range []struct {
		name           string
		removeManifest bool
		want           error
	}{
		{"complete prefix: another run", false, runarchive.ErrRunExists},
		{"incomplete prefix: object conflict", true, runarchive.ErrObjectConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent, cfg := dryRunTestRun(t)
			cfg.Options.ArchiveCacheDir = t.TempDir()
			cfg.Options.ArchiveMetaFiles = nil
			dir := cfg.Options.OutputDir
			path := filepath.Join(dir, testWALDB)
			require.NoError(t, writeWALDatabase(t, path, `CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (1);`).Close())

			// The run is archived with the database in state A.
			objs := &archivetest.Objects{}
			cfg.Options.DryRun = false
			require.NoError(t, runUpload(ctx, cfg, archivetest.Opener(t, objs)))
			require.NoError(t, os.Remove(filepath.Join(dir, runarchive.ManifestFile)))
			if tc.removeManifest {
				objs.Delete(loc.ObjectName(runarchive.ManifestFile))
			}
			creates := len(objs.Creates)

			// A + WAL → B.
			writer := writeWALDatabase(t, path, `INSERT INTO t VALUES (2);`)
			defer writer.Close()
			before := snapshotDir(t, parent)

			cfg.Options.DryRun = true
			require.ErrorIs(t, runUpload(ctx, cfg, archivetest.Opener(t, objs)), tc.want)
			require.Equal(t, before, snapshotDir(t, parent), "the database and its WAL are untouched")
			require.Len(t, objs.Creates, creates)

			cfg.Options.DryRun = false
			require.ErrorIs(t, runUpload(ctx, cfg, archivetest.Opener(t, objs)), tc.want, "the real upload agrees")
		})
	}
}

// TestDryRunUploadInconclusive: when the checkpointed copy cannot be made the dry run gives no verdict.
func TestDryRunUploadInconclusive(t *testing.T) {
	parent, cfg := dryRunTestRun(t)
	writer := writeWALDatabase(t, filepath.Join(cfg.Options.OutputDir, testWALDB), `CREATE TABLE t (v INTEGER);`)
	defer writer.Close()
	before := snapshotDir(t, parent)
	objs := &archivetest.Objects{}

	t.Setenv("TMPDIR", filepath.Join(parent, "no-such-dir"))
	err := runUpload(context.Background(), cfg, archivetest.Opener(t, objs))
	require.ErrorIs(t, err, ErrDryRunInconclusive)
	require.ErrorContains(t, err, testWALDB)

	// A temp dir inside the output dir would change it: refused too.
	t.Setenv("TMPDIR", cfg.Options.OutputDir)
	err = runUpload(context.Background(), cfg, archivetest.Opener(t, objs))
	require.ErrorIs(t, err, ErrDryRunInconclusive)
	require.ErrorContains(t, err, "inside the output dir")

	require.Equal(t, before, snapshotDir(t, parent))
	require.Empty(t, objs.Data)
}

// TestDryRunMetaFilesMatchCopyMetaFiles runs, on two copies of the same output dir, what the real upload
// does (copyMetaFiles, then CollectFiles) and what the dry run plans (dryRunUploadFiles): same error or same
// file list, whatever metafiles/ holds, and the dry run changes nothing.
func TestDryRunMetaFilesMatchCopyMetaFiles(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, path string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("content of "+filepath.Base(path)), 0o600))
	}
	mkdir := func(t *testing.T, path string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(path, 0o755))
	}

	for _, tc := range []struct {
		name string
		// setup shapes the output dir; metaDir is <dir>/metafiles (not created) and srcDir holds notes.md.
		setup   func(t *testing.T, dir, metaDir, srcDir string)
		sources []string // names in srcDir; default notes.md
		wantErr string
	}{
		{name: "no metafiles dir yet", setup: func(*testing.T, string, string, string) {}},
		{name: "stale files and an older copy", setup: func(t *testing.T, _, metaDir, _ string) {
			t.Helper()
			write(t, filepath.Join(metaDir, "stale.md"))
			write(t, filepath.Join(metaDir, "notes.md"))
			write(t, filepath.Join(metaDir, "sub", "deep.md"))
			write(t, filepath.Join(metaDir, "old.md.partial"))
		}},
		{name: "metafiles is a regular file", wantErr: "not a directory",
			setup: func(t *testing.T, _, metaDir, _ string) {
				t.Helper()
				write(t, metaDir)
			}},
		{name: "metafiles is a dangling symlink", wantErr: "file exists",
			setup: func(t *testing.T, dir, metaDir, _ string) {
				t.Helper()
				require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), metaDir))
			}},
		{name: "metafiles is a symlink to a directory", wantErr: "symlinks are not archived",
			setup: func(t *testing.T, _, metaDir, srcDir string) {
				t.Helper()
				mkdir(t, filepath.Join(srcDir, "elsewhere"))
				require.NoError(t, os.Symlink(filepath.Join(srcDir, "elsewhere"), metaDir))
			}},
		{name: "the destination is a directory", wantErr: "file exists",
			setup: func(t *testing.T, _, metaDir, _ string) {
				t.Helper()
				mkdir(t, filepath.Join(metaDir, "notes.md"))
			}},
		{name: "the destination .partial is a directory", wantErr: "is a directory",
			setup: func(t *testing.T, _, metaDir, _ string) {
				t.Helper()
				mkdir(t, filepath.Join(metaDir, "notes.md.partial"))
			}},
		{name: "a stale symlink is removed, not collected", setup: func(t *testing.T, dir, metaDir, _ string) {
			t.Helper()
			mkdir(t, metaDir)
			require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), filepath.Join(metaDir, "stale-link")))
		}},
		{name: "the destination is a symlink", setup: func(t *testing.T, _, metaDir, srcDir string) {
			t.Helper()
			mkdir(t, metaDir)
			write(t, filepath.Join(srcDir, "target.md"))
			require.NoError(t, os.Symlink(filepath.Join(srcDir, "target.md"), filepath.Join(metaDir, "notes.md")))
		}},
		{name: "a missing source", sources: []string{"notes.md", "missing.md"}, wantErr: "no such file",
			setup: func(*testing.T, string, string, string) {}},
		{name: "a source that is a directory", sources: []string{"adir"}, wantErr: "not a regular file",
			setup: func(t *testing.T, _, _, srcDir string) {
				t.Helper()
				mkdir(t, filepath.Join(srcDir, "adir"))
			}},
		{name: "a symlink elsewhere in the run", wantErr: "symlinks are not archived",
			setup: func(t *testing.T, dir, _, _ string) {
				t.Helper()
				require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), filepath.Join(dir, "link.json")))
			}},
		{name: "a meta file with a transient name", sources: []string{"notes.md", "db.sqlite-wal"},
			setup: func(t *testing.T, _, _, srcDir string) {
				t.Helper()
				write(t, filepath.Join(srcDir, "db.sqlite-wal"))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// build makes one copy of the fixture and returns its output dir and config.
			build := func() (string, *Config) {
				root := t.TempDir()
				dir, srcDir := filepath.Join(root, "output"), filepath.Join(root, "src")
				write(t, filepath.Join(dir, fileSignedCertificate))
				write(t, filepath.Join(dir, dirRecoveries, fileRecoveriesDelta))
				write(t, filepath.Join(srcDir, "notes.md"))
				tc.setup(t, dir, filepath.Join(dir, dirMetaFiles), srcDir)
				names := tc.sources
				if names == nil {
					names = []string{"notes.md"}
				}
				cfg := &Config{Options: Options{OutputDir: dir, ArchiveCacheDir: filepath.Join(root, "cache")}}
				for _, name := range names {
					cfg.Options.ArchiveMetaFiles = append(cfg.Options.ArchiveMetaFiles, filepath.Join(srcDir, name))
				}
				return root, cfg
			}

			realRoot, realCfg := build()
			var realFiles []string
			realErr := copyMetaFiles(realCfg.Options)
			if realErr == nil {
				realFiles, realErr = runarchive.CollectFiles(realCfg.Options.OutputDir, uploadSkip(realCfg))
			}

			dryRoot, dryCfg := build()
			before := snapshotDir(t, dryRoot)
			dryFiles, sources, dryErr := dryRunUploadFiles(dryCfg)
			require.Equal(t, before, snapshotDir(t, dryRoot), "the dry run changes nothing")

			if tc.wantErr != "" {
				require.ErrorContains(t, realErr, tc.wantErr)
				require.Error(t, dryErr)
				require.Equal(t, strings.ReplaceAll(realErr.Error(), realRoot, dryRoot), dryErr.Error())
				return
			}
			require.NoError(t, realErr)
			require.NoError(t, dryErr)
			require.Equal(t, realFiles, dryFiles)
			// Every planned meta file is hashed from a source with the content the real copy has.
			for rel, src := range sources {
				require.Equal(t, fileSHA256(t, filepath.Join(realCfg.Options.OutputDir, filepath.FromSlash(rel))),
					fileSHA256(t, strings.ReplaceAll(src, dryRoot, realRoot)))
			}
		})
	}
}

// TestDryRunDoesNotCreateOutputDir: `--dry-run --step upload` (or submit) on a path that does not exist
// fails without leaving an empty output dir behind; a real run, or a dry run of a step that writes local
// files, still creates it.
func TestDryRunDoesNotCreateOutputDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	newCfg := func(dryRun, delta bool) (string, *Config) {
		parent := t.TempDir()
		return parent, uploadTestConfig(Options{
			OutputDir: filepath.Join(parent, "output"), ArchiveURI: testArchiveURI, DryRun: dryRun, DeltaMode: delta,
		})
	}

	for _, raw := range []string{"upload", "upload-", "submit", "submit,wait", "submit-", "upload,submit,wait"} {
		for _, delta := range []bool{false, true} {
			parent, cfg := newCfg(true, delta)
			require.True(t, dryRunWritesNoOutput(cfg, raw), raw)
			require.NoError(t, ensureOutputDir(cfg, raw))
			entries, err := os.ReadDir(parent)
			require.NoError(t, err)
			require.Empty(t, entries, raw)
		}
	}
	for _, raw := range []string{"", "all", "sign-upload", "wait", "wait-", "upload,pending_claims", "recoveries", "nope"} {
		_, cfg := newCfg(true, false)
		require.False(t, dryRunWritesNoOutput(cfg, raw), raw)
		require.NoError(t, ensureOutputDir(cfg, raw))
		require.DirExists(t, cfg.Options.OutputDir, raw)
	}
	_, cfg := newCfg(false, false)
	require.NoError(t, ensureOutputDir(cfg, "upload"))
	require.DirExists(t, cfg.Options.OutputDir, "a real upload creates it as before")

	// The step itself does not create it either.
	for _, step := range []string{stepUpload, stepSubmit} {
		parent, cfg := newCfg(true, false)
		before := snapshotDir(t, parent)
		require.Error(t, runSingleStep(ctx, step, cfg))
		require.Equal(t, before, snapshotDir(t, parent), step)

		_, cfg = newCfg(false, false)
		require.Error(t, runSingleStep(ctx, step, cfg))
		require.DirExists(t, cfg.Options.OutputDir, step)
	}
}
