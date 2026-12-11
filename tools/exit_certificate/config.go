package exit_certificate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/agglayer/aggkit/agglayer"
	aggkitgrpc "github.com/agglayer/aggkit/grpc"
	"github.com/agglayer/aggkit/tools/exit_certificate/runarchive"
	aggkittypes "github.com/agglayer/aggkit/types"
	signertypes "github.com/agglayer/go_signer/signer/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/pelletier/go-toml/v2"
)

// Options holds tuning parameters for RPC parallelism and output.
type Options struct {
	BlockRange       int    `json:"blockRange"`
	ConcurrencyLimit int    `json:"concurrencyLimit"`
	RPCBatchSize     int    `json:"rpcBatchSize"`
	RPCDelayMs       int    `json:"rpcDelayMs"`
	OutputDir        string `json:"outputDir"`
	L1StartBlock     uint64 `json:"l1StartBlock"`
	// L1EndBlock is an optional L1 cutoff block for the L1 reads. When set (>0), Step E scans L1 for
	// unclaimed deposits only up to this block (and filters the bridge service cross-check
	// accordingly) and Step I starts its backward UpdateL1InfoTreeV2 scan from it, so L1 deposits
	// submitted after the L2 snapshot cannot block the pipeline (AET-03). Pick a block at or after
	// the moment the sequencer was stopped. 0 (the default) means no cutoff: the current latest L1
	// block is used (previous behaviour).
	L1EndBlock       uint64 `json:"l1EndBlock"`
	L2StartBlock     uint64 `json:"l2StartBlock"`
	AgglayerAdminURL string `json:"agglayerAdminURL"`
	// AgglayerAdminToken is an optional Bearer token for authenticating requests to agglayerAdminURL.
	// Required when the admin endpoint is protected by Google Cloud IAP.
	// Obtain it with: gcloud auth print-identity-token --impersonate-service-account=<SA>
	// --audiences=<AUDIENCE> --include-email
	AgglayerAdminToken string                `json:"agglayerAdminToken"`
	AgglayerClient     agglayer.ClientConfig `json:"agglayerClient"`
	// UseAgglayerAdminToStepFCheck, when true (the default), runs Step F: it queries the agglayer
	// admin API (admin_getTokenBalance) and verifies the per-token balances against the certificate
	// and LBT. When false, Step F is skipped entirely (no agglayer admin query, no balance check).
	UseAgglayerAdminToStepFCheck bool `json:"useAgglayerAdminToStepFCheck"`
	// IgnoreGenesisBalance, when true, suppresses the abort that fires when any EOA or contract has a
	// non-zero ETH balance at block 0 (a genesis preload that would inflate the exit certificate
	// totals): the check still runs and warns, but the run continues. Defaults to false (abort); set
	// to true only for Kurtosis or test environments.
	IgnoreGenesisBalance bool `json:"ignoreGenesisBalance"`
	// NativeSCLockedFromContracts, when true (the default), computes the native-token SC-locked value
	// in Step C from the actual ETH balances held by contract accounts (summed, excluding the L2
	// bridge) rather than from LBT − EOA_accumulated. That formula underflows on chains with a native
	// genesis premint, clamping to 0 and silently dropping contract-held ETH. Set to false to fall
	// back to the LBT − EOA derivation for the native token.
	NativeSCLockedFromContracts bool `json:"nativeSCLockedFromContracts"`
	// SkipSCLockedValue, when true, excludes the SC-locked funds from the certificate: Step D does not
	// create the per-token bridge exits that send each PendingSCLockedBalance (Step C) to exitAddress —
	// those funds are intentionally left behind. exitAddress is then no longer required. Step C still
	// runs (its output records what is left behind), and Step F discounts the omitted per-token amounts
	// from the LBT/agglayer budgets so the balance check still requires strict equality. Holder-bridge
	// exits (vault redistribution to real holders) are unaffected. Defaults to false.
	SkipSCLockedValue bool `json:"skipSCLockedValue"`
	// IgnoreBalanceMismatch suppresses the error returned by Step F when token balances
	// do not match. Set to true only when investigating discrepancies without blocking the pipeline.
	IgnoreBalanceMismatch bool `json:"ignoreBalanceMismatch"`
	// IgnoreUnclaimed skips adding unclaimed L1→L2 deposits to the certificate in Step E.
	// The step still detects and warns about any unclaimed deposits, but the certificate is left unchanged.
	IgnoreUnclaimed bool `json:"ignoreUnclaimed"`
	// PendingClaimMessages, when true, makes Step PENDING_CLAIMS also list the unclaimed L2→L1 message
	// bridges (leaf_type=1, claimed with claimMessage) emitted before the certificate, along with the
	// assets. Defaults to false: assets only, as in the first mainnet run. The --pending-claim-messages
	// CLI flag overrides it.
	PendingClaimMessages bool `json:"pendingClaimMessages"`
	// ExtraERC20Contracts is an optional list of ERC-20 contract addresses whose token holders
	// are decomposed in Step B3. Step A includes these contracts in its Transfer-log scan so even
	// passive holders (no ETH/nonce/code) are discovered; Step B3 then queries each contract with
	// balanceOf for every EOA address collected in Step A.
	ExtraERC20Contracts []common.Address `json:"extraErc20Contracts,omitempty"`
	// BridgeServiceURL is the base URL of the bridge service REST API.
	// When set, Step E queries the bridge service for pending bridges targeting this L2 and returns an
	// error if any unclaimed deposits are found.
	// Aggkit example:  "http://127.0.0.1:32970"
	// zkevm example:   "http://127.0.0.1:33019"
	BridgeServiceURL string `json:"bridgeServiceURL"`
	// BridgeServiceType selects the bridge service API flavour: "aggkit" (default) or "zkevm".
	BridgeServiceType string `json:"bridgeServiceType"`
	// IgnoreUnsupportedL2Events, when true, makes the Step G lite syncer log a warning
	// and continue instead of aborting when it sees an L2 event that would invalidate a
	// BridgeEvent-only reconstruction (SetSovereignTokenAddress, MigrateLegacyToken,
	// RemoveLegacySovereignTokenAddress, BackwardLET, ForwardLET). The computed NewLocalExitRoot may
	// then be incorrect; enable only to inspect such a chain knowingly. Defaults to false.
	IgnoreUnsupportedL2Events bool `json:"ignoreUnsupportedL2Events"`
	// IgnoreLERMismatch, when true, downgrades the AET-11 unsettled-bridge-exits
	// verification — Step CHECK check 9, the Step 0 guard and Step H's LER cross-check — from an
	// abort to a warning: the pipeline proceeds even when the L2 bridge's LER at the target block
	// does not match the agglayer's settled LER. The resulting certificate chains from a
	// PrevLocalExitRoot that does not cover every emitted bridge exit, so the agglayer will most
	// likely reject it — enable only to inspect such a snapshot knowingly. It does not affect
	// Step H's pending-certificate guard. Defaults to false. Rejected with DeltaMode: a delta chains on
	// PreviousRun by construction, so ignoring a mismatch would only yield a certificate that cannot chain.
	IgnoreLERMismatch bool `json:"ignoreLERMismatch"`
	// VerifyNewLocalExitRootUsingShadowFork, when true (the default), makes Step G2 spin up the Anvil
	// shadow-fork, replay every bridge exit against the real bridge contract, and verify the computed
	// NewLocalExitRoot against the contract's getRoot(). When false, Step G2 computes the
	// NewLocalExitRoot purely off-chain from the lite exit tree (Step G1's genesis→fork bridges plus
	// the certificate's bridge exits) without launching Anvil — much faster, but it trusts the
	// off-chain leaf encoding (notably each exit's metadata) rather than verifying it on-chain.
	VerifyNewLocalExitRootUsingShadowFork bool `json:"verifyNewLocalExitRootUsingShadowFork"`
	// CapMode selects how bridge exits are trimmed when Step F needs to cap a certificate whose token
	// totals exceed the allowed budget. "none" (the default) forbids capping entirely: if any exit
	// would have to be trimmed, Step F fails instead. "amount" allocates each token's budget to its
	// smallest-amount exits first, so the largest holders are the first to be capped/dropped once the
	// budget runs out. "appearance" allocates to its exits in the order they appear, capping/dropping
	// the ones that no longer fit. In both trimming modes the surviving exits are emitted in their
	// original order.
	CapMode string `json:"capMode"`
	// GenesisPrefundETHWei is an optional amount of native token (in Wei, as a decimal string) that was
	// pre-funded at genesis. Those funds sit in accounts — and therefore in the certificate's bridge
	// exits — without a matching agglayer deposit, so Step F subtracts this value from the native-token
	// certificate sum before comparing it against the agglayer balance and the LBT (which only count
	// genuinely bridged funds), logging the certificate total, the pre-fund and the difference. The
	// pre-fund has no agglayer collateral and can never be bridged out: even when the checks match,
	// Step F produces a capped certificate trimming the native exits to min(agglayer, LBT) — this
	// requires a trimming CapMode ("amount" or "appearance"; the default "none" fails instead). The
	// Step 0 LBT and Step C SC-locked totals are untouched. Step B verifies the declared value against
	// the detected genesis ETH preload total. Empty means 0. Typical testnet value:
	// 100000 ETH = "100000000000000000000000".
	GenesisPrefundETHWei string `json:"genesisPrefundETHWei"`
	// DeltaMode, when true, makes the tool build a certificate that only carries NEW bridge exits
	// (options.deltaExitsFile) chained on top of the previous run (options.previousRun) instead of
	// scanning the L2: the L2 scan steps are skipped and the tree of the previous run is continued.
	// Defaults to false (full pipeline).
	DeltaMode bool `json:"deltaMode"`
	// PreviousRun is the output directory of the previous (settled) run the delta certificate is chained
	// on. Required with DeltaMode. Relative paths resolve from the config file directory. It can also be
	// the archive of that run (gs://<bucket>/<prefix>, uploaded by --step upload): the files a delta needs
	// are then downloaded into ArchiveCacheDir and verified against the archive manifest.
	PreviousRun string `json:"previousRun"`
	// DryRun is set by the --dry-run CLI flag (never read from the config file): the steps make no remote
	// write. Step UPLOAD plans the upload without creating any object nor touching the output dir, and Step
	// SUBMIT fails with ErrDryRun instead of sending the certificate. Reads still happen.
	DryRun bool `json:"-"`
	// Permissive is set by the --permissive CLI flag (never read from the config file): the explicit opt-in
	// to go ahead past a safety check that is knowingly skipped. For now it only affects the delta Step F:
	// with UseAgglayerAdminToStepFCheck=false the agglayer balance check is skipped instead of failing. It
	// never disables a check that is enabled.
	Permissive bool `json:"-"`
	// PreviousRunArchive / PreviousRunArchiveManifestSHA256 are set at run time when PreviousRun was an
	// archive URI: the URI and the SHA-256 of its manifest (recorded in the delta manifest).
	PreviousRunArchive               string `json:"-"`
	PreviousRunArchiveManifestSHA256 string `json:"-"`
	// ArchiveURI is the archive base --step upload uses, gs://<bucket>/<prefix> (e.g.
	// gs://polygonlabs-zkevm-prod-let-archive/runs): the run goes to <ArchiveURI>/<networkID>/<height>,
	// zero-padded, from the certificate it settled. Optional; only the upload step needs it.
	// A local directory with the same layout (an absolute path or file://, e.g. the bucket mounted read-only)
	// is accepted only for the exit_certificate_claimer to read; a run whose steps include upload refuses it
	// before any step.
	ArchiveURI string `json:"archiveURI"`
	// ArchiveCacheDir is the base directory archived runs are downloaded into (one subdirectory per
	// bucket/prefix). Defaults to "archive-cache" next to OutputDir. Relative paths resolve from the
	// config file directory.
	ArchiveCacheDir string `json:"archiveCacheDir"`
	// ArchiveMetaFiles are extra files that document the run (the config, notes, the inputs it was built
	// from...) that --step upload archives with the run: it copies them, as they are, into
	// <OutputDir>/metafiles/<basename> right before uploading, and they are stored zstd-compressed like every
	// other file of the run. Basenames must be unique. Relative paths resolve from the config file directory.
	// Never list files holding secrets.
	ArchiveMetaFiles []string `json:"archiveMetaFiles"`
	// DeltaExitsFile is the JSON file with the new bridge exits (see DeltaExitsFile). Required with
	// DeltaMode. Relative paths resolve from the config file directory.
	DeltaExitsFile string `json:"deltaExitsFile"`
	// RecoveriesPath is the input of the delta-mode step `recoveries`: the recovery-verify.json of one case
	// verified by the zkevm-proof-of-ownership-kit, as the file itself (any name) or as the directory that holds
	// it (only <dir>/recovery-verify.json is read, no recursion). Optional; only the recoveries step needs it.
	// Relative paths resolve from the config file directory.
	RecoveriesPath string `json:"recoveriesPath"`
	// AllowDeltaExitsWithoutLedger lets the delta-mode Step G2 run when no recoveries-applied.json (the ledger
	// --step recoveries writes) is found next to DeltaExitsFile or in <OutputDir>/recoveries: the delta exits
	// are then not cross-checked against a ledger. Only for a delta exits file written by hand. Default false.
	AllowDeltaExitsWithoutLedger bool `json:"allowDeltaExitsWithoutLedger"`
}

