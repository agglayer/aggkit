package chaingersender

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/aggoraclecommittee"
	"github.com/agglayer/aggkit/aggkit/aggoracle/gervalidator"
	"github.com/agglayer/aggkit/aggkit/aggoracle/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

const (
	injectGERFuncName = "injectGER"

	// maxValidators is the maximum number of validators of the contract (uint8 indexes)
	maxValidators = 255

	// selectorLength is the length of the selector of a custom error
	selectorLength = 4
)

var (
	// ErrGERPendingTimeout is returned when the GER is not injected before PendingGERTimeout
	ErrGERPendingTimeout = errors.New("the GER was pending for too long")
	// ErrInjectAttemptsExhausted is returned when the GER couldn't be injected in MaxInjectAttempts attempts
	ErrInjectAttemptsExhausted = errors.New("the GER couldn't be injected")
)

// CommitteeV2Config is the configuration of the CommitteeV2Sender
type CommitteeV2Config struct {
	// CollectRetryInterval is the time to wait before the next attempt: when the threshold of signatures was
	// not reached but it still can be, and after an attempt that failed
	CollectRetryInterval time.Duration
	// MaxInjectAttempts is how many attempts fail (the committee changed after collecting the signatures, or the
	// transaction failed) before giving up with the GER. Waiting for the validators is not an attempt
	MaxInjectAttempts int
	// PendingGERTimeout is how long a GER is kept pending: 0 means until it is injected
	PendingGERTimeout time.Duration
	// ValidatorURLOverrides replaces the URL registered on-chain of the validators (or sets it, if empty)
	ValidatorURLOverrides map[common.Address]string
}

// attemptOutcome is the result of an attempt to inject a GER
type attemptOutcome int

const (
	// outcomeDone: there is nothing left to do with the GER (injected, or it already was)
	outcomeDone attemptOutcome = iota
	// outcomePending: the validators are not ready to sign the GER, but they can be later. Not an error
	outcomePending
	// outcomeRetry: the attempt failed in a way that collecting the signatures again can solve: the committee
	// changed, or the transaction failed. It comes with the error
	outcomeRetry
	// outcomeFail: the GER can't be injected (or the processing was cancelled). It comes with the error
	outcomeFail
)

// verification is the result of verifying the signatures with the contract
type verification int

const (
	verificationValid verification = iota
	verificationAlreadyInjected
	verificationCommitteeChanged
	verificationFailed
)

// CommitteeV2Sender sends the GERs to the AggOracleCommittee v2: it collects the signatures of the
// GER validators and injects the GER with a single transaction, sent by the proposer
// (the account of the EthTxManager).
//
// A GER that is not final yet for the validators is kept pending (and the new GERs are skipped, as they
// would restart the collection) until it is injected, it can't be injected (the validators reject it) or
// PendingGERTimeout expires. Skipping the intermediate GERs is safe: a later GER includes the exits of the
// previous ones.
// inFlightTx is an injectGER transaction that is in the transaction manager and was not seen mined yet
type inFlightTx struct {
	ger common.Hash
	id  common.Hash
}

type CommitteeV2Sender struct {
	logger *log.Logger
	cfg    CommitteeV2Config

	l2GERManager types.L2GERManagerContract

	committee     types.AggOracleCommitteeV2Contract
	committeeAddr common.Address
	committeeABI  *abi.ABI

	collector types.GERSignatureCollector
	submitter *txSubmitter
	proposer  common.Address

	// processing makes only one GER to be processed at the same time
	processing sync.Mutex

	// statusMu protects status, that is read by the calls to ProcessGER that skip their GER
	statusMu sync.Mutex
	// status is what is being done with the GER being processed (zero if none), to explain the skips
	status processingStatus

	// inFlight is the injectGER transaction that was left in the transaction manager when the processing of its
	// GER was cancelled or timed out (PendingGERTimeout) while it was being mined. The next attempt with the same GER
	// monitors it again instead of collecting the signatures again: a second transaction would revert with
	// GERAlreadyInjected and waste its gas. It is only used while holding processing
	inFlight *inFlightTx

	// lastCommittee is the last state of the committee that was read, to log its changes. It is only used by
	// the constructor and while holding processing
	lastCommittee *committeeSnapshot
}

