package exit_certificate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"

	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	bridgetypes "github.com/agglayer/aggkit/aggkit/bridgesync/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

// Recoveries step (delta mode, `--step recoveries`).
//
// It turns one recovery already verified through the zkevm-proof-of-ownership-kit — the recovery-verify.json
// that the kit's submission/verify.sh writes, see recoveries_v1.go — into the delta exits file of a delta run
// (options.deltaExitsFile) and keeps the balance files of the first run up to date, so the funds
// released by every recovery are accounted for exactly once:
//
//   - step-c-sc-locked-values.json: pendingSCLockedBalance (what the first certificate left behind) goes
//     down by the recovered amount and recoveredSCLockedBalance goes up.
//   - step-f-checks.json: the recovered amount moves from skippedSCLockedAmount to the certificate
//     (certificateAmount and lbtAmount, which Step F reports net of the skipped SC-locked value).
//   - recoveries-applied.json: the ledger of every applied case.
//
// The ownership/legitimacy of each case is NOT checked here: it is a manual prerequisite (the kit's
// verification). The step only checks that the money can be taken from the state we have, because the L2
// RPC no longer reflects reality and the agglayer offers no per-contract view.

const (
	// stepRecoveries is the explicit-only delta step that applies the recoveries.
	stepRecoveries = "recoveries"

	// dirRecoveries is the subdirectory of options.outputDir where the step writes the updated state. It is a
	// subdirectory because the delta pipeline itself writes step-f-checks.json in outputDir. The next
	// recoveries run reads it from <previousRun>/recoveries.
	dirRecoveries = "recoveries"

	fileRecoveriesLedger = "recoveries-applied.json"
	fileRecoveriesDelta  = "delta-exits.json"
	fileRecoveriesReport = "recoveries-report.md"

	// fileRecoveryVerify is the file options.recoveriesPath names, or the one read from that directory.
	fileRecoveryVerify = "recovery-verify.json"
)

// RecoveryLedgerEntry records one applied (case, output) so a case is never applied twice. Ledgers written
// before recovery-verify.json can also hold entries of the legacy recovery.json format — one per (case,
// token), without version, leafType, destinationNetwork, metadata nor depositCount, and with lockedContract —:
// they are read and written back unchanged, and their case hashes are still skipped.
type RecoveryLedgerEntry struct {
	CaseHash string `json:"caseHash"`
	Source   string `json:"source"`
	// RecoveryHash identifies the recovery whatever state it was verified on (recoveryV1.RecoveryHash). Legacy
	// entries hold the sha256 of their recovery.json instead, or nothing.
	RecoveryHash string `json:"recoveryHash,omitempty"`
	// Version of the case's file: 1; absent in legacy entries.
	Version int `json:"version,omitempty"`
	// LockedContract is set only in legacy entries (their locked_contract).
	LockedContract *common.Address `json:"lockedContract,omitempty"`
	// LeafType is the output's leaf_type (Transfer / Message); absent (legacy entries) = Transfer.
	LeafType           string         `json:"leafType,omitempty"`
	Destination        common.Address `json:"destination"`
	DestinationNetwork uint32         `json:"destinationNetwork,omitempty"`
	// Token is the L2 token whose balance the entry consumes (zero address = native, and in a Message, which
	// consumes none).
	Token common.Address `json:"token"`
	// OriginNetwork / OriginTokenAddress are the exit's token_info: the token, or a Message's sender.
	OriginNetwork      uint32         `json:"originNetwork"`
	OriginTokenAddress common.Address `json:"originTokenAddress"`
	Amount             string         `json:"amount"`
	// Metadata is the output's leaf metadata (0x hex); absent = empty.
	Metadata string `json:"metadata,omitempty"`
	// DepositCount is the deposit count the output gets in its delta (its deposit_count, checked by
	// applyRecoveries and again by the delta mode's Step G2); absent in legacy entries.
	DepositCount *uint32 `json:"depositCount,omitempty"`
}

