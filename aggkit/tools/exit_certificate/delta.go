package exit_certificate

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/agglayer/aggkit/aggkit/agglayer"
	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	bridgetypes "github.com/agglayer/aggkit/aggkit/bridgesync/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/bridgesyncerlite"
	"github.com/agglayer/aggkit/aggkit/tools/exit_certificate/runarchive"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// Delta mode (options.deltaMode) builds a certificate that only carries NEW bridge exits chained on
// top of a previous, already settled run. Where the full pipeline rebuilds every exit by scanning the
// L2, the delta takes its exits from an external file (options.deltaExitsFile), skips the L2 scan
// steps (0, A, B, C, D, E) and continues the previous run's local exit tree instead of rebuilding it.
//
// Pipeline: CHECK → F → G2 → H → I → SIGN, then (explicitly) SUBMIT → WAIT as in the full pipeline.
//
// Besides the (delta-only) certificate it writes `exit-certificate-full.json`: the same certificate
// shape carrying EVERY bridge exit (previous runs + this delta) with the final new_local_exit_root.
// It is not submittable — the agglayer only takes the new exits — but it is the input of the next
// delta and of the claimer, whose proofs must be built against the latest root for old and new exits
// alike.

// DeltaExitsFile is the format of options.deltaExitsFile: the new bridge exits, using the same
// BridgeExit shape as the certificate's `bridge_exits`.
//
// One difference: `metadata`, when present, is the RAW leaf metadata (hex, no 0x prefix) — not its
// keccak256 hash as in a certificate. The tool hashes it. When absent (or empty) it is derived from
// the L2 bridge the way bridgeAsset does (name/symbol/decimals of the L2 token for ERC-20 exits, the
// gas token metadata for native exits).
type DeltaExitsFile struct {
	BridgeExits []*agglayertypes.BridgeExit `json:"bridge_exits"`
}

// DeltaManifest links a delta run to the run it is chained on. It is written next to the delta outputs
// as delta-manifest.json.
type DeltaManifest struct {
	NetworkID uint32 `json:"networkId"`
	// PreviousRun is the previous run's output dir (options.previousRun; the local copy when it was an
	// archive URI).
	PreviousRun string `json:"previousRun"`
	// PreviousRunArchive is the archive URI options.previousRun pointed at, and
	// PreviousRunArchiveManifestSHA256 the SHA-256 of its manifest (both empty for a local previous run).
	PreviousRunArchive               string `json:"previousRunArchive,omitempty"`
	PreviousRunArchiveManifestSHA256 string `json:"previousRunArchiveManifestSha256,omitempty"`
	// PreviousCertificateHash is the agglayer hash of the previous certificate (from its
	// step-wait-result.json) and PreviousCertificateHeight its height.
	PreviousCertificateHash   common.Hash `json:"previousCertificateHash"`
	PreviousCertificateHeight uint64      `json:"previousCertificateHeight"`
	// DeltaCertificateID is the CertificateID of the delta certificate (its agglayer hash is only known
	// once it is submitted, see step-submit-result.json) and DeltaCertificateHeight its height.
	DeltaCertificateID     common.Hash `json:"deltaCertificateId"`
	DeltaCertificateHeight uint64      `json:"deltaCertificateHeight"`
	// RootBefore / RootAfter are the local exit root before and after appending the delta exits.
	RootBefore common.Hash `json:"rootBefore"`
	RootAfter  common.Hash `json:"rootAfter"`
	// FirstDepositCount / LastDepositCount delimit the leaf indexes added by the delta (inclusive).
	FirstDepositCount uint32 `json:"firstDepositCount"`
	LastDepositCount  uint32 `json:"lastDepositCount"`
	// DeltaExitCount is the number of exits added; TotalExitCount the exits in exit-certificate-full.json.
	DeltaExitCount int `json:"deltaExitCount"`
	TotalExitCount int `json:"totalExitCount"`
	// AgglayerBalanceCheckSkipped is true when Step F did not compare the delta exits against the agglayer
	// balance (options.useAgglayerAdminToStepFCheck=false with --permissive). Absent when the check ran.
	AgglayerBalanceCheckSkipped bool `json:"agglayerBalanceCheckSkipped,omitempty"`
}

// previousRun is the state of the settled run a delta is chained on.
type previousRun struct {
	Dir string
	// Certificate carries every bridge exit issued so far with the latest new_local_exit_root and height.
	Certificate *agglayertypes.Certificate
	// CertificateFile is the file Certificate was loaded from (full certificate, or the signed one of a
	// non-delta run).
	CertificateFile string
	// LiteDBPath is the previous run's lite syncer DB, holding every leaf of the exit tree so far.
	LiteDBPath string
	WaitResult *StepWaitResult
}

// loadPreviousRun loads the artifacts of a previous run: its (full) certificate, the lite exit-tree DB
// and the proof that it settled. A delta output is a valid previous run for the next delta; so is the
// output of a regular run (its signed certificate already holds every exit).
func loadPreviousRun(dir string) (*previousRun, error) {
	certFile := fileFullCertificate
	if !fileExists(filepath.Join(dir, certFile)) {
		certFile = fileSignedCertificate
	}
	var cj certificateJSON
	if err := loadJSON(dir, certFile, &cj); err != nil {
		return nil, fmt.Errorf("load previous run certificate (%s in %s): %w", certFile, dir, err)
	}
	cert, err := cj.toAgglayerCertificate()
	if err != nil {
		return nil, fmt.Errorf("parse previous run certificate %s: %w", certFile, err)
	}
	if cert.NewLocalExitRoot == (common.Hash{}) {
		return nil, fmt.Errorf("previous run certificate %s has no new_local_exit_root", certFile)
	}

	var wait StepWaitResult
	if err := loadJSON(dir, fileStepWaitResult, &wait); err != nil {
		return nil, fmt.Errorf("load previous run %s (the previous certificate must be submitted and settled): %w",
			fileStepWaitResult, err)
	}
	if !wait.FinalStatus.IsSettled() {
		return nil, fmt.Errorf("previous certificate %s is not settled (status %s)",
			wait.CertificateHash.Hex(), wait.FinalStatus)
	}

	dbPath := filepath.Join(dir, fileStepGLiteDB)
	if !fileExists(dbPath) {
		return nil, fmt.Errorf("previous run local exit tree DB %s not found", dbPath)
	}
	return &previousRun{
		Dir: dir, Certificate: cert, CertificateFile: certFile, LiteDBPath: dbPath, WaitResult: &wait,
	}, nil
}

