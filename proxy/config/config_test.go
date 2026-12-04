package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	ethermanconfig "github.com/agglayer/aggkit/etherman/config"
	"github.com/agglayer/aggkit/log"
	aggkittypes "github.com/agglayer/aggkit/types"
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
