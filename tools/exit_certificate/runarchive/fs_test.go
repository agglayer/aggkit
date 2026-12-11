package runarchive_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// fsStore returns the store of the local archive rooted at root.
func fsStore(t *testing.T, root runarchive.Location) *runarchive.FSStore {
	t.Helper()
	store, err := runarchive.NewFSStore(root)
	require.NoError(t, err)
	return store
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
	store, closeStore, err := runarchive.OpenLocal(loc)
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

	// A name cannot leave the root the store was opened at.
	sibling, err := runarchive.ParseLocation(dir + "-other")
	require.NoError(t, err)
	for _, name := range []string{
		"", "/etc/passwd", "../x", "etc/passwd", loc.ObjectName("run/../../x"), loc.ObjectName("run//x"),
		loc.Prefix, loc.Prefix + "/", sibling.ObjectName("file.json.zst"),
	} {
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

		manifest, err := runarchive.ReadManifest(ctx, fsStore(t, loc), loc)
		require.NoError(t, err)
		require.Len(t, manifest.Files, 3)

		res, err := runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
		require.NoError(t, err)
		require.Equal(t, 3, res.Downloaded)
		got, err := os.ReadFile(filepath.Join(dest, tree))
		require.NoError(t, err)
		require.Equal(t, "sqlite-content", string(got))

		res, err = runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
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
		_, err := runarchive.Download(ctx, fsStore(t, loc), loc, t.TempDir(), nil)
		require.ErrorIs(t, err, runarchive.ErrIncompleteRun)
		require.NotErrorIs(t, err, runarchive.ErrPartialManifest)
		_, err = runarchive.ReadManifest(ctx, fsStore(t, loc), loc)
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
			_, err = runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
			require.ErrorIs(t, err, runarchive.ErrIncompleteRun, name)
			require.ErrorIs(t, err, runarchive.ErrPartialManifest, name)
			require.NoDirExists(t, dest, name)
			_, err = runarchive.ReadManifest(ctx, fsStore(t, loc), loc)
			require.ErrorIs(t, err, runarchive.ErrIncompleteRun, name)
			require.ErrorIs(t, err, runarchive.ErrPartialManifest, name)
		}
		// Written whole, the run is read.
		require.NoError(t, os.WriteFile(manifestPath, whole, 0o600))
		_, err = runarchive.Download(ctx, fsStore(t, loc), loc, t.TempDir(), nil)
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
		_, err = runarchive.ReadManifest(ctx, fsStore(t, loc), loc)
		require.ErrorIs(t, err, runarchive.ErrUnsupportedVersion)
		require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
	})

	t.Run("a file the manifest lists is missing: incomplete, naming the file", func(t *testing.T) {
		t.Parallel()
		loc, dir := localArchive(t)
		require.NoError(t, os.Remove(filepath.Join(dir, tree+".zst")))
		_, err := runarchive.Download(ctx, fsStore(t, loc), loc, t.TempDir(), nil)
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
		require.ErrorContains(t, err, "file "+tree+" of the run")

		// A file that is not selected may be missing.
		_, err = runarchive.Download(ctx, fsStore(t, loc), loc, t.TempDir(),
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
			_, err = runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
			require.ErrorIs(t, err, runarchive.ErrIncompleteFiles, name)
			require.ErrorIs(t, err, runarchive.ErrChecksumMismatch, name)
			require.ErrorContains(t, err, "file "+tree+" of the run", name)
			require.NoFileExists(t, filepath.Join(dest, tree), name)
			require.NoFileExists(t, filepath.Join(dest, tree+".partial"), name)
		}
		// Once the copy ends, the same cache dir is completed.
		dest := t.TempDir()
		require.NoError(t, os.WriteFile(object, whole[:len(whole)/2], 0o600))
		_, err = runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
		require.ErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.NoError(t, os.WriteFile(object, whole, 0o600))
		_, err = runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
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
		_, err = runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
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
		"local store": fsStore(t, loc), "bucket store": newStore(t, &objects{}),
	} {
		_, err = runarchive.Upload(ctx, store, loc, dir, files, 1, nil, t.TempDir())
		require.ErrorIs(t, err, runarchive.ErrReadOnlyStore, name)
		_, err = runarchive.PlanUpload(ctx, store, loc, dir, files, nil, 1, nil)
		require.ErrorIs(t, err, runarchive.ErrReadOnlyStore, name)
	}
	require.NoDirExists(t, target)
}

