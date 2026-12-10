package exit_certificate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"

	bridgetypes "github.com/agglayer/aggkit/aggkit/bridgesync/types"
	"github.com/ethereum/go-ethereum/common"
)

// recovery-verify.json: the file --step recoveries reads.
//
// The zkevm-proof-of-ownership-kit's submission/verify.sh writes it for one case, after re-running the case on
// the latest archived state: the case's recovery.json (version 1, built by recovery-tx/build-recovery.sh and
// validated by recovery-tx/validate-recovery.sh: one output per BridgeEvent that move.sh emitted, plus
// origin_SC_funds) with, in each output, the deposit_count it got on that state, and
// `"metadata": {"case_hash": ...}`, the case hash its signatures cover (ownership-proof/case-hash.sh).

const (
	// recoveryVersionV1 is the only `version` of recovery-verify.json.
	recoveryVersionV1 = 1

	recoveryLeafTransfer = "Transfer" // bridgeAsset
	recoveryLeafMessage  = "Message"  // bridgeMessage
)

var (
	recoveryAmountV1Re       = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
	recoveryPositiveAmountRe = regexp.MustCompile(`^[1-9][0-9]*$`)
	recoveryMetadataV1Re     = regexp.MustCompile(`^0x([0-9a-fA-F]{2})*$`)
	recoveryAddressV1Re      = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
	recoveryCaseHashRe       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// kitPlaceholders are the template addresses the kit refuses as a destination.
	kitPlaceholders = []common.Address{{}, common.HexToAddress("0x000000000000000000000000000000000000dEaD")}
)

// RecoveryTokenInfo is the token_info of an output: the token of a Transfer (ETH is 0 / 0x0…0) or the
// sender of a Message (the L2 network and the contract that called bridgeMessage).
type RecoveryTokenInfo struct {
	OriginNetwork      *uint32 `json:"origin_network"`
	OriginTokenAddress *string `json:"origin_token_address"`
}

// RecoveryOutput is one outputs[] entry of recovery-verify.json: a BridgeEvent of the simulated move, with the
// names aggkit's bridgesync uses. Pointers tell a missing field from a zero value: every field is required.
type RecoveryOutput struct {
	LeafType           *string            `json:"leaf_type"`
	TokenInfo          *RecoveryTokenInfo `json:"token_info"`
	DestinationNetwork *uint32            `json:"destination_network"`
	DestinationAddress *string            `json:"destination_address"`
	Amount             *string            `json:"amount"`
	Metadata           *string            `json:"metadata"`
	// DepositCount is the deposit count the BridgeEvent got when verify.sh re-ran move.sh on the latest archived
	// state (every exit certified so far): the exit must get this same deposit count in the delta (anti-replay).
	DepositCount *uint32 `json:"deposit_count"`
}

// RecoveryOriginSCToken is one tokens[] entry of an origin_SC_funds contract: a token (ETH is 0 / 0x0…0, also
// when a Message carries it) and the total the contract bridged out of it.
type RecoveryOriginSCToken struct {
	TokenInfo *RecoveryTokenInfo `json:"token_info"`
	Amount    *string            `json:"amount"`
}

// RecoveryOriginSCFunds is one origin_SC_funds entry: a contract that held the funds before move.sh and what
// it paid for.
type RecoveryOriginSCFunds struct {
	Address *string                  `json:"address"`
	Tokens  *[]RecoveryOriginSCToken `json:"tokens"`
}

// RecoveryVerifyMetadata is the `metadata` object verify.sh adds to the case's recovery.json.
type RecoveryVerifyMetadata struct {
	// CaseHash is the kit's case hash (sha256 over recovery.json and move.sh), the one the signatures cover.
	CaseHash *string `json:"case_hash"`
}

// RecoveryVerifyFile is recovery-verify.json.
type RecoveryVerifyFile struct {
	Version       int                      `json:"version"`
	Metadata      *RecoveryVerifyMetadata  `json:"metadata"`
	Outputs       []RecoveryOutput         `json:"outputs"`
	OriginSCFunds *[]RecoveryOriginSCFunds `json:"origin_SC_funds"`
}

// recoveryExit is a validated output.
type recoveryExit struct {
	LeafType           bridgetypes.LeafType
	TokenInfo          tokenKey
	DestinationNetwork uint32
	DestinationAddress common.Address
	Amount             *big.Int
	Metadata           []byte
	DepositCount       uint32
}

// recoverySCToken is a validated origin_SC_funds token: the origin token and the amount the contract paid.
type recoverySCToken struct {
	Token  tokenKey
	Amount *big.Int
}

// recoverySCFunds is a validated origin_SC_funds entry.
type recoverySCFunds struct {
	Contract common.Address
	Tokens   []recoverySCToken
}

