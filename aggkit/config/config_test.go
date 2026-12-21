package config

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/aggoracle"
	aggsendertypes "github.com/agglayer/aggkit/aggkit/aggsender/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/config/types"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/multidownloader"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func TestLExploratorySetConfigFlag(t *testing.T) {
	value := []string{"config.json", "another_config.json"}
	ctx := newCliContextConfigFlag(t, value...)
	configFilePath := ctx.StringSlice(FlagCfg)
	require.Equal(t, value, configFilePath)
}

func TestLoadDefaultConfig(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "ut_config")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())
	_, err = tmpFile.Write([]byte(DefaultMandatoryVars))
	require.NoError(t, err)
	AggsenderrollupAddr := "0x1cE29253F94Ae8564c182AD760C18FC2adce77c1"
	os.Setenv("CDK_AGGSENDER_ROLLUPMANAGERADDR", AggsenderrollupAddr)
	// Check issue https://github.com/agglayer/aggkit/issues/751
	os.Setenv("CDK_VALIDATOR_LERQUERIERCONFIG_ROLLUPMANAGERADDR", AggsenderrollupAddr)
	ctx := newCliContextConfigFlag(t, tmpFile.Name())
	cfg, err := Load(ctx)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.ReorgDetectorL1.FinalizedBlock)
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.BridgeL2Sync.BlockFinality)
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.ClaimL2Sync.BlockFinality)
	require.Equal(t, "127.0.0.1", cfg.AdminREST.Host)
	require.Equal(t, int64(1024*1024), cfg.PublicREST.MaxRequestBodyBytes)
	require.Equal(t, int64(1024*1024), cfg.AdminREST.MaxRequestBodyBytes)
	require.Equal(t, uint64(10000), cfg.ClaimL1Sync.APIMaxBlockRange)
	require.Equal(t, uint64(1000), cfg.ClaimL1Sync.APIMaxClaims)
	require.Equal(t, uint64(10000), cfg.ClaimL2Sync.APIMaxBlockRange)
	require.Equal(t, uint64(1000), cfg.ClaimL2Sync.APIMaxClaims)
	require.Equal(t, aggkittypes.FinalizedBlock, cfg.L2GERSync.BlockFinality)
	require.Equal(t, AggsenderrollupAddr, cfg.AggSender.RollupManagerAddr.String())
	require.Equal(t, cfg.AggSender.AgglayerClient.Cached, false)
	require.Equal(t, cfg.AggSender.AgglayerClient.GRPC.RequestTimeout.Duration, 300*time.Second)
	require.Equal(t, cfg.AggSender.AgglayerClient.GRPC.Retry.MaxAttempts, 20)
	require.Equal(t, cfg.AggSender.OptimisticModeConfig.SovereignRollupAddr, cfg.AggSender.SovereignRollupAddr)
	require.Equal(t, cfg.AggSender.OptimisticModeConfig.TrustedSequencerKey, cfg.AggSender.AggsenderPrivateKey)
	require.Equal(t, cfg.AggSender.OptimisticModeConfig.OpNodeURL, "")
	require.Equal(t, cfg.AggSender.RetriesToBuildAndSendCertificate.String(),
		"RetryPolicyConfig{Mode: delays, Config: RetryDelaysConfig{Delays: [1m0s 1m0s 2m0s 5m0s 5m0s 8m0s], MaxRetries: 6}}")
	require.Equal(t, cfg.L1InfoTreeSync.RequireStorageContentCompatibility, true)
	require.Equal(t, ethermanconfig.RPCClientConfig{
		URL: "http://localhost:8123",
		RetryPolicyGenericConfig: aggkitcommon.RetryPolicyGenericConfig{
			Mode:              aggkitcommon.RetryConfigModeBackoff,
			MaxRetries:        5,
			InitialBackoff:    types.NewDuration(2 * time.Second),
			MaxBackoff:        types.NewDuration(10 * time.Second),
			BackoffMultiplier: 2.0,
		},
		Mode:                      ethermanconfig.RPCModeBasic,
		HashFromJSON:              true,
		BatchBlockHeaderRetrieval: true,
	}, cfg.Common.L2RPC)
	require.True(t, cfg.L1NetworkConfig.RPC.BatchBlockHeaderRetrieval)
	require.Equal(t, cfg.Profiling.ProfilingEnabled, false)
	require.Equal(t, cfg.Profiling.ProfilingHost, "localhost")
	require.Equal(t, cfg.Profiling.ProfilingPort, 6060)
	require.Equal(t, cfg.Validator.EnableRPC, false)
	require.Equal(t, "127.0.0.1", cfg.Validator.ServerConfig.Host,
		"the validator gRPC server must only listen on loopback by default")
	require.Equal(t, false, cfg.Validator.ServerConfig.EnableReflection,
		"gRPC reflection must be disabled by default")
	require.Equal(t, 9437184, cfg.Validator.ServerConfig.MaxDecodingMessageSize)
	require.Equal(t, 8, cfg.Validator.ServerConfig.MaxConcurrentRequests)
	require.Equal(t, uint32(100), cfg.Validator.ServerConfig.MaxConcurrentStreams)
	require.Equal(t, 5.0, cfg.Validator.ServerConfig.MaxRequestsPerSecondPerPeer)
	require.Equal(t, 20, cfg.Validator.ServerConfig.MaxRequestsBurstPerPeer)
	require.Equal(t, time.Minute, cfg.Validator.ProposerRequestMaxClockSkew.Duration)
	require.Equal(t, cfg.Validator.AgglayerClient.Cached, true)
	require.Equal(t, cfg.Validator.AgglayerClient.ConfigurationCache.Capacity, uint64(100))
	require.Equal(t,
		cfg.Validator.AgglayerClient.GRPC.MinConnectTimeout, cfg.AggSender.AgglayerClient.GRPC.MinConnectTimeout)
	require.Equal(t,
		cfg.Validator.AgglayerClient.GRPC.Retry.MaxAttempts, cfg.AggSender.AgglayerClient.GRPC.Retry.MaxAttempts)
	require.Equal(t, cfg.AggSender.RollupManagerAddr, cfg.Validator.LerQuerier.RollupManagerAddr)
	require.Equal(t, uint64(0), cfg.AggSender.UnsetClaimsMaxLogBlockRange)
	require.Equal(t, cfg.AggSender.UnsetClaimsMaxLogBlockRange, cfg.Validator.UnsetClaimsMaxLogBlockRange)
	require.Equal(t, uint64(0), cfg.AggSender.MaxL2BlockRange)
	require.Equal(t, cfg.AggSender.MaxL2BlockRange, cfg.Validator.MaxL2BlockRange)
	require.Equal(t, aggsendertypes.AutoMode, cfg.AggSender.Mode)
	require.Equal(t, aggsendertypes.AutoMode, cfg.Validator.Mode)
	require.Equal(t, cfg.AggSender.StorageRetainCertificatesPolicy.String(), "retain all certificates, keep history: true")
	require.Equal(t, multidownloader.NewConfigDefault("l1", ""), cfg.L1Multidownloader)
	cfgL2Multidownloader := multidownloader.NewConfigDefault("l2", "")
	cfgL2Multidownloader.BlockFinality = aggkittypes.LatestBlock
	cfgL2Multidownloader.Enabled = false
	require.Equal(t, cfgL2Multidownloader, cfg.L2Multidownloader)
	// Downloader defaults to the multidownloader in the L1 synchronizers and to legacy in the L2
	// ones (the only one they support), independently per section
	require.Equal(t, types.Multidownloader, cfg.BridgeL1Sync.Downloader)
	require.Equal(t, types.Multidownloader, cfg.ClaimL1Sync.Downloader)
	require.Equal(t, types.LegacyDownloader, cfg.BridgeL2Sync.Downloader)
	require.Equal(t, types.LegacyDownloader, cfg.ClaimL2Sync.Downloader)
	require.Nil(t, cfg.L2NetworkConfig.InitialLER)
	// AggOracle defaults: auto mode and a valid committee v2 section
	require.Equal(t, aggoracle.ModeAuto, cfg.AggOracle.Mode)
	require.Equal(t, 5*time.Second, cfg.AggOracle.CommitteeV2.RequestTimeout.Duration)
	require.Equal(t, 5*time.Second, cfg.AggOracle.CommitteeV2.CollectRetryInterval.Duration)
	require.Equal(t, 3, cfg.AggOracle.CommitteeV2.MaxInjectAttempts)
	require.Equal(t, time.Duration(0), cfg.AggOracle.CommitteeV2.PendingGERTimeout.Duration)
	require.Empty(t, cfg.AggOracle.CommitteeV2.ValidatorURLOverrides)
	require.NoError(t, cfg.AggOracle.Validate())
}

