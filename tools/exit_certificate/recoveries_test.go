package exit_certificate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

var (
	recWrapped = common.HexToAddress("0x00000000000000000000000000000000000000b1") // L2 address of the ERC-20
	recOrigin  = common.HexToAddress("0x00000000000000000000000000000000000000a1") // its L1 origin
	recDest1   = "0x2222222222222222222222222222222222222222"
	recDest2   = "0x3333333333333333333333333333333333333333"
)

const (
	recL2Network     = 1      // network ID of the exiting L2
	recNativePending = "1000" // pending native SC-locked
	recTokenPending  = "500"  // pending ERC-20 SC-locked
)

// newRecoveriesState builds a state shaped like the first run's files: native + one ERC-20 token, each
// with a pendingSCLockedBalance and the matching Step F check (lbt == certificate, skipped == pending).
func newRecoveriesState() *recoveriesState {
	return &recoveriesState{
		LBT: []LBTEntry{
			{WrappedTokenAddress: common.Address{}, OriginNetwork: 0, OriginTokenAddress: common.Address{}, Balance: "5000"},
			{WrappedTokenAddress: recWrapped, OriginNetwork: 0, OriginTokenAddress: recOrigin, Balance: "800"},
		},
		SC: []SCLockedValue{
			{OriginNetwork: 0, OriginTokenAddress: common.Address{}, PendingSCLockedBalance: recNativePending},
			{WrappedTokenAddress: recWrapped, OriginNetwork: 0, OriginTokenAddress: recOrigin,
				PendingSCLockedBalance: recTokenPending},
		},
		Checks: []TokenBalanceCheck{
			{OriginNetwork: 0, OriginTokenAddress: common.Address{}.Hex(), LBTAmount: "4000", CertificateAmount: "4000",
				Match: true, SkippedSCLockedAmount: recNativePending},
			{OriginNetwork: 0, OriginTokenAddress: recOrigin.Hex(), LBTAmount: "300", CertificateAmount: "300",
				Match: true, SkippedSCLockedAmount: recTokenPending},
		},
	}
}

// nativeTransfer is a Transfer of ETH (0 / 0x0…0) to recDest1.
func nativeTransfer(amount string) string {
	return v1Output("Transfer", 0, common.Address{}, 0, recDest1, amount, "0x")
}

func TestApplyRecoveries_UpdatesBalances(t *testing.T) {
	st := newRecoveriesState()
	out, err := applyRecoveries(st, testRecEnv(), []recoveryCase{v1Case(t, "c1", "h1", v1Doc(
		nativeTransfer("100"), v1Output("Transfer", 0, recOrigin, 0, recDest1, "50", "0x")))})
	require.NoError(t, err)

	// step C: pending down, recovered up.
	require.Equal(t, "900", st.SC[0].PendingSCLockedBalance)
	require.Equal(t, "100", st.SC[0].RecoveredSCLockedBalance)
	require.Equal(t, "450", st.SC[1].PendingSCLockedBalance)
	require.Equal(t, "50", st.SC[1].RecoveredSCLockedBalance)
	// step F: lbt and certificate up (they stay equal), skipped down.
	require.Equal(t, "4100", st.Checks[0].CertificateAmount)
	require.Equal(t, "4100", st.Checks[0].LBTAmount)
	require.Equal(t, "900", st.Checks[0].SkippedSCLockedAmount)
	require.Equal(t, "350", st.Checks[1].CertificateAmount)
	require.Equal(t, "450", st.Checks[1].SkippedSCLockedAmount)
	// the ledger holds every (case, output), and there is one exit per output.
	require.Len(t, st.Ledger, 2)
	require.Len(t, out.Applied, 2)
	require.Len(t, out.Exits, 2)
}

func TestApplyRecoveries_Idempotent(t *testing.T) {
	st := newRecoveriesState()
	c := v1Case(t, "c1", "h1", v1Doc(nativeTransfer("100")))
	_, err := applyRecoveries(st, testRecEnv(), []recoveryCase{c})
	require.NoError(t, err)

	out, err := applyRecoveries(st, testRecEnv(), []recoveryCase{c}) // same case hash, again
	require.NoError(t, err)
	require.Equal(t, []string{"c1"}, out.Skipped)
	require.Empty(t, out.Applied)
	require.Equal(t, "900", st.SC[0].PendingSCLockedBalance, "applying twice must not move the balance twice")
	require.Len(t, st.Ledger, 1)
}

