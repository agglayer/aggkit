package claimer

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agglayer/aggkit/log"
	exitcertificate "github.com/agglayer/aggkit/tools/exit_certificate"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

// localFollowEnv is a followEnv whose runs are also published, whole or in part, in a local directory with
// the layout of the archive: what the claimer sees of a bucket mounted on the filesystem, or of a directory
// a copy is filling.
type localFollowEnv struct {
	*followEnv
	// root is the local archive base.
	root string
}

func newLocalFollowEnv(t *testing.T) *localFollowEnv {
	t.Helper()
	return &localFollowEnv{followEnv: newFollowEnv(t), root: filepath.Join(t.TempDir(), "archive")}
}

// runDir is the directory of the run of height in the local archive.
func (e *localFollowEnv) runDir(height uint64) string {
	return filepath.Join(e.root, fmt.Sprint(followNetworkID), fmt.Sprintf("%010d", height))
}

// publish archives the run of height and writes its objects in the local archive, except the ones skip
// reports true for (by path relative to the run). It returns the directory of the run.
func (e *localFollowEnv) publish(height uint64, skip func(rel string) bool) string {
	e.t.Helper()
	loc := e.base.Run(followNetworkID, height)
	if _, ok := e.objs.Get(loc.ObjectName(runarchive.ManifestFile)); !ok {
		e.archive(height)
	}
	dir := e.runDir(height)
	e.objs.WriteDir(e.t, loc, dir, skip)
	return dir
}

// noOpener fails the test when the claimer opens a bucket: a local archive never does.
func noOpener(t *testing.T) archiveOpener {
	t.Helper()
	return func(context.Context, string) (runarchive.ObjectStore, func() error, error) {
		t.Error("a local archive must not open a bucket")
		return nil, nil, os.ErrInvalid
	}
}

// startLocal is followEnv.start on the local archive, given as source (a plain path or a file:// URI).
func (e *localFollowEnv) startLocal(height uint64, source string) *followClaimer {
	e.t.Helper()
	t := e.t
	logger := log.WithFields("test", t.Name())
	cfg := &Config{
		RunSource: source, RunSourceHeight: &height, NetworkID: followNetworkID, RunDataDir: t.TempDir(),
		L1InfoTreeDBPath: "l1.sqlite", FollowIntervalSeconds: 60, ReadTimeoutSeconds: 1, WriteTimeoutSeconds: 1,
	}
	require.NoError(t, fetchRunSource(context.Background(), cfg, logger, noOpener(t)))
	initial, err := loadRun(context.Background(), cfg, cfg.servedRun, e.l1.open, logger)
	require.NoError(t, err)
	require.NoError(t, inheritPendingBridges(context.Background(), cfg, initial, noOpener(t), logger))
	server := newServer(cfg, initial, logger)
	t.Cleanup(server.runs.close)
	follow, err := newFollower(cfg, server, e.l1.open, noOpener(t), logger)
	require.NoError(t, err)
	server.follow = follow
	return &followClaimer{cfg: cfg, server: server, follow: follow}
}

// cacheDir is where the claimer keeps its copy of the run of height.
func (e *localFollowEnv) cacheDir(c *followClaimer, height uint64) string {
	return filepath.Join(c.cfg.RunDataDir, "_local", e.runDir(height))
}