// Cap modes for Options.CapMode (how Step F trims exits when capping a certificate).
const (
	// CapModeNone forbids capping: Step F fails if any bridge exit would have to be trimmed.
	CapModeNone = "none"
	// CapModeByAppearance allocates each token's cap budget to its exits in appearance order.
	CapModeByAppearance = "appearance"
	// CapModeByAmount allocates each token's cap budget to its smallest-amount exits first, so the
	// largest-amount exits are the first to be capped/dropped.
	CapModeByAmount = "amount"
)

// Config holds all parameters required by the exit certificate tool.
type Config struct {
	L2RPCURL            string                          `json:"l2RpcUrl"`
	L1RPCURL            string                          `json:"l1RpcUrl"`
	L2BridgeAddress     common.Address                  `json:"l2BridgeAddress"`
	L1BridgeAddress     common.Address                  `json:"l1BridgeAddress"`
	L2NetworkID         uint32                          `json:"l2NetworkId"`
	TargetBlock         aggkittypes.BlockNumberFinality `json:"targetBlock"`
	ExitAddress         common.Address                  `json:"exitAddress"`
	DestinationNetwork  uint32                          `json:"destinationNetwork"`
	SovereignRollupAddr common.Address                  `json:"sovereignRollupAddr"`
	// L1GlobalExitRootAddress is the address of the PolygonZkEVMGlobalExitRootV2 contract on L1.
	// Required for Step I to fetch the L1InfoTreeLeafCount from UpdateL1InfoTreeV2 events.
	L1GlobalExitRootAddress common.Address `json:"l1GlobalExitRootAddress"`
	// RollupManagerAddress is the optional address of the PolygonRollupManager (AgglayerManager)
	// contract on L1. Used by Step WAIT to confirm the certificate was settled on L1 by scanning for
	// the VerifyBatchesTrustedAggregator event matching the rollupID and the certificate's exit root.
	// When unset it is resolved on-chain from SovereignRollupAddr.rollupManager() (PolygonConsensusBase).
	RollupManagerAddress common.Address           `json:"rollupManagerAddress"`
	Options              Options                  `json:"options"`
	SignerConfig         signertypes.SignerConfig `json:"-"`

	// ConfigPath is the path the config was loaded from, and ConfigSHA256 is the
	// hex sha256 of the exact on-disk bytes that produced this Config. Both are set
	// by LoadConfig and used by the startup traceability banner. Not serialized.
	ConfigPath   string `json:"-"`
	ConfigSHA256 string `json:"-"`
}

