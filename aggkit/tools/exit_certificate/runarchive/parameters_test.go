package runarchive_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive/mocks"
	"github.com/stretchr/testify/require"
)

const testParametersTOML = "# redacted\nl2RpcUrl = 'https://l2-rpc.example.com/<redacted>'\n"

var testSourceSHA256 = strings.Repeat("ab", 32)

func testParameters() *runarchive.Parameters {
	return &runarchive.Parameters{
		Data: []byte(testParametersTOML), SourceFormat: runarchive.ParametersSourceJSON, SourceSHA256: testSourceSHA256,
	}
}

func uploadWith(
	t *testing.T, objs *objects, dir string, p *runarchive.Parameters,
) (*runarchive.UploadResult, error) {
	t.Helper()
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	return runarchive.Upload(context.Background(), newStore(t, objs), testLoc, dir, files, 1, nil, t.TempDir(),
		p)
}

// TestUploadParameters: the parameters are stored as they are (uncompressed) right before the manifest,
// which describes them in its own entry, and are read back verified on request only.
func TestUploadParameters(t *testing.T) {
	ctx := context.Background()
	dir := runDir(t)
	objs := &objects{}
	res, err := uploadWith(t, objs, dir, testParameters())
	require.NoError(t, err)
	require.Equal(t, runarchive.ParametersToUpload, res.Parameters)

	name := testLoc.ObjectName(runarchive.ParametersFile)
	n := len(objs.Creates)
	require.Equal(t, 5, n, "3 files, the parameters and the manifest")
	require.Equal(t, testLoc.ObjectName(runarchive.ManifestFile), objs.Creates[n-1], "the manifest is still last")
	require.Equal(t, name, objs.Creates[n-2], "the parameters go right before it")
	require.Equal(t, testParametersTOML, string(objs.Data[name]), "stored uncompressed")
	require.NotContains(t, objs.Data, name+".zst")
	require.Equal(t, map[string]string{
		runarchive.MetadataSourceFormat: "json", runarchive.MetadataSourceSHA256: testSourceSHA256,
	}, objs.Metadata[name])

	want := &runarchive.ParametersEntry{
		Path: runarchive.ParametersFile, Size: int64(len(testParametersTOML)),
		SHA256: sha256Hex([]byte(testParametersTOML)), CRC32C: archivetest.CRC32C([]byte(testParametersTOML)),
		SourceFormat: "json", SourceSHA256: testSourceSHA256,
	}
	require.Equal(t, want, res.Manifest.Parameters)

	// Round trip of the version 2 manifest.
	m, err := runarchive.ReadManifest(ctx, newStore(t, objs), testLoc)
	require.NoError(t, err)
	require.Equal(t, 2, m.Version)
	require.Equal(t, runarchive.ManifestVersion, m.Version)
	require.Equal(t, want, m.Parameters)
	require.Len(t, m.Files, 3)
	_, listed := m.File(runarchive.ParametersFile)
	require.False(t, listed, "the parameters are not one of the files")
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(objs.Data[testLoc.ObjectName(runarchive.ManifestFile)], &raw))
	var entry map[string]any
	require.NoError(t, json.Unmarshal(raw["parameters"], &entry))
	require.ElementsMatch(t, []string{"path", "size", "sha256", "crc32c", "sourceFormat", "sourceSha256"}, keys(entry))

	got, err := runarchive.ReadParameters(ctx, newStore(t, objs), testLoc, m)
	require.NoError(t, err)
	require.Equal(t, testParametersTOML, string(got))

	// Download serves the files of the run and never fetches the parameters.
	dest := t.TempDir()
	dl, err := runarchive.Download(ctx, newStore(t, objs), testLoc, dest, nil)
	require.NoError(t, err)
	require.Len(t, dl.Files, 3)
	require.NoFileExists(t, filepath.Join(dest, runarchive.ParametersFile))

	// An object that is not the one the manifest describes is refused: other content, longer, shorter.
	for _, tampered := range []string{
		strings.Replace(testParametersTOML, "l2-rpc", "l3-rpc", 1), testParametersTOML + "x", testParametersTOML[1:],
	} {
		objs.Data[name] = []byte(tampered)
		_, err = runarchive.ReadParameters(ctx, newStore(t, objs), testLoc, m)
		require.ErrorIs(t, err, runarchive.ErrChecksumMismatch)
	}
	delete(objs.Data, name)
	_, err = runarchive.ReadParameters(ctx, newStore(t, objs), testLoc, m)
	require.ErrorIs(t, err, runarchive.ErrObjectNotExist)
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestUploadRequiresParameters: a run is never archived without its parameters. Nothing is hashed, read
// or created without them, and a version 2 manifest without the entry is not a valid manifest.
func TestUploadRequiresParameters(t *testing.T) {
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	store := mocks.NewObjectStore(t) // no call expected
	_, err = runarchive.Upload(context.Background(), store, testLoc, dir, files, 1, nil, t.TempDir(), nil)
	require.ErrorIs(t, err, runarchive.ErrParametersRequired)
	plan, err := runarchive.PlanUpload(context.Background(), store, testLoc, dir, files, nil, 1, nil, nil)
	require.ErrorIs(t, err, runarchive.ErrParametersRequired)
	require.Nil(t, plan)

	// ReadParameters on a version 1 run: there are none.
	_, err = runarchive.ReadParameters(context.Background(), store, testLoc, &runarchive.Manifest{Version: 1})
	require.ErrorIs(t, err, runarchive.ErrNoParameters)
}