func TestLoadConfigDownloaderSelector(t *testing.T) {
	t.Run("defaults to legacy when the selector is missing", func(t *testing.T) {
		cfg, err := LoadFileFromString("[BridgeL1Sync]\n", ConfigType)
		require.NoError(t, err)
		require.Empty(t, cfg.BridgeL1Sync.Downloader)
		require.True(t, cfg.BridgeL1Sync.Downloader.IsLegacy())
		require.True(t, cfg.ClaimL1Sync.Downloader.IsLegacy())
	})

	t.Run("bridge and claim selectors are independent", func(t *testing.T) {
		cfg, err := LoadFileFromString(`
[BridgeL1Sync]
Downloader = "multidownloader"
[ClaimL1Sync]
Downloader = "legacy"
[BridgeL2Sync]
Downloader = "legacy"
[ClaimL2Sync]
Downloader = "legacy"
`, ConfigType)
		require.NoError(t, err)
		require.Equal(t, types.Multidownloader, cfg.BridgeL1Sync.Downloader)
		require.Equal(t, types.LegacyDownloader, cfg.ClaimL1Sync.Downloader)
		require.Equal(t, types.LegacyDownloader, cfg.BridgeL2Sync.Downloader)
		require.Equal(t, types.LegacyDownloader, cfg.ClaimL2Sync.Downloader)
	})

	t.Run("case-insensitive and trimmed", func(t *testing.T) {
		cfg, err := LoadFileFromString(`
[BridgeL1Sync]
Downloader = " MultiDownloader "
`, ConfigType)
		require.NoError(t, err)
		require.Equal(t, types.Multidownloader, cfg.BridgeL1Sync.Downloader)
	})

	t.Run("invalid value is rejected while decoding", func(t *testing.T) {
		_, err := LoadFileFromString(`
[BridgeL1Sync]
Downloader = "bogus"
`, ConfigType)
		require.Error(t, err)
		require.ErrorContains(t, err, "invalid Downloader")
	})
}