func (l *RecoveryLedgerEntry) isMessage() bool { return l.LeafType == recoveryLeafMessage }

// recoveryCase is a recovery-verify.json plus where it came from.
type recoveryCase struct {
	Source string
	// CaseHash is the file's metadata.case_hash and RecoveryHash its recoveryV1.RecoveryHash.
	CaseHash      string
	RecoveryHash  string
	Exits         []recoveryExit
	OriginSCFunds []recoverySCFunds
}

// recoveriesState is the balance state the step reads and writes back.
type recoveriesState struct {
	LBT    []LBTEntry
	SC     []SCLockedValue
	Checks []TokenBalanceCheck
	Ledger []RecoveryLedgerEntry
	// SCRecovered is the cumulative amount recovered per (contract, token) of origin_SC_funds.
	SCRecovered []RecoveredSCFunds
	// TargetBlock is the L2 snapshot block (step-0-l2_target_block.json of the first run, carried delta to delta):
	// the block the contracts' balances are read at. Nil when the state has none.
	TargetBlock *uint64
}

// recoveryTokenReport is one row of the before/after summary.
type recoveryTokenReport struct {
	Token                         tokenKey
	PendingBefore, Recovered, Aft *big.Int
}

// recoveriesOutcome is the result of applying the cases to a state.
type recoveriesOutcome struct {
	Applied []RecoveryLedgerEntry
	Skipped []string // already-applied cases (idempotent re-runs)
	Exits   []*agglayertypes.BridgeExit
	Report  []recoveryTokenReport
	// SCBudget is the per-(contract, token) summary of the origin_SC_funds of this run.
	SCBudget []recoverySCBudgetRow
}

// --- loading the case ---