// TestParametersFileIsNotARunFile: the local copy of the parameters in a run directory is never collected
// as a file of the run, nor accepted as one in a manifest or in an upload.
func TestParametersFileIsNotARunFile(t *testing.T) {
	dir := runDir(t)
	writeFile(t, dir, runarchive.ParametersFile, testParametersTOML)
	writeFile(t, dir, "metafiles/"+runarchive.ParametersFile, "a meta file may have that name")
	require.True(t, runarchive.IsTransientFile(runarchive.ParametersFile))
	require.False(t, runarchive.IsTransientFile("metafiles/"+runarchive.ParametersFile))
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	require.NotContains(t, files, runarchive.ParametersFile)
	require.Contains(t, files, "metafiles/"+runarchive.ParametersFile)

	_, err = runarchive.Upload(context.Background(), mocks.NewObjectStore(t), testLoc, dir,
		[]string{runarchive.ParametersFile}, 1, nil, t.TempDir(), testParameters())
	require.ErrorContains(t, err, "invalid file path")

	// A download into a directory that has the local copy is not a cache dir mismatch.
	objs := &objects{}
	_, err = uploadWith(t, objs, dir, testParameters())
	require.NoError(t, err)
	dest := t.TempDir()
	writeFile(t, dest, runarchive.ParametersFile, testParametersTOML)
	_, err = runarchive.Download(context.Background(), newStore(t, objs), testLoc, dest, nil)
	require.NoError(t, err)
}

// TestUploadRejectsInvalidParameters: nothing is uploaded, nor planned, with parameters that cannot be
// described in the manifest.
func TestUploadRejectsInvalidParameters(t *testing.T) {
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	for name, edit := range map[string]func(p *runarchive.Parameters){
		"empty":             func(p *runarchive.Parameters) { p.Data = nil },
		"too large":         func(p *runarchive.Parameters) { p.Data = make([]byte, 1<<20+1) },
		"unknown format":    func(p *runarchive.Parameters) { p.SourceFormat = "yaml" },
		"no source sha256":  func(p *runarchive.Parameters) { p.SourceSHA256 = "" },
		"bad source sha256": func(p *runarchive.Parameters) { p.SourceSHA256 = "abc" },
	} {
		t.Run(name, func(t *testing.T) {
			p := testParameters()
			edit(p)
			store := mocks.NewObjectStore(t) // no call expected
			_, err := runarchive.Upload(context.Background(), store, testLoc, dir, files, 1, nil, t.TempDir(),
				p)
			require.ErrorContains(t, err, "parameters")
			_, err = runarchive.PlanUpload(context.Background(), store, testLoc, dir, files, nil, 1, nil,
				p)
			require.ErrorContains(t, err, "parameters")
		})
	}
}

// partialUpload archives a run with parameters and removes its manifest: an upload that stopped right
// before completing.
func partialUpload(t *testing.T, dir string) *objects {
	t.Helper()
	objs := &objects{}
	_, err := uploadWith(t, objs, dir, testParameters())
	require.NoError(t, err)
	objs.Delete(testLoc.ObjectName(runarchive.ManifestFile))
	objs.Creates = nil
	return objs
}