func TestLoadConfigWithSaveConfigFile(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "ut_config")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())
	_, err = tmpFile.Write([]byte(DefaultVars + "\n"))
	require.NoError(t, err)
	fmt.Printf("file: %s\n", tmpFile.Name())
	ctx := newCliContextConfigFlag(t, tmpFile.Name())
	dir, err := os.MkdirTemp("", "ut_test_save_config")
	require.NoError(t, err)
	defer os.RemoveAll(dir)

	err = ctx.Set(FlagSaveConfigPath, dir)
	require.NoError(t, err)
	cfg, err := Load(ctx)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	_, err = os.Stat(dir + "/" + SaveConfigFileName)
	require.NoError(t, err)
}

func TestLoadConfigWithInvalidFilename(t *testing.T) {
	ctx := newCliContextConfigFlag(t, "invalid_file")
	cfg, err := Load(ctx)
	require.Error(t, err)
	require.Nil(t, cfg)
}

func newCliContextConfigFlag(t *testing.T, values ...string) *cli.Context {
	t.Helper()
	flagSet := flag.NewFlagSet("test", flag.ContinueOnError)
	var configFilePaths cli.StringSlice
	flagSet.Var(&configFilePaths, FlagCfg, "")
	flagSet.Bool(FlagAllowDeprecatedFields, false, "")
	flagSet.String(FlagSaveConfigPath, "", "")
	for _, value := range values {
		err := flagSet.Parse([]string{"--" + FlagCfg, value})
		require.NoError(t, err)
	}
	return cli.NewContext(nil, flagSet, nil)
}

