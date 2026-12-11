package exit_certificate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agglayertypes "github.com/agglayer/aggkit/agglayer/types"
	"github.com/agglayer/aggkit/db"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/stretchr/testify/require"
)

const (
	// testArchiveURI is the archive base (options.archiveURI); a run lives at <base>/<network>/<height>.
	testArchiveURI = "gs://let-archive/runs"
	// testRunURI is the run writePreviousRun's certificate (network 7, height 3) is archived at.
	testRunURI = testArchiveURI + "/7/0000000003"
)

func TestArchiveConfig(t *testing.T) {
	t.Parallel()
	base := `"l2RpcUrl":"http://x","l2BridgeAddress":"0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe",` +
		`"targetBlock":"100","exitAddress":"0x2a3DD3EB832aF982ec71669E178424b10Dca2EDe"`
	load := func(t *testing.T, opts string) (*Config, error) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "cfg.json")
		content := `{` + base + `,"options":{"useAgglayerAdminToStepFCheck":false` + opts + `}}`
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		return LoadConfig(p)
	}

	cfg, err := load(t, `,"archiveURI":"`+testArchiveURI+`","archiveCacheDir":"cache"`)
	require.NoError(t, err)
	require.Equal(t, testArchiveURI, cfg.Options.ArchiveURI)
	require.True(t, filepath.IsAbs(cfg.Options.ArchiveCacheDir))
	require.Equal(t, "cache", filepath.Base(cfg.Options.ArchiveCacheDir))

	_, err = load(t, `,"archiveURI":"gs://bucket-only"`)
	require.ErrorContains(t, err, "invalid options.archiveURI")
	_, err = load(t, `,"archiveURI":"local/dir"`)
	require.ErrorContains(t, err, "invalid options.archiveURI")
	require.ErrorContains(t, err, "a relative path is not accepted")
	// A local directory (e.g. the bucket mounted read-only) is accepted for the exit_certificate_claimer, which
	// reads its archive from this option; a run that includes upload refuses it (TestCheckUploadArchiveURI).
	for _, local := range []string{"/mnt/archive", "file:///mnt/archive"} {
		cfg, err = load(t, `,"archiveURI":"`+local+`"`)
		require.NoError(t, err, local)
		require.Equal(t, local, cfg.Options.ArchiveURI)
	}

	// A gs:// previousRun is kept as is (not resolved as a path) and validated.
	cfg, err = load(t, `,"deltaMode":true,"previousRun":"`+testRunURI+`","deltaExitsFile":"exits.json"`)
	require.NoError(t, err)
	require.Equal(t, testRunURI, cfg.Options.PreviousRun)
	_, err = load(t, `,"deltaMode":true,"previousRun":"gs://bucket/","deltaExitsFile":"exits.json"`)
	require.ErrorContains(t, err, "invalid options.previousRun")

	// The default cache sits next to the output dir, not inside it.
	require.Equal(t, filepath.Join("/runs", defaultArchiveCacheDirName),
		ArchiveCacheDir(Options{OutputDir: "/runs/output-1"}))
	require.Equal(t, "/elsewhere", ArchiveCacheDir(Options{OutputDir: "/runs/output-1", ArchiveCacheDir: "/elsewhere"}))
}

func TestSelectPreviousRunFiles(t *testing.T) {
	t.Parallel()
	manifest := func(paths ...string) *runarchive.Manifest {
		m := &runarchive.Manifest{}
		for _, p := range paths {
			m.Files = append(m.Files, runarchive.FileEntry{Path: p})
		}
		return m
	}

	files, err := selectPreviousRunFiles(manifest(fileSignedCertificate, fileFullCertificate, fileStepWaitResult,
		fileStepGLiteDB, fileDeltaManifest, fileStepCSCLockedValues, "recoveries/delta-exits.json",
		fileStepBEOABalances, FileClaimerL1InfoTreeDB))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{fileFullCertificate, fileStepWaitResult, fileStepGLiteDB, fileDeltaManifest,
		fileStepCSCLockedValues, "recoveries/delta-exits.json"}, files)

	files, err = selectPreviousRunFiles(manifest(fileSignedCertificate, fileStepWaitResult, fileStepGLiteDB,
		fileStep0LBT, fileStepFChecks))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{fileSignedCertificate, fileStepWaitResult, fileStepGLiteDB, fileStep0LBT,
		fileStepFChecks}, files)

	_, err = selectPreviousRunFiles(manifest(fileSignedCertificate, fileStepWaitResult))
	require.ErrorContains(t, err, fileStepGLiteDB)

	// The recoveries state a delta carries to the next one: the ledger, the per-contract budget and the L2
	// target block of the first run (in recoveries/), plus the root step-0-l2_target_block.json.
	files, err = selectPreviousRunFiles(manifest(fileFullCertificate, fileStepWaitResult, fileStepGLiteDB,
		fileStep0TargetBlock, dirRecoveries+"/"+fileRecoveriesLedger, dirRecoveries+"/"+fileRecoveriesSCFunds,
		dirRecoveries+"/"+fileStep0TargetBlock))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{fileFullCertificate, fileStepWaitResult, fileStepGLiteDB, fileStep0TargetBlock,
		dirRecoveries + "/" + fileRecoveriesLedger, dirRecoveries + "/" + fileRecoveriesSCFunds,
		dirRecoveries + "/" + fileStep0TargetBlock}, files)
}

