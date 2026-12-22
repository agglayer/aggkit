package config

import (
	"bytes"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"

	"github.com/agglayer/aggkit/aggkit/aggoracle"
	aggsendercfg "github.com/agglayer/aggkit/aggkit/aggsender/config"
	"github.com/agglayer/aggkit/aggkit/aggsender/prover"
	validator "github.com/agglayer/aggkit/aggkit/aggsender/validator"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	"github.com/agglayer/aggkit/aggkit/claimsync"
	"github.com/agglayer/aggkit/aggkit/common"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/l1infotreesync"
	"github.com/agglayer/aggkit/aggkit/l2gersync"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/multidownloader"
	"github.com/agglayer/aggkit/aggkit/pprof"
	"github.com/agglayer/aggkit/aggkit/prometheus"
	"github.com/agglayer/aggkit/aggkit/reorgdetector"
	"github.com/mitchellh/mapstructure"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/viper"
	"github.com/urfave/cli/v2"
)

const (
	// FlagCfg is the flag for cfg.
	FlagCfg = "cfg"
	// FlagComponents is the flag for components.
	FlagComponents = "components"
	// FlagSaveConfigPath is the flag to save the final configuration file
	FlagSaveConfigPath = "save-config-path"
	// FlagDisableDefaultConfigVars is the flag to force all variables to be set on config-files
	FlagDisableDefaultConfigVars = "disable-default-config-vars"
	// FlagAllowDeprecatedFields is the flag to allow deprecated fields
	FlagAllowDeprecatedFields = "allow-deprecated-fields"

	EnvVarPrefix       = "CDK"
	ConfigType         = "toml"
	SaveConfigFileName = "aggkit_config.toml"

	DefaultCreationFilePermissions = os.FileMode(0600)

	bridgeAddrSetOnWrongSection = "polygonBridgeAddr is deprecated. Use L1Config.BridgeAddr for L1 bridge configuration " +
		"and L2Config.BridgeAddr for L2 bridge configuration."
	l2URLHint                = "Use L2URL instead"
	bridgeMetadataAsHashHint = "BridgeMetaDataAsHash is deprecated, remove it from configuration " +
		"(bridge metadata is always stored as hash)"
	aggsenderAgglayerClientHint           = "Use AggSender.AgglayerClient instead"
	aggsenderAggkitProverClientHint       = "Use AggSender.AggkitProverClient instead"
	aggsenderAgglayerClientUseTLSHint     = "Use AggSender.AgglayerClient.UseTLS instead"
	aggsenderAggkitProverClientUseTLSHint = "Use AggSender.AggkitProverClient.UseTLS instead"
	aggsenderUseRequestTimeoutHint        = "Use AggSender.AggkitProverClient.RequestTimeout instead"
	aggchainProofGenUseRequestTimeoutHint = "Use AggchainProofGen.AggkitProverClient.RequestTimeout instead"
	translatorDeprecatedHint              = "Translator parameter is deprecated, remove it from configuration"
	isValidiumModeDeprecatedHint          = "IsValidiumMode parameter is deprecated, remove it from configuration"
	contractVersionsDeprecatedHint        = "ContractVersions parameter is deprecated, remove it from configuration"
	ethermanDeprecatedHint                = "Etherman config is deprecated, remove it from configuration"
	networkConfigDeprecatedHint           = "NetworkConfig is deprecated, use L1NetworkConfig instead"
	l1NetworkConfigUsePolTokenAddrHint    = "Use L1NetworkConfig.POLTokenAddr instead"
	l1NetworkConfigUseRollupAddrHint      = "Use L1NetworkConfig.RollupAddr instead"
	delayBetweenRetriesHint               = "AggSender.DelayBeetweenRetries is deprecated, " +
		"use AggSender.DelayBetweenRetries instead"
	aggOracleBlockFinalityDeprecated       = "AggOracle.BlockFinality is deprecated, remove it from configuration"
	lastGERSyncDeprecatedHint              = "LastGERSync is deprecated, use L2GERSync instead"
	lastGERSyncSyncModeDeprecatedHint      = "LastGERSync.SyncMode is deprecated, remove it from configuration"
	l1NetworkConfigURLDeprecatedHint       = "L1NetworkConfig.URL is deprecated, use L1NetworkConfig.RPC.URL instead"
	requireValidatorCallDeprecatedHint     = "RequireValidatorCall is deprecated, remove it from configuration"
	maxSubmitCertificateRateDeprecatedHint = "AggSender.MaxSubmitCertificateRate is deprecated, " +
		"remove it from configuration, instead use AggSender.AgglayerClient.APIRateLimits"
	networkIDDeprecatedHint      = "Common.NetworkID is deprecated, remove it from configuration"
	urlRPCL1DeprecatedHint       = "URLRPCL1 field is deprecated, remove it from configuration"
	aggsenderEpochPercentageHint = "AggSender.EpochNotificationPercentage moved to AggSender.TriggerEpochBased.EpochNotificationPercentage"            //nolint:lll
	restSectionDeprecatedHint    = "REST section is deprecated and ignored, split into PublicREST and AdminREST, update your configuration"            //nolint:lll
	rpcSectionDeprecatedHint     = "RPC section is no longer used: the JSON-RPC API was removed; its endpoints are served by PublicREST and AdminREST" //nolint:lll
	autoClaimRemovedHint         = "AutoClaim has been removed, delete the [AutoClaim] section from the configuration"                                 //nolint:lll
	// The old AggOracleCommittee (v1) is not supported anymore
	enableAggOracleCommitteeRemovedHint = "AggOracle.EnableAggOracleCommittee was removed together with the support of " +
		"the old AggOracleCommittee (v1), remove it from the configuration. Use AggOracle.Mode (direct, committee " +
		"or auto) and migrate the chain to an AggOracleCommittee v2 if it still uses a v1"
	// The top-level [L2RPC] variable was removed: its defaults are set directly on [Common.L2RPC]
	l2RPCVarRemovedHint = "the top-level [L2RPC] variable was removed and is ignored: " +
		"set the L2 RPC client on [Common.L2RPC] instead"
	// L1Config.BlocksChunkSize was a mandatory var; now it has a default on L1NetworkConfig
	l1ConfigBlocksChunkSizeRemovedHint = "L1Config.BlocksChunkSize is no longer used and is ignored: " +
		"set L1NetworkConfig.BlocksChunkSize instead"
	// L1Config.RollupManagerCreationBlock was a step between rollupManagerCreationBlockNumber and L1NetworkConfig
	l1ConfigRollupManagerCreationBlockRemovedHint = "L1Config.RollupManagerCreationBlock is no longer used and is " +
		"ignored: set rollupManagerCreationBlockNumber (or L1NetworkConfig.RollupManagerCreationBlock) instead"
)