// loadRecoveryCase reads the one case of a run: options.recoveriesPath is either a file, read whatever its name,
// or a directory, of which only <dir>/recovery-verify.json is read (no other file, no subdirectory).
func loadRecoveryCase(p string) (*recoveryCase, error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, fmt.Errorf("options.recoveriesPath: %w", err)
	}
	file := p
	if info.IsDir() {
		file = filepath.Join(p, fileRecoveryVerify)
		if !fileExists(file) {
			return nil, fmt.Errorf("options.recoveriesPath %s: no %s in it (only that file is read: subdirectories "+
				"are not searched); name the file directly or put it there", p, fileRecoveryVerify)
		}
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	v, err := parseRecoveryFileV1(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return &recoveryCase{
		Source: file, CaseHash: v.CaseHash, RecoveryHash: v.RecoveryHash,
		Exits: v.Exits, OriginSCFunds: v.OriginSCFunds,
	}, nil
}

// --- applying cases ---

// applyRecoveries checks the cases against the state and, only if every check passes, updates the state
// in place and returns the new exits. On any error the state is left untouched. env carries the exiting network,
// the next deposit count and the L2 snapshot balances (recoveries_guards.go). A run has one case
// (loadRecoveryCase); several are applied in order, as if they were consecutive outputs.
//
// Rules: a case already in the ledger (same case hash) is skipped; a recovery already in the ledger under
// another case hash (the same recovery packaged again with another move.sh, recoveryV1.RecoveryHash) is an
// error; per token the new recoveries must fit in the pendingSCLockedBalance still left; a Transfer's
// token_info must be an LBT origin (not a token native to the L2); a Message must come from the L2 and go to
// another network, and the ETH it carries (if any) is charged to ETH; per (contract, token) of origin_SC_funds
// the contract's balance at the L2 snapshot must cover what earlier deltas and this case take (checkSCBudgets);
// every output's deposit_count must be the one its exit gets in this delta (checkRecoveryDepositCounts).
func applyRecoveries(st *recoveriesState, env *recoveriesEnv, cases []recoveryCase) (*recoveriesOutcome, error) {
	idx := newRecoveryIndex(st)
	applied := map[string]bool{}
	byRecoveryHash := map[string]string{} // recoveryV1.RecoveryHash → case hash
	for _, l := range st.Ledger {
		applied[l.CaseHash] = true
		if l.RecoveryHash != "" {
			byRecoveryHash[l.RecoveryHash] = l.CaseHash
		}
	}

	out := &recoveriesOutcome{}
	var errs []error
	var newCases []recoveryCase
	perToken := map[tokenKey]*big.Int{}
	accrue := func(k tokenKey, amount *big.Int) {
		if perToken[k] == nil {
			perToken[k] = new(big.Int)
		}
		perToken[k].Add(perToken[k], amount)
	}
	for _, c := range cases {
		if applied[c.CaseHash] {
			out.Skipped = append(out.Skipped, c.Source)
			continue
		}
		if prev, dup := byRecoveryHash[c.RecoveryHash]; dup && c.RecoveryHash != "" {
			errs = append(errs, fmt.Errorf("%s: the same recovery (outputs and origin_SC_funds, hash %s) is already "+
				"in the recoveries ledger under case hash %s: a recovery packaged again with another move.sh is not "+
				"applied twice", c.Source, c.RecoveryHash, prev))
			continue
		}
		applied[c.CaseHash] = true
		byRecoveryHash[c.RecoveryHash] = c.CaseHash
		entries, caseErrs := recoveryEntries(c, idx, env.L2NetworkID, accrue)
		newCases = append(newCases, c)
		errs = append(errs, caseErrs...)
		out.Applied = append(out.Applied, entries...)
	}

	report, capErrs := checkPendingCapacity(st, perToken)
	errs = append(errs, capErrs...)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	scRecovered, scRows, scErrs := checkSCBudgets(st, idx, env, newCases)
	if err := errors.Join(scErrs...); err != nil {
		return nil, err
	}
	out.Report = report
	out.SCBudget = scRows
	if len(out.Applied) == 0 {
		return out, nil
	}
	// Everything that can still fail runs before the state changes: a ledger entry must never record a recovery
	// whose delta the delta mode would then refuse.
	if err := rejectDuplicateRecoveryExits(out.Applied); err != nil {
		return nil, err
	}
	if err := checkRecoveryDepositCounts(out.Applied, env.NextDepositCount); err != nil {
		return nil, err
	}
	exits, err := buildRecoveryExits(out.Applied)
	if err != nil {
		return nil, err
	}
	applyToState(st, perToken)
	st.Ledger = append(st.Ledger, out.Applied...)
	st.SCRecovered = scRecovered
	out.Exits = exits
	return out, nil
}

// recoveryExitKey is what makes two recovery exits the same leaf in the delta mode, but the metadata of a
// Transfer (see rejectDuplicateRecoveryExits).
type recoveryExitKey struct {
	Message            bool
	Token              tokenKey
	DestinationNetwork uint32
	Destination        common.Address
	Amount             string
}

// rejectDuplicateRecoveryExits fails when two exits of this delta would be the same leaf, which the delta mode
// refuses (rejectDuplicateLeaves): two identical outputs of the case. A Transfer with an empty metadata gets the
// token's metadata in the delta mode (deltaRawMetadata), so it collides with an otherwise identical Transfer
// whatever the latter's metadata. Leaves identical to exits of previous runs are not checked here.
//
// It assumes every case passed its checks: each output then has exactly one entry, in order, so an entry's
// position within its case is its outputs[] index.
func rejectDuplicateRecoveryExits(applied []RecoveryLedgerEntry) error {
	type exit struct {
		label    string
		metadata string // 0x hex; "" = none
	}
	byKey := map[recoveryExitKey][]exit{}
	var errs []error
	outputIdx := map[string]int{} // case hash → next outputs[] index
	for _, a := range applied {
		amount, ok := new(big.Int).SetString(a.Amount, decimalBase)
		if !ok {
			return fmt.Errorf("%s: amount %q is not a base-10 integer", a.Source, a.Amount)
		}
		i := outputIdx[a.CaseHash]
		outputIdx[a.CaseHash] = i + 1
		k := recoveryExitKey{
			Message: a.isMessage(), Token: tokenKey{a.OriginNetwork, a.OriginTokenAddress},
			DestinationNetwork: a.DestinationNetwork, Destination: a.Destination, Amount: amount.String(),
		}
		metadata := strings.ToLower(a.Metadata)
		if metadata == "0x" {
			metadata = ""
		}
		byKey[k] = append(byKey[k], exit{label: fmt.Sprintf("%s: outputs[%d]", a.Source, i), metadata: metadata})
	}
	keys := make([]recoveryExitKey, 0, len(byKey))
	for k, exits := range byKey {
		if len(exits) > 1 {
			keys = append(keys, k)
		}
	}
	// deterministic error order: by the label of the first exit of each group
	sort.Slice(keys, func(i, j int) bool { return byKey[keys[i]][0].label < byKey[keys[j]][0].label })
	for _, k := range keys {
		exits := byKey[k]
		for i := range exits {
			for j := i + 1; j < len(exits); j++ {
				a, b := exits[i], exits[j]
				if a.metadata != b.metadata && (k.Message || (a.metadata != "" && b.metadata != "")) {
					continue
				}
				kind := "Transfer"
				if k.Message {
					kind = "Message"
				}
				errs = append(errs, fmt.Errorf("%s and %s are the same %s exit (token_info %d/%s, destination %d/%s, "+
					"amount %s): identical exits in one delta are refused by the delta mode — merge them into one "+
					"output (sum the amounts) or make them differ", a.label, b.label, kind, k.Token.OriginNetwork,
					k.Token.OriginTokenAddress.Hex(), k.DestinationNetwork, k.Destination.Hex(), k.Amount))
			}
		}
	}
	return errors.Join(errs...)
}

// recoveryIndex resolves tokens against the LBT: origin → L2 token, and L2 token → origin.
type recoveryIndex struct {
	wrapped  map[common.Address]tokenKey
	byOrigin map[tokenKey]common.Address
}

func newRecoveryIndex(st *recoveriesState) *recoveryIndex {
	idx := &recoveryIndex{
		wrapped:  make(map[common.Address]tokenKey, len(st.LBT)),
		byOrigin: make(map[tokenKey]common.Address, len(st.LBT)),
	}
	for _, e := range st.LBT {
		k := tokenKey{e.OriginNetwork, e.OriginTokenAddress}
		idx.wrapped[e.WrappedTokenAddress] = k
		idx.byOrigin[k] = e.WrappedTokenAddress
	}
	return idx
}

// recoveryEntries builds the ledger entries of a case: one per output, in order.
func recoveryEntries(
	c recoveryCase, idx *recoveryIndex, l2NetworkID uint32, accrue func(tokenKey, *big.Int),
) ([]RecoveryLedgerEntry, []error) {
	var entries []RecoveryLedgerEntry
	var errs []error
	for i, e := range c.Exits {
		w := fmt.Sprintf("%s: outputs[%d]", c.Source, i)
		entry := RecoveryLedgerEntry{
			CaseHash: c.CaseHash, Source: c.Source, RecoveryHash: c.RecoveryHash, Version: recoveryVersionV1,
			LeafType: e.LeafType.String(), Destination: e.DestinationAddress, DestinationNetwork: e.DestinationNetwork,
			OriginNetwork: e.TokenInfo.OriginNetwork, OriginTokenAddress: e.TokenInfo.OriginTokenAddress,
			Amount: e.Amount.String(),
		}
		depositCount := e.DepositCount
		entry.DepositCount = &depositCount
		if len(e.Metadata) > 0 {
			entry.Metadata = hexutil.Encode(e.Metadata)
		}
		if e.LeafType == bridgetypes.LeafTypeAsset {
			if e.TokenInfo.OriginNetwork == l2NetworkID {
				errs = append(errs, fmt.Errorf("%s: Transfer of %s, a token native to the L2 (origin network %d): a "+
					"recovery only bridges ETH and wrapped tokens", w, e.TokenInfo.OriginTokenAddress.Hex(), l2NetworkID))
				continue
			}
			l2Token, ok := idx.byOrigin[e.TokenInfo]
			if !ok {
				errs = append(errs, fmt.Errorf("%s: token %d/%s is not in the LBT (step-0-lbt.json)", w,
					e.TokenInfo.OriginNetwork, e.TokenInfo.OriginTokenAddress.Hex()))
				continue
			}
			entry.Token = l2Token
			accrue(e.TokenInfo, e.Amount)
			entries = append(entries, entry)
			continue
		}
		// Message: token_info is the sender, which the bridge always puts on the L2 network. The ETH it carries (if
		// any) is charged to ETH, as the agglayer does; a value-less message consumes no balance of this state.
		if e.TokenInfo.OriginNetwork != l2NetworkID {
			errs = append(errs, fmt.Errorf("%s: a Message's token_info.origin_network is the network that sent it "+
				"(the L2, %d), got %d", w, l2NetworkID, e.TokenInfo.OriginNetwork))
			continue
		}
		if e.DestinationNetwork == l2NetworkID {
			errs = append(errs, fmt.Errorf("%s: a Message to network %d, the exiting network itself, cannot be a "+
				"certificate exit", w, l2NetworkID))
			continue
		}
		if e.Amount.Sign() > 0 {
			accrue(recoveryETH, e.Amount)
		}
		entries = append(entries, entry)
	}
	return entries, errs
}

// checkPendingCapacity verifies, per token, that the new recoveries fit in pendingSCLockedBalance and in
// the skippedSCLockedAmount of Step F (when it has one for the token), and builds the before/after report.
func checkPendingCapacity(st *recoveriesState, perToken map[tokenKey]*big.Int) ([]recoveryTokenReport, []error) {
	var errs []error
	var report []recoveryTokenReport
	for _, k := range sortedTokenKeys(perToken) {
		total := perToken[k]
		sc := findSCLocked(st.SC, k)
		if sc == nil {
			errs = append(errs, fmt.Errorf("token %d/%s: no entry in step-c-sc-locked-values.json",
				k.OriginNetwork, k.OriginTokenAddress.Hex()))
			continue
		}
		pending, err := parseBigOrZero(sc.PendingSCLockedBalance)
		if err != nil {
			errs = append(errs, fmt.Errorf("token %d/%s pendingSCLockedBalance: %w",
				k.OriginNetwork, k.OriginTokenAddress.Hex(), err))
			continue
		}
		if total.Cmp(pending) > 0 {
			errs = append(errs, fmt.Errorf("token %d/%s: recovering %s exceeds pendingSCLockedBalance %s (short by %s)",
				k.OriginNetwork, k.OriginTokenAddress.Hex(), total, pending, new(big.Int).Sub(total, pending)))
			continue
		}
		if chk := findCheck(st.Checks, k); chk != nil && chk.SkippedSCLockedAmount != "" {
			skipped, err := parseBigOrZero(chk.SkippedSCLockedAmount)
			if err != nil || total.Cmp(skipped) > 0 {
				errs = append(errs, fmt.Errorf("token %d/%s: step-f-checks skippedSCLockedAmount %q cannot cover %s "+
					"(step C and step F state are inconsistent)", k.OriginNetwork, k.OriginTokenAddress.Hex(),
					chk.SkippedSCLockedAmount, total))
				continue
			}
		}
		report = append(report, recoveryTokenReport{
			Token: k, PendingBefore: pending, Recovered: total, Aft: new(big.Int).Sub(pending, total),
		})
	}
	return report, errs
}

// applyToState moves each token's recovered amount from "pending/skipped" to "recovered/certified". It
// assumes checkPendingCapacity passed.
func applyToState(st *recoveriesState, perToken map[tokenKey]*big.Int) {
	for k, total := range perToken {
		sc := findSCLocked(st.SC, k)
		pending, _ := parseBigOrZero(sc.PendingSCLockedBalance)
		already, _ := parseBigOrZero(sc.RecoveredSCLockedBalance)
		sc.PendingSCLockedBalance = new(big.Int).Sub(pending, total).String()
		sc.RecoveredSCLockedBalance = new(big.Int).Add(already, total).String()

		chk := findCheck(st.Checks, k)
		if chk == nil {
			continue
		}
		// Step F reports lbtAmount already net of the skipped SC-locked value (== certificateAmount), so the
		// recovered amount raises both and lowers the skipped one.
		cert, _ := parseBigOrZero(chk.CertificateAmount)
		chk.CertificateAmount = new(big.Int).Add(cert, total).String()
		if chk.LBTAmount != "" {
			lbt, _ := parseBigOrZero(chk.LBTAmount)
			chk.LBTAmount = new(big.Int).Add(lbt, total).String()
		}
		if chk.SkippedSCLockedAmount != "" {
			skipped, _ := parseBigOrZero(chk.SkippedSCLockedAmount)
			chk.SkippedSCLockedAmount = new(big.Int).Sub(skipped, total).String()
		}
	}
}

// buildRecoveryExits builds the delta exits of the applied entries: one exit per output, field by field and in
// the order of the cases and of their outputs — the order of the BridgeEvents of the kit's simulated move, which
// their deposit counts follow: they are never merged nor reordered.
func buildRecoveryExits(applied []RecoveryLedgerEntry) ([]*agglayertypes.BridgeExit, error) {
	exits := make([]*agglayertypes.BridgeExit, 0, len(applied))
	for _, a := range applied {
		amount, ok := new(big.Int).SetString(a.Amount, decimalBase)
		if !ok {
			return nil, fmt.Errorf("%s: amount %q is not a base-10 integer", a.Source, a.Amount)
		}
		metadata, err := ledgerMetadata(a)
		if err != nil {
			return nil, err
		}
		leafType := bridgetypes.LeafTypeAsset
		if a.isMessage() {
			leafType = bridgetypes.LeafTypeMessage
		}
		exits = append(exits, &agglayertypes.BridgeExit{
			LeafType: leafType,
			TokenInfo: &agglayertypes.TokenInfo{
				OriginNetwork: a.OriginNetwork, OriginTokenAddress: a.OriginTokenAddress,
			},
			DestinationNetwork: a.DestinationNetwork,
			DestinationAddress: a.Destination,
			Amount:             amount,
			Metadata:           metadata,
		})
	}
	return exits, nil
}

// ledgerMetadata decodes the metadata of a ledger entry.
func ledgerMetadata(a RecoveryLedgerEntry) ([]byte, error) {
	if a.Metadata == "" {
		return nil, nil
	}
	b, err := hexutil.Decode(a.Metadata)
	if err != nil {
		return nil, fmt.Errorf("%s: metadata %q: %w", a.Source, a.Metadata, err)
	}
	return b, nil
}

func findSCLocked(sc []SCLockedValue, k tokenKey) *SCLockedValue {
	for i := range sc {
		if sc[i].OriginNetwork == k.OriginNetwork && sc[i].OriginTokenAddress == k.OriginTokenAddress {
			return &sc[i]
		}
	}
	return nil
}

func findCheck(checks []TokenBalanceCheck, k tokenKey) *TokenBalanceCheck {
	for i := range checks {
		if checks[i].OriginNetwork == k.OriginNetwork &&
			common.HexToAddress(checks[i].OriginTokenAddress) == k.OriginTokenAddress {
			return &checks[i]
		}
	}
	return nil
}

func sortedTokenKeys(m map[tokenKey]*big.Int) []tokenKey {
	keys := make([]tokenKey, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].OriginNetwork != keys[j].OriginNetwork {
			return keys[i].OriginNetwork < keys[j].OriginNetwork
		}
		return bytes.Compare(keys[i].OriginTokenAddress[:], keys[j].OriginTokenAddress[:]) < 0
	})
	return keys
}