// TestUploadParametersResume: a retry after a partial upload never overwrites the parameters object. With
// the same parameters it is reused and the upload completes; with other ones (the parameters file or the tool
// changed in between) the upload is refused, and so is its dry run: the run is not archived with parameters
// that are not the ones of this upload.
func TestUploadParametersResume(t *testing.T) {
	ctx := context.Background()
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	name := testLoc.ObjectName(runarchive.ParametersFile)
	manifestName := testLoc.ObjectName(runarchive.ManifestFile)

	t.Run("same parameters", func(t *testing.T) {
		objs := partialUpload(t, dir)
		plan, err := runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, dir, files, nil, 1, nil,
			testParameters())
		require.NoError(t, err)
		require.Equal(t, runarchive.ParametersReused, plan.Parameters)
		require.Empty(t, objs.Creates)

		res, err := uploadWith(t, objs, dir, testParameters())
		require.NoError(t, err)
		require.Equal(t, runarchive.ParametersReused, res.Parameters)
		require.Equal(t, []string{manifestName}, objs.Creates)
		require.Equal(t, plan.Manifest.Parameters, res.Manifest.Parameters)
	})

	t.Run("same content from another source file", func(t *testing.T) {
		// The same bytes, built this time from a TOML file: it is the same content, so the object is reused,
		// and the manifest describes it with the source recorded when it was created.
		objs := partialUpload(t, dir)
		fromTOML := testParameters()
		fromTOML.SourceFormat, fromTOML.SourceSHA256 = runarchive.ParametersSourceTOML, strings.Repeat("cd", 32)
		res, err := uploadWith(t, objs, dir, fromTOML)
		require.NoError(t, err)
		require.Equal(t, runarchive.ParametersReused, res.Parameters)
		require.Equal(t, "json", res.Manifest.Parameters.SourceFormat)
		require.Equal(t, testSourceSHA256, res.Manifest.Parameters.SourceSHA256)
	})

	t.Run("other parameters", func(t *testing.T) {
		objs := partialUpload(t, dir)
		other := &runarchive.Parameters{
			Data: []byte("# other\n"), SourceFormat: runarchive.ParametersSourceTOML, SourceSHA256: strings.Repeat("cd", 32),
		}
		check := func(err error) {
			require.ErrorIs(t, err, runarchive.ErrParametersConflict)
			require.ErrorContains(t, err, sha256Hex([]byte(testParametersTOML)), "the sha256 of the archived object")
			require.ErrorContains(t, err, sha256Hex(other.Data), "the sha256 this upload would archive")
			require.ErrorContains(t, err, testSourceSHA256, "the source of the archived object, to find its file")
		}
		plan, err := runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, dir, files, nil, 1, nil, other)
		check(err)
		require.NotNil(t, plan)
		require.Nil(t, plan.Manifest.Parameters)

		res, err := uploadWith(t, objs, dir, other)
		check(err)
		require.Nil(t, res)
		require.Empty(t, objs.Creates, "no manifest: the prefix stays incomplete")
		require.Equal(t, testParametersTOML, string(objs.Data[name]), "never overwritten")

		// With the parameters of the first attempt it still completes.
		_, err = uploadWith(t, objs, dir, testParameters())
		require.NoError(t, err)
		require.Equal(t, []string{manifestName}, objs.Creates)
	})

	t.Run("an object that is not the parameters of a run", func(t *testing.T) {
		objs := partialUpload(t, dir)
		objs.Metadata[name] = nil
		_, err := runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, dir, files, nil, 1, nil,
			testParameters())
		require.ErrorIs(t, err, runarchive.ErrObjectConflict)
		_, err = uploadWith(t, objs, dir, testParameters())
		require.ErrorIs(t, err, runarchive.ErrObjectConflict)
		require.Empty(t, objs.Creates, "no manifest: the prefix stays incomplete")
	})
}

// asVersion1 rewrites the archived manifest as the previous version of the format wrote it: version 1, no
// parameters (and no parameters object).
func asVersion1(t *testing.T, objs *objects) []byte {
	t.Helper()
	name := testLoc.ObjectName(runarchive.ManifestFile)
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(objs.Data[name], &m))
	delete(m, "parameters")
	m["version"] = json.RawMessage("1")
	v1, err := json.Marshal(m)
	require.NoError(t, err)
	objs.Data[name] = v1
	objs.Delete(testLoc.ObjectName(runarchive.ParametersFile))
	objs.Creates = nil
	return v1
}