const (
	defaultBlockRange       = 5000
	defaultConcurrencyLimit = 20
	defaultRPCBatchSize     = 200
)

var defaultOptions = Options{
	BlockRange:                            defaultBlockRange,
	ConcurrencyLimit:                      defaultConcurrencyLimit,
	RPCBatchSize:                          defaultRPCBatchSize,
	RPCDelayMs:                            0,
	OutputDir:                             "output",
	L1StartBlock:                          0,
	L2StartBlock:                          0,
	UseAgglayerAdminToStepFCheck:          true,
	VerifyNewLocalExitRootUsingShadowFork: true,
	CapMode:                               CapModeNone,
	NativeSCLockedFromContracts:           true,
	// IgnoreGenesisBalance defaults to false (do abort on a genesis preload).
}

// LoadConfig reads and validates the config file. The format is selected by file extension:
// ".toml" is parsed as TOML, anything else (".json" or no extension) as JSON.
func LoadConfig(configPath string) (*Config, error) {
	raw, rawBytes, err := readRawConfig(configPath)
	if err != nil {
		return nil, err
	}
	if err := validateRawConfig(raw); err != nil {
		return nil, err
	}
	cfg, err := buildConfig(raw, filepath.Dir(configPath))
	if err != nil {
		return nil, err
	}
	cfg.ConfigPath = configPath
	cfg.ConfigSHA256 = fmt.Sprintf("%x", sha256.Sum256(rawBytes))
	return cfg, nil
}