// parseBigOrZero parses a base-10 integer; the empty string is 0.
func parseBigOrZero(s string) (*big.Int, error) {
	if s == "" {
		return new(big.Int), nil
	}
	v, ok := new(big.Int).SetString(s, decimalBase)
	if !ok {
		return nil, fmt.Errorf("%q is not a base-10 integer", s)
	}
	return v, nil
}

// --- step orchestration ---

// recoveriesStateDir returns where the state this run starts from lives: <previousRun>/recoveries when a
// previous recoveries run left it there, otherwise the previous run's own files — but only when that run
// is a first (non-delta) run, whose step-c / step-f files are the original ones. A previous delta without
// recoveries state would make us start from stale balances, so that is an error.
func recoveriesStateDir(previousRun string) (string, error) {
	sub := filepath.Join(previousRun, dirRecoveries)
	if fileExists(filepath.Join(sub, fileStepCSCLockedValues)) {
		return sub, nil
	}
	if fileExists(filepath.Join(previousRun, fileDeltaManifest)) {
		return "", fmt.Errorf("previous run %s is a delta run without %s/ state: the balances it would start from "+
			"are stale; run --step recoveries on every delta (or restore that directory)", previousRun, dirRecoveries)
	}
	return previousRun, nil
}

func loadRecoveriesState(dir string) (*recoveriesState, error) {
	st := &recoveriesState{}
	if err := loadJSON(dir, fileStep0LBT, &st.LBT); err != nil {
		return nil, err
	}
	if err := loadJSON(dir, fileStepCSCLockedValues, &st.SC); err != nil {
		return nil, err
	}
	if err := loadJSON(dir, fileStepFChecks, &st.Checks); err != nil {
		return nil, err
	}
	if err := loadOptionalJSON(dir, fileRecoveriesLedger, &st.Ledger); err != nil {
		return nil, err
	}
	if err := loadOptionalJSON(dir, fileRecoveriesSCFunds, &st.SCRecovered); err != nil {
		return nil, err
	}
	if fileExists(filepath.Join(dir, fileStep0TargetBlock)) {
		var block uint64
		if err := loadJSON(dir, fileStep0TargetBlock, &block); err != nil {
			return nil, err
		}
		st.TargetBlock = &block
	}
	return st, nil
}