type DeprecatedFieldsError struct {
	// key is the rule and the value is the field's name that matches the rule
	Fields map[DeprecatedField][]string
}

func NewErrDeprecatedFields() *DeprecatedFieldsError {
	return &DeprecatedFieldsError{
		Fields: make(map[DeprecatedField][]string),
	}
}

func (e *DeprecatedFieldsError) AddDeprecatedField(fieldName string, rule DeprecatedField) {
	e.Fields[rule] = append(e.Fields[rule], fieldName)
}

func (e *DeprecatedFieldsError) Error() string {
	res := "found deprecated fields:"
	for rule, matchingFields := range e.Fields {
		res += fmt.Sprintf("\n\t- %s: %s", strings.Join(matchingFields, ", "), rule.Reason)
	}
	return res
}

type DeprecatedField struct {
	// If the field name ends with a dot means that match a section
	FieldNamePattern string
	Reason           string
	// WarnOnly fields log a warning instead of failing the config load. Use it
	// for renames whose old section is still emitted by external tooling.
	WarnOnly bool
}

var (
	deprecatedFieldsOnConfig = []DeprecatedField{
		{
			FieldNamePattern: "AggOracle.EVMSender.URLRPCL2",
			Reason:           l2URLHint,
		},
		{
			FieldNamePattern: "polygonBridgeAddr",
			Reason:           bridgeAddrSetOnWrongSection,
		},
		{
			FieldNamePattern: "AggSender.URLRPCL2",
			Reason:           l2URLHint,
		},
		{
			FieldNamePattern: "AggSender.BridgeMetadataAsHash",
			Reason:           bridgeMetadataAsHashHint,
		},
		{
			FieldNamePattern: "AggSender.AggLayerURL",
			Reason:           aggsenderAgglayerClientHint,
		},
		{
			FieldNamePattern: "AggSender.AggchainProofURL",
			Reason:           aggsenderAggkitProverClientHint,
		},
		{
			FieldNamePattern: "AggchainProofGen.AggchainProofURL",
			Reason:           aggsenderAggkitProverClientHint,
		},
		{
			FieldNamePattern: "AggSender.UseAgglayerTLS",
			Reason:           aggsenderAgglayerClientUseTLSHint,
		},
		{
			FieldNamePattern: "AggSender.UseAggkitProverTLS",
			Reason:           aggsenderAggkitProverClientUseTLSHint,
		},
		{
			FieldNamePattern: "AggSender.GenerateAggchainProofTimeout",
			Reason:           aggsenderUseRequestTimeoutHint,
		},
		{
			FieldNamePattern: "AggchainProofGen.GenerateAggchainProofTimeout",
			Reason:           aggchainProofGenUseRequestTimeoutHint,
		},
		{
			FieldNamePattern: "Common.IsValidiumMode",
			Reason:           isValidiumModeDeprecatedHint,
		},
		{
			FieldNamePattern: "Common.ContractVersions",
			Reason:           contractVersionsDeprecatedHint,
		},
		{
			FieldNamePattern: "Common.Translator",
			Reason:           translatorDeprecatedHint,
		},
		{
			FieldNamePattern: "Etherman",
			Reason:           ethermanDeprecatedHint,
		},
		{
			FieldNamePattern: "NetworkConfig.L1.PolAddr",
			Reason:           l1NetworkConfigUsePolTokenAddrHint,
		},
		{
			FieldNamePattern: "NetworkConfig.L1.ZkEVMAddr",
			Reason:           l1NetworkConfigUseRollupAddrHint,
		},
		{
			FieldNamePattern: "NetworkConfig",
			Reason:           networkConfigDeprecatedHint,
		},
		{
			FieldNamePattern: "Aggsender.DelayBeetweenRetries",
			Reason:           delayBetweenRetriesHint,
		},
		{
			FieldNamePattern: "AggOracle.BlockFinality",
			Reason:           aggOracleBlockFinalityDeprecated,
		},
		{
			FieldNamePattern: "LastGERSync.SyncMode",
			Reason:           lastGERSyncSyncModeDeprecatedHint,
		},
		{
			FieldNamePattern: "LastGERSync",
			Reason:           lastGERSyncDeprecatedHint,
		},
		{
			FieldNamePattern: "L1NetworkConfig.URL",
			Reason:           l1NetworkConfigURLDeprecatedHint,
		},
		{
			FieldNamePattern: "AggSender.MaxSubmitCertificateRate",
			Reason:           maxSubmitCertificateRateDeprecatedHint,
		},
		{
			FieldNamePattern: "Aggsender.BlockFinality",
			Reason:           "aggsender use as finality BridgeL2Sync.BlockFinality",
		},
		{
			FieldNamePattern: "Aggsender.RequireValidatorCall",
			Reason:           requireValidatorCallDeprecatedHint,
		},
		{
			FieldNamePattern: "AggSender.KeepCertificatesHistory",
			Reason:           "field moved to AggSender.StorageRetainCertificatesPolicy.KeepCertificatesHistory",
		},
		{
			FieldNamePattern: "Common.NetworkID",
			Reason:           networkIDDeprecatedHint,
		},
		{
			FieldNamePattern: "Common.NetworkID",
			Reason:           networkIDDeprecatedHint,
		},
		{
			FieldNamePattern: "AggOracle.URLRPCL1",
			Reason:           urlRPCL1DeprecatedHint,
		},
		{
			FieldNamePattern: "L1InfoTreeSync.URLRPCL1",
			Reason:           urlRPCL1DeprecatedHint,
		},
		{
			FieldNamePattern: "AggSender.EpochNotificationPercentage",
			Reason:           aggsenderEpochPercentageHint,
		},
		{
			FieldNamePattern: "REST",
			Reason:           restSectionDeprecatedHint,
		},
		{
			FieldNamePattern: "RPC",
			Reason:           rpcSectionDeprecatedHint,
			WarnOnly:         true,
		},
		{
			FieldNamePattern: "AutoClaim",
			Reason:           autoClaimRemovedHint,
		},
		{
			// Only the top-level section: Common.L2RPC does not match it
			FieldNamePattern: "L2RPC",
			Reason:           l2RPCVarRemovedHint,
		},
		{
			FieldNamePattern: "L1Config.BlocksChunkSize",
			Reason:           l1ConfigBlocksChunkSizeRemovedHint,
		},
		{
			FieldNamePattern: "L1Config.RollupManagerCreationBlock",
			Reason:           l1ConfigRollupManagerCreationBlockRemovedHint,
		},
		{
			// Only a warning: it was false (the default) in many configurations, and the tooling that generates them
			// still emits it. A chain that still has an AggOracleCommittee v1 is detected and refused by the AggOracle
			FieldNamePattern: "AggOracle.EnableAggOracleCommittee",
			Reason:           enableAggOracleCommitteeRemovedHint,
			WarnOnly:         true,
		},
	}
)