// Reads of a local archive never leave its root: a symbolic link that points outside it is refused whether
// it is the file itself or a directory on the way, relative or absolute. A link that stays inside is fine.
func TestFSStoreConfinedToRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	top := t.TempDir()
	root := filepath.Join(top, "archive")
	writeFile(t, top, "outside/secret.txt", "secret")
	writeFile(t, root, "run/real.txt", "content")
	loc, err := runarchive.ParseLocation(root)
	require.NoError(t, err)
	store := fsStore(t, loc)

	symlink := func(target, rel string) {
		t.Helper()
		require.NoError(t, os.Symlink(target, filepath.Join(root, filepath.FromSlash(rel))))
	}
	symlink("../../outside/secret.txt", "run/relative-link.txt")
	symlink(filepath.Join(top, "outside", "secret.txt"), "run/absolute-link.txt")
	symlink("../outside", "linked-dir")
	symlink(filepath.Join(top, "outside"), "absolute-linked-dir")
	symlink("real.txt", "run/alias.txt")
	symlink("run", "run-alias")

	for _, rel := range []string{
		"run/relative-link.txt", "run/absolute-link.txt", "linked-dir/secret.txt", "absolute-linked-dir/secret.txt",
	} {
		_, err := store.NewReader(ctx, loc.ObjectName(rel))
		require.Error(t, err, rel)
		require.NotErrorIs(t, err, runarchive.ErrObjectNotExist, "%s must not look like a missing file", rel)
		require.ErrorContains(t, err, "inside the archive root", rel)
		_, err = store.Attrs(ctx, loc.ObjectName(rel))
		require.Error(t, err, rel)
		require.NotErrorIs(t, err, runarchive.ErrObjectNotExist, rel)
	}

	for _, rel := range []string{"run/real.txt", "run/alias.txt", "run-alias/real.txt"} {
		r, err := store.NewReader(ctx, loc.ObjectName(rel))
		require.NoError(t, err, rel)
		got, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, r.Close())
		require.Equal(t, "content", string(got), rel)
		attrs, err := store.Attrs(ctx, loc.ObjectName(rel))
		require.NoError(t, err, rel)
		require.Equal(t, int64(len("content")), attrs.Size, rel)
	}

	// The root is the directory the operator names: it may itself be reached through a link.
	symRoot := filepath.Join(top, "mounted")
	require.NoError(t, os.Symlink(root, symRoot))
	symLoc, err := runarchive.ParseLocation(symRoot)
	require.NoError(t, err)
	r, err := fsStore(t, symLoc).NewReader(ctx, symLoc.ObjectName("run/real.txt"))
	require.NoError(t, err)
	require.NoError(t, r.Close())
	_, err = fsStore(t, symLoc).NewReader(ctx, symLoc.ObjectName("run/relative-link.txt"))
	require.ErrorContains(t, err, "inside the archive root")

	// A root that does not exist (yet) holds nothing; a bucket location has no local store.
	missing, err := runarchive.ParseLocation(filepath.Join(top, "not-mounted"))
	require.NoError(t, err)
	_, err = fsStore(t, missing).NewReader(ctx, missing.ObjectName("run/real.txt"))
	require.ErrorIs(t, err, runarchive.ErrObjectNotExist)
	_, err = runarchive.NewFSStore(testLoc)
	require.ErrorContains(t, err, "not a local archive location")
	_, _, err = runarchive.OpenLocal(testLoc)
	require.Error(t, err)
}

