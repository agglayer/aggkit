package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/log"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

func TestLoadFilesDefaults(t *testing.T) {
	cfg, err := LoadFiles(nil)
	require.NoError(t, err)
	require.Equal(t, log.EnvironmentDevelopment, cfg.Log.Environment)
	require.Equal(t, "info", cfg.Log.Level)
	require.Equal(t, []string{"stderr"}, cfg.Log.Outputs)

	require.Equal(t, "http://localhost:8545", cfg.L1RPC.URL)
	require.Equal(t, ethermanconfig.RPCModeBasic, cfg.L1RPC.Mode)
	require.True(t, cfg.L1RPC.HashFromJSON)
	require.True(t, cfg.L1RPC.BatchBlockHeaderRetrieval)

	// L2RPC has no URL: each network's one is resolved by the finder
	require.Empty(t, cfg.L2RPC.URL)
	require.Equal(t, ethermanconfig.RPCModeBasic, cfg.L2RPC.Mode)
	require.True(t, cfg.L2RPC.HashFromJSON)
	require.True(t, cfg.L2RPC.BatchBlockHeaderRetrieval)
	require.Equal(t, 5, cfg.L2RPC.MaxRetries)
	require.Equal(t, 2*time.Second, cfg.L2RPC.InitialBackoff.Duration)
	require.Equal(t, 10*time.Second, cfg.L2RPC.MaxBackoff.Duration)

	require.Equal(t, common.Address{}, cfg.BridgeServiceFinder.RollupManagerAddr)
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.BridgeServiceFinder.BlockFinality)
	require.Equal(t, 30*time.Second, cfg.BridgeServiceFinder.PollInterval.Duration)
	require.Equal(t, uint64(10000), cfg.BridgeServiceFinder.BlockChunkSize)
	require.Equal(t, "/", cfg.BridgeServiceFinder.HealthCheckPath)
	require.Equal(t, 5*time.Second, cfg.BridgeServiceFinder.HealthCheckTimeout.Duration)
	require.False(t, cfg.BridgeServiceFinder.RequireAllHealthyOnStart)
	require.True(t, cfg.BridgeServiceFinder.AutoRegisterNewNetworks)
	require.Empty(t, cfg.BridgeServiceFinder.IgnoreNetworkIDs)
	require.Empty(t, cfg.BridgeServiceFinder.AllowNetworkIDs)

	// the proxy bounds its upstream requests by default, below the REST write timeout
	require.Equal(t, 30*time.Second, cfg.Proxy.UpstreamResponseHeaderTimeout.Duration)
	require.Equal(t, 2*time.Minute, cfg.Proxy.UpstreamRequestTimeout.Duration)
	require.Equal(t, 256, cfg.Proxy.UpstreamMaxConnsPerHost)
	require.NoError(t, cfg.Proxy.Validate())
	require.Empty(t, cfg.Proxy.Warnings(cfg.REST.WriteTimeout.Duration))

	require.Equal(t, 10*time.Minute, cfg.Tracker.RetentionPeriod.Duration)
	require.Equal(t, aggkittypes.LatestBlock, cfg.Tracker.L1BlockFinality)
	require.Equal(t, aggkittypes.LatestBlock, cfg.Tracker.L2BlockFinality)
	// what the proxy considers finalized is separate from the receipt-acceptance finality above
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.Tracker.L1FinalizedBlock)
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.Tracker.L2FinalizedBlock)
	require.Empty(t, cfg.Tracker.FinalizedBlockByNetwork)
	require.Equal(t, 100000, cfg.Tracker.MaxTrackedBridges)
	require.Equal(t, uint64(10000000), cfg.Tracker.L2InjectionLookbackBlocks)
	// URL is left unset by default: it must be supplied per-environment (see proxy/scripts)
	require.Empty(t, cfg.Tracker.AgglayerClient.GRPC.URL)
	require.True(t, cfg.Tracker.AgglayerClient.Cached)
	// flush_cache is a debugging aid, off unless the deployment opts into developer mode
	require.False(t, cfg.Tracker.DeveloperMode)
	require.Equal(t, 10*time.Second, cfg.Tracker.ClaimStateTTL.Duration)
}