func TestL2NetworkConfigInitialLER(t *testing.T) {
	specificHash := "0xaabbccddaabbccddaabbccddaabbccddaabbccddaabbccddaabbccddaabbccdd"
	zeroHash := "0x0000000000000000000000000000000000000000000000000000000000000000"

	tests := []struct {
		name          string
		toml          string
		expectNil     bool
		expectedValue string
	}{
		{
			name: "InitialLER set to a specific hash",
			toml: `
[L2NetworkConfig]
InitialLER = "` + specificHash + `"
`,
			expectNil:     false,
			expectedValue: specificHash,
		},
		{
			name: "InitialLER set to zero hash is valid and not nil",
			toml: `
[L2NetworkConfig]
InitialLER = "` + zeroHash + `"
`,
			expectNil:     false,
			expectedValue: zeroHash,
		},
		{
			name:      "InitialLER not set returns nil",
			toml:      ``,
			expectNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadFileFromString(tt.toml, ConfigType)
			require.NoError(t, err)
			require.NotNil(t, cfg)

			if tt.expectNil {
				require.Nil(t, cfg.L2NetworkConfig.InitialLER)
			} else {
				require.NotNil(t, cfg.L2NetworkConfig.InitialLER)
				require.Equal(t, tt.expectedValue, cfg.L2NetworkConfig.InitialLER.Hex())
			}
		})
	}
}

func TestLoadConfigWithRemovedAutoClaimSection(t *testing.T) {
	// An operator config that still carries the removed [AutoClaim] section must fail
	// the load with the hint, unless deprecated fields are explicitly allowed.
	filesData := []FileData{{Name: "autoclaim.toml", Content: `
[AutoClaim]
DryRun = true
StoragePath = "/tmp/aggkit/autoclaim.sqlite"
`}}
	cfg, err := LoadFile(filesData, "", true, false)
	require.Error(t, err)
	require.Nil(t, cfg)
	require.ErrorContains(t, err, autoClaimRemovedHint)

	cfg, err = LoadFile(filesData, "", true, true)
	require.NoError(t, err)
	require.NotNil(t, cfg)
}

func TestLoadConfigWithRemovedRPCSection(t *testing.T) {
	// A config that still carries the removed [RPC] section loads, and the section is ignored.
	filesData := []FileData{{Name: "rpc.toml", Content: `
[RPC]
Host = "0.0.0.0"
Port = 5576
ReadTimeout = "2s"
WriteTimeout = "2s"
MaxRequestsPerIPAndSecond = 10
`}}
	cfg, err := LoadFile(filesData, "", true, false)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Equal(t, "127.0.0.1", cfg.AdminREST.Host)

	keys := []string{"rpc.host", "rpc.port", "rpc.readtimeout", "publicrest.port"}
	require.NoError(t, checkDeprecatedFields(keys))
	rule := getDeprecatedField("rpc.host", deprecatedFieldsOnConfig)
	require.NotNil(t, rule)
	require.True(t, rule.WarnOnly)
	require.Equal(t, rpcSectionDeprecatedHint, rule.Reason)
	require.Nil(t, getDeprecatedField("l1networkconfig.rpc.url", deprecatedFieldsOnConfig))
}

