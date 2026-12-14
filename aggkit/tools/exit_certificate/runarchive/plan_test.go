package runarchive_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive/mocks"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// readOnlyStore is an empty archive that only expects reads: a call to Create fails the test (the mock has
// no expectation for it).
func readOnlyStore(t *testing.T, canCreate bool, canCreateErr error) *mocks.ObjectStore {
	t.Helper()
	store := mocks.NewObjectStore(t)
	store.EXPECT().NewReader(mock.Anything, testLoc.ObjectName(runarchive.ManifestFile)).
		Return(nil, runarchive.ErrObjectNotExist).Once()
	store.EXPECT().Attrs(mock.Anything, mock.Anything).Return(runarchive.ObjectAttrs{}, runarchive.ErrObjectNotExist)
	store.EXPECT().CanCreateObjects(mock.Anything).Return(canCreate, canCreateErr).Once()
	return store
}

func TestPlanUploadNeverCreates(t *testing.T) {
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)

	plan, err := runarchive.PlanUpload(context.Background(), readOnlyStore(t, true, nil), testLoc, dir, files, nil, 1,
		map[string]string{"mode": "full"}, archivetest.Parameters())
	require.NoError(t, err)
	require.False(t, plan.AlreadyComplete)
	require.Equal(t, files, plan.ToUpload)
	require.Empty(t, plan.Reused)
	require.Empty(t, plan.Conflicts)
	require.NoError(t, plan.CreatePermissionErr)
	require.Equal(t, runarchive.ManifestVersion, plan.Manifest.Version)
	require.Equal(t, "full", plan.Manifest.Info["mode"])
	require.Len(t, plan.Manifest.Files, len(files))
	for _, f := range plan.Manifest.Files {
		content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
		require.NoError(t, err)
		require.Equal(t, sha256Hex(content), f.SHA256)
		require.Equal(t, int64(len(content)), f.Size)
		require.Equal(t, f.Path+".zst", f.Object)
	}
}