// committeeSnapshot is the state of the committee read at some point
type committeeSnapshot struct {
	threshold int
	// onChain are the validators as registered on the contract
	onChain []gervalidator.Validator
	// validators are the validators to ask: onChain with the URL overrides applied (same order)
	validators []gervalidator.Validator
}

// gerStage is what the sender is doing with the GER being processed
type gerStage int

const (
	// stageChecking: checking if the GER is already injected and reading the committee
	stageChecking gerStage = iota
	// stageCollecting: asking the validators for their signatures
	stageCollecting
	// stageWaitingValidators: the threshold of signatures was not reached yet, waiting to ask again
	stageWaitingValidators
	// stageVerifying: verifying the collected signatures with the committee (verifyGER)
	stageVerifying
	// stageMining: the injectGER transaction was sent, waiting for it to be mined
	stageMining
	// stageWaitingRetry: an attempt failed, waiting before the next one
	stageWaitingRetry
)

// String describes the stage, to be used in the logs
func (g gerStage) String() string {
	switch g {
	case stageChecking:
		return "checking if it is already injected"
	case stageCollecting:
		return "collecting the signatures of the validators"
	case stageWaitingValidators:
		return "waiting for the validators, not enough signatures yet"
	case stageVerifying:
		return "verifying the signatures with the committee"
	case stageMining:
		return "injectGER transaction sent, waiting for it to be mined"
	case stageWaitingRetry:
		return "the last attempt failed, waiting to retry"
	default:
		return fmt.Sprintf("unknown stage %d", int(g))
	}
}

// processingStatus is the state of the GER being processed
type processingStatus struct {
	ger            common.Hash
	startedAt      time.Time
	stage          gerStage
	stageStartedAt time.Time
	// detail completes the stage: signatures collected, last error...
	detail string
	// failedAttempts is the number of attempts that failed (MaxInjectAttempts is the limit)
	failedAttempts int
}

// NewCommitteeV2Sender creates the sender and validates, at startup, that it can work with the committee:
//   - the contract is a v2 committee of the L2 GER manager, and it is its globalExitRootUpdater
//   - the account of the EthTxManager is the proposer of the committee
//   - the committee has, at least, threshold validators that can be reached (URL registered or overridden)
func NewCommitteeV2Sender(
	ctx context.Context,
	logger *log.Logger,
	evmCfg EVMConfig,
	cfg CommitteeV2Config,
	committeeAddr common.Address,
	l2GERManager types.L2GERManagerContract,
	committee types.AggOracleCommitteeV2Contract,
	collector types.GERSignatureCollector,
	ethTxMan types.EthTxManager,
) (*CommitteeV2Sender, error) {
	if cfg.MaxInjectAttempts < 1 {
		return nil, fmt.Errorf("MaxInjectAttempts must be at least 1, got %d", cfg.MaxInjectAttempts)
	}
	if cfg.CollectRetryInterval <= 0 {
		return nil, fmt.Errorf("CollectRetryInterval must be greater than 0, got %s", cfg.CollectRetryInterval)
	}

	committeeABI, err := aggoraclecommittee.AggoraclecommitteeMetaData.GetAbi()
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve the AggOracleCommittee v2 ABI: %w", err)
	}

	sender := &CommitteeV2Sender{
		logger:        logger,
		cfg:           cfg,
		l2GERManager:  l2GERManager,
		committee:     committee,
		committeeAddr: committeeAddr,
		committeeABI:  committeeABI,
		collector:     collector,
		proposer:      ethTxMan.From(),
		submitter: &txSubmitter{
			logger:              logger,
			ethTxMan:            ethTxMan,
			gasOffset:           evmCfg.GasOffset,
			waitPeriodMonitorTx: evmCfg.WaitPeriodMonitorTx.Duration,
		},
	}

	if err := sender.validate(ctx, evmCfg.GlobalExitRootL2Addr); err != nil {
		return nil, err
	}
	pendingTimeout := cfg.PendingGERTimeout.String()
	if cfg.PendingGERTimeout <= 0 {
		pendingTimeout = "no limit"
	}
	logger.Info(prefixLines(fmt.Sprintf("CommitteeV2Sender initialized:"+
		"\n  CollectRetryInterval: %s"+
		"\n  MaxInjectAttempts: %d"+
		"\n  PendingGERTimeout: %s"+
		"\n  ValidatorURLOverrides: %d"+
		"\n  the committee is read again on every attempt to inject a new GER",
		cfg.CollectRetryInterval, cfg.MaxInjectAttempts, pendingTimeout, len(cfg.ValidatorURLOverrides))))

	return sender, nil
}