// recoveryV1 is a validated recovery-verify.json.
type recoveryV1 struct {
	// CaseHash is metadata.case_hash.
	CaseHash string
	// RecoveryHash identifies the recovery itself, whatever state it was verified on: the sha256 of the file
	// without `metadata` and without the outputs' deposit_count, as canonical JSON (recoveryContentHash). The
	// same recovery packaged again with another move.sh gets another case hash but the same RecoveryHash.
	RecoveryHash  string
	Exits         []recoveryExit
	OriginSCFunds []recoverySCFunds
}

// parseRecoveryFileV1 parses and validates a recovery-verify.json: metadata.case_hash (64 lowercase hex chars)
// and the case's recovery.json with the rules of the kit's
// recovery-tx/validate-recovery.sh — no unknown fields, every field present, leaf_type Transfer/Message,
// addresses 0x + 40 hex, uint32 networks, amounts as base-10 strings, metadata as 0x hex bytes, a Transfer goes
// to network 0, and origin_SC_funds lists each contract once, each token once per contract, positive amounts,
// and per token totals what the outputs bridge — plus what a certificate exit needs: a real destination
// address, a Transfer of a positive amount, a Message with a non-empty metadata and a non-zero sender, and the
// deposit_count of every output (required here; the kit's fork assigns it). What depends on the exiting
// network or on our state (origin/destination networks, the LBT, the balances, the deposit counts the delta
// assigns) is checked later (applyRecoveries).
func parseRecoveryFileV1(data []byte) (*recoveryV1, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var rec RecoveryVerifyFile
	if err := dec.Decode(&rec); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", fileRecoveryVerify, err)
	}
	if rec.Version != recoveryVersionV1 {
		return nil, fmt.Errorf("invalid %s: version must be %d", fileRecoveryVerify, recoveryVersionV1)
	}
	if len(rec.Outputs) == 0 {
		return nil, errors.New("outputs must be a non-empty list")
	}
	out := &recoveryV1{Exits: make([]recoveryExit, 0, len(rec.Outputs))}
	var errs []error
	switch {
	case rec.Metadata == nil || rec.Metadata.CaseHash == nil:
		errs = append(errs, errors.New("missing field: metadata.case_hash (the file verify.sh writes carries it)"))
	case !recoveryCaseHashRe.MatchString(*rec.Metadata.CaseHash):
		errs = append(errs, fmt.Errorf("metadata.case_hash: must be 64 lowercase hex chars, got %q",
			*rec.Metadata.CaseHash))
	default:
		out.CaseHash = *rec.Metadata.CaseHash
	}
	for i, o := range rec.Outputs {
		e, err := parseRecoveryOutput(fmt.Sprintf("outputs[%d]", i), o)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out.Exits = append(out.Exits, *e)
	}
	funds, err := parseOriginSCFunds(rec.OriginSCFunds)
	if err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if err := checkOriginSCFundsTotals(funds, out.Exits); err != nil {
		return nil, err
	}
	out.OriginSCFunds = funds
	hash, err := recoveryContentHash(data)
	if err != nil {
		return nil, err
	}
	out.RecoveryHash = hash
	return out, nil
}

// recoveryContentHash is the sha256 of a recovery-verify.json without `metadata` and without the outputs'
// deposit_count, re-encoded as canonical JSON (object keys sorted, numbers as written): what stays the same when
// one recovery is verified on another state or packaged with another move.sh. The file is already validated.
func recoveryContentHash(data []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("invalid %s: %w", fileRecoveryVerify, err)
	}
	delete(doc, "metadata")
	outputs, _ := doc["outputs"].([]any)
	for _, o := range outputs {
		if m, ok := o.(map[string]any); ok {
			delete(m, "deposit_count")
		}
	}
	canonical, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("hash %s: %w", fileRecoveryVerify, err)
	}
	return hexSHA256(canonical), nil
}