// readRawConfig reads the config file at configPath, normalizing TOML to JSON so a single code path
// handles both formats (including the signerConfig json.RawMessage and agglayerClient custom JSON
// unmarshalling), then unmarshals it into a rawConfig. It also returns the original on-disk bytes
// (before any TOML→JSON normalization) so callers can hash the exact file content that was loaded.
func readRawConfig(configPath string) (*rawConfig, []byte, error) {
	rawBytes, err := os.ReadFile(configPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read config file %s: %w", configPath, err)
	}

	data := rawBytes
	if strings.EqualFold(filepath.Ext(configPath), ".toml") {
		data, err = tomlToJSON(rawBytes)
		if err != nil {
			return nil, nil, fmt.Errorf("parse config TOML %s: %w", configPath, err)
		}
	}

	var raw rawConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, nil, fmt.Errorf("parse config JSON: %w", err)
	}
	return &raw, rawBytes, nil
}

// validateRawConfig checks the required parameters and the exitAddress format/value.
func validateRawConfig(raw *rawConfig) error {
	if raw.L2RPCURL == "" {
		return fmt.Errorf("missing required parameter: l2RpcUrl")
	}
	if raw.L2BridgeAddress == "" {
		return fmt.Errorf("missing required parameter: l2BridgeAddress")
	}
	// exitAddress only receives the SC-locked funds (Step D), so with skipSCLockedValue enabled it is
	// no longer required (nor meaningful): the presence and zero-address checks are skipped. The hex
	// format check still runs on any non-empty value to catch typos early.
	// The delta mode builds no SC-locked exits either (it only carries the exits of the delta file).
	deltaMode := deltaModeEnabled(raw.Options)
	if err := validateDeltaOptions(raw.Options, deltaMode); err != nil {
		return err
	}
	skipSCLocked := skipSCLockedValueEnabled(raw.Options) || deltaMode
	if raw.ExitAddress == "" && !skipSCLocked {
		return fmt.Errorf("missing required parameter: exitAddress " +
			"(only optional with options.skipSCLockedValue=true)")
	}
	// Validate the hex format explicitly: common.HexToAddress silently returns the zero address on
	// any malformed input, so without this check a typo would surface as the (misleading) zero-address
	// error below instead of pointing at the real problem.
	if raw.ExitAddress != "" && !common.IsHexAddress(raw.ExitAddress) {
		return fmt.Errorf("invalid exitAddress %q: not a valid hex address", raw.ExitAddress)
	}
	if !skipSCLocked && common.HexToAddress(raw.ExitAddress) == (common.Address{}) {
		return fmt.Errorf("invalid exitAddress: the zero address (0x00...00) is not allowed; " +
			"set an address whose private key you control so the SC-locked funds can be recovered")
	}
	if raw.Options != nil && raw.Options.ArchiveURI != "" {
		// A local directory is accepted here for the exit_certificate_claimer, which reads its archive from this
		// option; Run refuses it when the steps include upload (checkUploadArchiveURI).
		if _, err := runarchive.ParseLocation(raw.Options.ArchiveURI); err != nil {
			return fmt.Errorf("invalid options.archiveURI: %w", err)
		}
	}
	if raw.Options != nil {
		if err := validateArchiveMetaFiles(raw.Options.ArchiveMetaFiles); err != nil {
			return err
		}
	}
	// capMode, when set, must be one of the known modes.
	if raw.Options != nil && raw.Options.CapMode != "" &&
		raw.Options.CapMode != CapModeNone &&
		raw.Options.CapMode != CapModeByAppearance && raw.Options.CapMode != CapModeByAmount {
		return fmt.Errorf("invalid options.capMode %q: must be %q, %q or %q",
			raw.Options.CapMode, CapModeNone, CapModeByAppearance, CapModeByAmount)
	}
	// genesisPrefundETHWei, when set, must be a non-negative base-10 integer (Wei).
	if raw.Options != nil && raw.Options.GenesisPrefundETHWei != "" {
		v, ok := new(big.Int).SetString(raw.Options.GenesisPrefundETHWei, decimalBase)
		if !ok {
			return fmt.Errorf("invalid options.genesisPrefundETHWei %q: must be a base-10 integer amount in Wei",
				raw.Options.GenesisPrefundETHWei)
		}
		if v.Sign() < 0 {
			return fmt.Errorf("invalid options.genesisPrefundETHWei %q: must not be negative",
				raw.Options.GenesisPrefundETHWei)
		}
	}
	// Step F (the agglayer admin balance check) needs agglayerAdminURL. When the check is enabled
	// (useAgglayerAdminToStepFCheck, default true), the URL must be set; otherwise set the flag to
	// false to skip Step F entirely.
	if useAgglayerAdminToStepFCheckEnabled(raw.Options) &&
		(raw.Options == nil || raw.Options.AgglayerAdminURL == "") {
		return fmt.Errorf("options.agglayerAdminURL is required when options.useAgglayerAdminToStepFCheck " +
			"is true (the default); set agglayerAdminURL, or set useAgglayerAdminToStepFCheck=false to skip Step F")
	}
	return nil
}