// validate checks the committee can be used by this sender
func (s *CommitteeV2Sender) validate(ctx context.Context, l2GERManagerAddr common.Address) error {
	opts := &bind.CallOpts{Context: ctx}

	version, err := s.committee.Version(opts)
	if err != nil {
		return fmt.Errorf("failed to read the version of the AggOracleCommittee %s: %w", s.committeeAddr, err)
	}
	if !strings.HasPrefix(version, "v2.") {
		return fmt.Errorf("the contract %s is not an AggOracleCommittee v2: its version is %q", s.committeeAddr, version)
	}

	gerManager, err := s.committee.AgglayerGERL2(opts)
	if err != nil {
		return fmt.Errorf("failed to read agglayerGERL2 from the AggOracleCommittee %s: %w", s.committeeAddr, err)
	}
	if gerManager != l2GERManagerAddr {
		return fmt.Errorf("the AggOracleCommittee %s works with the L2 GER manager %s, but %s is configured",
			s.committeeAddr, gerManager, l2GERManagerAddr)
	}

	updater, err := s.l2GERManager.GlobalExitRootUpdater(opts)
	if err != nil {
		return fmt.Errorf("failed to read the GER updater from the L2 GER manager %s: %w", l2GERManagerAddr, err)
	}
	if updater != s.committeeAddr {
		return fmt.Errorf("the AggOracleCommittee %s is not the GER updater of the L2 GER manager %s (it is %s)",
			s.committeeAddr, l2GERManagerAddr, updater)
	}

	proposer, err := s.committee.Proposer(opts)
	if err != nil {
		return fmt.Errorf("failed to read the proposer of the AggOracleCommittee %s: %w", s.committeeAddr, err)
	}
	if proposer != s.proposer {
		return fmt.Errorf("the account of the EthTxManager (%s) is not the proposer of the AggOracleCommittee %s (%s): "+
			"only the proposer can inject GERs", s.proposer, s.committeeAddr, proposer)
	}

	committee, err := s.committeeState(ctx)
	if err != nil {
		return err
	}
	s.lastCommittee = &committee
	reachable := countReachable(committee.validators)
	s.logger.Info(prefixLines(fmt.Sprintf("AggOracleCommittee %s:"+
		"\n  version: %s"+
		"\n  proposer: %s (this aggoracle)"+
		"\n  L2 GER manager: %s"+
		"\n  threshold %d of %d validators (%d with a URL):%s",
		s.committeeAddr, version, proposer, gerManager, committee.threshold, len(committee.validators), reachable,
		describeValidators(committee))))
	if unused := unusedURLOverrides(s.cfg.ValidatorURLOverrides, committee.onChain); len(unused) > 0 {
		s.logger.Warnf("AggOracle.CommitteeV2.ValidatorURLOverrides has addresses that are not validators of the "+
			"AggOracleCommittee %s, they are ignored: %s", s.committeeAddr, strings.Join(unused, ", "))
	}
	if reachable < committee.threshold {
		return fmt.Errorf("the AggOracleCommittee has threshold %d but only %d of its %d validators have a URL: "+
			"set the missing ones in AggOracle.CommitteeV2.ValidatorURLOverrides",
			committee.threshold, reachable, len(committee.validators))
	}
	return nil
}