/*
Config represents the configuration of the entire Aggkit Node
The file is [TOML format]

[TOML format]: https://en.wikipedia.org/wiki/TOML
*/
type Config struct {
	// Configure Log level for all the services, allow also to store the logs in a file
	Log log.Config

	// Common Config that affects all the services
	Common ethermanconfig.CommonConfig

	// L1NetworkConfig represents the L1 network config and contains RPC URL alongside L1 contract addresses.
	L1NetworkConfig ethermanconfig.L1NetworkConfig

	// L2NetworkConfig holds configuration specific to the L2 network.
	L2NetworkConfig ethermanconfig.L2NetworkConfig

	// PublicREST contains the configuration for the public-facing REST API server.
	PublicREST common.RESTConfig

	// AdminREST contains the configuration for the admin REST API server.
	AdminREST common.RESTConfig

	// Configuration of the reorg detector service to be used for the L1
	ReorgDetectorL1 reorgdetector.Config

	// Configuration of the reorg detector service to be used for the L2
	ReorgDetectorL2 reorgdetector.Config

	// Configuration of the aggOracle service
	AggOracle aggoracle.Config

	// Configuration of the L1 Info Treee Sync service
	L1InfoTreeSync l1infotreesync.Config

	// BridgeL1Sync is the configuration for the synchronizer of the bridge of the L1
	BridgeL1Sync bridgesync.Config
	// ClaimL1Sync is the configuration for the synchronizer of the claims of the L1
	ClaimL1Sync claimsync.ConfigStandalone

	// BridgeL2Sync is the configuration for the synchronizer of the bridge of the L2
	BridgeL2Sync bridgesync.Config
	// ClaimL2Sync is the configuration for the synchronizer of the claims of the L2
	ClaimL2Sync claimsync.ConfigStandalone

	// L2GERSync is the config for the synchronizer in charge of syncing the GER injected on L2.
	// Needed for the bridge service (RPC)
	L2GERSync l2gersync.Config

	// AggSender is the configuration of the agg sender service
	AggSender aggsendercfg.Config

	// Prometheus is the configuration of the prometheus service
	Prometheus prometheus.Config

	// AggchainProofGen is the configuration of the Aggchain Proof Generation Tool
	AggchainProofGen prover.Config

	// Profiling is the configuration of the profiling service
	Profiling pprof.Config

	// Validator is the configuration of the aggsender validator service
	Validator validator.Config

	// L1Multidownloader is the configuration of the multidownloader service for L1
	L1Multidownloader multidownloader.Config

	// L2Multidownloader is the configuration of the multidownloader service for L2
	L2Multidownloader multidownloader.Config
}