func TestLoadFilesOverridesDefaults(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "proxy.toml")
	cfgContent := `
[Log]
Environment = "production"
Level = "warn"

[L1RPC]
URL = "http://l1.example.com:8545"

[BridgeServiceFinder]
RollupManagerAddr = "0x1234567890123456789012345678901234567890"
PollInterval = "10s"

[Tracker]
RetentionPeriod = "1h"
DeveloperMode = true
`
	require.NoError(t, os.WriteFile(cfgFile, []byte(cfgContent), 0600))

	cfg, err := LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.Equal(t, log.EnvironmentProduction, cfg.Log.Environment)
	require.Equal(t, "warn", cfg.Log.Level)
	require.Equal(t, "http://l1.example.com:8545", cfg.L1RPC.URL)
	require.Equal(t,
		common.HexToAddress("0x1234567890123456789012345678901234567890"),
		cfg.BridgeServiceFinder.RollupManagerAddr)
	require.Equal(t, 10*time.Second, cfg.BridgeServiceFinder.PollInterval.Duration)
	require.Equal(t, time.Hour, cfg.Tracker.RetentionPeriod.Duration)
	require.True(t, cfg.Tracker.DeveloperMode)
	// not overridden fields keep the default value
	require.Equal(t, []string{"stderr"}, cfg.Log.Outputs)
	require.Equal(t, ethermanconfig.RPCModeBasic, cfg.L1RPC.Mode)
	require.Equal(t, "/", cfg.BridgeServiceFinder.HealthCheckPath)
	require.True(t, cfg.BridgeServiceFinder.AutoRegisterNewNetworks)

	// CDK_PROXY_* environment overrides are applied on top of file + defaults (viper.AutomaticEnv).
	t.Setenv("CDK_PROXY_BRIDGESERVICEFINDER_AUTOREGISTERNEWNETWORKS", "false")

	cfgWithEnvOverride, err := LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.False(t, cfgWithEnvOverride.BridgeServiceFinder.AutoRegisterNewNetworks,
		"CDK_PROXY_BRIDGESERVICEFINDER_AUTOREGISTERNEWNETWORKS=false must override the true TOML default")
}

func TestLoadFilesProxyOverrides(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "proxy.toml")
	cfgContent := `
[Proxy]
UpstreamResponseHeaderTimeout = "5s"
UpstreamRequestTimeout = "0s"
`
	require.NoError(t, os.WriteFile(cfgFile, []byte(cfgContent), 0600))

	cfg, err := LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.Equal(t, 5*time.Second, cfg.Proxy.UpstreamResponseHeaderTimeout.Duration)
	require.Zero(t, cfg.Proxy.UpstreamRequestTimeout.Duration, "0 disables the total deadline")
	require.NoError(t, cfg.Proxy.Validate())
	// not overridden fields keep the default value
	require.Equal(t, 256, cfg.Proxy.UpstreamMaxConnsPerHost)

	// CDK_PROXY_* environment overrides are applied on top of file + defaults
	t.Setenv("CDK_PROXY_PROXY_UPSTREAMMAXCONNSPERHOST", "8")
	t.Setenv("CDK_PROXY_PROXY_UPSTREAMREQUESTTIMEOUT", "45s")

	cfgWithEnvOverride, err := LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.Equal(t, 8, cfgWithEnvOverride.Proxy.UpstreamMaxConnsPerHost)
	require.Equal(t, 45*time.Second, cfgWithEnvOverride.Proxy.UpstreamRequestTimeout.Duration)
	require.Equal(t, 5*time.Second, cfgWithEnvOverride.Proxy.UpstreamResponseHeaderTimeout.Duration)
}