func TestApplyRecoveries_SameCaseTwiceInBatch(t *testing.T) {
	st := newRecoveriesState()
	c := v1Case(t, "c1", "h1", v1Doc(nativeTransfer("100")))
	dup := c
	dup.Source = "c1-copy"
	out, err := applyRecoveries(st, testRecEnv(), []recoveryCase{c, dup})
	require.NoError(t, err)
	require.Equal(t, []string{"c1-copy"}, out.Skipped)
	require.Equal(t, "900", st.SC[0].PendingSCLockedBalance)
}

func TestApplyRecoveries_Errors_LeaveStateUntouched(t *testing.T) {
	tests := map[string]struct {
		doc  string
		want string
	}{
		"exceeds pending": {v1Doc(nativeTransfer("1001")), "exceeds pendingSCLockedBalance"},
		"outputs that together exceed pending": {
			v1Doc(nativeTransfer("600"), v1Output("Transfer", 0, common.Address{}, 0, recDest2, "401", "0x")),
			"short by 1"},
		"unknown token": {
			v1Doc(v1Output("Transfer", 0, common.HexToAddress("0xff"), 0, recDest1, "1", "0x")), "not in the LBT"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			st := newRecoveriesState()
			_, err := applyRecoveries(st, testRecEnv(), []recoveryCase{v1Case(t, "c", "h", tc.doc)})
			require.ErrorContains(t, err, tc.want)
			require.Equal(t, newRecoveriesState(), st, "state must not change on error (all or nothing)")
		})
	}
}

func TestApplyRecoveries_InconsistentStepF(t *testing.T) {
	st := newRecoveriesState()
	st.Checks[0].SkippedSCLockedAmount = "10" // less than the pending in step C
	_, err := applyRecoveries(st, testRecEnv(), []recoveryCase{v1Case(t, "c", "h", v1Doc(nativeTransfer("100")))})
	require.ErrorContains(t, err, "inconsistent")
}

// options.recoveriesPath is one file, whatever its name, or a directory of which only recovery-verify.json is
// read: no subdirectory, no kit .tgz, no recovery.json.
func TestLoadRecoveryCase(t *testing.T) {
	doc := v1Doc(nativeTransfer("100"))
	var parsed struct {
		Metadata struct {
			CaseHash string `json:"case_hash"`
		} `json:"metadata"`
	}
	require.NoError(t, json.Unmarshal([]byte(doc), &parsed))

	// a directory: <dir>/recovery-verify.json.
	dir := t.TempDir()
	verify := filepath.Join(dir, fileRecoveryVerify)
	require.NoError(t, os.WriteFile(verify, []byte(doc), 0o600))
	c, err := loadRecoveryCase(dir)
	require.NoError(t, err)
	require.Equal(t, verify, c.Source)
	require.Equal(t, parsed.Metadata.CaseHash, c.CaseHash, "the case hash is metadata.case_hash")
	require.Len(t, c.Exits, 1)

	// a file, whatever its name.
	named := filepath.Join(t.TempDir(), "case-0412-verified.json")
	require.NoError(t, os.WriteFile(named, []byte(doc), 0o600))
	c, err = loadRecoveryCase(named)
	require.NoError(t, err)
	require.Equal(t, named, c.Source)

	// a directory without the file is an error, even if a subdirectory or another file has a case.
	nested := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(nested, "case-1"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nested, "case-1", fileRecoveryVerify), []byte(doc), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(nested, "recovery.json"), []byte(doc), 0o600))
	_, err = loadRecoveryCase(nested)
	require.ErrorContains(t, err, "no recovery-verify.json in it")
	require.ErrorContains(t, err, "subdirectories are not searched")

	// what earlier versions read is refused: a kit .tgz, a legacy recovery.json, a recovery.json without metadata.
	tgz := filepath.Join(t.TempDir(), "case.tgz")
	require.NoError(t, os.WriteFile(tgz, []byte{0x1f, 0x8b, 0x08, 0x00}, 0o600))
	_, err = loadRecoveryCase(tgz)
	require.ErrorContains(t, err, "invalid recovery-verify.json")
	legacy := filepath.Join(t.TempDir(), "recovery.json")
	require.NoError(t, os.WriteFile(legacy, []byte(`{"locked_contract":"0x1111111111111111111111111111111111111111",`+
		`"destination":"`+recDest1+`","funds":[{"token":"native","amount":"100"}]}`), 0o600))
	_, err = loadRecoveryCase(legacy)
	require.ErrorContains(t, err, "unknown field")
	plain := filepath.Join(t.TempDir(), "recovery.json")
	require.NoError(t, os.WriteFile(plain, []byte(strings.Replace(doc, `"metadata":{"case_hash":"`+
		parsed.Metadata.CaseHash+`"},`, ``, 1)), 0o600))
	_, err = loadRecoveryCase(plain)
	require.ErrorContains(t, err, "missing field: metadata.case_hash")

	_, err = loadRecoveryCase(filepath.Join(t.TempDir(), "missing"))
	require.ErrorContains(t, err, "options.recoveriesPath")
}