func TestLoadConfigPartialCommonL2RPC(t *testing.T) {
	// A [Common.L2RPC] table that only sets some keys keeps the defaults of the others
	filesData := []FileData{{Name: "l2rpc.toml", Content: `
[Common.L2RPC]
URL = "http://l2-node:8545"
MaxRetries = 9
`}}
	cfg, err := LoadFile(filesData, "", true, false)
	require.NoError(t, err)
	require.NotNil(t, cfg)

	l2RPC := cfg.Common.L2RPC
	require.Equal(t, "http://l2-node:8545", l2RPC.URL)
	require.Equal(t, 9, l2RPC.MaxRetries)
	require.Equal(t, ethermanconfig.RPCModeBasic, l2RPC.Mode)
	require.Equal(t, aggkitcommon.RetryConfigModeBackoff, l2RPC.RetryPolicyGenericConfig.Mode)
	require.Equal(t, 2*time.Second, l2RPC.InitialBackoff.Duration)
	require.Equal(t, 10*time.Second, l2RPC.MaxBackoff.Duration)
	require.InDelta(t, 2.0, l2RPC.BackoffMultiplier, 0)
	require.True(t, l2RPC.HashFromJSON)
	require.True(t, l2RPC.BatchBlockHeaderRetrieval)
}

func TestLoadConfigWithRemovedL2RPCVar(t *testing.T) {
	// The top-level [L2RPC] variable is not used anymore: a config that still sets it fails the load with the hint,
	// unless deprecated fields are explicitly allowed, and then it has no effect
	filesData := []FileData{{Name: "l2rpc.toml", Content: `
[L2RPC]
MaxRetries = 9
`}}
	cfg, err := LoadFile(filesData, "", true, false)
	require.Error(t, err)
	require.Nil(t, cfg)
	require.ErrorContains(t, err, l2RPCVarRemovedHint)

	cfg, err = LoadFile(filesData, "", true, true)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Equal(t, 5, cfg.Common.L2RPC.MaxRetries)

	require.Nil(t, getDeprecatedField("common.l2rpc.url", deprecatedFieldsOnConfig))
}

func TestLoadConfigWithRemovedL1ConfigBlocksChunkSize(t *testing.T) {
	// L1Config.BlocksChunkSize is not a var anymore: a config that still sets it fails the load with the hint, unless
	// deprecated fields are explicitly allowed, and then it has no effect. L1NetworkConfig.BlocksChunkSize is the field
	filesData := []FileData{{Name: "l1config.toml", Content: `
[L1Config]
BlocksChunkSize = 500
`}}
	cfg, err := LoadFile(filesData, "", true, false)
	require.Error(t, err)
	require.Nil(t, cfg)
	require.ErrorContains(t, err, l1ConfigBlocksChunkSizeRemovedHint)

	cfg, err = LoadFile(filesData, "", true, true)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Equal(t, uint64(1000), cfg.L1NetworkConfig.BlocksChunkSize)

	filesData = []FileData{{Name: "l1networkconfig.toml", Content: `
[L1NetworkConfig]
BlocksChunkSize = 500
`}}
	cfg, err = LoadFile(filesData, "", true, false)
	require.NoError(t, err)
	require.Equal(t, uint64(500), cfg.L1NetworkConfig.BlocksChunkSize)
}

func TestLoadConfigWithRemovedL1ConfigRollupManagerCreationBlock(t *testing.T) {
	// L1Config.RollupManagerCreationBlock is not a var anymore: a config that still sets it fails the load with the
	// hint, unless deprecated fields are explicitly allowed, and then it has no effect
	filesData := []FileData{{Name: "l1config.toml", Content: `
[L1Config]
RollupManagerCreationBlock = 1234
`}}
	cfg, err := LoadFile(filesData, "", true, false)
	require.Error(t, err)
	require.Nil(t, cfg)
	require.ErrorContains(t, err, l1ConfigRollupManagerCreationBlockRemovedHint)

	cfg, err = LoadFile(filesData, "", true, true)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Equal(t, uint64(0), cfg.L1NetworkConfig.RollupManagerCreationBlock)

	// rollupManagerCreationBlockNumber, the name of genesis.json, sets it
	filesData = []FileData{{Name: "genesis.toml", Content: "rollupManagerCreationBlockNumber = 4794475\n"}}
	cfg, err = LoadFile(filesData, "", true, false)
	require.NoError(t, err)
	require.Equal(t, uint64(4794475), cfg.L1NetworkConfig.RollupManagerCreationBlock)
}