// LoadDeltaExits reads and validates the delta exits file. Transfer exits need a positive amount; Message exits
// (bridgeMessage, e.g. from --step recoveries) carry their own metadata and may carry ETH (their amount,
// charged to L1 ETH), and come from the L2.
func LoadDeltaExits(path string, l2NetworkID uint32) ([]*agglayertypes.BridgeExit, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read delta exits file: %w", err)
	}
	var file DeltaExitsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse delta exits file %s: %w", path, err)
	}
	if len(file.BridgeExits) == 0 {
		return nil, fmt.Errorf("delta exits file %s has no bridge_exits", path)
	}
	// BridgeExit.UnmarshalJSON turns a malformed `metadata` (0x prefix, odd length, non-hex) into empty bytes
	// without an error, which would make the tool regenerate it from the L2 and silently change the leaf.
	// Check the raw text instead.
	var rawFile struct {
		BridgeExits []struct {
			Metadata json.RawMessage `json:"metadata"`
		} `json:"bridge_exits"`
	}
	if err := json.Unmarshal(raw, &rawFile); err != nil {
		return nil, fmt.Errorf("parse delta exits file %s: %w", path, err)
	}
	for i, be := range file.BridgeExits {
		// The raw metadata first: a malformed value reaches validateDeltaExit as empty bytes.
		if err := validateDeltaRawMetadata(rawFile.BridgeExits[i].Metadata); err != nil {
			return nil, fmt.Errorf("delta exit %d: %w", i, err)
		}
		if err := validateDeltaExit(be, l2NetworkID); err != nil {
			return nil, fmt.Errorf("delta exit %d: %w", i, err)
		}
	}
	return file.BridgeExits, nil
}

// deltaHashLikeMetadataLen is the size of a keccak256 hash: a certificate's `metadata` is that hash, so a
// 32-byte value in the delta file is most likely a certificate's metadata copied over by mistake.
const deltaHashLikeMetadataLen = 32

// validateDeltaRawMetadata checks the `metadata` of a delta exit as written in the file: absent, null or
// "" (derived from the L2 bridge), or the RAW leaf metadata as plain hex — no 0x prefix, even length.
func validateDeltaRawMetadata(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return errors.New("metadata must be a hex string or null")
	}
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		return errors.New("metadata must be plain hex without the 0x prefix")
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return fmt.Errorf("metadata is not valid hex (odd length or a non-hex character): %w", err)
	}
	if len(b) == deltaHashLikeMetadataLen {
		log.Warnf("delta exit metadata is %d bytes — a certificate's `metadata` is a keccak256 hash, whereas "+
			"this file expects the RAW leaf metadata; check it was not copied from a certificate", len(b))
	}
	return nil
}

func validateDeltaExit(be *agglayertypes.BridgeExit, l2NetworkID uint32) error {
	if be == nil {
		return errors.New("is null")
	}
	if err := be.Validate(); err != nil {
		return err
	}
	switch be.LeafType {
	case bridgetypes.LeafTypeAsset:
		if be.Amount == nil || be.Amount.Sign() <= 0 {
			return errors.New("amount must be positive")
		}
	case bridgetypes.LeafTypeMessage:
		if err := validateDeltaMessageExit(be, l2NetworkID); err != nil {
			return err
		}
	default:
		return fmt.Errorf("leaf_type %d is not supported", be.LeafType.Uint8())
	}
	if be.DestinationNetwork == l2NetworkID {
		return fmt.Errorf("dest_network %d is the exiting network itself", be.DestinationNetwork)
	}
	return nil
}

// validateDeltaMessageExit checks what only applies to a Message (bridgeMessage) exit. Its token_info is not a
// token but the sender — the bridge sets it to its own network and msg.sender, so anything else is not a leaf
// the L2 bridge could have emitted. It may carry ETH (bridgeMessage is payable): the agglayer charges its amount
// to L1 ETH, and so do Step F (amountTokenKey) and the recoveries step. Its metadata is the message itself:
// mandatory, never derived.
func validateDeltaMessageExit(be *agglayertypes.BridgeExit, l2NetworkID uint32) error {
	if be.Amount == nil || be.Amount.Sign() < 0 {
		return fmt.Errorf("a Message exit needs a non-negative amount (the ETH it carries), got %v", be.Amount)
	}
	if len(be.Metadata) == 0 {
		return errors.New("a Message exit needs a non-empty metadata (the message itself): it is never derived")
	}
	if be.TokenInfo.OriginNetwork != l2NetworkID {
		return fmt.Errorf("a Message's token_info.origin_network must be the exiting network %d (the sender's "+
			"network), got %d", l2NetworkID, be.TokenInfo.OriginNetwork)
	}
	if be.TokenInfo.OriginTokenAddress == (common.Address{}) {
		return errors.New("a Message's token_info.origin_token_address is its sender: it cannot be the zero address")
	}
	return nil
}