// deltaModeEnabled reports the effective value of options.deltaMode (false when absent).
func deltaModeEnabled(raw *rawOpts) bool {
	return raw != nil && raw.DeltaMode != nil && *raw.DeltaMode
}

// validateDeltaOptions checks the delta-mode options: with deltaMode enabled previousRun and
// deltaExitsFile are required; without it they would be silently ignored, so setting them is an error.
func validateDeltaOptions(raw *rawOpts, deltaMode bool) error {
	if raw == nil {
		return nil
	}
	if !deltaMode {
		if raw.PreviousRun != "" || raw.DeltaExitsFile != "" || raw.RecoveriesPath != "" ||
			raw.AllowDeltaExitsWithoutLedger != nil {
			return fmt.Errorf("options.previousRun / options.deltaExitsFile / options.recoveriesPath / " +
				"options.allowDeltaExitsWithoutLedger are only valid with options.deltaMode=true")
		}
		return nil
	}
	if raw.PreviousRun == "" {
		return fmt.Errorf("missing required parameter: options.previousRun (required by options.deltaMode)")
	}
	if runarchive.IsURI(raw.PreviousRun) {
		if _, err := runarchive.ParseURI(raw.PreviousRun); err != nil {
			return fmt.Errorf("invalid options.previousRun: %w", err)
		}
	}
	if raw.DeltaExitsFile == "" {
		return fmt.Errorf("missing required parameter: options.deltaExitsFile (required by options.deltaMode)")
	}
	// A delta chains on the previous certificate by construction (prev_local_exit_root and height come from
	// it), so ignoring the settled-LER/height mismatch would only yield a certificate that cannot chain.
	if raw.IgnoreLERMismatch != nil && *raw.IgnoreLERMismatch {
		return fmt.Errorf("options.ignoreLERMismatch is not supported with options.deltaMode: the delta is " +
			"chained on options.previousRun, so a mismatch with the agglayer's settled certificate cannot be ignored " +
			"(point options.previousRun at the latest settled run instead)")
	}
	return nil
}

// skipSCLockedValueEnabled reports the effective value of options.skipSCLockedValue, mirroring the
// default applied by mergeOptions: it is false when the option is absent (nil rawOpts or unset
// tri-state flag) and otherwise takes the explicit value.
func skipSCLockedValueEnabled(raw *rawOpts) bool {
	if raw == nil || raw.SkipSCLockedValue == nil {
		return defaultOptions.SkipSCLockedValue
	}
	return *raw.SkipSCLockedValue
}

// useAgglayerAdminToStepFCheckEnabled reports the effective value of
// options.useAgglayerAdminToStepFCheck, mirroring the default applied by mergeOptions: it is true
// when the option is absent (nil rawOpts or unset tri-state flag) and otherwise takes the explicit value.
func useAgglayerAdminToStepFCheckEnabled(raw *rawOpts) bool {
	if raw == nil || raw.UseAgglayerAdminToStepFCheck == nil {
		return defaultOptions.UseAgglayerAdminToStepFCheck
	}
	return *raw.UseAgglayerAdminToStepFCheck
}

// buildConfig assembles a *Config from an already-validated rawConfig, applying defaults
// (l1BridgeAddress, l2NetworkId) and parsing the targetBlock, options and signerConfig.
func buildConfig(raw *rawConfig, configDir string) (*Config, error) {
	targetBlock, err := parseTargetBlock(raw.TargetBlock)
	if err != nil {
		return nil, fmt.Errorf("invalid targetBlock %q: %w", raw.TargetBlock, err)
	}
	cfg := &Config{
		L2RPCURL:                raw.L2RPCURL,
		L1RPCURL:                raw.L1RPCURL,
		L2BridgeAddress:         common.HexToAddress(raw.L2BridgeAddress),
		L2NetworkID:             raw.L2NetworkID,
		ExitAddress:             common.HexToAddress(raw.ExitAddress),
		DestinationNetwork:      raw.DestinationNetwork,
		TargetBlock:             targetBlock,
		SovereignRollupAddr:     common.HexToAddress(raw.SovereignRollupAddr),
		L1GlobalExitRootAddress: common.HexToAddress(raw.L1GlobalExitRootAddress),
		RollupManagerAddress:    common.HexToAddress(raw.RollupManagerAddress),
	}

	if raw.L1BridgeAddress != "" {
		cfg.L1BridgeAddress = common.HexToAddress(raw.L1BridgeAddress)
	} else {
		cfg.L1BridgeAddress = cfg.L2BridgeAddress
	}

	if cfg.L2NetworkID == 0 {
		cfg.L2NetworkID = 1
	}

	cfg.Options = mergeOptions(raw.Options, configDir)
	if cfg.Options.L1EndBlock > 0 && cfg.Options.L1EndBlock < cfg.Options.L1StartBlock {
		return nil, fmt.Errorf("invalid options.l1EndBlock %d: below options.l1StartBlock %d",
			cfg.Options.L1EndBlock, cfg.Options.L1StartBlock)
	}
	if len(raw.SignerConfig) > 0 {
		signerCfg, err := parseSignerConfig(raw.SignerConfig, configDir)
		if err != nil {
			return nil, fmt.Errorf("parse signerConfig: %w", err)
		}
		cfg.SignerConfig = signerCfg
	}

	return cfg, nil
}