// runRecoveries is the `--step recoveries` entry point: it reads the state of options.previousRun and the
// case of options.recoveriesPath (loadRecoveryCase), and writes the updated state, the ledger and the delta
// exits file to <outputDir>/recoveries. It never modifies the previous run.
func runRecoveries(ctx context.Context, cfg *Config) error {
	if cfg.Options.RecoveriesPath == "" {
		return fmt.Errorf("step %s requires options.recoveriesPath", stepRecoveries)
	}
	if sameDir(cfg.Options.OutputDir, cfg.Options.PreviousRun) {
		return fmt.Errorf("options.outputDir and options.previousRun must be different directories (%s)",
			cfg.Options.OutputDir)
	}
	outDir := filepath.Join(cfg.Options.OutputDir, dirRecoveries)
	if fileExists(filepath.Join(outDir, fileRecoveriesLedger)) || fileExists(filepath.Join(outDir, fileRecoveriesDelta)) {
		return fmt.Errorf("%s already holds the recoveries of an earlier --step recoveries run for this delta: "+
			"running it again would overwrite them and drop those cases (the state is always read from "+
			"options.previousRun). Put every case of this delta in options.recoveriesPath and remove %s to "+
			"regenerate, or use a new options.outputDir", outDir, outDir)
	}
	stateDir, err := recoveriesStateDir(cfg.Options.PreviousRun)
	if err != nil {
		return err
	}
	st, err := loadRecoveriesState(stateDir)
	if err != nil {
		return fmt.Errorf("load recoveries state from %s: %w", stateDir, err)
	}
	c, err := loadRecoveryCase(cfg.Options.RecoveriesPath)
	if err != nil {
		return err
	}
	cases := []recoveryCase{*c}
	log.Infof("Recoveries: case %s from %s (%d outputs); state from %s (%d ledger entries)",
		c.CaseHash, c.Source, len(c.Exits), stateDir, len(st.Ledger))

	env, err := newRecoveriesEnv(ctx, cfg, st, cases)
	if err != nil {
		return err
	}
	out, err := applyRecoveries(st, env, cases)
	if err != nil {
		return fmt.Errorf("recoveries not applied (nothing written): %w", err)
	}
	for _, s := range out.Skipped {
		log.Infof("skipped %s: case already applied (same case hash)", s)
	}
	for _, r := range out.Report {
		log.Infof("token %d/%s: pending %s - recovered %s = %s",
			r.Token.OriginNetwork, r.Token.OriginTokenAddress.Hex(), r.PendingBefore, r.Recovered, r.Aft)
	}
	if len(out.Applied) == 0 {
		log.Info("nothing to apply: the case is already in the ledger")
		return nil
	}
	return writeRecoveriesOutput(outDir, st, out)
}