// runDelta runs the delta pipeline (CHECK → F → G2 → H → I → SIGN) and writes the delta certificate,
// the full certificate and the manifest to options.outputDir.
func runDelta(ctx context.Context, cfg *Config) error {
	// First of all, before the output dir is created or anything is read (previous run, Step CHECK): Step F
	// is bound to refuse the run.
	if err := checkDeltaStepFAllowed(cfg); err != nil {
		return err
	}
	dir := cfg.Options.OutputDir
	if err := os.MkdirAll(dir, dirPermissions); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	if sameDir(dir, cfg.Options.PreviousRun) {
		return fmt.Errorf("options.outputDir and options.previousRun must be different directories (%s)", dir)
	}

	prev, err := loadPreviousRun(cfg.Options.PreviousRun)
	if err != nil {
		return err
	}
	log.Infof("Previous run: %s (certificate %s: height %d, %d exits, new LER %s)", prev.Dir,
		prev.CertificateFile, prev.Certificate.Height, len(prev.Certificate.BridgeExits),
		prev.Certificate.NewLocalExitRoot.Hex())

	exits, err := LoadDeltaExits(cfg.Options.DeltaExitsFile, cfg.L2NetworkID)
	if err != nil {
		return err
	}
	log.Infof("Delta exits: %d (%s)", len(exits), cfg.Options.DeltaExitsFile)

	checkResult, err := RunStepCheckDelta(ctx, cfg, prev)
	if err != nil {
		return fmt.Errorf("step CHECK: %w", err)
	}
	if err := saveJSON(dir, fileStepCheckResult, checkResult); err != nil {
		return err
	}

	certificate := &agglayertypes.Certificate{NetworkID: cfg.L2NetworkID, BridgeExits: exits}
	fResult, err := runDeltaStepF(ctx, cfg, dir, certificate)
	if err != nil {
		return err
	}

	gResult, err := RunStepG2Delta(ctx, cfg, prev, certificate)
	if err != nil {
		return fmt.Errorf("step G2: %w", err)
	}
	if err := saveJSON(dir, fileStepGNewLocalExitRoot, gResult); err != nil {
		return err
	}
	if err := saveJSON(dir, fileStepGReorderedCertificate, certificate); err != nil {
		return err
	}

	hResult, err := RunStepHDelta(ctx, cfg, prev)
	if err != nil {
		return fmt.Errorf("step H: %w", err)
	}
	if err := saveJSON(dir, fileStepHPreviousLocalExitRoot, hResult); err != nil {
		return err
	}

	if err := RunStepI(ctx, cfg, certificate, gResult, hResult); err != nil {
		return fmt.Errorf("step I: %w", err)
	}
	if err := saveJSON(dir, fileFinalCertificate, certificate); err != nil {
		return err
	}

	submittable := certificate
	if cfg.SignerConfig.Method == "" {
		log.Warn("⚠️  no signerConfig.Method: the certificate is NOT signed and " + fileSignedCertificate +
			" is NOT written, so --step submit,wait will fail until it is signed (set signerConfig and run " +
			"--step sign, or provide the signed file by other means)")
	} else {
		signed, err := RunStepSign(ctx, cfg, certificate)
		if err != nil {
			return fmt.Errorf("step SIGN: %w", err)
		}
		if err := saveJSON(dir, fileSignedCertificate, signed); err != nil {
			return err
		}
		submittable = signed
	}

	full, manifest := buildFullCertificate(cfg, prev, submittable, gResult, fResult)
	if err := saveJSON(dir, fileFullCertificate, full); err != nil {
		return err
	}
	if err := saveJSON(dir, fileDeltaManifest, manifest); err != nil {
		return err
	}

	log.Info("")
	log.Info("╔═══════════════════════════════════════════╗")
	log.Info("║          Delta Pipeline Complete           ║")
	log.Info("╚═══════════════════════════════════════════╝")
	log.Infof("New bridge exits:    %d (leaf indexes %d..%d)", manifest.DeltaExitCount,
		manifest.FirstDepositCount, manifest.LastDepositCount)
	log.Infof("Total bridge exits:  %d", manifest.TotalExitCount)
	log.Infof("Local exit root:     %s → %s", manifest.RootBefore.Hex(), manifest.RootAfter.Hex())
	log.Infof("Output directory:    %s", dir)
	return nil
}

// runDeltaSteps runs the delta pipeline for --step all, or the post-generation steps (sign, submit, wait,
// upload; lists and ranges such as `submit-` too, see deltaStepList) that work off the delta certificate in
// the output dir. The L2 scan steps do not exist in delta mode.
func runDeltaSteps(ctx context.Context, cfg *Config, step string) error {
	wholeDelta := isWholePipeline(step)
	// Before fetching the previous run: the pipeline would only fail later, at Step F.
	if err := checkDeltaRunAllowed(cfg, step); err != nil {
		return err
	}
	if wholeDelta || step == stepRecoveries {
		// Both read options.previousRun: fetch it first when it is an archive URI.
		if err := resolvePreviousRun(ctx, cfg, runarchive.Open, newAgglayerClient); err != nil {
			return err
		}
	}
	if wholeDelta {
		return runDelta(ctx, cfg)
	}
	if step == stepRecoveries { // standalone: it only prepares the delta exits file and the balance state
		return runRecoveries(ctx, cfg)
	}
	steps, err := deltaStepList(step)
	if err != nil {
		return err
	}
	return runStepList(ctx, cfg, step, steps)
}

func sameDir(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return absA == absB
}