func hexSHA256(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// recoveryETH is the token a Message's value is charged to: ETH on L1 (0 / 0x0…0), as the agglayer does
// (amountTokenKey).
var recoveryETH = tokenKey{}

// recoveryOutputToken is the token an output's amount is charged to: a Transfer's token_info, ETH for a
// Message (bridgeMessage carries msg.value).
func recoveryOutputToken(e recoveryExit) tokenKey {
	if e.LeafType == bridgetypes.LeafTypeMessage {
		return recoveryETH
	}
	return e.TokenInfo
}

// parseOriginSCFunds validates the origin_SC_funds section as the kit does: required list; each entry
// {address, tokens}, the address once; tokens a non-empty list of {token_info, amount}, each token once per
// contract, amounts positive base-10 strings.
func parseOriginSCFunds(raw *[]RecoveryOriginSCFunds) ([]recoverySCFunds, error) {
	if raw == nil {
		return nil, errors.New("missing field: origin_SC_funds")
	}
	var errs []error
	funds := make([]recoverySCFunds, 0, len(*raw))
	seen := map[common.Address]int{}
	for i, e := range *raw {
		w := fmt.Sprintf("origin_SC_funds[%d]", i)
		var f recoverySCFunds
		if e.Address == nil {
			errs = append(errs, fmt.Errorf("%s: missing field: address", w))
		} else if a, err := recoveryV1Address(w+".address", *e.Address); err != nil {
			errs = append(errs, err)
		} else {
			if prev, dup := seen[a]; dup {
				errs = append(errs, fmt.Errorf("origin_SC_funds: %s is listed more than once (entries %d and %d)",
					a.Hex(), prev, i))
			}
			seen[a] = i
			f.Contract = a
		}
		if e.Tokens == nil || len(*e.Tokens) == 0 {
			errs = append(errs, fmt.Errorf("%s.tokens: must be a non-empty list", w))
			continue
		}
		tokens := map[tokenKey]bool{}
		for j, t := range *e.Tokens {
			u := fmt.Sprintf("%s.tokens[%d]", w, j)
			tok, err := parseOriginSCToken(u, t)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if tokens[tok.Token] {
				errs = append(errs, fmt.Errorf("%s.tokens: token %d/%s is listed more than once", w,
					tok.Token.OriginNetwork, tok.Token.OriginTokenAddress.Hex()))
				continue
			}
			tokens[tok.Token] = true
			f.Tokens = append(f.Tokens, tok)
		}
		funds = append(funds, f)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return funds, nil
}

func parseOriginSCToken(u string, t RecoveryOriginSCToken) (recoverySCToken, error) {
	var tok recoverySCToken
	var errs []error
	if t.TokenInfo == nil || t.TokenInfo.OriginNetwork == nil || t.TokenInfo.OriginTokenAddress == nil {
		errs = append(errs, fmt.Errorf("%s.token_info: must be {origin_network: <uint32>, origin_token_address: "+
			"<address>}", u))
	} else if a, err := recoveryV1Address(u+".token_info.origin_token_address",
		*t.TokenInfo.OriginTokenAddress); err != nil {
		errs = append(errs, err)
	} else {
		tok.Token = tokenKey{*t.TokenInfo.OriginNetwork, a}
	}
	if t.Amount == nil || !recoveryPositiveAmountRe.MatchString(*t.Amount) {
		got := "missing"
		if t.Amount != nil {
			got = fmt.Sprintf("%q", *t.Amount)
		}
		errs = append(errs, fmt.Errorf("%s.amount: must be a positive integer in base units, written as a string, "+
			"got %s", u, got))
	} else {
		tok.Amount, _ = new(big.Int).SetString(*t.Amount, decimalBase)
	}
	return tok, errors.Join(errs...)
}

// checkOriginSCFundsTotals requires, per token, that the origin_SC_funds amounts over every contract add up to
// what the outputs bridge (recoveryOutputToken; outputs of amount 0 pay for nothing).
func checkOriginSCFundsTotals(funds []recoverySCFunds, exits []recoveryExit) error {
	want := map[tokenKey]*big.Int{}
	got := map[tokenKey]*big.Int{}
	add := func(m map[tokenKey]*big.Int, k tokenKey, v *big.Int) {
		if m[k] == nil {
			m[k] = new(big.Int)
		}
		m[k].Add(m[k], v)
	}
	for _, e := range exits {
		if e.Amount.Sign() > 0 {
			add(want, recoveryOutputToken(e), e.Amount)
		}
	}
	for _, f := range funds {
		for _, t := range f.Tokens {
			add(got, t.Token, t.Amount)
		}
	}
	keys := map[tokenKey]*big.Int{}
	for k := range want {
		keys[k] = nil
	}
	for k := range got {
		keys[k] = nil
	}
	var errs []error
	for _, k := range sortedTokenKeys(keys) {
		w, g := want[k], got[k]
		if w == nil {
			w = new(big.Int)
		}
		if g == nil {
			g = new(big.Int)
		}
		if w.Cmp(g) != 0 {
			errs = append(errs, fmt.Errorf("origin_SC_funds: token %d/%s totals %s over the contracts, but the "+
				"outputs bridge %s", k.OriginNetwork, k.OriginTokenAddress.Hex(), g, w))
		}
	}
	return errors.Join(errs...)
}

func parseRecoveryOutput(w string, o RecoveryOutput) (*recoveryExit, error) {
	var errs []error
	missing := func(field string) { errs = append(errs, fmt.Errorf("%s: missing field: %s", w, field)) }
	e := &recoveryExit{}

	switch {
	case o.LeafType == nil:
		missing("leaf_type")
	case *o.LeafType == recoveryLeafTransfer:
		e.LeafType = bridgetypes.LeafTypeAsset
	case *o.LeafType == recoveryLeafMessage:
		e.LeafType = bridgetypes.LeafTypeMessage
	default:
		errs = append(errs, fmt.Errorf("%s.leaf_type: must be %q (bridgeAsset) or %q (bridgeMessage), got %q",
			w, recoveryLeafTransfer, recoveryLeafMessage, *o.LeafType))
	}

	if o.TokenInfo == nil {
		missing("token_info")
	} else {
		if o.TokenInfo.OriginNetwork == nil {
			missing("token_info.origin_network")
		} else {
			e.TokenInfo.OriginNetwork = *o.TokenInfo.OriginNetwork
		}
		if o.TokenInfo.OriginTokenAddress == nil {
			missing("token_info.origin_token_address")
		} else if a, err := recoveryV1Address(w+".token_info.origin_token_address",
			*o.TokenInfo.OriginTokenAddress); err != nil {
			errs = append(errs, err)
		} else {
			e.TokenInfo.OriginTokenAddress = a
		}
	}

	if o.DestinationNetwork == nil {
		missing("destination_network")
	} else {
		e.DestinationNetwork = *o.DestinationNetwork
	}
	if o.DestinationAddress == nil {
		missing("destination_address")
	} else if a, err := recoveryV1Address(w+".destination_address", *o.DestinationAddress); err != nil {
		errs = append(errs, err)
	} else if isRecoveryPlaceholder(a) {
		errs = append(errs, fmt.Errorf("%s.destination_address is a placeholder (%s): the funds would be lost",
			w, a.Hex()))
	} else {
		e.DestinationAddress = a
	}

	if o.Amount == nil {
		missing("amount")
	} else if !recoveryAmountV1Re.MatchString(*o.Amount) {
		errs = append(errs, fmt.Errorf("%s.amount: must be an integer in base units, written as a string, got %q",
			w, *o.Amount))
	} else {
		e.Amount, _ = new(big.Int).SetString(*o.Amount, decimalBase)
	}

	if o.Metadata == nil {
		missing("metadata")
	} else if !recoveryMetadataV1Re.MatchString(*o.Metadata) {
		errs = append(errs, fmt.Errorf("%s.metadata: must be hex bytes (0x...), got %q", w, *o.Metadata))
	} else {
		e.Metadata, _ = hex.DecodeString(strings.TrimPrefix(*o.Metadata, "0x"))
	}

	if o.DepositCount == nil {
		missing("deposit_count")
	} else {
		e.DepositCount = *o.DepositCount
	}

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if e.LeafType == bridgetypes.LeafTypeAsset {
		if e.DestinationNetwork != 0 {
			errs = append(errs, fmt.Errorf("%s.destination_network: must be 0 (Ethereum) for a Transfer, got %d",
				w, e.DestinationNetwork))
		}
		if e.Amount.Sign() == 0 {
			errs = append(errs, fmt.Errorf("%s.amount: a Transfer of 0 cannot be a certificate exit", w))
		}
		return e, errors.Join(errs...)
	}
	// Message: the same rules as the delta mode (validateDeltaMessageExit), checked here so a case is refused
	// before anything is written. It may carry ETH (bridgeMessage is payable): its amount is charged to ETH.
	if len(e.Metadata) == 0 {
		errs = append(errs, fmt.Errorf("%s.metadata: a Message needs a non-empty metadata (the message itself)", w))
	}
	if e.TokenInfo.OriginTokenAddress == (common.Address{}) {
		errs = append(errs, fmt.Errorf("%s.token_info.origin_token_address: a Message's sender cannot be the zero "+
			"address", w))
	}
	return e, errors.Join(errs...)
}

// recoveryV1Address parses an address written as the kit writes it: 0x + 40 hex chars (any case). The zero address
// is valid here (it is ETH's origin_token_address); destinations are checked against kitPlaceholders apart.
func recoveryV1Address(field, v string) (common.Address, error) {
	if !recoveryAddressV1Re.MatchString(v) {
		return common.Address{}, fmt.Errorf("%s: must be an address (0x + 40 hex chars), got %q", field, v)
	}
	return common.HexToAddress(v), nil
}

func isRecoveryPlaceholder(a common.Address) bool {
	for _, p := range kitPlaceholders {
		if a == p {
			return true
		}
	}
	return false
}