// tomlToJSON decodes TOML into a generic map and re-encodes it as JSON, so the existing JSON
// unmarshalling (rawConfig) can handle both formats from one code path.
func tomlToJSON(data []byte) ([]byte, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("unmarshal TOML: %w", err)
	}
	out, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("re-encode config as JSON: %w", err)
	}
	return out, nil
}

// parseTargetBlock converts the raw JSON string to a BlockNumberFinality.
// An empty value resolves to LatestBlock; any other invalid value returns an error.
func parseTargetBlock(s string) (aggkittypes.BlockNumberFinality, error) {
	if s == "" {
		return aggkittypes.LatestBlock, nil
	}
	tb, err := aggkittypes.NewBlockNumberFinality(s)
	if err != nil {
		return aggkittypes.LatestBlock, err
	}
	return *tb, nil
}

// parseSignerConfig converts the flat JSON signer config into a SignerConfig.
// The JSON format mirrors the TOML used by aggsender:
//
//	{ "Method": "local", "Path": "keystore.json", "Password": "pass" }
func parseSignerConfig(data json.RawMessage, configDir string) (signertypes.SignerConfig, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return signertypes.SignerConfig{}, fmt.Errorf("unmarshal signer config: %w", err)
	}
	method, _ := raw["Method"].(string)

	// The go_signer library looks up config keys in lowercase (e.g. "path", "password").
	// Normalize all non-Method keys to lowercase so JSON with "Path"/"Password" works.
	cfg := make(map[string]any, len(raw))
	for k, v := range raw {
		if k == "Method" {
			continue
		}
		key := strings.ToLower(k)
		if key == "path" {
			if s, ok := v.(string); ok {
				v = resolvePath(configDir, s)
			}
		}
		cfg[key] = v
	}
	return signertypes.SignerConfig{
		Method: signertypes.SignMethod(method),
		Config: cfg,
	}, nil
}

func resolvePath(baseDir, path string) string {
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(baseDir, path)
}

func mergeOptions(raw *rawOpts, configDir string) Options {
	opts := defaultOptions
	if raw == nil {
		return opts
	}
	mergeScalarOptions(&opts, raw, configDir)
	mergeFlagOptions(&opts, raw)
	if raw.AgglayerClient != nil {
		opts.AgglayerClient = mergeAgglayerClient(raw.AgglayerClient)
	}
	return opts
}

// mergeScalarOptions overrides the non-boolean option fields with any non-zero raw values.
func mergeScalarOptions(opts *Options, raw *rawOpts, configDir string) {
	if raw.BlockRange > 0 {
		opts.BlockRange = raw.BlockRange
	}
	if raw.ConcurrencyLimit > 0 {
		opts.ConcurrencyLimit = raw.ConcurrencyLimit
	}
	if raw.RPCBatchSize > 0 {
		opts.RPCBatchSize = raw.RPCBatchSize
	}
	if raw.RPCDelayMs > 0 {
		opts.RPCDelayMs = raw.RPCDelayMs
	}
	if raw.OutputDir != "" {
		opts.OutputDir = resolvePath(configDir, raw.OutputDir)
	}
	if raw.L1StartBlock > 0 {
		opts.L1StartBlock = raw.L1StartBlock
	}
	if raw.L1EndBlock > 0 {
		opts.L1EndBlock = raw.L1EndBlock
	}
	if raw.L2StartBlock > 0 {
		opts.L2StartBlock = raw.L2StartBlock
	}
	if raw.AgglayerAdminURL != "" {
		opts.AgglayerAdminURL = raw.AgglayerAdminURL
	}
	if raw.AgglayerAdminToken != "" {
		opts.AgglayerAdminToken = raw.AgglayerAdminToken
	}
	if len(raw.ExtraERC20Contracts) > 0 {
		addrs := make([]common.Address, 0, len(raw.ExtraERC20Contracts))
		for _, s := range raw.ExtraERC20Contracts {
			addrs = append(addrs, common.HexToAddress(s))
		}
		opts.ExtraERC20Contracts = addrs
	}
	if raw.BridgeServiceURL != "" {
		opts.BridgeServiceURL = raw.BridgeServiceURL
	}
	if raw.BridgeServiceType != "" {
		opts.BridgeServiceType = raw.BridgeServiceType
	}
	if raw.CapMode != "" {
		opts.CapMode = raw.CapMode
	}
	if raw.GenesisPrefundETHWei != "" {
		opts.GenesisPrefundETHWei = raw.GenesisPrefundETHWei
	}
	if raw.PreviousRun != "" {
		opts.PreviousRun = raw.PreviousRun
		if !runarchive.IsURI(raw.PreviousRun) {
			opts.PreviousRun = resolvePath(configDir, raw.PreviousRun)
		}
	}
	if raw.ArchiveURI != "" {
		opts.ArchiveURI = raw.ArchiveURI
	}
	if raw.ArchiveCacheDir != "" {
		opts.ArchiveCacheDir = resolvePath(configDir, raw.ArchiveCacheDir)
	}
	if len(raw.ArchiveMetaFiles) > 0 {
		opts.ArchiveMetaFiles = make([]string, 0, len(raw.ArchiveMetaFiles))
		for _, f := range raw.ArchiveMetaFiles {
			opts.ArchiveMetaFiles = append(opts.ArchiveMetaFiles, resolvePath(configDir, f))
		}
	}
	if raw.DeltaExitsFile != "" {
		opts.DeltaExitsFile = resolvePath(configDir, raw.DeltaExitsFile)
	}
	if raw.RecoveriesPath != "" {
		opts.RecoveriesPath = resolvePath(configDir, raw.RecoveriesPath)
	}
}