// The run of the next height shows up in a local archive step by step, as a copy (or a FUSE mount with stale
// metadata) makes it: the claimer keeps serving the run it has until the new one is complete and intact.
func TestFollowLocalArchiveRunAppearsInSteps(t *testing.T) { //nolint:paralleltest // its subtests are steps of one scenario
	e := newLocalFollowEnv(t)
	e.publish(4, nil)
	c := e.startLocal(4, e.root)
	c.requireServing(t, 4)
	require.Equal(t, "file://"+e.runDir(4), c.health(t).Run.Source)
	require.DirExists(t, e.cacheDir(c, 4))

	const tree = localExitTreeDBFile + ".zst"
	isManifest := func(rel string) bool { return rel == runarchive.ManifestFile }
	check := func(t *testing.T, want string) {
		t.Helper()
		require.Zero(t, c.follow.CheckPending(context.Background()))
		h := c.health(t)
		require.Equal(t, want, h.Follow.LastCheckResult)
		require.False(t, h.Follow.Preparing)
		require.Equal(t, "ok", h.Status)
		c.requireServing(t, 4)
	}

	t.Run("nothing there", func(t *testing.T) {
		check(t, FollowResultNoNewRun)
	})

	var dir string
	t.Run("files without a manifest", func(t *testing.T) {
		dir = e.publish(5, isManifest)
		check(t, FollowResultNoNewRun)
		require.NoDirExists(t, e.cacheDir(c, 5), "nothing is copied from a run without a manifest")
	})

	manifest, ok := e.objs.Get(e.base.Run(followNetworkID, 5).ObjectName(runarchive.ManifestFile))
	require.True(t, ok)
	manifestPath := filepath.Join(dir, runarchive.ManifestFile)
	t.Run("a manifest still being written", func(t *testing.T) {
		require.NoError(t, os.WriteFile(manifestPath, manifest[:len(manifest)/2], 0o600))
		check(t, FollowResultNoNewRun)
		require.NoDirExists(t, e.cacheDir(c, 5))
	})

	treePath := filepath.Join(dir, tree)
	whole, err := os.ReadFile(treePath)
	require.NoError(t, err)
	t.Run("a manifest and a missing file", func(t *testing.T) {
		require.NoError(t, os.WriteFile(manifestPath, manifest, 0o600))
		require.NoError(t, os.Remove(treePath))
		check(t, FollowResultIncomplete)
	})

	t.Run("a truncated file", func(t *testing.T) {
		require.NoError(t, os.WriteFile(treePath, whole[:len(whole)/2], 0o600))
		check(t, FollowResultIncomplete)
		require.NoFileExists(t, filepath.Join(e.cacheDir(c, 5), localExitTreeDBFile))
	})

	t.Run("a file of the right size with other content", func(t *testing.T) {
		damaged := append([]byte(nil), whole...)
		damaged[len(damaged)-1] ^= 0xff
		require.NoError(t, os.WriteFile(treePath, damaged, 0o600))
		check(t, FollowResultIncomplete)
		require.DirExists(t, e.cacheDir(c, 4), "the run served is never cleaned up")
	})

	t.Run("complete: the claimer switches", func(t *testing.T) {
		require.NoError(t, os.WriteFile(treePath, whole, 0o600))
		require.Equal(t, 1, c.follow.CheckPending(context.Background()))
		c.requireServing(t, 5)
		h := c.health(t)
		require.Equal(t, "file://"+e.runDir(5), h.Run.Source)
		require.Equal(t, "file://"+e.runDir(6), h.Follow.NextRun)
		require.Equal(t, FollowResultNoNewRun, h.Follow.LastCheckResult, "it looked for height 6 right after")
		require.NotEmpty(t, h.Follow.LastSwitchTime)
		require.FileExists(t, filepath.Join(e.cacheDir(c, 5), localExitTreeDBFile))
		require.NoDirExists(t, e.cacheDir(c, 4), "the copy of the run left behind is removed")
	})

	// The archive directory is only ever read.
	for _, height := range []uint64{4, 5} {
		files, err := runarchive.CollectFiles(e.runDir(height), nil)
		require.NoError(t, err)
		for _, f := range files {
			require.True(t, strings.HasSuffix(f, ".zst"), "unexpected %s in the archive of height %d", f, height)
		}
	}
}

// A file:// URI names the same archive, the run itself can be given instead of the base and a height, and
// the pending bridges of a delta run are found walking back the local archive.
func TestFollowLocalArchiveFileURI(t *testing.T) {
	t.Parallel()
	e := newLocalFollowEnv(t)
	e.pending, e.writePending = 1, true
	e.publish(4, nil)
	e.writePending = false
	e.publish(5, nil)

	logger := log.WithFields("test", t.Name())
	cfg := &Config{
		RunSource: "file://" + e.runDir(5), RunDataDir: t.TempDir(), L1InfoTreeDBPath: "l1.sqlite",
		FollowIntervalSeconds: 60, NetworkID: followNetworkID,
	}
	require.NoError(t, cfg.validate())
	require.NoError(t, fetchRunSource(context.Background(), cfg, logger, noOpener(t)))
	require.Equal(t, filepath.Join(cfg.RunDataDir, "_local", e.runDir(5), fullCertificateFile), cfg.SignedCertificatePath)
	run, err := loadRun(context.Background(), cfg, cfg.servedRun, e.l1.open, logger)
	require.NoError(t, err)
	t.Cleanup(run.retire)
	require.NoError(t, inheritPendingBridges(context.Background(), cfg, run, noOpener(t), logger))
	require.NotNil(t, run.info.PendingBridgesFromHeight)
	require.Equal(t, uint64(4), *run.info.PendingBridgesFromHeight)

	server := newServer(cfg, run, logger)
	follow, err := newFollower(cfg, server, e.l1.open, noOpener(t), logger)
	require.NoError(t, err)
	require.Equal(t, "file://"+e.runDir(6), follow.Status().NextRun)

	e.publish(6, nil)
	require.Equal(t, 1, follow.CheckPending(context.Background()))
	require.Equal(t, uint64(6), server.runs.current().info.Height)
}

