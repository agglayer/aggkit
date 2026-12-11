package claimer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agglayer/aggkit/log"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive/archivetest"
	"github.com/stretchr/testify/require"
)

// TestFetchRunSourceManifestVersions: the claimer serves runs archived with manifest version 1 (no
// parameters) and version 2 (with the run's parameters, which it never downloads), and refuses version 3.
func TestFetchRunSourceManifestVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logger := log.WithFields("test", t.Name())
	loc, err := runarchive.ParseURI(testRunSource)
	require.NoError(t, err)
	manifestName := loc.ObjectName(runarchive.ManifestFile)
	parametersName := loc.ObjectName(runarchive.ParametersFile)

	// A version 2 run with parameters, as exit_certificate --step upload archives it.
	archive := func(t *testing.T) *archivetest.Objects {
		t.Helper()
		dir := t.TempDir()
		files := []string{signedCertificateFile, localExitTreeDBFile, stepWaitResultFile}
		for _, name := range files {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600))
		}
		objs := &archivetest.Objects{}
		_, err := runarchive.Upload(ctx, archivetest.NewStore(t, objs), loc, dir, files, 1, nil, t.TempDir(),
			runarchive.WithParameters(&runarchive.Parameters{
				Data: []byte("l2NetworkId = 1\n"), SourceFormat: runarchive.ParametersSourceTOML,
				SourceSHA256: strings.Repeat("ab", 32),
			}))
		require.NoError(t, err)
		return objs
	}
	fetch := func(t *testing.T, objs *archivetest.Objects) (*Config, error) {
		t.Helper()
		cfg := &Config{RunSource: testRunSource, RunDataDir: t.TempDir(), L1InfoTreeDBPath: "l1.sqlite"}
		return cfg, fetchRunSource(ctx, cfg, logger, archivetest.Opener(t, objs))
	}

	t.Run("version 2 with parameters", func(t *testing.T) {
		t.Parallel()
		objs := archive(t)
		raw, _ := objs.Get(manifestName)
		require.Contains(t, string(raw), `"version": 2`)
		require.Contains(t, string(raw), `"parameters"`)
		cfg, err := fetch(t, objs)
		require.NoError(t, err)
		require.FileExists(t, cfg.SignedCertificatePath)
		require.NoFileExists(t, filepath.Join(filepath.Dir(cfg.SignedCertificatePath), runarchive.ParametersFile),
			"the claimer does not download the parameters")

		// It does not need the object at all.
		objs.Delete(parametersName)
		_, err = fetch(t, objs)
		require.NoError(t, err)
	})

	t.Run("version 1", func(t *testing.T) {
		t.Parallel()
		objs := archive(t)
		var m map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(objs.Delete(manifestName), &m))
		delete(m, "parameters")
		m["version"] = json.RawMessage("1")
		v1, err := json.Marshal(m)
		require.NoError(t, err)
		objs.Data[manifestName] = v1
		objs.Delete(parametersName)
		cfg, err := fetch(t, objs)
		require.NoError(t, err)
		require.FileExists(t, cfg.SignedCertificatePath)
	})

	t.Run("version 3", func(t *testing.T) {
		t.Parallel()
		objs := archive(t)
		raw := objs.Delete(manifestName)
		objs.Data[manifestName] = []byte(strings.Replace(string(raw), `"version": 2`, `"version": 3`, 1))
		_, err := fetch(t, objs)
		require.ErrorIs(t, err, runarchive.ErrUnsupportedVersion)
	})
}