func TestLoadConfigWithRemovedEnableAggOracleCommittee(t *testing.T) {
	// The flag selected the old AggOracleCommittee (v1), which is not supported anymore. Many configurations still have
	// it (false is what they generate), so it must not stop aggkit: it is only a warning. A v1 that is still in use is
	// refused by the AggOracle when it detects the mode.
	for _, value := range []string{"false", "true"} {
		t.Run(value, func(t *testing.T) {
			filesData := []FileData{{Name: "aggoracle.toml", Content: "[AggOracle]\nEnableAggOracleCommittee = " + value + "\n"}}
			cfg, err := LoadFile(filesData, "", true, false)
			require.NoError(t, err)
			require.NotNil(t, cfg)
			require.Equal(t, aggoracle.ModeAuto, cfg.AggOracle.Mode, "the flag has no effect")
		})
	}

	rule := getDeprecatedField("AggOracle.EnableAggOracleCommittee", deprecatedFieldsOnConfig)
	require.NotNil(t, rule)
	require.True(t, rule.WarnOnly)
	require.Contains(t, rule.Reason, "AggOracle.Mode")
}

func TestLoadConfigWithDeprecatedFields(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "ut_config")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())
	_, err = tmpFile.Write([]byte(`

	polygonBridgeAddr = "0x0000000000000000000000000000000000000000"
	[Common]
	IsValidiumMode = true
	ContractVersions="banana"
	Translator = ""

	[L1NetworkConfig]
	URL = "http://localhost:8545"

	[L1Config]
	polygonBridgeAddr = "0x0000000000000000000000000000000000000000"

	[AggSender]
	BridgeMetaDataAsHash = true
	AggLayerUrl = "https://localhost:5575"
	UseAgglayerTLS = true
	AggchainProofURL = "http://localhost:5576"
	UseAggkitProverTLS = true
	GenerateAggchainProofTimeout = "1h"
	DelayBeetweenRetries = "1s"
	RequireValidatorCall = true
	EpochNotificationPercentage = 80
	[AggSender.MaxSubmitCertificateRate]
		NumRequests = 20
		Interval = "1h"

	[AggchainProofGen]
	AggchainProofUrl = "http://localhost:5577"
	GenerateAggchainProofTimeout = "1h"

	[NetworkConfig.L1]
	URL="{{L1URL}}"
	PolAddr="{{L1Config.polTokenAddress}}"
	ZkEVMAddr="{{L1Config.polygonZkEVMAddress}}"

	[Etherman]
	URL = "{{L1URL}}"
	[Etherman.EthermanConfig]
		URL = "{{L1URL}}"
		MultiGasProvider = false
		L1ChainID = {{L1NetworkConfig.L1ChainID}}
		HTTPHeaders = []
		[Etherman.EthermanConfig.Etherscan]
			ApiKey = ""
			Url = "https://api.etherscan.io/api?module=gastracker&action=gasoracle&apikey="

	[AggOracle]
	BlockFinality = "FinalizedBlock"
	URLRPCL1 = "http://localhost:8545"

	[L1InfoTreeSync]
	URLRPCL1 = "http://localhost:8545"

	[LastGERSync]
	SyncMode = "Legacy"
	DBPath = "{{PathRWData}}/l2gersync.sqlite"

	[REST]
	Host = "0.0.0.0"
	Port = 5577
`))
	require.NoError(t, err)
	ctx := newCliContextConfigFlag(t, tmpFile.Name())
	_, err = Load(ctx)
	require.Error(t, err)
	require.ErrorContains(t, err, bridgeMetadataAsHashHint)
	require.ErrorContains(t, err, bridgeAddrSetOnWrongSection)
	require.ErrorContains(t, err, aggsenderAgglayerClientHint)
	require.ErrorContains(t, err, aggsenderAggkitProverClientHint)
	require.ErrorContains(t, err, aggsenderAggkitProverClientHint)
	require.ErrorContains(t, err, aggsenderAgglayerClientUseTLSHint)
	require.ErrorContains(t, err, aggsenderAggkitProverClientUseTLSHint)
	require.ErrorContains(t, err, aggsenderUseRequestTimeoutHint)
	require.ErrorContains(t, err, aggchainProofGenUseRequestTimeoutHint)
	require.ErrorContains(t, err, contractVersionsDeprecatedHint)
	require.ErrorContains(t, err, isValidiumModeDeprecatedHint)
	require.ErrorContains(t, err, translatorDeprecatedHint)
	require.ErrorContains(t, err, ethermanDeprecatedHint)
	require.ErrorContains(t, err, networkConfigDeprecatedHint)
	require.ErrorContains(t, err, l1NetworkConfigUsePolTokenAddrHint)
	require.ErrorContains(t, err, l1NetworkConfigUseRollupAddrHint)
	require.ErrorContains(t, err, delayBetweenRetriesHint)
	require.ErrorContains(t, err, aggOracleBlockFinalityDeprecated)
	require.ErrorContains(t, err, lastGERSyncDeprecatedHint)
	require.ErrorContains(t, err, lastGERSyncSyncModeDeprecatedHint)
	require.ErrorContains(t, err, l1NetworkConfigURLDeprecatedHint)
	require.ErrorContains(t, err, requireValidatorCallDeprecatedHint)
	require.ErrorContains(t, err, maxSubmitCertificateRateDeprecatedHint)
	require.ErrorContains(t, err, urlRPCL1DeprecatedHint)
	require.ErrorContains(t, err, aggsenderEpochPercentageHint)
	require.ErrorContains(t, err, restSectionDeprecatedHint)
}