// TestArchiveRoundTrip archives a settled run with --step upload and uses the archive as the previousRun of
// a delta: loadPreviousRun reads the downloaded copy exactly as it would read the original directory.
func TestArchiveRoundTrip(t *testing.T) {
	t.Parallel()
	dir, root := writePreviousRun(t, fileSignedCertificate, 3, nil)
	// Files that must not be archived: the claimer's L1 Info Tree DBs and SQLite side files.
	require.NoError(t, os.WriteFile(filepath.Join(dir, FileClaimerL1InfoTreeDB), []byte("l1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, FileClaimerMultidownloadDB), []byte("md"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, FileClaimerL1InfoTreeDB+"-shm"), nil, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, dirRecoveries), 0o755))
	require.NoError(t, saveJSON(filepath.Join(dir, dirRecoveries), fileRecoveriesDelta, map[string]any{}))

	objs := &archivetest.Objects{}
	open := archivetest.Opener(t, objs)
	upCfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
		OutputDir: dir, ArchiveURI: testArchiveURI, ArchiveCacheDir: t.TempDir(),
	}}
	require.NoError(t, runUpload(context.Background(), upCfg, open))

	// The run goes to <base>/<network>/<height>: the certificate's network 7 and height 3.
	loc, err := runarchive.ParseURI(testRunURI)
	require.NoError(t, err)
	raw, ok := objs.Get(loc.ObjectName(runarchive.ManifestFile))
	require.True(t, ok)
	var m runarchive.Manifest
	require.NoError(t, json.Unmarshal(raw, &m))
	paths := make([]string, 0, len(m.Files))
	for _, f := range m.Files {
		paths = append(paths, f.Path)
	}
	require.ElementsMatch(t, []string{fileSignedCertificate, fileStepWaitResult, fileStepGLiteDB,
		dirRecoveries + "/" + fileRecoveriesDelta}, paths)
	require.Equal(t, "full", m.Info["mode"])
	require.Equal(t, "3", m.Info["height"])
	require.Equal(t, root.Hex(), m.Info["newLocalExitRoot"])
	require.Equal(t, runarchive.CompressionZstd, m.Compression)
	_, ok = objs.Get(loc.ObjectName(fileStepGLiteDB + ".zst"))
	require.True(t, ok, "files are stored compressed")
	var cert agglayertypes.Certificate
	require.NoError(t, loadJSON(dir, fileSignedCertificate, &cert))
	require.Equal(t, cert.CertificateID().Hex(), m.Info["certificateHash"], "the settled certificate's id")
	require.FileExists(t, filepath.Join(dir, runarchive.ManifestFile), "local copy of the archived manifest")

	// Uploading the same output dir again is a no-op (the local manifest copy is not part of the run).
	require.NoError(t, runUpload(context.Background(), upCfg, open))

	cache := t.TempDir()
	deltaCfg := &Config{Options: Options{
		DeltaMode: true, PreviousRun: testRunURI, OutputDir: t.TempDir(), ArchiveCacheDir: cache,
	}}
	require.NoError(t, resolvePreviousRun(context.Background(), deltaCfg, open, nil))
	require.Equal(t, runarchive.CacheDir(cache, loc), deltaCfg.Options.PreviousRun)
	require.Equal(t, loc.String(), deltaCfg.Options.PreviousRunArchive)
	require.NotEmpty(t, deltaCfg.Options.PreviousRunArchiveManifestSHA256)

	prev, err := loadPreviousRun(deltaCfg.Options.PreviousRun)
	require.NoError(t, err)
	require.Equal(t, root, prev.Certificate.NewLocalExitRoot)
	stateDir, err := recoveriesStateDir(deltaCfg.Options.PreviousRun)
	require.NoError(t, err)
	require.Equal(t, deltaCfg.Options.PreviousRun, stateDir)

	// A local previousRun is left untouched (nothing to download).
	localCfg := &Config{Options: Options{PreviousRun: dir}}
	require.NoError(t, resolvePreviousRun(context.Background(), localCfg, open, nil))
	require.Equal(t, dir, localCfg.Options.PreviousRun)
}

// A local archive is read-only: --step upload refuses it before reading anything, dry run included, and
// writes nothing there.
func TestRunUploadRefusesLocalArchive(t *testing.T) {
	t.Parallel()
	open := func(context.Context, string) (runarchive.ObjectStore, func() error, error) {
		t.Error("the archive must not be opened")
		return nil, nil, errors.New("unexpected")
	}
	archive := filepath.Join(t.TempDir(), "archive")
	for _, uri := range []string{archive, "file://" + archive} {
		for _, dryRun := range []bool{false, true} {
			cfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
				OutputDir: t.TempDir(), ArchiveURI: uri, DryRun: dryRun,
			}}
			err := runUpload(context.Background(), cfg, open)
			require.ErrorContains(t, err, "archives in a GCS bucket only", uri)
			require.ErrorContains(t, err, "is a local directory", uri)
		}
	}
	require.NoDirExists(t, archive)
}