// TestUploadOverExistingRun: a complete run is never touched. Uploading it again succeeds, as a no-op, only
// when it is this very run: the same files and the same parameters. A run archived without parameters
// (version 1) or with other ones is refused, and so is its dry run; other files are another run, as before.
func TestUploadOverExistingRun(t *testing.T) {
	ctx := context.Background()
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)
	other := &runarchive.Parameters{
		Data: []byte("# other\n"), SourceFormat: runarchive.ParametersSourceTOML, SourceSHA256: strings.Repeat("cd", 32),
	}
	manifestName := testLoc.ObjectName(runarchive.ManifestFile)

	t.Run("version 1 run: no parameters", func(t *testing.T) {
		objs := &objects{}
		_, err := uploadWith(t, objs, dir, testParameters())
		require.NoError(t, err)
		v1 := asVersion1(t, objs)

		plan, err := runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, dir, files, nil, 1, nil,
			testParameters())
		require.ErrorIs(t, err, runarchive.ErrRunWithoutParameters)
		require.ErrorContains(t, err, "version 1 manifest")
		require.NotNil(t, plan)
		require.False(t, plan.AlreadyComplete)

		res, err := uploadWith(t, objs, dir, testParameters())
		require.ErrorIs(t, err, runarchive.ErrRunWithoutParameters)
		require.Nil(t, res)
		require.Empty(t, objs.Creates)
		require.NotContains(t, objs.Data, testLoc.ObjectName(runarchive.ParametersFile))
		require.Equal(t, string(v1), string(objs.Data[manifestName]))

		// Other files at a version 1 run: another run, before anything is said about parameters.
		otherDir := runDir(t)
		writeFile(t, otherDir, "exit-certificate-signed.json", `{"height":2}`)
		_, err = uploadWith(t, objs, otherDir, testParameters())
		require.ErrorIs(t, err, runarchive.ErrRunExists)
		require.NotErrorIs(t, err, runarchive.ErrRunWithoutParameters)
	})

	t.Run("version 2 run", func(t *testing.T) {
		objs := &objects{}
		first, err := uploadWith(t, objs, dir, testParameters())
		require.NoError(t, err)
		objs.Creates = nil

		// The same files and the same parameters: the idempotent re-run.
		plan, err := runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, dir, files, nil, 1, nil,
			testParameters())
		require.NoError(t, err)
		require.True(t, plan.AlreadyComplete)
		require.Equal(t, runarchive.ParametersNone, plan.Parameters)
		res, err := uploadWith(t, objs, dir, testParameters())
		require.NoError(t, err)
		require.True(t, res.AlreadyComplete)
		require.Equal(t, first.Manifest.Parameters, res.Manifest.Parameters)
		require.Empty(t, objs.Creates)

		// The same files with other parameters: refused, both sha256 named.
		check := func(err error) {
			require.ErrorIs(t, err, runarchive.ErrParametersConflict)
			require.ErrorContains(t, err, sha256Hex([]byte(testParametersTOML)))
			require.ErrorContains(t, err, sha256Hex(other.Data))
		}
		plan, err = runarchive.PlanUpload(ctx, newStore(t, objs), testLoc, dir, files, nil, 1, nil, other)
		check(err)
		require.False(t, plan.AlreadyComplete)
		res, err = uploadWith(t, objs, dir, other)
		check(err)
		require.Nil(t, res)
		require.Empty(t, objs.Creates)
		require.Equal(t, testParametersTOML, string(objs.Data[testLoc.ObjectName(runarchive.ParametersFile)]))

		// Other files: another run, whatever the parameters.
		otherDir := runDir(t)
		writeFile(t, otherDir, "exit-certificate-signed.json", `{"height":2}`)
		_, err = uploadWith(t, objs, otherDir, other)
		require.ErrorIs(t, err, runarchive.ErrRunExists)
	})
}