// committeeState reads the threshold and the validators, as registered on the contract and with the configured
// URL overrides applied
func (s *CommitteeV2Sender) committeeState(ctx context.Context) (committeeSnapshot, error) {
	opts := &bind.CallOpts{Context: ctx}

	rawThreshold, err := s.committee.Threshold(opts)
	if err != nil {
		return committeeSnapshot{}, fmt.Errorf("failed to read the threshold of the AggOracleCommittee: %w", err)
	}
	if !rawThreshold.IsUint64() || rawThreshold.Uint64() == 0 || rawThreshold.Uint64() > maxValidators {
		return committeeSnapshot{}, fmt.Errorf("unexpected threshold in the AggOracleCommittee: %s", rawThreshold)
	}
	threshold := int(rawThreshold.Uint64())

	infos, err := s.committee.GetValidatorsInfo(opts)
	if err != nil {
		return committeeSnapshot{}, fmt.Errorf("failed to read the validators of the AggOracleCommittee: %w", err)
	}
	if threshold > len(infos) {
		return committeeSnapshot{}, fmt.Errorf(
			"the AggOracleCommittee has a threshold (%d) greater than its validators (%d)", threshold, len(infos))
	}

	committee := committeeSnapshot{
		threshold:  threshold,
		onChain:    make([]gervalidator.Validator, len(infos)),
		validators: make([]gervalidator.Validator, len(infos)),
	}
	for i, info := range infos {
		committee.onChain[i] = gervalidator.Validator{Address: info.Addr, URL: info.Url}
		url := info.Url
		if override, ok := s.cfg.ValidatorURLOverrides[info.Addr]; ok {
			url = override
		}
		committee.validators[i] = gervalidator.Validator{Address: info.Addr, URL: url}
	}
	return committee, nil
}

// noteCommitteeState logs the changes of the committee since the last time it was read
func (s *CommitteeV2Sender) noteCommitteeState(current committeeSnapshot) {
	previous := s.lastCommittee
	s.lastCommittee = &current
	if previous == nil {
		return
	}
	changes := describeCommitteeChanges(*previous, current)
	if len(changes) == 0 {
		return
	}
	reachable := countReachable(current.validators)
	s.logger.Warn(prefixLines(fmt.Sprintf("AggOracleCommittee %s changed:\n  - %s"+
		"\n  now threshold %d of %d validators (%d with a URL):%s",
		s.committeeAddr, strings.Join(changes, "\n  - "),
		current.threshold, len(current.validators), reachable, describeValidators(current))))
	if reachable < current.threshold {
		s.logger.Warnf("AggOracleCommittee %s has threshold %d but only %d of its validators have a URL: "+
			"no GER can be injected until the missing ones are set in AggOracle.CommitteeV2.ValidatorURLOverrides",
			s.committeeAddr, current.threshold, reachable)
	}
}

// describeCommitteeChanges describes what changed on the contract from previous to current, one item per change
// (none if nothing did). The URL overrides are not changes of the committee: the URLs compared are the ones
// registered on the contract
func describeCommitteeChanges(previous, current committeeSnapshot) []string {
	var changes []string
	if previous.threshold != current.threshold {
		changes = append(changes, fmt.Sprintf("threshold %d -> %d", previous.threshold, current.threshold))
	}

	previousURLs := make(map[common.Address]string, len(previous.onChain))
	for _, validator := range previous.onChain {
		previousURLs[validator.Address] = validator.URL
	}
	currentURLs := make(map[common.Address]string, len(current.onChain))
	for _, validator := range current.onChain {
		currentURLs[validator.Address] = validator.URL
	}

	var added, removed, urlChanged []string
	for _, validator := range current.onChain {
		previousURL, existed := previousURLs[validator.Address]
		switch {
		case !existed:
			added = append(added, validator.Address.Hex())
		case previousURL != validator.URL:
			urlChanged = append(urlChanged, fmt.Sprintf("%s (%s -> %s)",
				validator.Address, describeURL(previousURL), describeURL(validator.URL)))
		}
	}
	for _, validator := range previous.onChain {
		if _, exists := currentURLs[validator.Address]; !exists {
			removed = append(removed, validator.Address.Hex())
		}
	}
	if len(added) > 0 {
		changes = append(changes, "validators added: "+strings.Join(added, ", "))
	}
	if len(removed) > 0 {
		changes = append(changes, "validators removed: "+strings.Join(removed, ", "))
	}
	if len(urlChanged) > 0 {
		changes = append(changes, "on-chain URL changed: "+strings.Join(urlChanged, ", "))
	}
	if len(changes) == 0 && !sameOrder(previous.onChain, current.onChain) {
		changes = append(changes, "the order of the validators changed")
	}
	return changes
}