// At startup there is no run to keep serving: an incomplete local run is a fatal error that names the file.
func TestStartupIncompleteLocalRunFails(t *testing.T) {
	t.Parallel()
	logger := log.WithFields("test", t.Name())
	const tree = localExitTreeDBFile + ".zst"
	newConfig := func(e *localFollowEnv) *Config {
		return &Config{
			RunSource: e.root, RunSourceHeight: ptr(uint64(4)), NetworkID: followNetworkID, RunDataDir: t.TempDir(),
			L1InfoTreeDBPath: "l1.sqlite", FollowIntervalSeconds: 30,
		}
	}

	t.Run("a file is missing", func(t *testing.T) {
		t.Parallel()
		e := newLocalFollowEnv(t)
		e.publish(4, func(rel string) bool { return rel == tree })
		cfg := newConfig(e)
		err := fetchRunSource(context.Background(), cfg, logger, noOpener(t))
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.ErrorContains(t, err, "is incomplete")
		require.ErrorContains(t, err, "file "+localExitTreeDBFile+" of the run")
		require.ErrorContains(t, err, "file://"+e.runDir(4))
		require.Empty(t, cfg.SignedCertificatePath)
	})

	t.Run("a file is truncated", func(t *testing.T) {
		t.Parallel()
		e := newLocalFollowEnv(t)
		dir := e.publish(4, nil)
		whole, err := os.ReadFile(filepath.Join(dir, tree))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, tree), whole[:len(whole)/2], 0o600))
		err = fetchRunSource(context.Background(), newConfig(e), logger, noOpener(t))
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.ErrorContains(t, err, "file "+localExitTreeDBFile+" of the run")
	})

	t.Run("no manifest, or a partial one", func(t *testing.T) {
		t.Parallel()
		e := newLocalFollowEnv(t)
		dir := e.publish(4, func(rel string) bool { return rel == runarchive.ManifestFile })
		err := fetchRunSource(context.Background(), newConfig(e), logger, noOpener(t))
		require.ErrorIs(t, err, runarchive.ErrIncompleteRun)

		require.NoError(t, os.WriteFile(filepath.Join(dir, runarchive.ManifestFile), []byte(`{"version": 1, "fil`), 0o600))
		err = fetchRunSource(context.Background(), newConfig(e), logger, noOpener(t))
		require.ErrorIs(t, err, runarchive.ErrIncompleteRun)
		require.ErrorIs(t, err, runarchive.ErrPartialManifest)
	})
}

// With a bucket nothing changes: a file that is missing or does not match the manifest stays a failed
// download (the bucket is write-once and its manifest is uploaded last, so it is not a run being copied).
func TestFollowBucketNeverIncomplete(t *testing.T) {
	t.Parallel()
	bucket, err := runarchive.ParseURI(testRunSource)
	require.NoError(t, err)
	local, err := runarchive.ParseLocation("/mnt/archive/1/0000000005")
	require.NoError(t, err)
	incomplete := fmtWrap(runarchive.ErrIncompleteFiles)
	require.Equal(t, FollowResultDownloadFailed, followDownloadResult(bucket, incomplete))
	require.Equal(t, FollowResultIncomplete, followDownloadResult(local, incomplete))
	// The manifest read at the lookup is gone, or partial, when the run is downloaded.
	for _, gone := range []error{
		fmtWrap(runarchive.ErrIncompleteRun), errors.Join(runarchive.ErrIncompleteRun, runarchive.ErrPartialManifest),
	} {
		require.Equal(t, FollowResultNoNewRun, followDownloadResult(local, gone))
		require.Equal(t, FollowResultDownloadFailed, followDownloadResult(bucket, gone))
	}
	for _, loc := range []runarchive.Location{bucket, local} {
		require.Equal(t, FollowResultUnsupportedVersion, followDownloadResult(loc, fmtWrap(runarchive.ErrUnsupportedVersion)))
		require.Equal(t, FollowResultDownloadFailed, followDownloadResult(loc, fmtWrap(runarchive.ErrCacheDirMismatch)))
		require.Equal(t, FollowResultDownloadFailed, followDownloadResult(loc, os.ErrPermission))
	}
}