// Load loads the configuration
func Load(ctx *cli.Context) (*Config, error) {
	configFilePath := ctx.StringSlice(FlagCfg)
	filesData, err := readFiles(configFilePath)
	if err != nil {
		return nil, fmt.Errorf("error reading files:  Err:%w", err)
	}
	saveConfigPath := ctx.String(FlagSaveConfigPath)
	defaultConfigVars := !ctx.Bool(FlagDisableDefaultConfigVars)
	allowDeprecatedFields := ctx.Bool(FlagAllowDeprecatedFields)
	return LoadFile(filesData, saveConfigPath, defaultConfigVars, allowDeprecatedFields)
}

// ReadFiles reads the given config files, converting the non-TOML ones (e.g. JSON) to TOML.
func ReadFiles(files []string) ([]FileData, error) {
	return readFiles(files)
}

func readFiles(files []string) ([]FileData, error) {
	result := make([]FileData, 0, len(files))
	for _, file := range files {
		fileContent, err := readFileToString(file)
		if err != nil {
			return nil, fmt.Errorf("error reading file content: %s. Err:%w", file, err)
		}
		fileExtension := getFileExtension(file)
		if fileExtension != ConfigType {
			fileContent, err = convertFileToToml(fileContent, fileExtension)
			if err != nil {
				return nil, fmt.Errorf("error converting file: %s from %s to TOML. Err:%w", file, fileExtension, err)
			}
		}
		result = append(result, FileData{Name: file, Content: fileContent})
	}
	return result, nil
}