// buildFullCertificate assembles the full certificate (every exit: previous runs + delta, with the
// final new_local_exit_root) and the manifest. The delta certificate's exits already carry their
// metadata hash, the same form the previous exits have. fResult is the delta Step F result: the manifest
// records whether its agglayer balance check was skipped.
func buildFullCertificate(
	cfg *Config, prev *previousRun, delta *agglayertypes.Certificate, gResult *StepGResult, fResult *StepFResult,
) (*agglayertypes.Certificate, *DeltaManifest) {
	all := make([]*agglayertypes.BridgeExit, 0, len(prev.Certificate.BridgeExits)+len(delta.BridgeExits))
	all = append(all, prev.Certificate.BridgeExits...)
	all = append(all, delta.BridgeExits...)

	full := &agglayertypes.Certificate{
		NetworkID:           delta.NetworkID,
		Height:              delta.Height,
		PrevLocalExitRoot:   delta.PrevLocalExitRoot,
		NewLocalExitRoot:    delta.NewLocalExitRoot,
		BridgeExits:         all,
		L1InfoTreeLeafCount: delta.L1InfoTreeLeafCount,
	}
	manifest := &DeltaManifest{
		NetworkID:                        delta.NetworkID,
		PreviousRun:                      cfg.Options.PreviousRun,
		PreviousRunArchive:               cfg.Options.PreviousRunArchive,
		PreviousRunArchiveManifestSHA256: cfg.Options.PreviousRunArchiveManifestSHA256,
		PreviousCertificateHash:          prev.WaitResult.CertificateHash,
		PreviousCertificateHeight:        prev.Certificate.Height,
		DeltaCertificateID:               delta.CertificateID(),
		DeltaCertificateHeight:           delta.Height,
		RootBefore:                       prev.Certificate.NewLocalExitRoot,
		RootAfter:                        delta.NewLocalExitRoot,
		FirstDepositCount:                gResult.FirstDepositCount,
		LastDepositCount:                 gResult.FirstDepositCount + uint32(len(delta.BridgeExits)) - 1,
		DeltaExitCount:                   len(delta.BridgeExits),
		TotalExitCount:                   len(all),
		AgglayerBalanceCheckSkipped:      fResult != nil && fResult.AgglayerBalanceCheckSkipped,
	}
	return full, manifest
}

// --- Step F (delta) ---

// errDeltaStepFCheckRequired is returned in delta mode when options.useAgglayerAdminToStepFCheck=false and
// --permissive was not given: the agglayer balance check is only skipped on an explicit request.
var errDeltaStepFCheckRequired = errors.New("step F (delta) requires the agglayer admin balance check: set " +
	"options.useAgglayerAdminToStepFCheck=true and agglayerAdminURL, or pass --" + FlagPermissive + " to skip it")

// deltaStepFCheckSkipped tells whether the delta Step F skips the agglayer balance check: the check is
// disabled in the config AND --permissive was given. --permissive alone never disables an enabled check.
func deltaStepFCheckSkipped(cfg *Config) bool {
	return !cfg.Options.UseAgglayerAdminToStepFCheck && cfg.Options.Permissive
}

// checkDeltaStepFAllowed returns errDeltaStepFCheckRequired when the delta Step F would refuse to run: the
// agglayer balance check is disabled without --permissive.
func checkDeltaStepFAllowed(cfg *Config) error {
	if !cfg.Options.UseAgglayerAdminToStepFCheck && !cfg.Options.Permissive {
		return errDeltaStepFCheckRequired
	}
	return nil
}

// isWholePipeline tells whether the --step value runs the whole pipeline (the default).
func isWholePipeline(step string) bool {
	return step == "" || step == "all"
}

// checkDeltaRunAllowed is checkDeltaStepFAllowed for the --step value of a delta run: only the whole
// pipeline runs Step F (sign, submit, wait, upload and recoveries do not). Run calls it before creating the
// output dir, so a refused run leaves nothing behind.
func checkDeltaRunAllowed(cfg *Config, step string) error {
	if !isWholePipeline(step) {
		return nil
	}
	return checkDeltaStepFAllowed(cfg)
}

// removeStaleStepFAgglayerFiles deletes the Step F files that hold agglayer data (token balances and the
// LBT dump). A skipped check writes neither, so the ones left in the output dir by an earlier attempt (one
// that ran the check and failed later) would be archived next to outputs that declare the skip.
func removeStaleStepFAgglayerFiles(dir string) error {
	for _, name := range []string{fileStepFTokenBalances, fileStepFAgglayerLBT} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove stale %s: %w", name, err)
		}
	}
	return nil
}

// runDeltaStepF runs the delta Step F and persists its outputs. The delta exits are never trimmed, so the
// certificate is left as it was received.
func runDeltaStepF(
	ctx context.Context, cfg *Config, dir string, certificate *agglayertypes.Certificate,
) (*StepFResult, error) {
	result, err := RunStepFDelta(ctx, cfg, certificate)
	if err != nil {
		return nil, fmt.Errorf("step F: %w", err)
	}
	if result.AgglayerBalanceCheckSkipped {
		if err := removeStaleStepFAgglayerFiles(dir); err != nil {
			return nil, fmt.Errorf("step F: %w", err)
		}
	}
	if result.TokenBalances != nil {
		if err := saveJSON(dir, fileStepFTokenBalances, result.TokenBalances); err != nil {
			return nil, err
		}
	}
	if err := saveJSON(dir, fileStepFChecks, result.Checks); err != nil {
		return nil, err
	}
	return result, nil
}