func fmtWrap(err error) error { return &wrapped{err} }

type wrapped struct{ err error }

func (w *wrapped) Error() string { return "wrapped: " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }

func TestRunRefLocal(t *testing.T) {
	t.Parallel()
	base, err := runarchive.ParseLocation("/mnt/archive")
	require.NoError(t, err)

	for _, source := range []string{"/mnt/archive/1/0000000005", "file:///mnt/archive/1/0000000005"} {
		ref, err := (&Config{RunSource: source}).runRef()
		require.NoError(t, err, source)
		require.Equal(t, &runRef{Location: base.Run(1, 5), InLayout: true, Base: base, NetworkID: 1, Height: 5}, ref)
	}
	for _, source := range []string{"/mnt/archive", "/mnt/archive/", "file:///mnt/archive"} {
		ref, err := (&Config{RunSource: source, RunSourceHeight: ptr(uint64(5)), NetworkID: 1}).runRef()
		require.NoError(t, err, source)
		require.Equal(t, &runRef{Location: base.Run(1, 5), InLayout: true, Base: base, NetworkID: 1, Height: 5}, ref)
		require.Equal(t, "file:///mnt/archive/1/0000000005", ref.Location.String())
	}
	// A directory of another shape is a run outside the layout: served, not followed.
	ref, err := (&Config{RunSource: "/mnt/some/run"}).runRef()
	require.NoError(t, err)
	require.False(t, ref.InLayout)

	for _, source := range []string{"archive/runs", "./archive", "file://archive/runs", "/"} {
		_, err := (&Config{RunSource: source}).runRef()
		require.ErrorContains(t, err, "invalid runSource", source)
	}
	_, err = (&Config{RunSource: "archive/runs"}).runRef()
	require.ErrorContains(t, err, "a relative path is not accepted")
}

func TestLoadConfigLocalRunSource(t *testing.T) {
	t.Parallel()
	cfg, err := LoadConfig(writeConfig(t, "config.toml", `
runSource = "/mnt/archive"
runSourceHeight = 4
networkId = 1
followIntervalSeconds = 60
l1InfoTreeDBPath = "L1InfoTreeSync.sqlite"
`))
	require.NoError(t, err)
	require.Equal(t, "/mnt/archive", cfg.RunSource, "runSource is not resolved against the config dir")

	_, err = LoadConfig(writeConfig(t, "config.toml", `
runSource = "archive"
l1InfoTreeDBPath = "L1InfoTreeSync.sqlite"
`))
	require.ErrorContains(t, err, "a relative path is not accepted")
}