// With upload among the steps, a local options.archiveURI is refused before any step runs (so `submit-`
// never submits); without it, the same config is fine: it is the claimer that reads a local archive.
func TestCheckUploadArchiveURI(t *testing.T) {
	t.Parallel()
	newCfg := func(uri string, delta, dryRun bool) *Config {
		return &Config{Options: Options{ArchiveURI: uri, DeltaMode: delta, DryRun: dryRun}}
	}
	withUpload := []string{"upload", "upload-", "submit-", "wait-", "sign-upload", "submit,wait,upload", "submit-upload"}
	for _, uri := range []string{"/mnt/archive", "file:///mnt/archive"} {
		for _, delta := range []bool{false, true} {
			for _, dryRun := range []bool{false, true} {
				cfg := newCfg(uri, delta, dryRun)
				for _, raw := range withUpload {
					err := checkUploadArchiveURI(cfg, raw)
					require.ErrorContains(t, err, "archives in a GCS bucket only", raw)
					require.ErrorContains(t, err, uri, raw)
				}
				// No upload among the steps (a value that does not parse fails on its own, later).
				for _, raw := range []string{"", "all", "recoveries", "sign", "submit", "submit,wait", "sign-wait", "nope"} {
					require.NoError(t, checkUploadArchiveURI(cfg, raw), raw)
				}
			}
		}
	}
	// The full pipeline has steps a delta does not: they are checked in the mode they run in.
	require.ErrorContains(t, checkUploadArchiveURI(newCfg("/mnt/archive", false, false), "f-upload"), "GCS bucket only")
	require.NoError(t, checkUploadArchiveURI(newCfg("/mnt/archive", false, false), "f-"), "an open range stops at sign")
	require.NoError(t, checkUploadArchiveURI(newCfg("/mnt/archive", false, false), "pending_claims"))

	// A bucket, or no archive at all (runUpload asks for it), is never refused here.
	for _, uri := range []string{testArchiveURI, ""} {
		for _, raw := range append(withUpload, "all", "sign") {
			require.NoError(t, checkUploadArchiveURI(newCfg(uri, false, false), raw), raw)
			require.NoError(t, checkUploadArchiveURI(newCfg(uri, true, true), raw), raw)
		}
	}
}