// RunStepFDelta verifies that, per token, the sum of the delta exits does not exceed the balance the
// agglayer still holds for it (admin_getTokenBalance, which already reflects the previous
// certificates). Unlike the full pipeline there is no LBT equality to check: the delta only recovers
// part of what is left. An excess always fails: options.ignoreBalanceMismatch / options.capMode do not
// apply, because capping would desynchronise the delta from the recoveries ledger.
//
// The check is the only point where a delta is compared against the agglayer state, so it is skipped only
// when options.useAgglayerAdminToStepFCheck=false AND --permissive was given (options.Permissive): then the
// agglayer is not queried (agglayerAdminURL is not needed) and the result only carries the per-token sums of
// the exits, flagged AgglayerBalanceCheckSkipped. With the check disabled and no --permissive it fails
// (errDeltaStepFCheckRequired); --permissive with the check enabled changes nothing.
func RunStepFDelta(
	ctx context.Context, cfg *Config, certificate *agglayertypes.Certificate,
) (*StepFResult, error) {
	log.Info("═══════════════════════════════════════════")
	log.Info(" STEP F (delta) — Agglayer remaining balance check")
	log.Info("═══════════════════════════════════════════")

	if err := checkDeltaStepFAllowed(cfg); err != nil {
		return nil, err
	}
	if deltaStepFCheckSkipped(cfg) {
		return skipDeltaStepF(certificate), nil
	}
	if cfg.Options.AgglayerAdminURL == "" {
		return nil, fmt.Errorf("step F requires agglayerAdminURL to be set in options")
	}

	raw, err := queryAgglayerTokenBalance(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Options.OutputDir != "" {
		if err := saveJSON(cfg.Options.OutputDir, fileStepFAgglayerLBT, raw); err != nil {
			return nil, err
		}
	}
	var resp agglayerBalanceResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("parse admin_getTokenBalance response: %w", err)
	}

	checks, err := compareDeltaBalances(groupBridgeExitsByToken(certificate), resp.Balances)
	if err != nil {
		return nil, err
	}
	allMatch := true
	for _, c := range checks {
		if c.Match {
			log.Infof("✅ (network=%d addr=%s): delta=%s ≤ agglayer remaining=%s",
				c.OriginNetwork, c.OriginTokenAddress, c.CertificateAmount, c.AgglayerAmount)
			continue
		}
		allMatch = false
		log.Warnf("❌ EXCEEDS REMAINING BALANCE (network=%d addr=%s): delta=%s  "+
			"agglayer remaining=%s  (delta−agglayer=%s)",
			c.OriginNetwork, c.OriginTokenAddress, c.CertificateAmount, c.AgglayerAmount,
			amountDiff(c.CertificateAmount, c.AgglayerAmount))
	}
	result := &StepFResult{AllMatch: allMatch, TokenBalances: raw, Checks: checks}
	if allMatch {
		log.Infof("All %d token deltas are within the agglayer remaining balance ✅", len(checks))
		log.Info("STEP F (delta) complete")
		return result, nil
	}

	// Capping is not available in delta mode: the delta exits are exactly what --step recoveries recorded in
	// its ledger and balance state, so trimming them here would leave those files saying more was paid out than
	// the certificate carries (and the case could never be re-applied).
	return result, errors.New("delta exits exceed the agglayer remaining balance; capping is not supported in " +
		"delta mode (fix the exits or the state they come from)")
}

// skipDeltaStepF is the delta Step F with --permissive and the agglayer check disabled: no agglayer query.
// It still reports the per-token sum of the delta exits, each check flagged AgglayerBalanceCheckSkipped
// (AgglayerAmount empty and Match false: nothing was compared).
func skipDeltaStepF(certificate *agglayertypes.Certificate) *StepFResult {
	// Info level on purpose: a warning carries a stack trace, which would bury the message.
	log.Info("╔══════════════════════════════════════════════════════════════╗")
	log.Info("║  ⚠️  WARNING: AGGLAYER BALANCE CHECK SKIPPED (--permissive)   ║")
	log.Info("╚══════════════════════════════════════════════════════════════╝")
	log.Info("⚠️  options.useAgglayerAdminToStepFCheck=false with --" + FlagPermissive + ": the new exits are NOT " +
		"checked against the agglayer balance (no admin_getTokenBalance query)")
	log.Info("⚠️  A certificate whose exits exceed what the agglayer holds is expected to be rejected only when " +
		"the agglayer validates it, after submission")

	groups := groupBridgeExitsByToken(certificate)
	checks := make([]TokenBalanceCheck, 0, len(groups))
	for k, exits := range groups {
		sum := new(big.Int)
		for _, e := range exits {
			sum.Add(sum, e.Amount)
		}
		checks = append(checks, TokenBalanceCheck{
			OriginNetwork:               k.OriginNetwork,
			OriginTokenAddress:          k.OriginTokenAddress.Hex(),
			CertificateAmount:           sum.String(),
			AgglayerBalanceCheckSkipped: true,
		})
	}
	sortTokenBalanceChecks(checks)
	for _, c := range checks {
		log.Infof("⚠️  NOT CHECKED (network=%d addr=%s): delta=%s", c.OriginNetwork, c.OriginTokenAddress,
			c.CertificateAmount)
	}
	log.Info("STEP F (delta) complete: agglayer balance check SKIPPED")
	return &StepFResult{Checks: checks, AgglayerBalanceCheckSkipped: true}
}

