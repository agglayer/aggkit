package claimer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const sampleJSONConfig = `{
  "address": "127.0.0.1",
  "port": 9090,
  "signedCertificatePath": "exit-certificate-signed.json",
  "localExitTreeDBPath": "step-g-l2bridgesyncerlite.sqlite",
  "l1InfoTreeDBPath": "L1InfoTreeSync.sqlite",
  "stepWaitResultPath": "step-wait-result.json",
  "networkId": 2,
  "l1Sync": {
    "enabled": true,
    "rpcUrl": "http://localhost:8545",
    "globalExitRootAddr": "0x580bda1e7A0CFAe92Fa7F6c20A3794F169CE3CFb",
    "rollupManagerAddr": "0x5132A183E9F3CB7C848b0AAC5Ae0c4f0491B7aB2"
  }
}`

func writeConfig(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestLoadConfigJSON(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, "config.json", sampleJSONConfig)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	require.Equal(t, "127.0.0.1", cfg.Address)
	require.Equal(t, 9090, cfg.Port)
	require.Equal(t, uint32(2), cfg.NetworkID)
	require.True(t, cfg.L1Sync.Enabled)
	require.Equal(t, "http://localhost:8545", cfg.L1Sync.RPCURL)

	// Relative paths are resolved against the config's directory.
	baseDir := filepath.Dir(path)
	require.Equal(t, filepath.Join(baseDir, "exit-certificate-signed.json"), cfg.SignedCertificatePath)
	require.Equal(t, filepath.Join(baseDir, "step-wait-result.json"), cfg.StepWaitResultPath)

	// Defaults applied for the unspecified timeouts.
	require.Equal(t, defaultReadTimeoutSeconds, cfg.ReadTimeoutSeconds)
	require.Equal(t, defaultWriteTimeoutSeconds, cfg.WriteTimeoutSeconds)
}

func TestLoadConfigTOML(t *testing.T) {
	t.Parallel()

	const tomlConfig = `
port = 8081
signedCertificatePath = "/abs/exit-certificate-signed.json"
localExitTreeDBPath = "/abs/local.sqlite"
l1InfoTreeDBPath = "/abs/l1.sqlite"
stepWaitResultPath = "/abs/step-wait-result.json"

[l1Sync]
enabled = false
`
	path := writeConfig(t, "config.toml", tomlConfig)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	require.Equal(t, 8081, cfg.Port)
	require.Equal(t, defaultAddress, cfg.Address) // default applied
	require.False(t, cfg.L1Sync.Enabled)
	// Absolute paths are left untouched.
	require.Equal(t, "/abs/exit-certificate-signed.json", cfg.SignedCertificatePath)
}

func TestLoadConfigDefaults(t *testing.T) {
	t.Parallel()

	const minimal = `{
  "signedCertificatePath": "/c.json",
  "localExitTreeDBPath": "/l.sqlite",
  "l1InfoTreeDBPath": "/i.sqlite",
  "stepWaitResultPath": "/w.json"
}`
	path := writeConfig(t, "config.json", minimal)
	cfg, err := LoadConfig(path)
	require.NoError(t, err)

	require.Equal(t, defaultAddress, cfg.Address)
	require.Equal(t, defaultPort, cfg.Port)
	require.Equal(t, defaultReadTimeoutSeconds, cfg.ReadTimeoutSeconds)
	require.Equal(t, defaultWriteTimeoutSeconds, cfg.WriteTimeoutSeconds)
}

func TestLoadConfigErrors(t *testing.T) {
	t.Parallel()

	_, err := LoadConfig(filepath.Join(t.TempDir(), "missing.json"))
	require.Error(t, err)

	_, err = LoadConfig(writeConfig(t, "bad.json", `{not json`))
	require.ErrorContains(t, err, "parsing config")

	_, err = LoadConfig(writeConfig(t, "bad.toml", "= invalid toml"))
	require.ErrorContains(t, err, "parsing TOML config")

	// Parses fine but fails validation (required path missing).
	const incomplete = `{"localExitTreeDBPath": "/l.sqlite"}`
	_, err = LoadConfig(writeConfig(t, "incomplete.json", incomplete))
	require.ErrorContains(t, err, "signedCertificatePath is required")
}

func TestConfigValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{
			name:    "missing signed certificate",
			mutate:  func(c *Config) { c.SignedCertificatePath = "" },
			wantErr: "signedCertificatePath is required",
		},
		{
			name:    "missing local exit tree",
			mutate:  func(c *Config) { c.LocalExitTreeDBPath = "" },
			wantErr: "localExitTreeDBPath is required",
		},
		{
			name:    "missing l1 info tree",
			mutate:  func(c *Config) { c.L1InfoTreeDBPath = "" },
			wantErr: "l1InfoTreeDBPath is required",
		},
		{
			name:    "missing wait result",
			mutate:  func(c *Config) { c.StepWaitResultPath = "" },
			wantErr: "stepWaitResultPath is required",
		},
		{
			name: "l1 sync enabled without rpc url",
			mutate: func(c *Config) {
				c.L1Sync.Enabled = true
				c.L1Sync.RPCURL = ""
			},
			wantErr: "l1Sync.rpcUrl is required",
		},
		{
			name: "l1 sync enabled without global exit root",
			mutate: func(c *Config) {
				c.L1Sync = validL1Sync()
				c.L1Sync.GlobalExitRootAddr = ""
			},
			wantErr: "l1Sync.globalExitRootAddr is required",
		},
		{
			name: "l1 sync enabled with a malformed rollup manager",
			mutate: func(c *Config) {
				c.L1Sync = validL1Sync()
				c.L1Sync.RollupManagerAddr = "0x5132"
			},
			wantErr: "l1Sync.rollupManagerAddr is required",
		},
		{
			name: "l1 sync enabled with the zero rollup manager",
			mutate: func(c *Config) {
				c.L1Sync = validL1Sync()
				c.L1Sync.RollupManagerAddr = "0x0000000000000000000000000000000000000000"
			},
			wantErr: "l1Sync.rollupManagerAddr must not be the zero address",
		},
	}

	valid := func() *Config {
		return &Config{
			SignedCertificatePath: "/c.json",
			LocalExitTreeDBPath:   "/l.sqlite",
			L1InfoTreeDBPath:      "/i.sqlite",
			StepWaitResultPath:    "/w.json",
		}
	}

	require.NoError(t, valid().validate())
	withL1Sync := valid()
	withL1Sync.L1Sync = validL1Sync()
	require.NoError(t, withL1Sync.validate())

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := valid()
			tc.mutate(cfg)
			require.ErrorContains(t, cfg.validate(), tc.wantErr)
		})
	}
}

func TestListenAddress(t *testing.T) {
	t.Parallel()

	cfg := &Config{Address: "127.0.0.1", Port: 7080}
	require.Equal(t, "127.0.0.1:7080", cfg.ListenAddress())
}

const nativeConfigTOMLPaths = `
signedCertificatePath = "/abs/exit-certificate-signed.json"
localExitTreeDBPath = "/abs/tree.sqlite"
l1InfoTreeDBPath = "/abs/l1.sqlite"
stepWaitResultPath = "/abs/step-wait-result.json"
`

func TestLoadConfigMessageRoutes(t *testing.T) {
	t.Parallel()

	// TOML ([[messageRoutes]] must come after the top-level keys).
	cfg, err := LoadConfig(writeConfig(t, "config.toml", nativeConfigTOMLPaths+circleRoutesTOML))
	require.NoError(t, err)
	require.Equal(t, []MessageRoute{circleRoute()}, cfg.MessageRoutes)

	// JSON.
	jsonConfig := `{
  "signedCertificatePath": "/c.json", "localExitTreeDBPath": "/l.sqlite",
  "l1InfoTreeDBPath": "/i.sqlite", "stepWaitResultPath": "/w.json",
  "messageRoutes": ` + circleRoutesJSON[len(`{"messageRoutes": `):len(circleRoutesJSON)-1] + `}`
	cfg, err = LoadConfig(writeConfig(t, "config.json", jsonConfig))
	require.NoError(t, err)
	require.Equal(t, []MessageRoute{circleRoute()}, cfg.MessageRoutes)

	// No routes is valid: Message exits are then only found by destination address.
	cfg, err = LoadConfig(writeConfig(t, "config.toml", nativeConfigTOMLPaths))
	require.NoError(t, err)
	require.Empty(t, cfg.MessageRoutes)
}