func writeRecoveriesOutput(dir string, st *recoveriesState, out *recoveriesOutcome) error {
	if err := os.MkdirAll(dir, dirPermissions); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	scRecovered := st.SCRecovered
	if scRecovered == nil {
		scRecovered = []RecoveredSCFunds{}
	}
	if st.TargetBlock != nil { // carried so the next delta reads the balances at the same snapshot block
		if err := saveJSON(dir, fileStep0TargetBlock, *st.TargetBlock); err != nil {
			return err
		}
	}
	for _, w := range []struct {
		name string
		data any
	}{
		{fileStep0LBT, st.LBT}, // unchanged: copied so this dir is a complete state for the next run
		{fileStepCSCLockedValues, st.SC},
		{fileStepFChecks, st.Checks},
		{fileRecoveriesLedger, st.Ledger},
		{fileRecoveriesSCFunds, scRecovered},
		{fileRecoveriesDelta, &DeltaExitsFile{BridgeExits: out.Exits}},
	} {
		if err := saveJSON(dir, w.name, w.data); err != nil {
			return err
		}
	}
	report := recoveriesReport(out)
	path := filepath.Join(dir, fileRecoveriesReport)
	if err := os.WriteFile(path, []byte(report), filePermissions); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	log.Infof("Written: %s", path)
	log.Infof("Delta exits file for options.deltaExitsFile: %s", filepath.Join(dir, fileRecoveriesDelta))
	return nil
}