// Download from a local archive does not follow a manifest, a file or a run directory that is a link out of
// the archive root, even when what it points at is a valid copy: the hashes of the manifest say what a file
// must contain, not where it may be read from. It is an error, not a run that is still being copied.
func TestDownloadLocalRefusesLinksOutOfTheRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const tree = "step-g-l2bridgesyncerlite.sqlite"

	// setup returns the archive base, the run inside it and a copy of the run outside the archive.
	setup := func(t *testing.T) (base runarchive.Location, run runarchive.Location, runDir, outside string) {
		t.Helper()
		top := t.TempDir()
		baseDir := filepath.Join(top, "archive")
		runDir = filepath.Join(baseDir, "1", "0000000007")
		outside = filepath.Join(top, "outside")
		objs := archived(t)
		objs.WriteDir(t, testLoc, runDir, nil)
		objs.WriteDir(t, testLoc, outside, nil)
		base, err := runarchive.ParseLocation(baseDir)
		require.NoError(t, err)
		return base, base.Run(1, 7), runDir, outside
	}
	relink := func(t *testing.T, target, link string) {
		t.Helper()
		require.NoError(t, os.RemoveAll(link))
		require.NoError(t, os.Symlink(target, link))
	}
	refused := func(t *testing.T, base, run runarchive.Location) {
		t.Helper()
		dest := filepath.Join(t.TempDir(), "cache")
		_, err := runarchive.Download(ctx, fsStore(t, base), run, dest, nil)
		require.ErrorContains(t, err, "inside the archive root")
		require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
		require.NotErrorIs(t, err, runarchive.ErrIncompleteFiles)
		require.NoFileExists(t, filepath.Join(dest, tree))
	}

	t.Run("the manifest", func(t *testing.T) {
		t.Parallel()
		base, run, runDir, outside := setup(t)
		relink(t, filepath.Join(outside, runarchive.ManifestFile), filepath.Join(runDir, runarchive.ManifestFile))
		refused(t, base, run)
		_, err := runarchive.ReadManifest(ctx, fsStore(t, base), run)
		require.ErrorContains(t, err, "inside the archive root")
		require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
	})

	t.Run("a file of the run", func(t *testing.T) {
		t.Parallel()
		base, run, runDir, _ := setup(t)
		relink(t, filepath.Join("..", "..", "..", "outside", tree+".zst"), filepath.Join(runDir, tree+".zst"))
		refused(t, base, run)
	})

	t.Run("the directory of the run", func(t *testing.T) {
		t.Parallel()
		base, run, runDir, outside := setup(t)
		relink(t, outside, runDir)
		refused(t, base, run)
		// Also when the store is rooted at the run itself: its root is then the link, which the operator named.
		_, err := runarchive.Download(ctx, fsStore(t, run), run, filepath.Join(t.TempDir(), "cache"), nil)
		require.NoError(t, err)
	})

	t.Run("without links the same run is read", func(t *testing.T) {
		t.Parallel()
		base, run, _, _ := setup(t)
		_, err := runarchive.Download(ctx, fsStore(t, base), run, filepath.Join(t.TempDir(), "cache"), nil)
		require.NoError(t, err)
	})
}