func TestValidateComponents(t *testing.T) {
	require.NoError(t, ValidateComponents(nil))
	require.NoError(t, ValidateComponents([]string{PROXY}))
	require.NoError(t, ValidateComponents([]string{PROXY, TRACKER}))

	err := ValidateComponents([]string{PROXY, "bogus"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "bogus")
	require.Contains(t, err.Error(), PROXY)
	require.Contains(t, err.Error(), TRACKER)
}

func TestLoadFilesMissingFile(t *testing.T) {
	_, err := LoadFiles([]string{"non-existing-file.toml"})
	require.Error(t, err)
}

func TestLoadFilesFinalizedBlockOverrides(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "proxy.toml")
	cfgContent := `
[Tracker]
L2FinalizedBlock = "SafeBlock"

[Tracker.FinalizedBlockByNetwork]
3 = "LatestBlock/-5"
7 = "FinalizedBlock"
`
	require.NoError(t, os.WriteFile(cfgFile, []byte(cfgContent), 0600))

	cfg, err := LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.Tracker.L1FinalizedBlock, "not overridden: the default")
	require.Equal(t, aggkittypes.SafeBlock, cfg.Tracker.L2FinalizedBlock)
	require.Equal(t, map[uint32]aggkittypes.BlockNumberFinality{
		3: {Block: aggkittypes.Latest, Offset: -5},
		7: aggkittypes.FinalizedBlock,
	}, cfg.Tracker.FinalizedBlockByNetwork)

	require.Equal(t, aggkittypes.FinalizedBlock, cfg.Tracker.FinalizedBlockFor(0))
	require.Equal(t, aggkittypes.SafeBlock, cfg.Tracker.FinalizedBlockFor(1))
	require.Equal(t, aggkittypes.BlockNumberFinality{Block: aggkittypes.Latest, Offset: -5}, cfg.Tracker.FinalizedBlockFor(3))
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.Tracker.FinalizedBlockFor(7))
	require.Len(t, cfg.Tracker.FinalizedBlockWarnings(), 2)

	// CDK_PROXY_* environment overrides work like for any other [Tracker] setting
	t.Setenv("CDK_PROXY_TRACKER_L1FINALIZEDBLOCK", "SafeBlock")
	cfgWithEnvOverride, err := LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.Equal(t, aggkittypes.SafeBlock, cfgWithEnvOverride.Tracker.L1FinalizedBlock)
}

func TestLoadFilesInvalidFinalizedBlock(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "proxy.toml")
	require.NoError(t, os.WriteFile(cfgFile, []byte("[Tracker]\nL1FinalizedBlock = \"NotABlock\"\n"), 0600))

	_, err := LoadFiles([]string{cfgFile})
	require.ErrorContains(t, err, "NotABlock")
}