// sameOrder tells if both lists have the same validators in the same order
func sameOrder(a, b []gervalidator.Validator) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Address != b[i].Address {
			return false
		}
	}
	return true
}

// describeURL is the URL, or a text that says there is none
func describeURL(url string) string {
	if url == "" {
		return "no URL"
	}
	return url
}

// countReachable is the number of validators that have a URL, the only ones that can be asked
func countReachable(validators []gervalidator.Validator) int {
	reachable := 0
	for _, validator := range validators {
		if validator.URL != "" {
			reachable++
		}
	}
	return reachable
}

// unusedURLOverrides returns, sorted, the addresses of the overrides that are not validators of the committee
func unusedURLOverrides(overrides map[common.Address]string, validators []gervalidator.Validator) []string {
	isValidator := make(map[common.Address]bool, len(validators))
	for _, validator := range validators {
		isValidator[validator.Address] = true
	}
	var unused []string
	for addr := range overrides {
		if !isValidator[addr] {
			unused = append(unused, addr.Hex())
		}
	}
	sort.Strings(unused)
	return unused
}

// logLinePrefix starts every line of the logs of several lines, so all of them are found when the logs are filtered
const logLinePrefix = "aggoracle: "

// prefixLines puts logLinePrefix at the start of every line of msg
func prefixLines(msg string) string {
	return logLinePrefix + strings.ReplaceAll(msg, "\n", "\n"+logLinePrefix)
}

// describeValidators describes the validators of the committee, one per line: address, URL that is used and
// where it comes from and, when it is overridden, the URL registered on the contract
func describeValidators(committee committeeSnapshot) string {
	var desc strings.Builder
	for i, validator := range committee.validators {
		onChainURL := committee.onChain[i].URL
		overridden := validator.URL != onChainURL
		fmt.Fprintf(&desc, "\n    - %s: ", validator.Address)
		switch {
		case validator.URL == "" && overridden:
			desc.WriteString("no URL, it can't be asked (ValidatorURLOverrides; on-chain: " + onChainURL + ")")
		case validator.URL == "":
			desc.WriteString("no URL, it can't be asked")
		case overridden:
			desc.WriteString(validator.URL + " (ValidatorURLOverrides; on-chain: " + describeURL(onChainURL) + ")")
		default:
			desc.WriteString(validator.URL + " (on-chain)")
		}
	}
	return desc.String()
}

// IsGERInjected checks if the GER is registered on the L2 GER manager
func (s *CommitteeV2Sender) IsGERInjected(ger common.Hash) (bool, error) {
	return s.isGERInjected(context.Background(), ger)
}

// isGERInjected is IsGERInjected bound to ctx: ProcessGER holds the processing lock while it runs, so a hung L2 RPC
// must not keep it forever (PendingGERTimeout and the shutdown cancel ctx)
func (s *CommitteeV2Sender) isGERInjected(ctx context.Context, ger common.Hash) (bool, error) {
	gerIndex, err := s.l2GERManager.GlobalExitRootMap(&bind.CallOpts{Pending: false, Context: ctx}, ger)
	if err != nil {
		return false, fmt.Errorf("failed to check if global exit root is injected %s: %w", ger, err)
	}
	return gerIndex.Sign() > 0, nil
}