// Through Run: `submit-` with a local options.archiveURI fails before anything runs or is created.
func TestRunRefusesLocalArchiveBeforeAnyStep(t *testing.T) {
	t.Parallel()
	outputDir := filepath.Join(t.TempDir(), "output")
	cfg := `{
  "l2RpcUrl": "http://127.0.0.1:1",
  "l1RpcUrl": "http://127.0.0.1:1",
  "l2BridgeAddress": "0x1111111111111111111111111111111111111111",
  "exitAddress": "0x2222222222222222222222222222222222222222",
  "targetBlock": "100",
  "options": {"useAgglayerAdminToStepFCheck": false, "outputDir": "` + outputDir + `", "archiveURI": "/mnt/archive"}
}`
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, []byte(cfg), 0o600))

	for _, step := range []string{"submit-", "upload", "sign-upload"} {
		err := Run(newRunContext(t, []string{"--config", path, "--step", step}))
		require.ErrorContains(t, err, "archives in a GCS bucket only", step)
		require.ErrorContains(t, err, "/mnt/archive is a local directory", step)
		require.NoDirExists(t, outputDir, step)
	}
	// Without upload among the steps the config is accepted: the step runs (and fails on its own input).
	err := Run(newRunContext(t, []string{"--config", path, "--step", "sign"}))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "GCS bucket only")
}

func TestRunUploadRequiresSettledRun(t *testing.T) {
	t.Parallel()
	open := archivetest.Opener(t, &archivetest.Objects{})

	err := runUpload(context.Background(), &Config{Options: Options{OutputDir: t.TempDir()}}, open)
	require.ErrorContains(t, err, "requires options.archiveURI")

	dir := t.TempDir()
	cfg := &Config{L2NetworkID: deltaTestNetworkID, Options: Options{OutputDir: dir, ArchiveURI: testArchiveURI}}
	err = runUpload(context.Background(), cfg, open)
	require.ErrorContains(t, err, "archives a settled run only")

	require.NoError(t, saveJSON(dir, fileStepWaitResult, &StepWaitResult{FinalStatus: agglayertypes.InError}))
	err = runUpload(context.Background(), cfg, open)
	require.ErrorContains(t, err, "archives a settled run only")

	require.NoError(t, saveJSON(dir, fileStepWaitResult, &StepWaitResult{FinalStatus: agglayertypes.Settled}))
	err = runUpload(context.Background(), cfg, open)
	require.ErrorContains(t, err, fileSignedCertificate+" not found")

	cfg.Options.DeltaMode = true
	err = runUpload(context.Background(), cfg, open)
	require.ErrorContains(t, err, fileFullCertificate+" not found")
}

func TestRunUploadRefusesAnotherRunAtTheSameHeight(t *testing.T) {
	t.Parallel()
	objs := &archivetest.Objects{}
	open := archivetest.Opener(t, objs)
	first, _ := writePreviousRun(t, fileSignedCertificate, 2, nil)
	require.NoError(t, runUpload(context.Background(),
		&Config{L2NetworkID: deltaTestNetworkID, Options: Options{
			OutputDir: first, ArchiveURI: testArchiveURI, ArchiveCacheDir: t.TempDir(),
		}}, open))

	second, _ := writePreviousRun(t, fileSignedCertificate, 5, nil)
	// Same network and height (3): the write-once bucket holds one run per certificate height.
	err := runUpload(context.Background(), &Config{L2NetworkID: deltaTestNetworkID, Options: Options{
		OutputDir: second, ArchiveURI: testArchiveURI, ArchiveCacheDir: t.TempDir(),
	}}, open)
	require.ErrorIs(t, err, runarchive.ErrRunExists)
}

// TestCheckpointSQLiteFiles: a database with pending WAL frames is checkpointed into its main file before
// it is archived (the -wal file itself is never archived).
func TestCheckpointSQLiteFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.sqlite")
	writer, err := db.NewSQLiteDB(path)
	require.NoError(t, err)
	_, err = writer.Exec(`CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (42);`)
	require.NoError(t, err)
	// Keep the writer open: its frames stay in data.sqlite-wal until a checkpoint.
	wal, err := os.Stat(path + "-wal")
	require.NoError(t, err)
	require.Positive(t, wal.Size())

	require.NoError(t, checkpointSQLiteFiles(context.Background(), dir, []string{"data.sqlite", "other.json"}))
	wal, err = os.Stat(path + "-wal")
	require.NoError(t, err)
	require.Zero(t, wal.Size())
	require.NoError(t, writer.Close())

	// The main file alone (as archived) holds the data.
	copyPath := filepath.Join(t.TempDir(), "copy.sqlite")
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(copyPath, content, 0o600))
	reader, err := db.NewSQLiteDB(copyPath)
	require.NoError(t, err)
	defer reader.Close()
	var v int
	require.NoError(t, reader.QueryRow(`SELECT v FROM t`).Scan(&v))
	require.Equal(t, 42, v)
}

