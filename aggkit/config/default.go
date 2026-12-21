//nolint:lll
package config

// This values doesnt have a default value because depend on the
// environment / deployment
const DefaultMandatoryVars = `
L1URL = "http://localhost:8545"
L2URL = "http://localhost:8123"
OpNodeURL = ""

AggLayerURL = "https://agglayer-dev.polygon.technology"
AggchainProofURL = "http://localhost:5576"

# Folder of every database and file that aggkit writes. The default only suits a local run: /tmp is lost when a
# container is recreated or a host reboots, and every syncer then starts again from scratch
PathRWData = "/tmp/aggkit"

SequencerPrivateKeyPath = "/etc/aggkit/sequencer.keystore"
SequencerPrivateKeyPassword = "test"

# This values can be override directly from genesis.json
rollupCreationBlockNumber = 0
rollupManagerCreationBlockNumber = 0
genesisBlockNumber = 0
[L1Config]
	URL = "{{L1URL}}"
	chainId = 0
	polygonZkEVMGlobalExitRootAddress = "0x0000000000000000000000000000000000000000"
	polygonRollupManagerAddress = "0x0000000000000000000000000000000000000000"
	polTokenAddress = "0x0000000000000000000000000000000000000000"
	polygonZkEVMAddress = "0x0000000000000000000000000000000000000000"
	BridgeAddr = "0x0000000000000000000000000000000000000000"

[L2Config]
	GlobalExitRootAddr = "0x0000000000000000000000000000000000000000"
	AggOracleCommitteeAddr = "0x0000000000000000000000000000000000000000"
	BridgeAddr = "0x0000000000000000000000000000000000000000"
`

// This doesnt below to config, but are the vars used
// to avoid repetition in config-files
const DefaultVars = `
RequireStorageContentCompatibility = true
GenerateAggchainProofTimeout = "1h"
# Default database query timeout
defaultDBQueryTimeout = "5m"
`