// isProcessed returns true if there is nothing left to do with the GER: it is registered on the L2 GER manager,
// or the committee already processed it. The committee never processes a GER twice, not even
// if it was removed from the L2 GER manager afterwards, so retrying it would be useless.
func (s *CommitteeV2Sender) isProcessed(ctx context.Context, ger common.Hash) (bool, error) {
	injected, err := s.isGERInjected(ctx, ger)
	if err != nil {
		return false, err
	}
	if injected {
		return true, nil
	}
	processed, err := s.committee.InjectedGERs(&bind.CallOpts{Context: ctx}, ger)
	if err != nil {
		return false, fmt.Errorf("failed to check if the GER %s was processed by the committee: %w", ger, err)
	}
	return processed, nil
}

// ProcessGER gets the GER injected: collects the signatures of the validators and sends injectGER.
// If another GER is being processed it does nothing: that one has to finish (or give up) first.
func (s *CommitteeV2Sender) ProcessGER(ctx context.Context, ger common.Hash) error {
	if !s.processing.TryLock() {
		s.logger.Debug(s.describeSkip(ger))
		return nil
	}
	defer s.processing.Unlock()
	s.startStatus(ger)
	defer s.clearStatus()

	if s.cfg.PendingGERTimeout <= 0 {
		return s.processGER(ctx, ger)
	}

	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, s.cfg.PendingGERTimeout)
	defer cancel()
	err := s.processGER(ctx, ger)
	if err != nil && parent.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: GER %s was not injected in %s: %w",
			ErrGERPendingTimeout, ger, s.cfg.PendingGERTimeout, err)
	}
	return err
}

// processGER makes attempts to inject the GER until it is done, it can't be injected or the
// context is done
func (s *CommitteeV2Sender) processGER(ctx context.Context, ger common.Hash) error {
	failedAttempts := 0
	for {
		s.setStage(stageChecking, "")
		processed, err := s.isProcessed(ctx, ger)
		if err != nil {
			return err
		}
		if processed {
			s.logger.Debugf("GER %s is already processed", ger)
			s.inFlight = nil
			return nil
		}

		outcome, err := s.tryInject(ctx, ger)
		switch outcome {
		case outcomeDone:
			return nil
		case outcomeFail:
			return err
		case outcomeRetry:
			failedAttempts++
			s.setFailedAttempts(failedAttempts)
			s.setStage(stageWaitingRetry, fmt.Sprintf("attempt %d of %d: %s", failedAttempts, s.cfg.MaxInjectAttempts, err))
			s.logger.Warnf("GER %s: attempt %d of %d failed: %s", ger, failedAttempts, s.cfg.MaxInjectAttempts, err)
			if failedAttempts >= s.cfg.MaxInjectAttempts {
				return fmt.Errorf("%w: GER %s, %d attempts, last error: %w",
					ErrInjectAttemptsExhausted, ger, failedAttempts, err)
			}
		case outcomePending:
		}

		if err := sleepContext(ctx, s.cfg.CollectRetryInterval); err != nil {
			return fmt.Errorf("processing GER %s: %w", ger, err)
		}
	}
}

// tryInject makes one attempt to inject the GER
func (s *CommitteeV2Sender) tryInject(ctx context.Context, ger common.Hash) (attemptOutcome, error) {
	if s.inFlight != nil {
		if s.inFlight.ger == ger {
			s.setStage(stageMining, "transaction "+s.inFlight.id.Hex()+" of a previous attempt")
			s.logger.Infof("GER %s: monitoring again its injectGER transaction %s, left by a previous attempt",
				ger, s.inFlight.id.Hex())
			return s.submitOutcome(ctx, s.waitInjectTx(ctx, ger, s.inFlight.id))
		}
		// The transaction manager keeps handling it: it injects a GER older than this one
		s.logger.Infof("the injectGER transaction %s of GER %s is not monitored anymore: GER %s is newer",
			s.inFlight.id.Hex(), s.inFlight.ger, ger)
		s.inFlight = nil
	}

	committee, err := s.committeeState(ctx)
	if err != nil {
		return outcomeFail, err
	}
	s.noteCommitteeState(committee)
	validators, threshold := committee.validators, committee.threshold

	s.setStage(stageCollecting, fmt.Sprintf("threshold %d of %d validators", threshold, len(validators)))
	result, err := s.collector.Collect(ctx, ger, validators, threshold)
	if err != nil {
		return s.classifyCollectError(ger, err)
	}

	s.setStage(stageVerifying, "")
	verified, err := s.verify(ctx, ger, result.Signatures)
	switch verified {
	case verificationAlreadyInjected:
		return outcomeDone, nil
	case verificationCommitteeChanged:
		return outcomeRetry, err
	case verificationFailed:
		return outcomeFail, err
	case verificationValid:
	}

	return s.submitOutcome(ctx, s.submit(ctx, ger, result))
}