// Only a manifest that is not whole JSON is taken as still being written. One that is whole JSON but is not
// a valid manifest is damaged: it is an error to report, in a local archive as in a bucket, never "not
// archived yet" (which would hide it for good).
func TestLocalManifestWholeButInvalidIsAnError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, edit := range map[string]func(string) string{
		"unknown field": func(m string) string {
			return strings.Replace(m, `"compression"`, `"addedByANewerTool": true, "compression"`, 1)
		},
		"missing version":   func(m string) string { return strings.Replace(m, `"version": 1,`, ``, 1) },
		"wrong compression": func(m string) string { return strings.Replace(m, `"zstd"`, `"gzip"`, 1) },
		"object name mismatch": func(m string) string {
			return strings.Replace(m, `exit-certificate-signed.json.zst`, `other.json.zst`, 1)
		},
		"unsafe path": func(m string) string {
			return strings.Replace(m, `"exit-certificate-signed.json"`, `"../exit-certificate-signed.json"`, 1)
		},
		"wrong type": func(m string) string { return strings.Replace(m, `"files": [`, `"files": 7, "x": [`, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			loc, dir := localArchive(t)
			manifestPath := filepath.Join(dir, runarchive.ManifestFile)
			whole, err := os.ReadFile(manifestPath)
			require.NoError(t, err)
			edited := edit(string(whole))
			require.NotEqual(t, string(whole), edited, "the edit must change the manifest")
			require.NoError(t, os.WriteFile(manifestPath, []byte(edited), 0o600))

			dest := filepath.Join(t.TempDir(), "cache")
			_, err = runarchive.Download(ctx, fsStore(t, loc), loc, dest, nil)
			require.Error(t, err)
			require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
			require.NotErrorIs(t, err, runarchive.ErrPartialManifest)
			require.NoDirExists(t, dest)
			_, err = runarchive.ReadManifest(ctx, fsStore(t, loc), loc)
			require.Error(t, err)
			require.NotErrorIs(t, err, runarchive.ErrIncompleteRun)
			require.NotErrorIs(t, err, runarchive.ErrPartialManifest)
		})
	}

	// What a copy in progress leaves: nothing, blanks, or JSON cut anywhere.
	for name, partial := range map[string]string{
		"empty": "", "blank": " \n", "cut in a string": `{"version": 1, "compre`, "cut after a value": `{"version": 1`,
		"cut in the list": `{"version": 1, "compression": "zstd", "files": [{"path": "a.json"},`,
	} {
		loc, dir := localArchive(t)
		require.NoError(t, os.WriteFile(filepath.Join(dir, runarchive.ManifestFile), []byte(partial), 0o600))
		_, err := runarchive.ReadManifest(ctx, fsStore(t, loc), loc)
		require.ErrorIs(t, err, runarchive.ErrPartialManifest, name)
		require.ErrorIs(t, err, runarchive.ErrIncompleteRun, name)
	}
}

// A failure writing the local copy (a full disk) is an error of this host: it is neither a checksum mismatch
// nor an incomplete run, so nobody waits for a copy that already ended.
func TestDownloadDestinationWriteErrorIsNotAMismatch(t *testing.T) {
	t.Parallel()
	const full = "/dev/full" // every write fails with ENOSPC
	if _, err := os.Stat(full); err != nil {
		t.Skipf("%s not available: %v", full, err)
	}
	ctx := context.Background()
	const tree = "step-g-l2bridgesyncerlite.sqlite"
	loc, _ := localArchive(t)
	manifest, err := runarchive.ReadManifest(ctx, fsStore(t, loc), loc)
	require.NoError(t, err)
	entry, ok := manifest.File(tree)
	require.True(t, ok)

	err = runarchive.FetchVerified(ctx, fsStore(t, loc), loc.ObjectName(entry.Object), full, entry)
	require.ErrorIs(t, err, syscall.ENOSPC)
	require.ErrorContains(t, err, "write "+full)
	require.NotErrorIs(t, err, runarchive.ErrChecksumMismatch)
	require.NotErrorIs(t, err, runarchive.ErrIncompleteFiles)

	// The same object into a destination that can be written is fine, and a damaged object still is a mismatch.
	dest := filepath.Join(t.TempDir(), tree+".partial")
	require.NoError(t, runarchive.FetchVerified(ctx, fsStore(t, loc), loc.ObjectName(entry.Object), dest, entry))
	bad := entry
	bad.SHA256 = sha256Hex([]byte("other content"))
	err = runarchive.FetchVerified(ctx, fsStore(t, loc), loc.ObjectName(entry.Object), dest, bad)
	require.ErrorIs(t, err, runarchive.ErrChecksumMismatch)
}