func TestUploadSkip(t *testing.T) {
	t.Parallel()
	skip := uploadSkip(&Config{Options: Options{OutputDir: "/runs/out", ArchiveCacheDir: "/runs/out/cache"}})
	require.True(t, skip("cache", true))
	require.False(t, skip("recoveries", true))
	require.True(t, skip(FileClaimerL1InfoTreeDB, false))
	require.True(t, skip(FileClaimerMultidownloadDB, false))
	require.False(t, skip(fileStepGLiteDB, false))

	// The default cache is outside the output dir: no directory is skipped.
	skip = uploadSkip(&Config{Options: Options{OutputDir: "/runs/out"}})
	require.False(t, skip(defaultArchiveCacheDirName, true))
}

func TestRunDeltaStepsAllowsUpload(t *testing.T) {
	t.Parallel()
	err := runDeltaSteps(context.Background(), &Config{Options: Options{OutputDir: t.TempDir()}}, stepUpload)
	require.ErrorContains(t, err, "requires options.archiveURI")
}

func TestRunCertificateHeader(t *testing.T) {
	t.Parallel()
	dir, root := writePreviousRun(t, fileSignedCertificate, 2, nil)
	cfg := &Config{L2NetworkID: deltaTestNetworkID}

	header, err := runCertificateHeader(cfg, dir, fileSignedCertificate)
	require.NoError(t, err)
	require.Equal(t, certificateHeader{NetworkID: deltaTestNetworkID, Height: 3, NewLocalExitRoot: root}, *header)

	_, err = runCertificateHeader(&Config{L2NetworkID: 99}, dir, fileSignedCertificate)
	require.ErrorContains(t, err, "is for network 7")

	require.NoError(t, saveJSON(dir, fileStepHPreviousLocalExitRoot, &StepHResult{Height: 4}))
	_, err = runCertificateHeader(cfg, dir, fileSignedCertificate)
	require.ErrorContains(t, err, "has height 3 but")

	require.NoError(t, saveJSON(dir, fileStepHPreviousLocalExitRoot, &StepHResult{Height: 3}))
	_, err = runCertificateHeader(cfg, dir, fileSignedCertificate)
	require.NoError(t, err)
}

func TestReadCertificateHeaderStopsBeforeTheExits(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "cert.json")
	// The exits after the header are not valid JSON: reading must stop once the header is complete.
	content := `{"network_id":1,"height":5,"prev_local_exit_root":"0x` + strings.Repeat("11", 32) +
		`","new_local_exit_root":"0x` + strings.Repeat("22", 32) + `","bridge_exits":[NOT JSON`
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	header, err := readCertificateHeader(p)
	require.NoError(t, err)
	require.Equal(t, uint64(5), header.Height)
	require.Equal(t, uint32(1), header.NetworkID)

	require.NoError(t, os.WriteFile(p, []byte(`{"network_id":1}`), 0o600))
	_, err = readCertificateHeader(p)
	require.ErrorContains(t, err, "header incomplete")
}

func TestPrepareUploadTmpDir(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), uploadTmpDirName)
	require.NoError(t, os.MkdirAll(base, dirPermissions))
	// A leftover of a killed upload (old) and the files of an upload still running elsewhere (recent).
	stale := filepath.Join(base, "upload-killed")
	require.NoError(t, os.MkdirAll(stale, dirPermissions))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "archive-1.zst"), []byte("x"), filePermissions))
	old := time.Now().Add(-2 * staleUploadTmpAge)
	require.NoError(t, os.Chtimes(stale, old, old))
	running := filepath.Join(base, "upload-running")
	require.NoError(t, os.MkdirAll(running, dirPermissions))

	dir, cleanup, err := prepareUploadTmpDir(base)
	require.NoError(t, err)
	require.Equal(t, base, filepath.Dir(dir))
	require.DirExists(t, dir)
	require.NoDirExists(t, stale, "a leftover older than staleUploadTmpAge is removed")
	require.DirExists(t, running, "a recent entry (another upload in progress) is kept")

	cleanup()
	require.NoDirExists(t, dir, "the per-upload dir is removed when the upload returns")
	require.DirExists(t, running)
}