func TestLoadFilesBridgeHeaders(t *testing.T) {
	const fileKey, envKey = "key-from-the-file", "key-from-the-env"

	// defaults: no headers, no per-network health path, i.e. the behaviour before these settings
	defaults, err := LoadFiles(nil)
	require.NoError(t, err)
	require.Empty(t, defaults.BridgeServiceFinder.BridgeHeaders)
	require.Empty(t, defaults.BridgeServiceFinder.HealthCheckPaths)
	require.NoError(t, defaults.BridgeServiceFinder.Validate())

	cfgFile := filepath.Join(t.TempDir(), "proxy.toml")
	cfgContent := `
[BridgeServiceFinder.BridgeURLs]
1 = "https://bridge.example.com/prefix"
2 = "https://other.example.com"

[BridgeServiceFinder.HealthCheckPaths]
1 = "/bridge/v1/sync-status"
`
	require.NoError(t, os.WriteFile(cfgFile, []byte(cfgContent), 0600))

	// the secret lives in a file of its own, merged on top of the main one
	secretFile := filepath.Join(t.TempDir(), "proxy-secrets.toml")
	secretContent := `
[BridgeServiceFinder.BridgeHeaders.1]
X-API-Key = "` + fileKey + `"
X-Tenant = "tenant-1"
`
	require.NoError(t, os.WriteFile(secretFile, []byte(secretContent), 0600))

	cfg, err := LoadFiles([]string{cfgFile, secretFile})
	require.NoError(t, err)
	// viper lower-cases every key, header names included: they are sent in canonical form anyway
	require.Equal(t, map[uint32]aggkitcommon.HTTPHeaders{
		1: {"x-api-key": fileKey, "x-tenant": "tenant-1"},
	}, cfg.BridgeServiceFinder.BridgeHeaders)
	require.Equal(t, map[uint32]string{1: "/bridge/v1/sync-status"}, cfg.BridgeServiceFinder.HealthCheckPaths)
	require.Equal(t, "/", cfg.BridgeServiceFinder.HealthCheckPath, "the global path keeps its default")
	require.NoError(t, cfg.BridgeServiceFinder.Validate())

	// no printed or serialized form of the effective config carries the value; names are shown
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		printed := fmt.Sprintf(verb, cfg)
		require.NotContains(t, printed, fileKey, verb)
		require.Contains(t, printed, "X-Api-Key:***", verb)
	}
	asJSON, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(asJSON), fileKey)
	require.Contains(t, string(asJSON), `"X-Api-Key":"***"`)

	// an environment variable overrides a header declared in a file ("." and "-" become "_")
	fingerprint, err := SHA1(cfg)
	require.NoError(t, err)
	t.Setenv("CDK_PROXY_BRIDGESERVICEFINDER_BRIDGEHEADERS_1_X_API_KEY", envKey)
	// a header that no file declares is NOT picked up from the environment
	t.Setenv("CDK_PROXY_BRIDGESERVICEFINDER_BRIDGEHEADERS_2_X_API_KEY", envKey)
	t.Setenv("CDK_PROXY_BRIDGESERVICEFINDER_HEALTHCHECKPATHS_1", "/health")

	cfgWithEnv, err := LoadFiles([]string{cfgFile, secretFile})
	require.NoError(t, err)
	require.Equal(t, map[uint32]aggkitcommon.HTTPHeaders{
		1: {"x-api-key": envKey, "x-tenant": "tenant-1"},
	}, cfgWithEnv.BridgeServiceFinder.BridgeHeaders)
	require.Equal(t, map[uint32]string{1: "/health"}, cfgWithEnv.BridgeServiceFinder.HealthCheckPaths)

	// the secret takes no part in the config fingerprint the health endpoint exposes
	t.Setenv("CDK_PROXY_BRIDGESERVICEFINDER_HEALTHCHECKPATHS_1", "/bridge/v1/sync-status")
	cfgOtherKey, err := LoadFiles([]string{cfgFile, secretFile})
	require.NoError(t, err)
	require.Equal(t, envKey, cfgOtherKey.BridgeServiceFinder.BridgeHeaders[1]["x-api-key"])
	fingerprintOtherKey, err := SHA1(cfgOtherKey)
	require.NoError(t, err)
	require.Equal(t, fingerprint, fingerprintOtherKey)
}

func TestLoadFilesBridgeHeadersPlaceholderFilledFromEnv(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "proxy.toml")
	cfgContent := `
[BridgeServiceFinder.BridgeURLs]
1 = "https://bridge.example.com/prefix"

[BridgeServiceFinder.BridgeHeaders.1]
X-API-Key = ""
`
	require.NoError(t, os.WriteFile(cfgFile, []byte(cfgContent), 0600))

	// without the variable the placeholder stays empty, which is rejected instead of sent
	cfg, err := LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.ErrorContains(t, cfg.BridgeServiceFinder.Validate(), `"X-Api-Key" has an empty value`)

	t.Setenv("CDK_PROXY_BRIDGESERVICEFINDER_BRIDGEHEADERS_1_X_API_KEY", "key-from-the-env")
	cfg, err = LoadFiles([]string{cfgFile})
	require.NoError(t, err)
	require.NoError(t, cfg.BridgeServiceFinder.Validate())
	require.Equal(t, "key-from-the-env", cfg.BridgeServiceFinder.BridgeHeaders[1]["x-api-key"])
}