// mergeFlagOptions overrides the boolean (tri-state *bool) option flags that were explicitly set.
func mergeFlagOptions(opts *Options, raw *rawOpts) {
	if raw.UseAgglayerAdminToStepFCheck != nil {
		opts.UseAgglayerAdminToStepFCheck = *raw.UseAgglayerAdminToStepFCheck
	}
	if raw.IgnoreGenesisBalance != nil {
		opts.IgnoreGenesisBalance = *raw.IgnoreGenesisBalance
	}
	if raw.NativeSCLockedFromContracts != nil {
		opts.NativeSCLockedFromContracts = *raw.NativeSCLockedFromContracts
	}
	if raw.SkipSCLockedValue != nil {
		opts.SkipSCLockedValue = *raw.SkipSCLockedValue
	}
	if raw.IgnoreBalanceMismatch != nil {
		opts.IgnoreBalanceMismatch = *raw.IgnoreBalanceMismatch
	}
	if raw.IgnoreUnclaimed != nil {
		opts.IgnoreUnclaimed = *raw.IgnoreUnclaimed
	}
	if raw.PendingClaimMessages != nil {
		opts.PendingClaimMessages = *raw.PendingClaimMessages
	}
	if raw.IgnoreUnsupportedL2Events != nil {
		opts.IgnoreUnsupportedL2Events = *raw.IgnoreUnsupportedL2Events
	}
	if raw.IgnoreLERMismatch != nil {
		opts.IgnoreLERMismatch = *raw.IgnoreLERMismatch
	}
	if raw.AllowDeltaExitsWithoutLedger != nil {
		opts.AllowDeltaExitsWithoutLedger = *raw.AllowDeltaExitsWithoutLedger
	}
	if raw.VerifyNewLocalExitRootUsingShadowFork != nil {
		opts.VerifyNewLocalExitRootUsingShadowFork = *raw.VerifyNewLocalExitRootUsingShadowFork
	}
	if raw.DeltaMode != nil {
		opts.DeltaMode = *raw.DeltaMode
	}
}

// mergeAgglayerClient overlays the raw agglayer client config onto the gRPC defaults, keeping each
// default when its corresponding raw field is unset.
func mergeAgglayerClient(raw *agglayer.ClientConfig) agglayer.ClientConfig {
	clientCfg := *raw
	grpcDefaults := aggkitgrpc.DefaultConfig()
	if g := clientCfg.GRPC; g != nil {
		if g.URL != "" {
			grpcDefaults.URL = g.URL
		}
		if g.MinConnectTimeout.Duration != 0 {
			grpcDefaults.MinConnectTimeout = g.MinConnectTimeout
		}
		if g.RequestTimeout.Duration != 0 {
			grpcDefaults.RequestTimeout = g.RequestTimeout
		}
		if g.UseTLS {
			grpcDefaults.UseTLS = g.UseTLS
		}
		if g.Retry != nil {
			grpcDefaults.Retry = g.Retry
		}
	}
	clientCfg.GRPC = grpcDefaults
	return clientCfg
}

// rawConfig mirrors the JSON structure with string addresses.
type rawConfig struct {
	L2RPCURL                string          `json:"l2RpcUrl"`
	L1RPCURL                string          `json:"l1RpcUrl"`
	L2BridgeAddress         string          `json:"l2BridgeAddress"`
	L1BridgeAddress         string          `json:"l1BridgeAddress"`
	L2NetworkID             uint32          `json:"l2NetworkId"`
	TargetBlock             string          `json:"targetBlock"`
	ExitAddress             string          `json:"exitAddress"`
	DestinationNetwork      uint32          `json:"destinationNetwork"`
	SovereignRollupAddr     string          `json:"sovereignRollupAddr"`
	L1GlobalExitRootAddress string          `json:"l1GlobalExitRootAddress"`
	RollupManagerAddress    string          `json:"rollupManagerAddress"`
	Options                 *rawOpts        `json:"options"`
	SignerConfig            json.RawMessage `json:"signerConfig"`
}