// submitOutcome classifies the result of sending (or monitoring again) the injectGER transaction
func (s *CommitteeV2Sender) submitOutcome(ctx context.Context, err error) (attemptOutcome, error) {
	if err == nil {
		return outcomeDone, nil
	}
	if ctx.Err() != nil {
		return outcomeFail, err
	}
	// The transaction failed or was evicted: the GER may have been injected anyway (processGER checks it), if not
	// it is worth collecting the signatures again. If its status couldn't be read, the next attempt monitors it again
	return outcomeRetry, err
}

// classifyCollectError decides what to do after failing to collect the signatures
func (s *CommitteeV2Sender) classifyCollectError(ger common.Hash, err error) (attemptOutcome, error) {
	var notReached *gervalidator.ThresholdNotReachedError
	if !errors.As(err, &notReached) {
		return outcomeFail, err
	}
	if notReached.Retryable() {
		s.setStage(stageWaitingValidators, fmt.Sprintf("%d valid of threshold %d, %d validators failed",
			notReached.Valid, notReached.Threshold, len(notReached.Failures)))
		s.logger.Infof("GER %s is pending: %s", ger, err)
		return outcomePending, nil
	}
	return outcomeFail, fmt.Errorf("not enough validators can sign GER %s, dropping it: %w", ger, err)
}

// verify checks the signatures with the contract before spending gas. A reverted call is classified by its
// custom error: the GER is already injected, the committee changed since the validators and the
// threshold were read, or anything else.
func (s *CommitteeV2Sender) verify(ctx context.Context, ger common.Hash, signatures []byte) (verification, error) {
	valid, err := s.committee.VerifyGER(&bind.CallOpts{Context: ctx, From: s.proposer}, ger, signatures)
	if err == nil {
		if !valid {
			return verificationFailed, fmt.Errorf("the AggOracleCommittee didn't validate the signatures of GER %s", ger)
		}
		return verificationValid, nil
	}

	selector, hasSelector := revertSelector(err)
	if !hasSelector {
		return verificationFailed, fmt.Errorf("verifyGER failed for GER %s: %w", ger, err)
	}
	switch selector {
	case s.errorSelector("GERAlreadyInjected"):
		s.logger.Infof("GER %s was already injected into the committee", ger)
		return verificationAlreadyInjected, nil
	case s.errorSelector("InvalidSignaturesLength"),
		s.errorSelector("ValidatorDoesNotExist"),
		s.errorSelector("ValidatorsNotOrdered"):
		return verificationCommitteeChanged, fmt.Errorf("the committee changed while collecting the signatures: %w", err)
	default:
		return verificationFailed, fmt.Errorf("verifyGER reverted for GER %s (error selector 0x%x): %w", ger, selector, err)
	}
}

// submit sends injectGER and waits until it is mined
func (s *CommitteeV2Sender) submit(ctx context.Context, ger common.Hash, result *gervalidator.Result) error {
	txInput, err := s.committeeABI.Pack(injectGERFuncName, [common.HashLength]byte(ger), result.Signatures)
	if err != nil {
		return fmt.Errorf("failed to pack the %s call: %w", injectGERFuncName, err)
	}

	s.setStage(stageMining, fmt.Sprintf("signed by %d validators", len(result.Signers)))
	s.logger.Infof("injecting GER %s with the signatures of %d validators", ger, len(result.Signers))
	id, err := s.submitter.add(ctx, &s.committeeAddr, txInput, "inject", ger)
	if err != nil {
		return err
	}
	return s.waitInjectTx(ctx, ger, id)
}