// TestPlanUploadMatchesUpload: the plan lists the very files (path, size, sha256) the real upload archives,
// and once the run is archived the plan says there is nothing left to do.
func TestPlanUploadMatchesUpload(t *testing.T) {
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	objs := &objects{}

	plan, err := runarchive.PlanUpload(context.Background(), newStore(t, objs), testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
	require.NoError(t, err)
	require.Empty(t, objs.Creates)
	require.Empty(t, objs.Data)

	res, err := runarchive.Upload(context.Background(), newStore(t, objs), testLoc, dir, files, 1, nil, t.TempDir(), archivetest.Parameters())
	require.NoError(t, err)
	require.Len(t, res.Manifest.Files, len(plan.Manifest.Files))
	for i, f := range res.Manifest.Files {
		planned := plan.Manifest.Files[i]
		require.Equal(t, f.Path, planned.Path)
		require.Equal(t, f.Size, planned.Size)
		require.Equal(t, f.SHA256, planned.SHA256)
		require.Equal(t, f.Object, planned.Object)
	}
	creates := len(objs.Creates)

	plan, err = runarchive.PlanUpload(context.Background(), newStore(t, objs), testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
	require.NoError(t, err)
	require.True(t, plan.AlreadyComplete)
	require.Len(t, objs.Creates, creates)

	// Without the manifest (an upload that stopped half way) every object is reused.
	objs.Delete(testLoc.ObjectName(runarchive.ManifestFile))
	plan, err = runarchive.PlanUpload(context.Background(), newStore(t, objs), testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
	require.NoError(t, err)
	require.False(t, plan.AlreadyComplete)
	require.Equal(t, files, plan.Reused)
	require.Empty(t, plan.ToUpload)
	for _, f := range plan.Manifest.Files {
		require.Positive(t, f.ObjectSize, "the object attributes of an archived file are known")
	}
	require.Len(t, objs.Creates, creates)
}

func TestPlanUploadFailsWhereUploadWould(t *testing.T) {
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	ctx := context.Background()

	t.Run("another run at the location", func(t *testing.T) {
		objs := &objects{}
		_, err := runarchive.Upload(ctx, newStore(t, objs), testLoc, dir, files, 1, nil, t.TempDir(), archivetest.Parameters())
		require.NoError(t, err)
		creates := len(objs.Creates)

		other := runDir(t)
		writeFile(t, other, "exit-certificate-signed.json", `{"height":2}`)
		plan, err := runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, other, files, nil, 1, nil, archivetest.Parameters())
		require.ErrorIs(t, err, runarchive.ErrRunExists)
		require.NotNil(t, plan)
		require.Len(t, objs.Creates, creates)
	})

	t.Run("object conflict", func(t *testing.T) {
		objs := &objects{
			Data: map[string][]byte{
				testLoc.ObjectName(files[0] + ".zst"): []byte("x"), testLoc.ObjectName(files[2] + ".zst"): []byte("y"),
			},
			Metadata: map[string]map[string]string{
				testLoc.ObjectName(files[0] + ".zst"): {runarchive.MetadataSourceSHA256: "other"},
				testLoc.ObjectName(files[2] + ".zst"): {runarchive.MetadataSourceSHA256: "another"},
			},
		}
		plan, err := runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
		require.ErrorIs(t, err, runarchive.ErrObjectConflict)
		require.ErrorContains(t, err, files[0], "the error of the first conflict, as Upload")
		require.Equal(t, []string{files[0], files[2]}, plan.Conflicts, "every file is checked")
		require.Equal(t, []string{files[1]}, plan.ToUpload)
		require.Empty(t, objs.Creates)
	})

	t.Run("no permission to create objects", func(t *testing.T) {
		plan, err := runarchive.PlanUpload(ctx, readOnlyStore(t, false, nil), testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
		require.ErrorIs(t, err, runarchive.ErrNoCreatePermission)
		require.Equal(t, files, plan.ToUpload)
	})

	t.Run("a store that cannot tell the permission is a warning", func(t *testing.T) {
		errUnsupported := errors.New("testIamPermissions not supported")
		plan, err := runarchive.PlanUpload(ctx, readOnlyStore(t, false, errUnsupported), testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
		require.NoError(t, err)
		require.ErrorIs(t, plan.CreatePermissionErr, errUnsupported)
	})

	t.Run("invalid data version", func(t *testing.T) {
		_, err := runarchive.PlanUpload(ctx, mocks.NewObjectStore(t), testLoc, dir, files, nil, 0, nil, archivetest.Parameters())
		require.ErrorContains(t, err, "invalid data version")
	})
}

// TestPlanUploadSources: a file that is not in the run directory yet is hashed from its source path, under
// the relative path it will have.
func TestPlanUploadSources(t *testing.T) {
	dir := runDir(t)
	src := filepath.Join(t.TempDir(), "notes.md")
	require.NoError(t, os.WriteFile(src, []byte("# notes"), 0o600))
	files := []string{"exit-certificate-signed.json", "metafiles/notes.md"}

	plan, err := runarchive.PlanUpload(context.Background(), readOnlyStore(t, true, nil), testLoc, dir, files,
		map[string]string{"metafiles/notes.md": src}, 1, nil, archivetest.Parameters())
	require.NoError(t, err)
	entry, ok := plan.Manifest.File("metafiles/notes.md")
	require.True(t, ok)
	require.Equal(t, sha256Hex([]byte("# notes")), entry.SHA256)
	require.Equal(t, "metafiles/notes.md.zst", entry.Object)
	require.NoDirExists(t, filepath.Join(dir, "metafiles"))

	_, err = runarchive.PlanUpload(context.Background(), mocks.NewObjectStore(t), testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
	require.ErrorContains(t, err, "metafiles/notes.md", "without a source it is read from the run directory")
}

// TestPlanUploadConflictWinsOverLaterError: Upload stops at the first conflict, so that is the error of the
// plan even when a later object cannot be read.
func TestPlanUploadConflictWinsOverLaterError(t *testing.T) {
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	errAttrs := errors.New("attrs: connection reset")

	store := mocks.NewObjectStore(t)
	store.EXPECT().NewReader(mock.Anything, testLoc.ObjectName(runarchive.ManifestFile)).
		Return(nil, runarchive.ErrObjectNotExist)
	store.EXPECT().Attrs(mock.Anything, testLoc.ObjectName(files[0]+".zst")).
		Return(runarchive.ObjectAttrs{Metadata: map[string]string{runarchive.MetadataSourceSHA256: "other"}}, nil).Once()
	store.EXPECT().Attrs(mock.Anything, testLoc.ObjectName(files[1]+".zst")).Return(runarchive.ObjectAttrs{}, errAttrs)

	plan, err := runarchive.PlanUpload(context.Background(), store, testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
	require.ErrorIs(t, err, runarchive.ErrObjectConflict)
	require.NotErrorIs(t, err, errAttrs)
	require.Equal(t, []string{files[0]}, plan.Conflicts)

	// Without an earlier conflict the read error is the result, as in Upload.
	store = mocks.NewObjectStore(t)
	store.EXPECT().NewReader(mock.Anything, mock.Anything).Return(nil, runarchive.ErrObjectNotExist)
	store.EXPECT().Attrs(mock.Anything, mock.Anything).Return(runarchive.ObjectAttrs{}, errAttrs).Once()
	_, err = runarchive.PlanUpload(context.Background(), store, testLoc, dir, files, nil, 1, nil, archivetest.Parameters())
	require.ErrorIs(t, err, errAttrs)
}