type rawOpts struct {
	BlockRange                            int                    `json:"blockRange"`
	ConcurrencyLimit                      int                    `json:"concurrencyLimit"`
	RPCBatchSize                          int                    `json:"rpcBatchSize"`
	RPCDelayMs                            int                    `json:"rpcDelayMs"`
	OutputDir                             string                 `json:"outputDir"`
	L1StartBlock                          uint64                 `json:"l1StartBlock"`
	L1EndBlock                            uint64                 `json:"l1EndBlock"`
	L2StartBlock                          uint64                 `json:"l2StartBlock"`
	AgglayerAdminURL                      string                 `json:"agglayerAdminURL"`
	AgglayerAdminToken                    string                 `json:"agglayerAdminToken"`
	AgglayerClient                        *agglayer.ClientConfig `json:"agglayerClient"`
	UseAgglayerAdminToStepFCheck          *bool                  `json:"useAgglayerAdminToStepFCheck"`
	IgnoreGenesisBalance                  *bool                  `json:"ignoreGenesisBalance"`
	NativeSCLockedFromContracts           *bool                  `json:"nativeSCLockedFromContracts"`
	SkipSCLockedValue                     *bool                  `json:"skipSCLockedValue"`
	IgnoreBalanceMismatch                 *bool                  `json:"ignoreBalanceMismatch"`
	IgnoreUnclaimed                       *bool                  `json:"ignoreUnclaimed"`
	PendingClaimMessages                  *bool                  `json:"pendingClaimMessages"`
	ExtraERC20Contracts                   []string               `json:"extraErc20Contracts"`
	CapMode                               string                 `json:"capMode"`
	GenesisPrefundETHWei                  string                 `json:"genesisPrefundETHWei"`
	BridgeServiceURL                      string                 `json:"bridgeServiceURL"`
	BridgeServiceType                     string                 `json:"bridgeServiceType"`
	IgnoreUnsupportedL2Events             *bool                  `json:"ignoreUnsupportedL2Events"`
	IgnoreLERMismatch                     *bool                  `json:"ignoreLERMismatch"`
	VerifyNewLocalExitRootUsingShadowFork *bool                  `json:"verifyNewLocalExitRootUsingShadowFork"`
	DeltaMode                             *bool                  `json:"deltaMode"`
	PreviousRun                           string                 `json:"previousRun"`
	DeltaExitsFile                        string                 `json:"deltaExitsFile"`
	RecoveriesPath                        string                 `json:"recoveriesPath"`
	AllowDeltaExitsWithoutLedger          *bool                  `json:"allowDeltaExitsWithoutLedger"`
	ArchiveURI                            string                 `json:"archiveURI"`
	ArchiveCacheDir                       string                 `json:"archiveCacheDir"`
	ArchiveMetaFiles                      []string               `json:"archiveMetaFiles"`
}

// --- LBT file parsing ---

// rawLBTEntry handles both string-encoded ("0") and numeric (0) originNetwork via json.Number.
type rawLBTEntry struct {
	WrappedTokenAddress string      `json:"wrappedTokenAddress"`
	OriginNetwork       json.Number `json:"originNetwork"`
	OriginTokenAddress  string      `json:"originTokenAddress"`
	Balance             string      `json:"balance"`
}

func (r rawLBTEntry) toLBTEntry() LBTEntry {
	return LBTEntry{
		WrappedTokenAddress: common.HexToAddress(r.WrappedTokenAddress),
		OriginNetwork:       parseJSONNumber(r.OriginNetwork),
		OriginTokenAddress:  common.HexToAddress(r.OriginTokenAddress),
		Balance:             r.Balance,
	}
}

func parseJSONNumber(n json.Number) uint32 {
	v, err := n.Int64()
	if err != nil {
		return 0
	}
	return uint32(v)
}

// LoadLBTWrappedTokens reads the LBT JSON file and returns only non-zero-address tokens.
func LoadLBTWrappedTokens(lbtFilePath string) ([]WrappedToken, error) {
	if lbtFilePath == "" {
		return nil, nil
	}
	entries, err := LoadLBTEntries(lbtFilePath)
	if err != nil {
		return nil, err
	}
	return LBTEntriesToWrappedTokens(entries), nil
}

// LoadLBTEntries reads the full LBT JSON file.
func LoadLBTEntries(lbtFilePath string) ([]LBTEntry, error) {
	if lbtFilePath == "" {
		return nil, nil
	}

	f, err := os.Open(lbtFilePath)
	if err != nil {
		return nil, fmt.Errorf("read LBT file %s: %w", lbtFilePath, err)
	}
	defer f.Close()

	dec := json.NewDecoder(f)
	dec.UseNumber()

	var raw []rawLBTEntry
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse LBT JSON: %w", err)
	}

	entries := make([]LBTEntry, len(raw))
	for i, r := range raw {
		entries[i] = r.toLBTEntry()
	}
	return entries, nil
}

// LBTEntriesToWrappedTokens extracts the wrapped token list from LBT entries,
// filtering out entries with a zero wrappedTokenAddress (native token entry).
func LBTEntriesToWrappedTokens(entries []LBTEntry) []WrappedToken {
	var tokens []WrappedToken
	for _, e := range entries {
		if e.WrappedTokenAddress != (common.Address{}) {
			tokens = append(tokens, WrappedToken{
				WrappedTokenAddress: e.WrappedTokenAddress,
				OriginNetwork:       e.OriginNetwork,
				OriginTokenAddress:  e.OriginTokenAddress,
			})
		}
	}
	return tokens
}