// --run-source and options.archiveURI take a local directory like a gs:// URI.
func TestApplyRunSourceFlagsLocal(t *testing.T) {
	t.Parallel()
	newContext := func(args ...string) *cli.Context {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.String("run-source", "", "")
		fs.Bool("from-archive", false, "")
		fs.Uint64("run-source-height", 0, "")
		fs.Int("follow-interval-seconds", 0, "")
		fs.Bool("follow-keep-old-runs", false, "")
		require.NoError(t, fs.Parse(args))
		return cli.NewContext(nil, fs, nil)
	}
	derived := func() *Config {
		return &Config{NetworkID: 1, L1InfoTreeDBPath: "/runs/output/L1InfoTreeSync.sqlite"}
	}
	settled := func(height uint64) settledHeightFunc {
		return func(context.Context, *exitcertificate.Config) (uint64, bool, error) { return height, true, nil }
	}
	served := func(cfg *Config) string {
		ref, err := cfg.runRef()
		require.NoError(t, err)
		return ref.Location.String()
	}
	ec := &exitcertificate.Config{L2NetworkID: 1, Options: exitcertificate.Options{OutputDir: "/runs/output"}}
	apply := func(c *cli.Context, cfg *Config, ecCfg *exitcertificate.Config, sh settledHeightFunc) error {
		return applyRunSourceFlags(context.Background(), c, cfg, ecCfg, sh, log.GetDefaultLogger())
	}

	// The example of the issue: the base, a starting height and follow mode.
	cfg := derived()
	require.NoError(t, apply(newContext("--run-source", "/mnt/archive", "--run-source-height", "4",
		"--follow-interval-seconds", "60"), cfg, ec, settled(99)))
	require.Equal(t, "file:///mnt/archive/1/0000000004", served(cfg))
	require.Equal(t, 60, cfg.FollowIntervalSeconds)
	require.Equal(t, "/runs/archive-cache", cfg.RunDataDir)

	// The run itself, as a file:// URI, followed: no height is asked for.
	cfg = derived()
	require.NoError(t, apply(newContext("--run-source", "file:///mnt/archive/1/0000000004",
		"--follow-interval-seconds", "60"), cfg, ec, settled(99)))
	require.Nil(t, cfg.RunSourceHeight)
	require.Equal(t, "file:///mnt/archive/1/0000000004", served(cfg))

	// The base followed without a height: the last settled one, as with a bucket.
	cfg = derived()
	require.NoError(t, apply(newContext("--run-source", "/mnt/archive", "--follow-interval-seconds", "60"),
		cfg, ec, settled(7)))
	require.Equal(t, "file:///mnt/archive/1/0000000007", served(cfg))

	// options.archiveURI as a local directory.
	ecLocal := &exitcertificate.Config{L2NetworkID: 1, Options: exitcertificate.Options{
		OutputDir: "/runs/output", ArchiveURI: "/mnt/archive",
	}}
	cfg = derived()
	require.NoError(t, apply(newContext("--from-archive"), cfg, ecLocal, settled(7)))
	require.Equal(t, "file:///mnt/archive/1/0000000007", served(cfg))

	// A relative path is refused.
	err := apply(newContext("--run-source", "archive", "--run-source-height", "4"), derived(), ec, settled(99))
	require.ErrorContains(t, err, "a relative path is not accepted")
}

// vanishingManifestStore is a store of a local archive where the manifest of a run is removed right after
// it is first read: what the follower sees when the directory is rewritten between its lookup of the next
// run and the download.
type vanishingManifestStore struct {
	runarchive.ObjectStore
	manifest string // object name
	path     string // its file
	reads    int
}

func (s *vanishingManifestStore) NewReader(ctx context.Context, name string) (io.ReadCloser, error) {
	r, err := s.ObjectStore.NewReader(ctx, name)
	if err == nil && name == s.manifest {
		s.reads++
		if s.reads == 1 {
			if rmErr := os.Remove(s.path); rmErr != nil {
				return nil, rmErr
			}
		}
	}
	return r, err
}

// A manifest of a local archive that disappears between the lookup and the download is what it would have
// been at the lookup: no new run, not a failed download.
func TestFollowLocalManifestVanishesBetweenReads(t *testing.T) {
	t.Parallel()
	e := newLocalFollowEnv(t)
	e.publish(4, nil)
	c := e.startLocal(4, e.root)
	dir := e.publish(5, nil)
	manifestPath := filepath.Join(dir, runarchive.ManifestFile)
	whole, err := os.ReadFile(manifestPath)
	require.NoError(t, err)

	base, err := runarchive.ParseLocation(e.root)
	require.NoError(t, err)
	inner, err := runarchive.NewFSStore(base)
	require.NoError(t, err)
	store := &vanishingManifestStore{
		ObjectStore: inner, manifest: base.Run(followNetworkID, 5).ObjectName(runarchive.ManifestFile), path: manifestPath,
	}
	c.follow.store = store

	require.Zero(t, c.follow.CheckPending(context.Background()))
	require.Equal(t, 1, store.reads, "the lookup read the manifest; the download found it gone")
	require.NoFileExists(t, manifestPath)
	h := c.health(t)
	require.Equal(t, FollowResultNoNewRun, h.Follow.LastCheckResult)
	require.False(t, h.Follow.Preparing)
	c.requireServing(t, 4)

	// Written again, the run is picked up at the next check.
	require.NoError(t, os.WriteFile(manifestPath, whole, 0o600))
	require.Equal(t, 1, c.follow.CheckPending(context.Background()))
	c.requireServing(t, 5)
}