// compareDeltaBalances builds the per-token check for the delta: Match when the exits' sum is within
// the agglayer's remaining balance (a token the agglayer holds nothing of has balance 0). The
// remaining balance is also the cap budget (RemainingBalance).
func compareDeltaBalances(
	groups map[tokenKey][]*agglayertypes.BridgeExit, agglayerEntries []agglayerTokenEntry,
) ([]TokenBalanceCheck, error) {
	balances := make(map[tokenKey]*big.Int, len(agglayerEntries))
	for _, e := range agglayerEntries {
		amount, ok := new(big.Int).SetString(e.Amount, decimalBase)
		if !ok {
			return nil, fmt.Errorf("parse agglayer amount %q for token (network=%d addr=%s)",
				e.Amount, e.OriginNetwork, e.OriginTokenAddress.Hex())
		}
		balances[tokenKey{e.OriginNetwork, e.OriginTokenAddress}] = amount
	}

	checks := make([]TokenBalanceCheck, 0, len(groups))
	for k, exits := range groups {
		sum := new(big.Int)
		for _, e := range exits {
			sum.Add(sum, e.Amount)
		}
		balance := balances[k]
		if balance == nil {
			balance = new(big.Int)
		}
		check := TokenBalanceCheck{
			OriginNetwork:      k.OriginNetwork,
			OriginTokenAddress: k.OriginTokenAddress.Hex(),
			CertificateAmount:  sum.String(),
			AgglayerAmount:     balance.String(),
			Match:              sum.Cmp(balance) <= 0,
			RemainingBalance:   new(big.Int).Set(balance),
		}
		if !check.Match {
			check.CertificateEntries = make([]CertificateEntry, len(exits))
			for i, e := range exits {
				check.CertificateEntries[i] = CertificateEntry{
					DestinationNetwork: e.DestinationNetwork,
					DestinationAddress: e.DestinationAddress.Hex(),
					Amount:             e.Amount.String(),
				}
			}
		}
		checks = append(checks, check)
	}
	sortTokenBalanceChecks(checks)
	return checks, nil
}

// --- Step G2 (delta) ---

// RunStepG2Delta computes the delta's NewLocalExitRoot by continuing the previous run's exit tree:
// it copies the previous lite DB, appends the certificate's exits as leaves continuing the deposit
// counts, and returns the resulting root. The certificate's exits get their Metadata set to the
// keccak256 of their raw leaf metadata, as the full pipeline's Step G2 does.
//
// The leaf encoding is the same code path as the full pipeline's off-chain mode
// (liteLeavesFromExits). There is no shadow-fork verification: the L2 bridge never saw the previous
// exits, so its getRoot() cannot anchor the tree; the previous tree's root is instead checked against
// the previous certificate's new_local_exit_root before appending.
func RunStepG2Delta(
	ctx context.Context, cfg *Config, prev *previousRun, certificate *agglayertypes.Certificate,
) (*StepGResult, error) {
	log.Info("═══════════════════════════════════════════")
	log.Info(" STEP G2 (delta) - Calculate NewLocalExitRoot")
	log.Info("═══════════════════════════════════════════")

	if certificate == nil || len(certificate.BridgeExits) == 0 {
		return nil, fmt.Errorf("the delta certificate has no bridge exits")
	}

	rawMetadata, err := deltaRawMetadata(ctx, cfg, certificate.BridgeExits)
	if err != nil {
		return nil, err
	}
	gasTokenNetwork, gasTokenAddress, err := fetchL2GasTokenInfo(ctx, cfg)
	if err != nil {
		return nil, err
	}

	dbPath := g2LiteDBPath(cfg)
	if err := copyLiteDB(prev.LiteDBPath, dbPath); err != nil {
		return nil, fmt.Errorf("copy previous run lite syncer DB: %w", err)
	}
	log.Infof("Copied previous lite syncer DB %s → %s", prev.LiteDBPath, dbPath)

	syncer, err := bridgesyncerlite.New(ctx, bridgesyncerlite.Config{DBPath: dbPath},
		log.WithFields("module", "exit-cert-bridgesyncerlite"))
	if err != nil {
		return nil, fmt.Errorf("open lite syncer DB: %w", err)
	}
	defer func() {
		if cerr := syncer.Close(); cerr != nil {
			log.Warnf("error closing lite bridge syncer: %v", cerr)
		}
	}()

	rootBefore, err := syncer.LocalExitRoot()
	if err != nil {
		return nil, err
	}
	if rootBefore != prev.Certificate.NewLocalExitRoot {
		return nil, fmt.Errorf("previous run is inconsistent: its local exit tree root %s differs from the "+
			"%s new_local_exit_root %s", rootBefore.Hex(), prev.CertificateFile,
			prev.Certificate.NewLocalExitRoot.Hex())
	}
	firstDepositCount, err := syncer.NextDepositCount(ctx)
	if err != nil {
		return nil, err
	}
	blockNum, err := syncer.NextBlockNum(ctx)
	if err != nil {
		return nil, err
	}

	leaves := liteLeavesFromExits(certificate.BridgeExits, blockNum, firstDepositCount,
		gasTokenNetwork, gasTokenAddress, rawMetadata)
	existing, err := syncer.GetBridges(ctx)
	if err != nil {
		return nil, err
	}
	if err := rejectDuplicateLeaves(leaves); err != nil {
		return nil, err
	}
	if err := verifyRecoveryDepositCounts(cfg, prev, firstDepositCount, leaves); err != nil {
		return nil, err
	}
	warnLeavesAlreadyInTree(existing, leaves)
	newLER, err := syncer.AppendBridges(ctx, leaves)
	if err != nil {
		return nil, fmt.Errorf("append delta leaves to the exit tree: %w", err)
	}
	// The leaves were checked at the deposit counts liteLeavesFromExits gave them: the tree must have assigned
	// exactly those (the recoveries ledger and the claimer rely on them).
	if next, err := syncer.NextDepositCount(ctx); err != nil {
		return nil, err
	} else if want := uint64(firstDepositCount) + uint64(len(leaves)); uint64(next) != want {
		return nil, fmt.Errorf("the exit tree assigned deposit counts up to %d after appending the delta, expected %d",
			int64(next)-1, want-1)
	}

	for i, be := range certificate.BridgeExits {
		be.Metadata = crypto.Keccak256(rawMetadata[i])
	}

	result := &StepGResult{
		InitialLocalExitRoot: rootBefore,
		NewLocalExitRoot:     newLER,
		BridgeExitCount:      uint64(len(certificate.BridgeExits)),
		BridgeExitMetadata:   rawMetadata,
		FirstDepositCount:    firstDepositCount,
	}
	log.Infof("Delta bridge exits appended: %d (leaf indexes %d..%d)", result.BridgeExitCount,
		firstDepositCount, firstDepositCount+uint32(len(leaves))-1)
	log.Infof("Local exit root: %s → %s", rootBefore.Hex(), newLER.Hex())
	log.Info("STEP G2 (delta) complete")
	return result, nil
}