// DefaultValues is the default configuration
const DefaultValues = `
AggsenderPrivateKey = "{Method =  \"local\", Path = \"{{SequencerPrivateKeyPath}}\", Password = \"{{SequencerPrivateKeyPassword}}\"}"

[Log]
Environment = "development" # "production" or "development"
Level = "info"
Outputs = ["stderr"]

[Common.L2RPC]
	Mode = "basic"
	URL = "{{L2URL}}"
	RetryMode = "backoff"
	MaxRetries = 5
	InitialBackoff = "2s"
	MaxBackoff = "10s"
	BackoffMultiplier = 2.0
	HashFromJSON = true
	BatchBlockHeaderRetrieval = true
	SupportNonEthereumWithMaxGapsInBlocks = 0

[L1NetworkConfig]
L1ChainID = {{L1Config.chainId}}
POLTokenAddr = "{{L1Config.polTokenAddress}}"
RollupAddr = "{{L1Config.polygonZkEVMAddress}}"
RollupManagerAddr = "{{L1Config.polygonRollupManagerAddress}}"
GlobalExitRootManagerAddr = "{{L1Config.polygonZkEVMGlobalExitRootAddress}}"
RollupManagerCreationBlock = {{rollupManagerCreationBlockNumber}}
BlocksChunkSize = 1000
	[L1NetworkConfig.RPC]
		Mode = "basic"
		URL = "{{L1Config.URL}}"
		RetryMode = "backoff"
		MaxRetries = 5
		InitialBackoff = "2s"
		MaxBackoff = "10s"
		BackoffMultiplier = 2.0
		HashFromJSON = true
		BatchBlockHeaderRetrieval = true
		SupportNonEthereumWithMaxGapsInBlocks = 0

[L2NetworkConfig]
# InitialLER: optional override for the initial Local Exit Root (0x000...000 is a valid value).
# If not set, the value is queried from the RollupManager contract on L1.
# InitialLER =

[ReorgDetectorL1]
DBPath = "{{PathRWData}}/reorgdetectorl1.sqlite"
FinalizedBlock = "FinalizedBlock"

[ReorgDetectorL2]
DBPath = "{{PathRWData}}/reorgdetectorl2.sqlite"
FinalizedBlock = "LatestBlock"

[L1InfoTreeSync]
DBPath = "{{PathRWData}}/L1InfoTreeSync.sqlite"
GlobalExitRootAddr = "{{L1Config.polygonZkEVMGlobalExitRootAddress}}"
RollupManagerAddr = "{{L1NetworkConfig.RollupManagerAddr}}"
BlockFinality = "FinalizedBlock"
SyncBlockChunkSize = 100
WaitForNewBlocksPeriod = "100ms"
InitialBlock = {{genesisBlockNumber}}
RetryAfterErrorPeriod = "1s"
MaxRetryAttemptsAfterError = -1
RequireStorageContentCompatibility = {{RequireStorageContentCompatibility}}

[AggOracle]
TargetChainType = "EVM"
WaitPeriodNextGER = "10s"
Mode = "auto"
	[AggOracle.CommitteeV2]
		RequestTimeout = "5s"
		CollectRetryInterval = "5s"
		MaxInjectAttempts = 3
		PendingGERTimeout = "0s"
	[AggOracle.EVMSender]
		GlobalExitRootL2 = "{{L2Config.GlobalExitRootAddr}}"
		AggOracleCommitteeAddr = "{{L2Config.AggOracleCommitteeAddr}}"
		GasOffset = 0
		WaitPeriodMonitorTx = "1s"
		[AggOracle.EVMSender.EthTxManager]
				FrequencyToMonitorTxs = "1s"
				WaitTxToBeMined = "2s"
				WaitReceiptMaxTime = "250ms"
				WaitReceiptCheckInterval = "1s"
				PrivateKeys = [
					{Method =  "local", Path = "/app/keystore/aggoracle.keystore", Password = "testonly"},
				]
				ForcedGas = 0
				GasPriceMarginFactor = 1
				MaxGasPriceLimit = 0
				StoragePath = "{{PathRWData}}/ethtxmanager-aggoracle.sqlite"
				ReadPendingL1Txs = false
				SafeStatusL1NumberOfBlocks = 5
				FinalizedStatusL1NumberOfBlocks = 10
				EstimateGasMaxRetries = 1
					[AggOracle.EVMSender.EthTxManager.Etherman]
						URL = "{{L2URL}}"
						MultiGasProvider = false
						# L1ChainID = 0 indicates it will be set at runtime
						# This field should be populated with L2ChainID
						L1ChainID = 0
						HTTPHeaders = []

[PublicREST]
Host = "0.0.0.0"
Port = 5577
ReadTimeout = "5m"
WriteTimeout = "5m"
MaxRequestsPerIPAndSecond = 0
MaxRequestBodyBytes = 1048576

[AdminREST]
Host = "127.0.0.1"
Port = 5579
ReadTimeout = "5m"
WriteTimeout = "5m"
MaxRequestsPerIPAndSecond = 0
MaxRequestBodyBytes = 1048576

[BridgeL1Sync]
DBPath = "{{PathRWData}}/bridgel1sync.sqlite"
BlockFinality = "LatestBlock"
InitialBlockNum = 0
BridgeAddr = "{{L1Config.BridgeAddr}}"
SyncBlockChunkSize = 100
RetryAfterErrorPeriod = "1s"
MaxRetryAttemptsAfterError = -1
WaitForNewBlocksPeriod = "3s"
RequireStorageContentCompatibility = {{RequireStorageContentCompatibility}}
DBQueryTimeout = "{{defaultDBQueryTimeout}}"
SyncFromInBridges = "auto"
EmbeddedClaimSync = "auto"
# Downloader selects the download backend: "multidownloader" (shared L1 multidownloader, that also
# detects the reorgs; it requires L1Multidownloader.Enabled = true) or "legacy"
Downloader = "multidownloader"

[ClaimL1Sync]
DBPath = "{{PathRWData}}/claiml1sync.sqlite"
DBQueryTimeout = "{{BridgeL1Sync.DBQueryTimeout}}"

BlockFinality = "{{BridgeL1Sync.BlockFinality}}"
InitialBlockNum = {{BridgeL1Sync.InitialBlockNum}}
AutoStart = "auto"
# Downloader is intentionally independent from BridgeL1Sync.Downloader (mixed modes are allowed)
Downloader = "multidownloader"

BridgeAddr = "{{BridgeL1Sync.BridgeAddr}}"
SyncBlockChunkSize = {{BridgeL1Sync.SyncBlockChunkSize}}
RetryAfterErrorPeriod = "{{BridgeL1Sync.RetryAfterErrorPeriod}}"
MaxRetryAttemptsAfterError = {{BridgeL1Sync.MaxRetryAttemptsAfterError}}
WaitForNewBlocksPeriod = "{{BridgeL1Sync.WaitForNewBlocksPeriod}}"
RequireStorageContentCompatibility = {{BridgeL1Sync.RequireStorageContentCompatibility}}
APIMaxBlockRange = 10000
APIMaxClaims = 1000

[BridgeL2Sync]
DBPath = "{{PathRWData}}/bridgel2sync.sqlite"
BlockFinality = "FinalizedBlock"
InitialBlockNum = 0
BridgeAddr = "{{L2Config.BridgeAddr}}"
SyncBlockChunkSize = 100
RetryAfterErrorPeriod = "1s"
MaxRetryAttemptsAfterError = -1
WaitForNewBlocksPeriod = "3s"
RequireStorageContentCompatibility = {{RequireStorageContentCompatibility}}
DBQueryTimeout = "{{defaultDBQueryTimeout}}"
SyncFromInBridges = "auto"
EmbeddedClaimSync = "auto"
# Only "legacy" is supported for L2
Downloader = "legacy"

[ClaimL2Sync]
DBPath = "{{PathRWData}}/claiml2sync.sqlite"
DBQueryTimeout = "{{BridgeL2Sync.DBQueryTimeout}}"

BlockFinality = "{{BridgeL2Sync.BlockFinality}}"
InitialBlockNum = {{BridgeL2Sync.InitialBlockNum}}
AutoStart = "auto"
# Only "legacy" is supported for L2
Downloader = "legacy"

BridgeAddr = "{{BridgeL2Sync.BridgeAddr}}"
SyncBlockChunkSize = {{BridgeL2Sync.SyncBlockChunkSize}}
RetryAfterErrorPeriod = "{{BridgeL2Sync.RetryAfterErrorPeriod}}"
MaxRetryAttemptsAfterError = {{BridgeL2Sync.MaxRetryAttemptsAfterError}}
WaitForNewBlocksPeriod = "{{BridgeL2Sync.WaitForNewBlocksPeriod}}"
RequireStorageContentCompatibility = {{BridgeL2Sync.RequireStorageContentCompatibility}}
APIMaxBlockRange = 10000
APIMaxClaims = 1000

[L2GERSync]
DBPath = "{{PathRWData}}/l2gersync.sqlite"
BlockFinality = "FinalizedBlock"
InitialBlockNum = 0
GlobalExitRootL2Addr = "{{L2Config.GlobalExitRootAddr}}"
GlobalExitRootL1Addr = "{{L1Config.polygonZkEVMGlobalExitRootAddress}}"
SyncBlockChunkSize = 100
RetryAfterErrorPeriod = "1s"
MaxRetryAttemptsAfterError = -1
WaitForNewBlocksPeriod = "1s"
DownloadBufferSize = 100
RequireStorageContentCompatibility = {{RequireStorageContentCompatibility}}

[AggSender]
StoragePath = "{{PathRWData}}/aggsender.sqlite"
CertificatesDir = "{{PathRWData}}/certificates/"
AggsenderPrivateKey = {{AggsenderPrivateKey}}
MaxRetriesStoreCertificate = 3
DelayBetweenRetries = "30s"
# MaxSize of the certificate to 8Mb
MaxCertSize = 8388608
DryRun = false
EnableRPC = true
# PessimisticProof, AggchainProof or Auto
Mode = "Auto"
CheckStatusCertificateInterval = "5m"
RetryCertAfterInError = false
GlobalExitRootL2 = "{{L2Config.GlobalExitRootAddr}}"
GlobalExitRootL1Addr = "{{L1Config.polygonZkEVMGlobalExitRootAddress}}"
SovereignRollupAddr = "{{L1Config.polygonZkEVMAddress}}"
RequireStorageContentCompatibility = {{RequireStorageContentCompatibility}}
RequireNoFEPBlockGap = false
RequireOneBridgeInPPCertificate = false
RollupManagerAddr = "{{L1Config.polygonRollupManagerAddress}}"
RollupCreationBlockL1 = {{rollupCreationBlockNumber}}
MaxL2BlockNumber = 0
MaxL2BlockRange = 0
StopOnFinishedSendingAllCertificates = false
RequireCommitteeMembershipCheck = false
AgglayerBridgeL2Addr = "{{L2Config.BridgeAddr}}"
# Max block range per eth_getLogs call for unset-claims queries. 0 disables proactive chunking.
UnsetClaimsMaxLogBlockRange = 0
BlockFinalityForL1InfoTree = "FinalizedBlock"
TriggerCertMode = "Auto"
[AggSender.TriggerEpochBased]
	# Percentage of epoch completion to trigger certificate sending
	EpochNotificationPercentage = 50
[AggSender.TriggerASAP]
	DelayBetweenCertificates = "1s"
	MinimumNewCertificateInterval = "5m"
	OnNewL2Bridge = false

	[AggSender.RetriesToBuildAndSendCertificate]
		RetryMode = "delays"
		Delays = [ "1m", "1m", "2m", "5m", "5m", "8m" ]
		MaxRetries = 6 # 1+6 attempts, around 22m
	[AggSender.AgglayerClient]
		Cached = false
		[[AggSender.AgglayerClient.APIRateLimits]]
			MethodName = "SendCertificate"
			[AggSender.AgglayerClient.APIRateLimits.RateLimit]
				NumRequests = 15 # up to 15 requests per minute (avg ~1 request every 4s)
				Interval = "1m"
		[AggSender.AgglayerClient.ConfigurationCache]
			TTL = "5m"
			Capacity = 100
			SendCertificate = "passthrough"
			GetCertificateHeader = "cached"
			GetEpochConfiguration = "passthrough"
			GetLatestSettledCertificateHeader = "passthrough"
			GetLatestPendingCertificateHeader = "passthrough"
			GetNetworkInfo = "passthrough"
		[AggSender.AgglayerClient.GRPC]
			URL = "{{AggLayerURL}}"
			MinConnectTimeout = "5s"
			RequestTimeout = "300s"
			UseTLS = false
			MaxDecodingMessageSize = 16777216  # 16MiB
			[AggSender.AgglayerClient.GRPC.Retry]
				InitialBackoff = "1s"
				MaxBackoff = "10s"
				BackoffMultiplier = 2.0
				MaxAttempts = 20
	[AggSender.AggkitProverClient]
		URL = "{{AggchainProofURL}}"
		MinConnectTimeout = "5s"
		RequestTimeout = "{{GenerateAggchainProofTimeout}}"
		UseTLS = false
		MaxDecodingMessageSize = 16777216  # 16MiB
	[AggSender.OptimisticModeConfig]
		SovereignRollupAddr = "{{AggSender.SovereignRollupAddr}}"
		# By default use the same key that aggsender signs certs
		TrustedSequencerKey = {{AggSender.AggsenderPrivateKey}}
		OpNodeURL = "{{OpNodeURL}}"
		# TODO: For now set it to false, until it gets fixed on the contracts deployment end
		RequireKeyMatchTrustedSequencer = false
	[AggSender.ValidatorClient]
		URL = ""
		MinConnectTimeout = "5s"
		RequestTimeout = "30s"
		UseTLS = false
		MaxDecodingMessageSize = 16777216  # 16MiB
	# Overide a committee URL to point to a local service
	# [AggSender.CommitteeOverride]
	#	URLMapping = { "http://aggkit-001-aggsender-validator-001:5578" = "http://localhost:32954" }

	[AggSender.StorageRetainCertificatesPolicy]
		RetainCertificatesCount = 0 # 0 means keep all certificates
		KeepCertificatesHistory = true

[Prometheus]
Enabled = true
Host = "localhost"
Port = 9091

[AggchainProofGen]
SovereignRollupAddr = "{{L1Config.polygonZkEVMAddress}}"
GlobalExitRootL2 = "{{L2Config.GlobalExitRootAddr}}"
GlobalExitRootL1Addr = "{{L1Config.polygonZkEVMGlobalExitRootAddress}}"
DeveloperMode = false
	[AggchainProofGen.AggkitProverClient]
		URL = "{{AggchainProofURL}}"
		MinConnectTimeout = "5s"
		UseTLS = false
		RequestTimeout = "{{GenerateAggchainProofTimeout}}"
		MaxDecodingMessageSize = 16777216  # 16MiB

[Profiling]
ProfilingHost = "localhost"
ProfilingPort = 6060
ProfilingEnabled = false

[Validator]
EnableRPC = false
# check SignerConfig in docs/common_config.md for more details
Signer = {{AggsenderPrivateKey}}
MaxCertSize = "{{AggSender.MaxCertSize}}"
MaxL2BlockNumber = "{{AggSender.MaxL2BlockNumber}}"
MaxL2BlockRange = "{{AggSender.MaxL2BlockRange}}"
DelayBetweenRetries = "{{AggSender.DelayBetweenRetries}}"
# PessimisticProof, AggchainProof or Auto
Mode = "{{AggSender.Mode}}"
RequireCommitteeMembershipCheck = {{AggSender.RequireCommitteeMembershipCheck}}
AgglayerBridgeL2Addr = "{{L2Config.BridgeAddr}}"
# Max block range per eth_getLogs call for unset-claims queries. 0 disables proactive chunking.
UnsetClaimsMaxLogBlockRange = {{AggSender.UnsetClaimsMaxLogBlockRange}}
GlobalExitRootL1Addr = "{{L1Config.polygonZkEVMGlobalExitRootAddress}}"
BlockFinalityForL1InfoTree = "{{AggSender.BlockFinalityForL1InfoTree}}"
# How far the timestamp of a ValidateCertificate request may be from the local clock
ProposerRequestMaxClockSkew = "1m"
[Validator.ServerConfig]
	# Loopback by default. Set it to "0.0.0.0" (or another interface) when the proposer
	# connects from another machine, and protect that address with the infrastructure.
	Host = "127.0.0.1"
	Port = 5578
	EnableReflection = false
	# MaxCertSize (8Mb) plus protobuf overhead
	MaxDecodingMessageSize = 9437184
	MaxConcurrentRequests = 8
	MaxConcurrentStreams = 100
	MaxRequestsPerSecondPerPeer = 5
	MaxRequestsBurstPerPeer = 20
[Validator.LerQuerierConfig]
	RollupManagerAddr = "{{AggSender.RollupManagerAddr}}"
	RollupCreationBlockL1 = "{{AggSender.RollupCreationBlockL1}}"
[Validator.PPConfig]
	RequireOneBridgeInPPCertificate = "{{AggSender.RequireOneBridgeInPPCertificate}}"
[Validator.FEPConfig]
	SovereignRollupAddr = "{{AggSender.SovereignRollupAddr}}"
	RequireNoBlockGap = "{{AggSender.RequireNoFEPBlockGap}}"
	OpNodeURL = "{{OpNodeURL}}"
[Validator.AgglayerClient]
	Cached = true
	[Validator.AgglayerClient.ConfigurationCache]
		TTL = "5m"
		Capacity = 100
		SendCertificate = "passthrough"
		GetCertificateHeader = "cached"
		GetEpochConfiguration = "passthrough"
		GetLatestSettledCertificateHeader = "passthrough"
		GetLatestPendingCertificateHeader = "passthrough"
		GetNetworkInfo = "passthrough"
	[Validator.AgglayerClient.GRPC]
		URL = "{{AggSender.AgglayerClient.GRPC.URL}}"
		MinConnectTimeout = "{{AggSender.AgglayerClient.GRPC.MinConnectTimeout}}"
		RequestTimeout = "{{AggSender.AgglayerClient.GRPC.RequestTimeout}}"
		UseTLS = "{{AggSender.AgglayerClient.GRPC.UseTLS}}"
		MaxDecodingMessageSize = "{{AggSender.AgglayerClient.GRPC.MaxDecodingMessageSize}}"
		[Validator.AgglayerClient.GRPC.Retry]
			InitialBackoff = "{{AggSender.AgglayerClient.GRPC.Retry.InitialBackoff}}"
			MaxBackoff = "{{AggSender.AgglayerClient.GRPC.Retry.MaxBackoff}}"
			BackoffMultiplier = "{{AggSender.AgglayerClient.GRPC.Retry.BackoffMultiplier}}"
			MaxAttempts = "{{AggSender.AgglayerClient.GRPC.Retry.MaxAttempts}}"

[L1Multidownloader]
	Enabled = true
	DeveloperMode = false
	StoragePath = "{{PathRWData}}/l1_multidownloader.sqlite"
	BlockChunkSize = 10000
	MaxParallelBlockHeaderRetrieval = 30
	BlockFinality = "FinalizedBlock"
	WaitPeriodToCheckCatchUp = "10s"
	PeriodToCheckReorgs = "5s"
	# Delays between retries of a failing step (e.g. the RPC is down or rate limiting), exponential (x2) up to
	# 5m; the last one is reused and it resets on success. RetryMode = "backoff" (InitialBackoff,
	# BackoffMultiplier, MaxBackoff) is also supported. MaxRetries must be -1: it never gives up
	[L1Multidownloader.RetryAfterError]
		RetryMode = "delays"
		Delays = ["1s", "2s", "4s", "8s", "16s", "32s", "1m4s", "2m8s", "4m16s", "5m"]
		MaxRetries = -1

[L2Multidownloader]
	Enabled = false
	DeveloperMode = false
	StoragePath = "{{PathRWData}}/l2_multidownloader.sqlite"
	BlockChunkSize = 10000
	MaxParallelBlockHeaderRetrieval = 30
	BlockFinality = "LatestBlock"
	WaitPeriodToCheckCatchUp = "10s"
	PeriodToCheckReorgs = "5s"
	# Delays between retries of a failing step (e.g. the RPC is down or rate limiting), exponential (x2) up to
	# 5m; the last one is reused and it resets on success. RetryMode = "backoff" (InitialBackoff,
	# BackoffMultiplier, MaxBackoff) is also supported. MaxRetries must be -1: it never gives up
	[L2Multidownloader.RetryAfterError]
		RetryMode = "delays"
		Delays = ["1s", "2s", "4s", "8s", "16s", "32s", "1m4s", "2m8s", "4m16s", "5m"]
		MaxRetries = -1
`