// The claimer reads nothing outside the local archive it was pointed at: a file of the next run that is a
// link out of the archive is not followed, even to a valid copy. It is a failed download (an error to look
// at), not a run still being copied, and at startup it is fatal.
func TestLocalArchiveLinkOutOfTheRootIsNotFollowed(t *testing.T) {
	t.Parallel()
	const tree = localExitTreeDBFile + ".zst"
	e := newLocalFollowEnv(t)
	e.publish(4, nil)
	c := e.startLocal(4, e.root)

	dir := e.publish(5, nil)
	outside := filepath.Join(filepath.Dir(e.root), "outside")
	require.NoError(t, os.MkdirAll(outside, 0o755))
	require.NoError(t, os.Rename(filepath.Join(dir, tree), filepath.Join(outside, tree)))
	require.NoError(t, os.Symlink(filepath.Join(outside, tree), filepath.Join(dir, tree)))

	require.Zero(t, c.follow.CheckPending(context.Background()))
	require.Equal(t, FollowResultDownloadFailed, c.health(t).Follow.LastCheckResult)
	c.requireServing(t, 4)
	require.NoFileExists(t, filepath.Join(e.cacheDir(c, 5), localExitTreeDBFile))

	// Starting on that run fails, whether it is named by the base and a height or by itself.
	logger := log.WithFields("test", t.Name())
	for _, cfg := range []*Config{
		{
			RunSource: e.root, RunSourceHeight: ptr(uint64(5)), NetworkID: followNetworkID, RunDataDir: t.TempDir(),
			L1InfoTreeDBPath: "l1.sqlite",
		},
		{RunSource: dir, RunDataDir: t.TempDir(), L1InfoTreeDBPath: "l1.sqlite"},
	} {
		err := fetchRunSource(context.Background(), cfg, logger, noOpener(t))
		require.ErrorContains(t, err, "inside the archive root")
		require.NotErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.Empty(t, cfg.SignedCertificatePath)
	}

	// The file back in place, the run is served.
	require.NoError(t, os.Remove(filepath.Join(dir, tree)))
	require.NoError(t, os.Rename(filepath.Join(outside, tree), filepath.Join(dir, tree)))
	require.Equal(t, 1, c.follow.CheckPending(context.Background()))
	c.requireServing(t, 5)
}

// A local archive that goes away (a FUSE mount that is lost leaves an empty directory) must not look like
// "no new run" for ever: the run being served is no longer there either, so the check fails loudly until the
// archive is back.
func TestFollowLocalArchiveLost(t *testing.T) { //nolint:paralleltest // its subtests are steps of one scenario
	e := newLocalFollowEnv(t)
	e.publish(4, nil)
	c := e.startLocal(4, e.root)
	require.Zero(t, c.follow.CheckPending(context.Background()))
	require.Equal(t, FollowResultNoNewRun, c.health(t).Follow.LastCheckResult)

	away := e.root + ".unmounted"
	check := func(t *testing.T, want string) {
		t.Helper()
		require.Zero(t, c.follow.CheckPending(context.Background()))
		h := c.health(t)
		require.Equal(t, want, h.Follow.LastCheckResult)
		require.Equal(t, "ok", h.Status)
		c.requireServing(t, 4)
	}

	t.Run("the mount point is left empty", func(t *testing.T) {
		require.NoError(t, os.Rename(e.root, away))
		require.NoError(t, os.Mkdir(e.root, 0o755))
		check(t, FollowResultLookupFailed)
	})

	t.Run("the directory is gone", func(t *testing.T) {
		require.NoError(t, os.Remove(e.root))
		check(t, FollowResultLookupFailed)
	})

	t.Run("a run archived meanwhile is picked up once the archive is back", func(t *testing.T) {
		require.NoError(t, os.Rename(away, e.root))
		check(t, FollowResultNoNewRun)
		e.publish(5, nil)
		require.Equal(t, 1, c.follow.CheckPending(context.Background()))
		c.requireServing(t, 5)
	})
}