func recoveriesReport(out *recoveriesOutcome) string {
	var b strings.Builder
	transfers, messages := 0, 0
	for _, e := range out.Exits {
		if e.LeafType == bridgetypes.LeafTypeMessage {
			messages++
		} else {
			transfers++
		}
	}
	fmt.Fprintf(&b, "# Recoveries applied\n\nNew ledger entries: %d · exits: %d (Transfer: %d, Message: %d)\n\n",
		len(out.Applied), len(out.Exits), transfers, messages)
	if messages > 0 {
		fmt.Fprintf(&b, "The %d Message exit(s) move only the ETH they carry, charged to ETH below (what they trigger "+
			"on the destination network is not checked here).\n\n", messages)
	}
	b.WriteString("| origin | pending before | recovered | pending after |\n|---|---:|---:|---:|\n")
	for _, r := range out.Report {
		fmt.Fprintf(&b, "| %d/%s | %s | %s | %s |\n",
			r.Token.OriginNetwork, r.Token.OriginTokenAddress.Hex(), r.PendingBefore, r.Recovered, r.Aft)
	}
	if len(out.SCBudget) > 0 {
		b.WriteString("\n## Origin contracts (balance at the L2 snapshot block)\n\n" +
			"| contract | origin | snapshot | recovered before | this run | left |\n|---|---|---:|---:|---:|---:|\n")
		for _, r := range out.SCBudget {
			fmt.Fprintf(&b, "| %s | %d/%s | %s | %s | %s | %s |\n", r.Contract.Hex(), r.Token.OriginNetwork,
				r.Token.OriginTokenAddress.Hex(), r.Snapshot, r.Before, r.Recovered, r.Aft)
		}
	}
	return b.String()
}
