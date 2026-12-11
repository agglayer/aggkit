package runarchive_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/stretchr/testify/require"
)

func TestParseLocation(t *testing.T) {
	t.Parallel()

	// A gs:// URI parses as with ParseURI.
	loc, err := runarchive.ParseLocation("gs://my-bucket/runs")
	require.NoError(t, err)
	require.Equal(t, runarchive.Location{Bucket: "my-bucket", Prefix: "runs"}, loc)
	require.False(t, loc.IsLocal())

	// A local directory: file:// or a plain absolute path, with or without a trailing slash.
	for _, s := range []string{"file:///mnt/archive/runs", "file:///mnt/archive/runs/", "/mnt/archive/runs", "/mnt/archive/runs/"} {
		loc, err := runarchive.ParseLocation(s)
		require.NoError(t, err, s)
		require.Equal(t, runarchive.Location{Prefix: "mnt/archive/runs", Local: true}, loc, s)
		require.True(t, loc.IsLocal())
		require.Equal(t, "file:///mnt/archive/runs", loc.String())
		require.Equal(t, "mnt/archive/runs/a/b.json", loc.ObjectName("a/b.json"))
	}

	// Its String parses back to the same location.
	again, err := runarchive.ParseLocation(loc.String())
	require.NoError(t, err)
	require.Equal(t, loc, again)

	for _, bad := range []string{
		"", "runs", "./runs", "../runs", "mnt/archive", "file://", "file:///", "file://mnt/archive", "file://./runs",
		"/", "/mnt//archive", "/mnt/../archive", "/mnt/./archive", "s3://b/p", "gs://bucket",
	} {
		_, err := runarchive.ParseLocation(bad)
		require.Error(t, err, bad)
	}
	_, err = runarchive.ParseLocation("archive/runs")
	require.ErrorContains(t, err, "a relative path is not accepted")

	// ParseURI stays GCS-only: what writes to the archive never takes a local location.
	_, err = runarchive.ParseURI("/mnt/archive/runs")
	require.Error(t, err)
	_, err = runarchive.ParseURI("file:///mnt/archive/runs")
	require.Error(t, err)
	require.False(t, runarchive.IsURI("file:///mnt/archive/runs"))
}

func TestLocalLocationRuns(t *testing.T) {
	t.Parallel()
	base, err := runarchive.ParseLocation("/mnt/archive")
	require.NoError(t, err)

	// Same layout as a bucket: <base>/<networkID>/<height, 10 digits>, and RunParts is the inverse of Run.
	run := base.Run(1, 42)
	require.Equal(t, "file:///mnt/archive/1/0000000042", run.String())
	require.True(t, run.IsLocal())
	gotBase, networkID, height, ok := run.RunParts()
	require.True(t, ok)
	require.Equal(t, base, gotBase)
	require.Equal(t, uint32(1), networkID)
	require.Equal(t, uint64(42), height)

	parsed, err := runarchive.ParseLocation("file:///mnt/archive/1/0000000042")
	require.NoError(t, err)
	require.Equal(t, run, parsed)

	// The base itself is not a run, nor is a path with too few segments.
	require.False(t, isRun(base))
	short, err := runarchive.ParseLocation("/1/0000000042")
	require.NoError(t, err)
	require.False(t, isRun(short))

	// The cache of a local location lives under _local, which no bucket can be named.
	require.Equal(t, filepath.Join("/cache", "_local", "mnt", "archive", "1", "0000000042"),
		runarchive.CacheDir("/cache", run))
	bucket, err := runarchive.ParseURI("gs://mnt/archive")
	require.NoError(t, err)
	require.NotEqual(t, runarchive.CacheDir("/cache", bucket.Run(1, 42)), runarchive.CacheDir("/cache", run))
}

// isRun reports whether loc is the location of a run (RunParts).
func isRun(loc runarchive.Location) bool {
	_, _, _, ok := loc.RunParts() //nolint:dogsled // only whether it is a run matters
	return ok
}

func TestFSStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	writeFile(t, dir, "run/file.json.zst", "content")
	loc, err := runarchive.ParseLocation(dir)
	require.NoError(t, err)
	store, closeStore, err := runarchive.OpenLocal()
	require.NoError(t, err)
	require.NoError(t, closeStore())

	attrs, err := store.Attrs(ctx, loc.ObjectName("run/file.json.zst"))
	require.NoError(t, err)
	require.Equal(t, runarchive.ObjectAttrs{Size: int64(len("content"))}, attrs)

	r, err := store.NewReader(ctx, loc.ObjectName("run/file.json.zst"))
	require.NoError(t, err)
	got, err := io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	require.Equal(t, "content", string(got))

	// A missing file, also under a missing directory, is ErrObjectNotExist.
	for _, missing := range []string{"run/missing.zst", "no-such-run/file.json.zst"} {
		_, err = store.Attrs(ctx, loc.ObjectName(missing))
		require.ErrorIs(t, err, runarchive.ErrObjectNotExist, missing)
		_, err = store.NewReader(ctx, loc.ObjectName(missing))
		require.ErrorIs(t, err, runarchive.ErrObjectNotExist, missing)
	}

	// A directory is not an object, and it is not "missing" either.
	_, err = store.Attrs(ctx, loc.ObjectName("run"))
	require.ErrorContains(t, err, "not a regular file")
	require.NotErrorIs(t, err, runarchive.ErrObjectNotExist)
	_, err = store.NewReader(ctx, loc.ObjectName("run"))
	require.ErrorContains(t, err, "not a regular file")

	// A name cannot leave the location it was built from.
	for _, name := range []string{"", "/etc/passwd", "../x", loc.ObjectName("run/../../x"), loc.ObjectName("run//x")} {
		_, err = store.Attrs(ctx, name)
		require.ErrorContains(t, err, "invalid object name", name)
		_, err = store.NewReader(ctx, name)
		require.ErrorContains(t, err, "invalid object name", name)
	}

	// Read-only.
	target := loc.ObjectName("run/new.zst")
	err = store.Create(ctx, target, strings.NewReader("x"), 0, nil)
	require.ErrorIs(t, err, runarchive.ErrReadOnlyStore)
	require.NoFileExists(t, filepath.Join(dir, "run", "new.zst"))
	can, err := store.CanCreateObjects(ctx)
	require.NoError(t, err)
	require.False(t, can)
}

// localArchive archives runDir in memory and writes the run as a local directory, as a mounted bucket shows
// it. It returns the location of the run and its directory.
func localArchive(t *testing.T) (runarchive.Location, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "runs", "1", "0000000007")
	archived(t).WriteDir(t, testLoc, dir, nil)
	loc, err := runarchive.ParseLocation(dir)
	require.NoError(t, err)
	return loc, dir
}

func TestDownloadLocal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const tree = "step-g-l2bridgesyncerlite.sqlite"

	t.Run("a complete run is decompressed into the cache dir and the archive is left untouched", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		before, err := runarchive.CollectFiles(dir, nil)
		require.NoError(t, err)
		dest := runarchive.CacheDir(t.TempDir(), loc)

		manifest, err := runarchive.ReadManifest(ctx, runarchive.NewFSStore(), loc)
		require.NoError(t, err)
		require.Len(t, manifest.Files, 3)

		res, err := runarchive.Download(ctx, runarchive.NewFSStore(), loc, dest, nil)
		require.NoError(t, err)
		require.Equal(t, 3, res.Downloaded)
		got, err := os.ReadFile(filepath.Join(dest, tree))
		require.NoError(t, err)
		require.Equal(t, "sqlite-content", string(got))

		res, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, dest, nil)
		require.NoError(t, err)
		require.Equal(t, 3, res.Reused)

		after, err := runarchive.CollectFiles(dir, nil)
		require.NoError(t, err)
		require.Equal(t, before, after, "nothing is written to the archive directory")
	})

	t.Run("no manifest: not archived yet", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		require.NoError(t, os.Remove(filepath.Join(dir, runarchive.ManifestFile)))
		_, err := runarchive.Download(ctx, runarchive.NewFSStore(), loc, t.TempDir(), nil)
		require.ErrorIs(t, err, runarchive.ErrIncompleteRun)
		require.NotErrorIs(t, err, runarchive.ErrPartialManifest)
		_, err = runarchive.ReadManifest(ctx, runarchive.NewFSStore(), loc)
		require.ErrorIs(t, err, runarchive.ErrIncompleteRun)
	})

	t.Run("a partially written manifest: not archived yet, nothing downloaded", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		manifestPath := filepath.Join(dir, runarchive.ManifestFile)
		whole, err := os.ReadFile(manifestPath)
		require.NoError(t, err)
		for name, partial := range map[string][]byte{
			"empty": {}, "first half": whole[:len(whole)/2], "without its end": whole[:len(whole)-2],
		} {
			require.NoError(t, os.WriteFile(manifestPath, partial, 0o600))
			dest := filepath.Join(t.TempDir(), "cache")
			_, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, dest, nil)
			require.ErrorIs(t, err, runarchive.ErrIncompleteRun, name)
			require.ErrorIs(t, err, runarchive.ErrPartialManifest, name)
			require.NoDirExists(t, dest, name)
			_, err = runarchive.ReadManifest(ctx, runarchive.NewFSStore(), loc)
			require.ErrorIs(t, err, runarchive.ErrIncompleteRun, name)
			require.ErrorIs(t, err, runarchive.ErrPartialManifest, name)
		}
		// Written whole, the run is read.
		require.NoError(t, os.WriteFile(manifestPath, whole, 0o600))
		_, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, t.TempDir(), nil)
		require.NoError(t, err)
	})

	t.Run("a manifest of an unsupported version is not taken as partial", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		manifestPath := filepath.Join(dir, runarchive.ManifestFile)
		whole, err := os.ReadFile(manifestPath)
		require.NoError(t, err)
		edited := strings.Replace(string(whole), `"version": 1`, `"version": 2`, 1)
		require.NotEqual(t, string(whole), edited)
		require.NoError(t, os.WriteFile(manifestPath, []byte(edited), 0o600))
		_, err = runarchive.ReadManifest(ctx, runarchive.NewFSStore(), loc)
		require.ErrorIs(t, err, runarchive.ErrUnsupportedVersion)
		require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
	})

	t.Run("a file the manifest lists is missing: incomplete, naming the file", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		require.NoError(t, os.Remove(filepath.Join(dir, tree+".zst")))
		_, err := runarchive.Download(ctx, runarchive.NewFSStore(), loc, t.TempDir(), nil)
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
		require.ErrorContains(t, err, "file "+tree+" of the run")

		// A file that is not selected may be missing.
		_, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, t.TempDir(),
			func(*runarchive.Manifest) ([]string, error) { return []string{"exit-certificate-signed.json"}, nil })
		require.NoError(t, err)
	})

	t.Run("a truncated file: incomplete, naming the file", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		object := filepath.Join(dir, tree+".zst")
		whole, err := os.ReadFile(object)
		require.NoError(t, err)
		for name, truncated := range map[string][]byte{"empty": {}, "half": whole[:len(whole)/2]} {
			require.NoError(t, os.WriteFile(object, truncated, 0o600))
			dest := t.TempDir()
			_, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, dest, nil)
			require.ErrorIs(t, err, runarchive.ErrIncompleteFiles, name)
			require.ErrorIs(t, err, runarchive.ErrChecksumMismatch, name)
			require.ErrorContains(t, err, "file "+tree+" of the run", name)
			require.NoFileExists(t, filepath.Join(dest, tree), name)
			require.NoFileExists(t, filepath.Join(dest, tree+".partial"), name)
		}
		// Once the copy ends, the same cache dir is completed.
		dest := t.TempDir()
		require.NoError(t, os.WriteFile(object, whole[:len(whole)/2], 0o600))
		_, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, dest, nil)
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.NoError(t, os.WriteFile(object, whole, 0o600))
		_, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, dest, nil)
		require.NoError(t, err)
	})

	t.Run("a file with another SHA-256 than the manifest says: incomplete, naming the file", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		// The object is intact (size and CRC32C match): only the SHA-256 of the decompressed file differs.
		manifestPath := filepath.Join(dir, runarchive.ManifestFile)
		whole, err := os.ReadFile(manifestPath)
		require.NoError(t, err)
		sha := sha256Hex([]byte("sqlite-content"))
		require.Contains(t, string(whole), sha)
		other := sha256Hex([]byte("other content"))
		require.NoError(t, os.WriteFile(manifestPath, []byte(strings.Replace(string(whole), sha, other, 1)), 0o600))
		dest := t.TempDir()
		_, err = runarchive.Download(ctx, runarchive.NewFSStore(), loc, dest, nil)
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.ErrorIs(t, err, runarchive.ErrChecksumMismatch)
		require.ErrorContains(t, err, "file "+tree+" of the run")
		require.ErrorContains(t, err, "sha256")
		require.NoFileExists(t, filepath.Join(dest, tree))
	})
}