func TestConfigChecksum(t *testing.T) {
	cfgA := &Config{}
	cfgB := &Config{}
	cfgB.BridgeL1Sync.SyncBlockChunkSize = 42

	sumA1, err := cfgA.Checksum()
	require.NoError(t, err)
	require.NotEmpty(t, sumA1)

	// Deterministic: same config -> same checksum
	sumA2, err := cfgA.Checksum()
	require.NoError(t, err)
	require.Equal(t, sumA1, sumA2)

	// Different config -> different checksum
	sumB, err := cfgB.Checksum()
	require.NoError(t, err)
	require.NotEqual(t, sumA1, sumB)
}

func TestLoadFilePathRWDataIsMandatoryVar(t *testing.T) {
	// Every mandatory var but PathRWData, which the default config still uses for its storage paths
	mandatoryWithoutPathRWData := strings.Replace(DefaultMandatoryVars, `PathRWData = "/tmp/aggkit"`, "", 1)
	require.NotEqual(t, DefaultMandatoryVars, mandatoryWithoutPathRWData)

	t.Run("default vars give it the local default", func(t *testing.T) {
		cfg, err := LoadFile(nil, "", true, false)
		require.NoError(t, err)
		require.Equal(t, "/tmp/aggkit/L1InfoTreeSync.sqlite", cfg.L1InfoTreeSync.DBPath)
	})

	t.Run("without default vars it must be set", func(t *testing.T) {
		_, err := LoadFile([]FileData{{Name: "config", Content: mandatoryWithoutPathRWData}}, "", false, false)
		require.ErrorIs(t, err, ErrMissingVars)
		require.ErrorContains(t, err, "PathRWData")
	})

	t.Run("without default vars a set value is used", func(t *testing.T) {
		content := "PathRWData = \"/data/aggkit\"\n" + mandatoryWithoutPathRWData
		cfg, err := LoadFile([]FileData{{Name: "config", Content: content}}, "", false, false)
		require.NoError(t, err)
		require.Equal(t, "/data/aggkit/L1InfoTreeSync.sqlite", cfg.L1InfoTreeSync.DBPath)
	})
}