// A manifest of the next run that is whole JSON but not a valid manifest is damaged, not still being
// written: the check fails (lookup_failed) instead of waiting for ever on no_new_run.
func TestFollowLocalInvalidManifestIsLookupFailed(t *testing.T) {
	t.Parallel()
	e := newLocalFollowEnv(t)
	e.publish(4, nil)
	c := e.startLocal(4, e.root)
	dir := e.publish(5, nil)
	manifestPath := filepath.Join(dir, runarchive.ManifestFile)
	whole, err := os.ReadFile(manifestPath)
	require.NoError(t, err)
	edited := strings.Replace(string(whole), `"compression"`, `"addedByANewerTool": true, "compression"`, 1)
	require.NotEqual(t, string(whole), edited)
	require.NoError(t, os.WriteFile(manifestPath, []byte(edited), 0o600))

	require.Zero(t, c.follow.CheckPending(context.Background()))
	require.Equal(t, FollowResultLookupFailed, c.health(t).Follow.LastCheckResult)
	c.requireServing(t, 4)
	require.NoDirExists(t, e.cacheDir(c, 5))

	require.NoError(t, os.WriteFile(manifestPath, whole, 0o600))
	require.Equal(t, 1, c.follow.CheckPending(context.Background()))
	c.requireServing(t, 5)
}

// The startup error says what to do about the run: wait for the copy in a local directory, but never for a
// bucket (write-once, manifest uploaded last: there the run is damaged), and a manifest cut short is not a
// reason to change runSource.
func TestStartupErrorWording(t *testing.T) {
	t.Parallel()
	logger := log.WithFields("test", t.Name())
	const tree = localExitTreeDBFile + ".zst"

	t.Run("bucket: a missing object is a damaged run", func(t *testing.T) {
		t.Parallel()
		e := newFollowEnv(t)
		loc := e.archive(4)
		e.deleteObject(loc.ObjectName(tree))
		cfg := &Config{RunSource: loc.String(), RunDataDir: t.TempDir(), L1InfoTreeDBPath: "l1.sqlite"}
		err := fetchRunSource(context.Background(), cfg, logger, archivetest.Opener(t, e.objs))
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.ErrorContains(t, err, "is damaged")
		require.ErrorContains(t, err, "file "+localExitTreeDBFile+" of the run")
		require.NotContains(t, err.Error(), "still being copied")
		require.NotContains(t, err.Error(), "start the claimer again")
	})

	t.Run("local: a missing file may be a copy in progress", func(t *testing.T) {
		t.Parallel()
		e := newLocalFollowEnv(t)
		dir := e.publish(4, func(rel string) bool { return rel == tree })
		cfg := &Config{RunSource: dir, RunDataDir: t.TempDir(), L1InfoTreeDBPath: "l1.sqlite"}
		err := fetchRunSource(context.Background(), cfg, logger, noOpener(t))
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.ErrorContains(t, err, "still being copied")
		require.NotContains(t, err.Error(), "is damaged")
	})

	t.Run("local run outside the layout with a manifest cut short", func(t *testing.T) {
		t.Parallel()
		e := newLocalFollowEnv(t)
		published := e.publish(4, nil)
		dir := filepath.Join(t.TempDir(), "data", "myrun")
		require.NoError(t, os.MkdirAll(filepath.Dir(dir), 0o755))
		require.NoError(t, os.Rename(published, dir))
		manifestPath := filepath.Join(dir, runarchive.ManifestFile)
		whole, err := os.ReadFile(manifestPath)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(manifestPath, whole[:len(whole)/2], 0o600))

		cfg := &Config{RunSource: dir, RunDataDir: t.TempDir(), L1InfoTreeDBPath: "l1.sqlite"}
		err = fetchRunSource(context.Background(), cfg, logger, noOpener(t))
		require.ErrorIs(t, err, runarchive.ErrPartialManifest)
		require.ErrorContains(t, err, "cannot be parsed yet")
		require.NotContains(t, err.Error(), "runSourceHeight")

		// With no manifest at all the layout hint is still what helps.
		require.NoError(t, os.Remove(manifestPath))
		err = fetchRunSource(context.Background(), cfg, logger, noOpener(t))
		require.ErrorIs(t, err, runarchive.ErrIncompleteRun)
		require.ErrorContains(t, err, "runSourceHeight")

		// Whole, the run is served.
		require.NoError(t, os.WriteFile(manifestPath, whole, 0o600))
		require.NoError(t, fetchRunSource(context.Background(), cfg, logger, noOpener(t)))
	})
}