func getFileExtension(fileName string) string {
	return fileName[strings.LastIndex(fileName, ".")+1:]
}

// Load loads the configuration
func LoadFileFromString(configFileData string, configType string) (*Config, error) {
	cfg := &Config{}
	err := loadString(cfg, configFileData, configType, true, EnvVarPrefix)
	if err != nil {
		return cfg, err
	}
	return cfg, nil
}

// Checksum returns a hex-encoded FNV-1a checksum of the fully-resolved configuration (public and
// private alike), marshaled to TOML the same way it's written to disk by SaveConfigToFile. It's
// not cryptographically secure — it's not meant to be, just a fast, dependency-free fingerprint —
// so it must never be used to detect tampering, only incidental change.
//
// It's reported as InternalConfigChecksum on the bridge service's public config endpoint, where it
// lets an operator with access to the full config detect any change to it, even one that isn't
// exposed on that endpoint. To detect changes limited to the fields actually exposed there, see
// bridgeservice/types.PublicConfigResponse.PublicChecksum instead.
func (cfg *Config) Checksum() (string, error) {
	marshaled, err := toml.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("failed to marshal config for checksum: %w", err)
	}
	h := fnv.New64a()
	h.Write(marshaled) // hash.Hash.Write never returns an error
	return fmt.Sprintf("%016x", h.Sum64()), nil
}

func SaveConfigToFile(cfg *Config, saveConfigPath string) error {
	marshaled, err := toml.Marshal(cfg)
	if err != nil {
		log.Errorf("Can't marshal config to toml. Err: %w", err)
		return err
	}
	return SaveDataToFile(saveConfigPath, "final config file", marshaled)
}

func SaveDataToFile(fullPath, reason string, data []byte) error {
	log.Infof("Writing %s to: %s", reason, fullPath)
	err := os.WriteFile(fullPath, data, DefaultCreationFilePermissions)
	if err != nil {
		err = fmt.Errorf("error writing %s to file %s. Err: %w", reason, fullPath, err)
		log.Error(err)
		return err
	}
	return nil
}