// rejectDuplicateLeaves fails when two new leaves have the same hash (token or sender, destination, amount and
// metadata): two identical exits in one delta have no reason to exist — identical Transfers are merged into
// one — and the recoveries ledger could not tell which case each belongs to.
//
// A new leaf identical to one already in the tree (an exit of a previous run or an older L2 bridge) is
// allowed: they are distinct leaves, each with its own deposit count and global index, and the claimer matches
// certificate exits to leaves by position (see warnLeavesAlreadyInTree).
func rejectDuplicateLeaves(leaves []bridgesyncerlite.BridgeLeaf) error {
	seen := make(map[common.Hash]int, len(leaves))
	for i := range leaves {
		h := leaves[i].Hash()
		if other, dup := seen[h]; dup {
			return fmt.Errorf("delta exit %d (origin %d/%s, dest %s, amount %s) is identical to delta exit %d in this "+
				"run: identical leaves share a hash — merge delta exits that are identical into one (sum the "+
				"amounts), or make them differ",
				i, leaves[i].OriginNetwork, leaves[i].OriginAddress.Hex(), leaves[i].DestinationAddress.Hex(),
				leaves[i].Amount, other)
		}
		seen[h] = i
	}
	return nil
}

// warnLeavesAlreadyInTree logs the new leaves whose hash equals a leaf already in the exit tree (an exit of a
// previous run or an older L2 bridge). It is allowed — the new leaf gets its own deposit count — but worth a
// look: it needs a claimer that matches exits to leaves by position, since one that indexes leaves by hash
// would serve only one of the two.
func warnLeavesAlreadyInTree(existing, leaves []bridgesyncerlite.BridgeLeaf) {
	if len(existing) == 0 {
		return
	}
	inTree := make(map[common.Hash]uint32, len(existing))
	for i := range existing {
		inTree[existing[i].Hash()] = existing[i].DepositCount
	}
	for i := range leaves {
		if dc, dup := inTree[leaves[i].Hash()]; dup {
			log.Warnf("delta exit %d (origin %d/%s, dest %s, amount %s) is identical to the leaf already in the "+
				"exit tree at deposit count %d: it is appended as a new leaf with deposit count %d (both are "+
				"claimable separately by a claimer that matches exits to leaves by position)",
				i, leaves[i].OriginNetwork, leaves[i].OriginAddress.Hex(), leaves[i].DestinationAddress.Hex(),
				leaves[i].Amount, dc, leaves[i].DepositCount)
		}
	}
}

// deltaRawMetadata returns each exit's raw leaf metadata, aligned by index: the metadata the delta file
// carries, or — for the Transfer exits without it — the one the L2 bridge would embed (generateMetadata). A
// Message's metadata is the message itself: it is used as given and never derived (LoadDeltaExits requires it).
func deltaRawMetadata(
	ctx context.Context, cfg *Config, exits []*agglayertypes.BridgeExit,
) ([][]byte, error) {
	raw := make([][]byte, len(exits))
	var missing []int
	missingExits := make([]*agglayertypes.BridgeExit, 0, len(exits))
	for i, be := range exits {
		if len(be.Metadata) > 0 || be.LeafType == bridgetypes.LeafTypeMessage {
			raw[i] = be.Metadata
			continue
		}
		missing = append(missing, i)
		missingExits = append(missingExits, be)
	}
	if len(missing) == 0 {
		return raw, nil
	}

	log.Infof("Generating metadata from the L2 bridge for %d of %d delta exits", len(missing), len(exits))
	backend := &anvilForkBackend{url: cfg.L2RPCURL, bridgeAddr: cfg.L2BridgeAddress}
	generated, err := generateMetadata(ctx, backend, cfg,
		&agglayertypes.Certificate{BridgeExits: missingExits}, nil)
	if err != nil {
		return nil, fmt.Errorf("generate metadata for delta exits without it: %w", err)
	}
	for j, i := range missing {
		raw[i] = generated[j]
	}
	return raw, nil
}

// --- Step H (delta) ---

// RunStepHDelta chains the delta certificate on the previous one: PreviousLocalExitRoot is the previous
// certificate's new_local_exit_root and Height the previous height + 1. It cross-checks both against
// the agglayer (a pending certificate, a different settled LER or a different settled height abort).
func RunStepHDelta(ctx context.Context, cfg *Config, prev *previousRun) (*StepHResult, error) {
	log.Info("═══════════════════════════════════════════")
	log.Info(" STEP H (delta) - Chain on the previous certificate")
	log.Info("═══════════════════════════════════════════")

	agglayerClientCfg := cfg.Options.AgglayerClient
	if agglayerClientCfg.GRPC == nil || agglayerClientCfg.GRPC.URL == "" {
		return nil, fmt.Errorf("agglayerClient.grpc.url is required for step H")
	}
	client, err := agglayer.NewAgglayerClient(agglayerClientCfg, log.GetDefaultLogger())
	if err != nil {
		return nil, fmt.Errorf("create agglayer client: %w", err)
	}
	return runStepHDelta(ctx, cfg, client, prev)
}