// TestManifestVersions: readers accept manifest versions 1 and 2 (a version 1 manifest has no parameters)
// and refuse anything newer as ErrUnsupportedVersion; a parameters entry is validated.
func TestManifestVersions(t *testing.T) {
	ctx := context.Background()
	require.Equal(t, 2, runarchive.ManifestVersion)
	require.Equal(t, 1, runarchive.MinManifestVersion)

	objs := &objects{}
	_, err := uploadWith(t, objs, runDir(t), testParameters())
	require.NoError(t, err)
	name := testLoc.ObjectName(runarchive.ManifestFile)
	v2 := string(objs.Data[name])
	require.Contains(t, v2, `"version": 2`)
	read := func(t *testing.T, manifest string) (*runarchive.Manifest, error) {
		t.Helper()
		o := &objects{Data: map[string][]byte{}}
		for k, v := range objs.Data {
			o.Data[k] = v
		}
		o.Data[name] = []byte(manifest)
		m, err := runarchive.ReadManifest(ctx, newStore(t, o), testLoc)
		// Download reads the same manifest: both agree.
		_, dlErr := runarchive.Download(ctx, newStore(t, o), testLoc, filepath.Join(t.TempDir(), "run"), nil)
		require.Equal(t, err == nil, dlErr == nil, "ReadManifest: %v, Download: %v", err, dlErr)
		return m, err
	}

	m, err := read(t, v2)
	require.NoError(t, err)
	require.Equal(t, 2, m.Version)
	require.NotNil(t, m.Parameters)

	// Version 1: what was written before the parameters existed.
	v1 := string(asVersion1(t, &objects{Data: map[string][]byte{name: []byte(v2)}}))
	m, err = read(t, v1)
	require.NoError(t, err)
	require.Equal(t, 1, m.Version)
	require.Nil(t, m.Parameters)
	require.Len(t, m.Files, 3)

	// Version 3 is what a version 2 manifest is to an older reader: unsupported, not corrupted.
	_, err = read(t, strings.Replace(v2, `"version": 2`, `"version": 3`, 1))
	require.ErrorIs(t, err, runarchive.ErrUnsupportedVersion)
	require.ErrorContains(t, err, "manifest version 3, this tool supports 1 to 2")
	_, err = read(t, strings.Replace(v2, `"version": 2`, `"version": 0`, 1))
	require.ErrorIs(t, err, runarchive.ErrUnsupportedVersion)

	entry := func(m string, old, replacement string) string {
		require.Contains(t, m, old)
		return strings.Replace(m, old, replacement, 1)
	}
	withoutEntry := func(m string) string {
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(m), &fields))
		delete(fields, "parameters")
		out, err := json.Marshal(fields)
		require.NoError(t, err)
		return string(out)
	}
	for name, tc := range map[string]struct{ manifest, want string }{
		"version 2 without parameters": {withoutEntry(v2), "must have the parameters"},
		"parameters in a version 1 manifest": {
			entry(v2, `"version": 2`, `"version": 1`), "cannot have parameters",
		},
		"another path": {
			entry(v2, `"path": "exit-certificate-parameters.toml"`, `"path": "../parameters.toml"`), "parameters path",
		},
		"unknown source format": {entry(v2, `"sourceFormat": "json"`, `"sourceFormat": "yaml"`), "source format"},
		"no source sha256":      {entry(v2, `"sourceSha256": "`+testSourceSHA256+`"`, `"sourceSha256": ""`), "source sha256"},
		"negative size": {
			entry(v2, `"size": `+jsonInt(len(testParametersTOML))+`,`+"\n"+`    "sha256"`, `"size": -1,`+"\n"+`    "sha256"`),
			"invalid size or sha256 for the parameters",
		},
		"unknown field in the entry": {entry(v2, `"sourceFormat": "json"`, `"sourceFormat": "json", "object": "x"`), "unknown field"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := read(t, tc.manifest)
			require.ErrorContains(t, err, tc.want)
			require.NotErrorIs(t, err, runarchive.ErrUnsupportedVersion)
		})
	}
}

func jsonInt(n int) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}

// TestPlanUploadParameters: the plan covers the parameters object and never creates anything.
func TestPlanUploadParameters(t *testing.T) {
	dir := runDir(t)
	files, err := runarchive.CollectFiles(dir, nil)
	require.NoError(t, err)

	// readOnlyStore has no expectation for Create.
	plan, err := runarchive.PlanUpload(context.Background(), readOnlyStore(t, true, nil), testLoc, dir, files, nil, 1,
		nil, testParameters())
	require.NoError(t, err)
	require.Equal(t, runarchive.ParametersToUpload, plan.Parameters)
	require.Equal(t, runarchive.ManifestVersion, plan.Manifest.Version)
	require.Equal(t, &runarchive.ParametersEntry{
		Path: runarchive.ParametersFile, Size: int64(len(testParametersTOML)),
		SHA256: sha256Hex([]byte(testParametersTOML)), CRC32C: archivetest.CRC32C([]byte(testParametersTOML)),
		SourceFormat: "json", SourceSHA256: testSourceSHA256,
	}, plan.Manifest.Parameters)

	// The plan is the manifest the real upload writes.
	objs := &objects{}
	res, err := uploadWith(t, objs, dir, testParameters())
	require.NoError(t, err)
	require.Equal(t, plan.Manifest.Parameters, res.Manifest.Parameters)
}