// Load loads the configuration
func LoadFile(files []FileData, saveConfigPath string,
	setDefaultVars bool, allowDeprecatedFields bool) (*Config, error) {
	log.Infof("Loading configuration: saveConfigPath: %s, setDefaultVars: %t, allowDeprecatedFields: %t",
		saveConfigPath, setDefaultVars, allowDeprecatedFields)
	fileData := make([]FileData, 0)
	if setDefaultVars {
		log.Info("Setting default vars")
		fileData = append(fileData, FileData{Name: "default_mandatory_vars", Content: DefaultMandatoryVars})
	}
	fileData = append(fileData, FileData{Name: "default_vars", Content: DefaultVars})
	fileData = append(fileData, FileData{Name: "default_values", Content: DefaultValues})
	fileData = append(fileData, files...)

	merger := NewConfigRender(fileData, EnvVarPrefix)

	renderedCfg, err := merger.Render()
	if err != nil {
		return nil, err
	}
	if saveConfigPath != "" {
		fullPath := filepath.Join(saveConfigPath, fmt.Sprintf("%s.merged", SaveConfigFileName))
		err = SaveDataToFile(fullPath, "merged config file", []byte(renderedCfg))
		if err != nil {
			return nil, err
		}
	}
	cfg, err := LoadFileFromString(renderedCfg, ConfigType)
	// If allowDeprecatedFields is true, we ignore the deprecated fields
	if err != nil && allowDeprecatedFields {
		var customErr *DeprecatedFieldsError
		if errors.As(err, &customErr) {
			log.Warnf("detected deprecated fields: %s", err.Error())
			err = nil
		}
	}

	if err != nil {
		return nil, err
	}
	if saveConfigPath != "" {
		fullPath := saveConfigPath + "/" + SaveConfigFileName
		err = SaveConfigToFile(cfg, fullPath)
		if err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// Load loads the configuration
func loadString(cfg *Config, configData string, configType string,
	allowEnvVars bool, envPrefix string) error {
	viper.SetConfigType(configType)
	if allowEnvVars {
		replacer := strings.NewReplacer(".", "_")
		viper.SetEnvKeyReplacer(replacer)
		viper.SetEnvPrefix(envPrefix)
		viper.AutomaticEnv()
	}
	err := viper.ReadConfig(bytes.NewBuffer([]byte(configData)))
	if err != nil {
		return err
	}
	decodeHooks := []viper.DecoderConfigOption{
		// this allows arrays to be decoded from env var separated by ",", example: MY_VAR="value1,value2,value3"
		viper.DecodeHook(mapstructure.ComposeDecodeHookFunc(
			mapstructure.TextUnmarshallerHookFunc(),
			mapstructure.StringToSliceHookFunc(","),
		)),
	}

	err = viper.Unmarshal(&cfg, decodeHooks...)
	if err != nil {
		return err
	}
	configKeys := viper.AllKeys()
	err = checkDeprecatedFields(configKeys)
	if err != nil {
		return err
	}
	return nil
}

func checkDeprecatedFields(keysOnConfig []string) error {
	return CheckDeprecatedFields(keysOnConfig, deprecatedFieldsOnConfig)
}

// DefaultDeprecatedFields returns a copy of the deprecated-fields rules used by aggkit.
func DefaultDeprecatedFields() []DeprecatedField {
	return append([]DeprecatedField(nil), deprecatedFieldsOnConfig...)
}

// CheckDeprecatedFields checks the config keys against the given rules. WarnOnly rules are
// logged; for the rest it returns a *DeprecatedFieldsError listing the matching keys.
func CheckDeprecatedFields(keysOnConfig []string, rules []DeprecatedField) error {
	err := NewErrDeprecatedFields()
	warned := make(map[string]struct{})
	for _, key := range keysOnConfig {
		forbbidenInfo := getDeprecatedField(key, rules)
		if forbbidenInfo == nil {
			continue
		}
		if forbbidenInfo.WarnOnly {
			if _, ok := warned[forbbidenInfo.Reason]; !ok {
				warned[forbbidenInfo.Reason] = struct{}{}
				log.Warnf("deprecated config field %s: %s", key, forbbidenInfo.Reason)
			}
			continue
		}
		err.AddDeprecatedField(key, *forbbidenInfo)
	}
	if len(err.Fields) > 0 {
		return err
	}
	return nil
}

func getDeprecatedField(fieldName string, rules []DeprecatedField) *DeprecatedField {
	field := strings.ToLower(fieldName)
	for _, deprecatedField := range rules {
		pattern := strings.ToLower(deprecatedField.FieldNamePattern)

		// Exact match
		if pattern == field {
			return &deprecatedField
		}

		// Prefix match if the pattern represents a section
		if strings.HasSuffix(pattern, ".") {
			if strings.HasPrefix(field, pattern) {
				return &deprecatedField
			}
		} else {
			// If it's a section, match everything under it
			if strings.HasPrefix(field, pattern+".") {
				return &deprecatedField
			}
		}
	}
	return nil
}