// runStepHDelta is the client-injectable core of RunStepHDelta.
func runStepHDelta(
	ctx context.Context, cfg *Config, client agglayer.AgglayerClientInterface, prev *previousRun,
) (*StepHResult, error) {
	settledLER, nextHeight, err := fetchSettledNetworkState(ctx, cfg, client)
	if err != nil {
		return nil, err
	}
	// options.ignoreLERMismatch is rejected with deltaMode (LoadConfig): the chain on the previous certificate
	// cannot be skipped.
	if err := verifyChainsOnPreviousRun(prev, settledLER, nextHeight); err != nil {
		return nil, err
	}
	log.Info("✅ agglayer settled LER and height match the previous certificate")

	result := &StepHResult{
		PreviousLocalExitRoot: prev.Certificate.NewLocalExitRoot,
		Height:                prev.Certificate.Height + 1,
	}
	log.Infof("PreviousLocalExitRoot (previous certificate): %s", result.PreviousLocalExitRoot.Hex())
	log.Infof("Certificate height: %d", result.Height)
	log.Info("STEP H (delta) complete")
	return result, nil
}

// verifyChainsOnPreviousRun is the delta's AET-11: the agglayer's settled LER must be the previous
// certificate's new_local_exit_root (not the L2 bridge's getRoot(), which never saw those exits) and
// the next height must follow the previous certificate's. A mismatch wraps errUnsettledBridgeExits.
func verifyChainsOnPreviousRun(prev *previousRun, settledLER common.Hash, nextHeight uint64) error {
	if settledLER != prev.Certificate.NewLocalExitRoot {
		return fmt.Errorf("%w: the agglayer settled LER %s is not the previous certificate's "+
			"new_local_exit_root %s (previous certificate %s, height %d): it is not the latest settled "+
			"certificate, or it is not settled yet", errUnsettledBridgeExits, settledLER.Hex(),
			prev.Certificate.NewLocalExitRoot.Hex(), prev.WaitResult.CertificateHash.Hex(), prev.Certificate.Height)
	}
	if nextHeight != prev.Certificate.Height+1 {
		return fmt.Errorf("%w: the agglayer next certificate height is %d but the previous certificate "+
			"has height %d", errUnsettledBridgeExits, nextHeight, prev.Certificate.Height)
	}
	return nil
}

// checkDeltaUnsettledExits is Step CHECK's check 9 in delta mode: no pending certificate, and the
// agglayer's settled LER / height are those of the previous certificate (verifyChainsOnPreviousRun).
func checkDeltaUnsettledExits(
	ctx context.Context, cfg *Config, prev *previousRun, result *StepCheckResult, failures *[]string,
) {
	agglayerClientCfg := cfg.Options.AgglayerClient
	if agglayerClientCfg.GRPC == nil || agglayerClientCfg.GRPC.URL == "" {
		result.UnsettledExitsStatus = uncheckedStatus
		reportUnsettledExitsFailure(cfg, failures,
			"agglayerClient.grpc.url is required (needed to verify the previous certificate is settled, "+
				"and later by step H)")
		return
	}
	client, err := agglayer.NewAgglayerClient(agglayerClientCfg, log.GetDefaultLogger())
	if err != nil {
		result.UnsettledExitsStatus = errorStatus
		reportUnsettledExitsFailure(cfg, failures, fmt.Sprintf("create agglayer client: %v", err))
		return
	}
	checkDeltaUnsettledExitsWith(ctx, cfg, client, prev, result, failures)
}

// checkDeltaUnsettledExitsWith is the client-injectable core of checkDeltaUnsettledExits.
func checkDeltaUnsettledExitsWith(
	ctx context.Context, cfg *Config, client agglayer.AgglayerClientInterface, prev *previousRun,
	result *StepCheckResult, failures *[]string,
) {
	settledLER, nextHeight, err := fetchSettledNetworkState(ctx, cfg, client)
	if err != nil {
		result.UnsettledExitsStatus = errorStatus
		reportUnsettledExitsFailure(cfg, failures, err.Error())
		return
	}
	result.SettledLER = settledLER.Hex()
	if err := verifyChainsOnPreviousRun(prev, settledLER, nextHeight); err != nil {
		result.UnsettledExitsStatus = "previous certificate is not the latest settled"
		reportUnsettledExitsFailure(cfg, failures, err.Error())
		return
	}
	result.UnsettledExitsStatus = okStatus
	log.Infof("✅ agglayer settled LER %s is the previous certificate's new_local_exit_root", settledLER.Hex())
}

// deltaStepList expands a delta --step value other than all/recoveries (lists and ranges, e.g. `submit-` =
// submit, wait, upload, or `sign-upload`) and checks that every step works off the delta certificate in the
// output dir: sign and the post-submission steps. The L2 scan steps do not exist in delta mode.
func deltaStepList(step string) ([]string, error) {
	steps, err := parseStepList(step)
	if err != nil {
		return nil, err
	}
	for _, s := range steps {
		switch s {
		case lastAutoStep, stepSubmit, stepWait, stepUpload: // lastAutoStep is "sign"
		default:
			return nil, fmt.Errorf("step %q is not available with options.deltaMode "+
				"(only all, recoveries, sign, submit, wait, upload, or a range of the last four)", s)
		}
	}
	return steps, nil
}