// In a bucket nothing changes for the manifest: one that cannot be parsed is an error, not "not archived
// yet" (objects appear whole). A file that does not match is reported with the same ErrIncompleteFiles.
func TestDownloadBucketClassification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	objs := archived(t)
	name := testLoc.ObjectName(runarchive.ManifestFile)
	objs.Data[name] = objs.Data[name][:len(objs.Data[name])/2]
	_, err := runarchive.Download(ctx, newStore(t, objs), testLoc, t.TempDir(), nil)
	require.Error(t, err)
	require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
	require.NotErrorIs(t, err, runarchive.ErrPartialManifest)
	_, err = runarchive.ReadManifest(ctx, newStore(t, objs), testLoc)
	require.Error(t, err)
	require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)

	objs = archived(t)
	delete(objs.Data, testLoc.ObjectName("step-g-l2bridgesyncerlite.sqlite.zst"))
	_, err = runarchive.Download(ctx, newStore(t, objs), testLoc, t.TempDir(), nil)
	require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
	require.ErrorIs(t, err, runarchive.ErrObjectNotExist)
	require.ErrorContains(t, err, "file step-g-l2bridgesyncerlite.sqlite of the run")
}

// A local location is read-only: uploading to it, or planning to, is refused before anything is read.
func TestUploadRefusesLocalLocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target := filepath.Join(t.TempDir(), "runs", "1", "0000000007")
	loc, err := runarchive.ParseLocation(target)
	require.NoError(t, err)
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)

	for name, store := range map[string]runarchive.ObjectStore{
		"local store": runarchive.NewFSStore(), "bucket store": newStore(t, &objects{}),
	} {
		_, err = runarchive.Upload(ctx, store, loc, dir, files, 1, nil, t.TempDir())
		require.ErrorIs(t, err, runarchive.ErrReadOnlyStore, name)
		_, err = runarchive.PlanUpload(ctx, store, loc, dir, files, nil, 1, nil)
		require.ErrorIs(t, err, runarchive.ErrReadOnlyStore, name)
	}
	require.NoDirExists(t, target)
}