// waitInjectTx monitors the injectGER transaction id of the GER until it is mined. While it is not seen mined, failed
// or evicted it is kept as inFlight: if the context ends (shutdown, PendingGERTimeout) or its status can't be read,
// the next attempt with this GER monitors it again
func (s *CommitteeV2Sender) waitInjectTx(ctx context.Context, ger, id common.Hash) error {
	s.inFlight = &inFlightTx{ger: ger, id: id}
	err := s.submitter.wait(ctx, id, "inject", ger)
	if ctx.Err() != nil {
		// wait returns nil when the context is cancelled: don't report that as injected
		s.logger.Infof("GER %s: its injectGER transaction %s is left in the transaction manager (%s)",
			ger, id.Hex(), ctx.Err())
		return ctx.Err()
	}
	if err == nil || errors.Is(err, ErrTxFailed) || errors.Is(err, ErrTxEvicted) {
		s.inFlight = nil
	}
	return err
}

// startStatus records that the GER starts being processed
func (s *CommitteeV2Sender) startStatus(ger common.Hash) {
	now := time.Now()
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status = processingStatus{ger: ger, startedAt: now, stage: stageChecking, stageStartedAt: now}
}

// clearStatus records that no GER is being processed
func (s *CommitteeV2Sender) clearStatus() {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status = processingStatus{}
}

// setStage records the stage of the GER being processed
func (s *CommitteeV2Sender) setStage(stage gerStage, detail string) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.status.stage != stage {
		s.status.stageStartedAt = time.Now()
	}
	s.status.stage = stage
	s.status.detail = detail
}

// setFailedAttempts records the failed attempts of the GER being processed
func (s *CommitteeV2Sender) setFailedAttempts(failedAttempts int) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status.failedAttempts = failedAttempts
}

// describeSkip explains why the GER is skipped: which GER is being processed and what is being done with it
func (s *CommitteeV2Sender) describeSkip(ger common.Hash) string {
	s.statusMu.Lock()
	status := s.status
	s.statusMu.Unlock()

	if status.ger == (common.Hash{}) {
		// The lock was just taken (or released) and the status is not set yet (or anymore)
		return fmt.Sprintf("GER %s skipped: another GER is starting (or finishing) to be processed", ger)
	}

	now := time.Now()
	stage := fmt.Sprintf("%s (for %s", status.stage, now.Sub(status.stageStartedAt).Round(time.Second))
	if status.detail != "" {
		stage += ", " + status.detail
	}
	stage += ")"
	if status.failedAttempts > 0 {
		stage += fmt.Sprintf(", %d of %d attempts failed", status.failedAttempts, s.cfg.MaxInjectAttempts)
	}
	elapsed := now.Sub(status.startedAt).Round(time.Second)

	if status.ger == ger {
		return fmt.Sprintf("GER %s is already being processed (for %s), nothing new to do: %s",
			ger, elapsed, stage)
	}
	return fmt.Sprintf("GER %s skipped: GER %s is still being processed (for %s): %s. "+
		"The latest GER will be processed once it finishes", ger, status.ger, elapsed, stage)
}

// errorSelector returns the selector of a custom error of the committee
func (s *CommitteeV2Sender) errorSelector(name string) [selectorLength]byte {
	var selector [selectorLength]byte
	if abiErr, ok := s.committeeABI.Errors[name]; ok {
		copy(selector[:], abiErr.ID[:selectorLength])
	}
	return selector
}

// revertSelector returns the selector of the custom error that made a call revert, if the error carries it
func revertSelector(err error) ([selectorLength]byte, bool) {
	var selector [selectorLength]byte
	var dataErr interface{ ErrorData() any }
	if !errors.As(err, &dataErr) {
		return selector, false
	}
	hexData, ok := dataErr.ErrorData().(string)
	if !ok {
		return selector, false
	}
	data, decodeErr := hexutil.Decode(hexData)
	if decodeErr != nil || len(data) < selectorLength {
		return selector, false
	}
	copy(selector[:], data[:selectorLength])
	return selector, true
}

// sleepContext waits for the duration or until the context is done
func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