func TestLoadConfigInvalidMessageRoute(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct{ old, new, want string }{
		"address":  {`"0x70E70e58ed7B1Cec0D8ef7464072ED8A52d755eB"`, `"L1Escrow"`, "messageRoutes[0]: destinationAddress"},
		"decoder":  {`"beneficiary-amount"`, `"address,uint256"`, "messageRoutes[0]: unknown decoder"},
		"decimals": {"decimals = 6", "decimals = 100", "messageRoutes[0]: displayToken.decimals 100 out of range"},
	} {
		routes := strings.Replace(circleRoutesTOML, c.old, c.new, 1)
		require.NotEqual(t, circleRoutesTOML, routes, name)
		_, err := LoadConfig(writeConfig(t, "config.toml", nativeConfigTOMLPaths+routes))
		require.ErrorContains(t, err, c.want, name)
	}
}

func validL1Sync() L1SyncConfig {
	return L1SyncConfig{
		Enabled:            true,
		RPCURL:             "http://localhost:8545",
		GlobalExitRootAddr: "0x580bda1e7A0CFAe92Fa7F6c20A3794F169CE3CFb",
		RollupManagerAddr:  "0x5132A183E9F3CB7C848b0AAC5Ae0c4f0491B7aB2",
	}
}

func TestLoadConfigAgglayerClient(t *testing.T) {
	t.Parallel()

	const base = `
runSource = "gs://bucket/runs"
l1InfoTreeDBPath = "l1.sqlite"
`
	t.Run("archive base without height: the height is left to the agglayer", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "config.toml", base+`networkId = 1

[agglayerClient.GRPC]
URL = "passthrough:///agglayer.example:443"
UseTLS = true
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		require.True(t, cfg.heightFromAgglayer())
		require.Nil(t, cfg.RunSourceHeight)
		require.Equal(t, "passthrough:///agglayer.example:443", cfg.AgglayerClient.GRPC.URL)
		require.True(t, cfg.AgglayerClient.GRPC.UseTLS)
		// Unset gRPC fields take the defaults.
		require.NotZero(t, cfg.AgglayerClient.GRPC.RequestTimeout.Duration)
		require.NotNil(t, cfg.AgglayerClient.GRPC.Retry)
	})

	t.Run("follow mode on the archive base", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "config.toml", base+`networkId = 1
followIntervalSeconds = 60

[agglayerClient.GRPC]
URL = "agglayer.example:443"
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		require.True(t, cfg.heightFromAgglayer())
	})

	t.Run("networkId is required to ask the agglayer", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "config.toml", base+`
[agglayerClient.GRPC]
URL = "agglayer.example:443"
`)
		_, err := LoadConfig(path)
		require.ErrorContains(t, err, "networkId is required to ask the agglayer")
	})

	t.Run("agglayerClient without URL", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "config.toml", base+`networkId = 1

[agglayerClient.GRPC]
UseTLS = true
`)
		_, err := LoadConfig(path)
		require.ErrorContains(t, err, "agglayerClient.GRPC.URL is required")
	})

	t.Run("explicit runSourceHeight wins over the agglayer", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "config.toml", base+`networkId = 1
runSourceHeight = 7

[agglayerClient.GRPC]
URL = "agglayer.example:443"
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		require.False(t, cfg.heightFromAgglayer())
		require.Equal(t, uint64(7), *cfg.RunSourceHeight)
	})

	t.Run("runSource naming a run needs no agglayer", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "config.toml", `
runSource = "gs://bucket/runs/1/0000000005"
l1InfoTreeDBPath = "l1.sqlite"

[agglayerClient.GRPC]
URL = "agglayer.example:443"
`)
		cfg, err := LoadConfig(path)
		require.NoError(t, err)
		require.False(t, cfg.heightFromAgglayer())
	})

	t.Run("archive base in follow mode without agglayerClient nor height", func(t *testing.T) {
		t.Parallel()
		path := writeConfig(t, "config.toml", base+`networkId = 1
followIntervalSeconds = 60
`)
		_, err := LoadConfig(path)
		require.ErrorContains(t, err, "followIntervalSeconds needs a runSource of the archive layout")
	})
}