func TestLoadFilesBridgeHeadersCaseCollision(t *testing.T) {
	const valueA, valueB = "value-a-secret", "value-b-secret"
	load := func(t *testing.T, contents ...string) (*Config, error) {
		t.Helper()
		files := make([]string, 0, len(contents))
		for i, content := range contents {
			file := filepath.Join(t.TempDir(), fmt.Sprintf("proxy-%d.toml", i))
			require.NoError(t, os.WriteFile(file, []byte(content), 0600))
			files = append(files, file)
		}
		return LoadFiles(files)
	}
	const urls = "[BridgeServiceFinder.BridgeURLs]\n1 = \"https://bridge.example.com/prefix\"\n"

	testCases := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name: "same header twice in one table, different case",
			content: urls + "[BridgeServiceFinder.BridgeHeaders.1]\n" +
				"X-API-Key = \"" + valueA + "\"\nx-api-key = \"" + valueB + "\"\n",
			wantErr: `network 1 sets HTTP header "X-Api-Key" 2 times (as X-API-Key, x-api-key)`,
		},
		{
			name: "same header under two spellings of the table",
			content: urls + "[BridgeServiceFinder.BridgeHeaders.1]\nX-API-Key = \"" + valueA + "\"\n" +
				"[bridgeservicefinder.bridgeheaders.1]\nX-API-Key = \"" + valueB + "\"\n",
			wantErr: `network 1 sets HTTP header "X-Api-Key" 2 times (as X-API-Key, X-API-Key)`,
		},
		{
			name: "inline table",
			content: urls + "[BridgeServiceFinder.BridgeHeaders]\n" +
				"1 = { X-API-Key = \"" + valueA + "\", X-Api-Key = \"" + valueB + "\" }\n",
			wantErr: `network 1 sets HTTP header "X-Api-Key" 2 times`,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(t, tc.content)
			require.ErrorContains(t, err, tc.wantErr)
			require.NotContains(t, err.Error(), valueA, "the error must not carry a header value")
			require.NotContains(t, err.Error(), valueB, "the error must not carry a header value")
		})
	}

	t.Run("the same header for two networks is not a collision", func(t *testing.T) {
		cfg, err := load(t, urls+"2 = \"https://other.example.com\"\n"+
			"[BridgeServiceFinder.BridgeHeaders.1]\nX-API-Key = \""+valueA+"\"\n"+
			"[BridgeServiceFinder.BridgeHeaders.2]\nx-api-key = \""+valueB+"\"\n")
		require.NoError(t, err)
		require.Equal(t, valueA, cfg.BridgeServiceFinder.BridgeHeaders[1]["x-api-key"])
		require.Equal(t, valueB, cfg.BridgeServiceFinder.BridgeHeaders[2]["x-api-key"])
	})

	t.Run("a later file overrides a header of an earlier one, whatever its case", func(t *testing.T) {
		cfg, err := load(t,
			urls+"[BridgeServiceFinder.BridgeHeaders.1]\nX-API-Key = \""+valueA+"\"\n",
			"[BridgeServiceFinder.BridgeHeaders.1]\nx-api-key = \""+valueB+"\"\n")
		require.NoError(t, err)
		require.Equal(t, map[uint32]aggkitcommon.HTTPHeaders{1: {"x-api-key": valueB}},
			cfg.BridgeServiceFinder.BridgeHeaders)
	})

	t.Run("a file that is not valid TOML is reported by the loader", func(t *testing.T) {
		_, err := load(t, "[BridgeServiceFinder.BridgeHeaders.1\n")
		require.ErrorContains(t, err, "error merging config file")
	})
}