func writeJSONFile(t *testing.T, dir, name string, v any) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	b, err := json.Marshal(v)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), b, 0o600))
}

// writeFirstRun writes the files of a first (non-delta) run that --step recoveries reads: the balance state, the
// L2 snapshot block and an exit tree of `leaves` leaves.
func writeFirstRun(t *testing.T, dir string, leaves int) {
	t.Helper()
	st := newRecoveriesState()
	writeJSONFile(t, dir, fileStep0LBT, st.LBT)
	writeJSONFile(t, dir, fileStepCSCLockedValues, st.SC)
	writeJSONFile(t, dir, fileStepFChecks, st.Checks)
	writeJSONFile(t, dir, fileStep0TargetBlock, uint64(1234))
	writeLiteTree(t, filepath.Join(dir, fileStepGLiteDB), baseLeaves(leaves))
}

// Running --step recoveries again into the same outputDir would overwrite its state (which is always read
// from previousRun) and drop the earlier case: it must fail instead.
func TestRunRecoveries_RefusesToOverwriteEarlierOutput(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "output-first")
	writeFirstRun(t, first, 5)
	caseDir := filepath.Join(root, "case")
	require.NoError(t, os.MkdirAll(caseDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(caseDir, fileRecoveryVerify), []byte(v1DocAt(5,
		nativeTransfer("100"))), 0o600))
	cfg := &Config{L2NetworkID: recL2Network, L2RPCURL: balanceRPCStub(t, 1234), Options: Options{
		DeltaMode: true, PreviousRun: first, OutputDir: filepath.Join(root, "output-delta-1"), RecoveriesPath: caseDir,
	}}
	require.NoError(t, runRecoveries(t.Context(), cfg))
	exitsFile := filepath.Join(cfg.Options.OutputDir, dirRecoveries, fileRecoveriesDelta)
	before, err := os.ReadFile(exitsFile)
	require.NoError(t, err)

	// another case arrives before the delta is generated: re-running into the same dir is refused ...
	require.NoError(t, os.WriteFile(filepath.Join(caseDir, fileRecoveryVerify), []byte(v1DocAt(5,
		v1Output("Transfer", 0, common.Address{}, 0, recDest2, "5", "0x"))), 0o600))
	require.ErrorContains(t, runRecoveries(t.Context(), cfg), "already holds the recoveries of an earlier")
	after, err := os.ReadFile(exitsFile)
	require.NoError(t, err)
	require.Equal(t, string(before), string(after), "the earlier output is left untouched")

	// ... and removing the directory regenerates it with the case now in recoveriesPath.
	require.NoError(t, os.RemoveAll(filepath.Join(cfg.Options.OutputDir, dirRecoveries)))
	require.NoError(t, runRecoveries(t.Context(), cfg))
	exits, err := LoadDeltaExits(exitsFile, recL2Network)
	require.NoError(t, err)
	require.Len(t, exits, 1)
	require.Equal(t, "5", exits[0].Amount.String())
}

func TestRecoveriesStateDir(t *testing.T) {
	dir := t.TempDir()
	// first (non-delta) run: its own files.
	got, err := recoveriesStateDir(dir)
	require.NoError(t, err)
	require.Equal(t, dir, got)

	// a delta run without recoveries/ state is refused.
	require.NoError(t, os.WriteFile(filepath.Join(dir, fileDeltaManifest), []byte("{}"), 0o600))
	_, err = recoveriesStateDir(dir)
	require.ErrorContains(t, err, "stale")

	// ... and with it, it is used.
	writeJSONFile(t, filepath.Join(dir, dirRecoveries), fileStepCSCLockedValues, []SCLockedValue{})
	got, err = recoveriesStateDir(dir)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(dir, dirRecoveries), got)
}

func TestRunRecoveries_RequiresPathAndDistinctDirs(t *testing.T) {
	require.ErrorContains(t, runRecoveries(t.Context(), &Config{Options: Options{}}), "recoveriesPath")
	d := t.TempDir()
	require.ErrorContains(t,
		runRecoveries(t.Context(), &Config{Options: Options{PreviousRun: d, OutputDir: d, RecoveriesPath: d}}),
		"different directories")
}
