package aggoracle

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/aggoracle/chaingersender"
	"github.com/agglayer/aggkit/aggkit/aggoracle/mocks"
	cfgtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/log"
	typesmocks "github.com/agglayer/aggkit/aggkit/types/mocks"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var (
	factoryGERAddr   = common.HexToAddress("0x00000000000000000000000000000000000000a1")
	factoryCommittee = common.HexToAddress("0x00000000000000000000000000000000000000c1")
	factoryEOA       = common.HexToAddress("0x00000000000000000000000000000000000000e1")
	factoryProposer  = common.HexToAddress("0x00000000000000000000000000000000000000b1")
	errExecReverted  = errors.New("execution reverted")
)

// l2Fixture describes what the L2 contracts answer, as test data, and builds the generated mock of the L2 client
type l2Fixture struct {
	t         *testing.T
	code      map[common.Address][]byte
	responses map[factoryCallKey][]byte
}

type factoryCallKey struct {
	to       common.Address
	selector [4]byte
}

func newL2Fixture(t *testing.T) *l2Fixture {
	t.Helper()
	return &l2Fixture{t: t, code: map[common.Address][]byte{}, responses: map[factoryCallKey][]byte{}}
}

func (f *l2Fixture) on(to common.Address, signature string, out []byte) *l2Fixture {
	var selector [4]byte
	copy(selector[:], crypto.Keccak256([]byte(signature))[:4])
	f.responses[factoryCallKey{to: to, selector: selector}] = out
	return f
}

func word(addr common.Address) []byte { return common.LeftPadBytes(addr.Bytes(), 32) }

func (f *l2Fixture) stringOut(str string) []byte {
	f.t.Helper()
	stringType, err := abi.NewType("string", "", nil)
	require.NoError(f.t, err)
	out, err := abi.Arguments{{Type: stringType}}.Pack(str)
	require.NoError(f.t, err)
	return out
}

// withUpdater sets the GER updater of the L2 GER manager
func (f *l2Fixture) withUpdater(updater common.Address) *l2Fixture {
	return f.on(factoryGERAddr, "globalExitRootUpdater()", word(updater))
}

func (f *l2Fixture) asCommitteeV2(addr common.Address) *l2Fixture {
	f.code[addr] = []byte{0x60, 0x80}
	return f.on(addr, "version()", f.stringOut("v2.0.0")).
		on(addr, "agglayerGERL2()", word(factoryGERAddr)).
		on(addr, "threshold()", common.LeftPadBytes([]byte{2}, 32)).
		on(addr, "proposer()", word(factoryProposer))
}

func (f *l2Fixture) asCommitteeV1(addr common.Address) *l2Fixture {
	f.code[addr] = []byte{0x60, 0x80}
	return f.on(addr, "VERSION()", f.stringOut("v1.0.0")).
		on(addr, "globalExitRootManagerL2Sovereign()", word(factoryGERAddr)).
		on(addr, "quorum()", common.LeftPadBytes([]byte{2}, 32))
}

// mock builds the L2 client. Calls with no answer revert, and addresses with no code are EOAs
func (f *l2Fixture) mock() *typesmocks.BaseEthereumClienter {
	f.t.Helper()
	client := typesmocks.NewBaseEthereumClienter(f.t)
	for key, out := range f.responses {
		client.EXPECT().CallContract(mock.Anything, mock.MatchedBy(func(msg ethereum.CallMsg) bool {
			return msg.To != nil && *msg.To == key.to && len(msg.Data) >= 4 && bytes.Equal(msg.Data[:4], key.selector[:])
		}), mock.Anything).Return(out, nil).Maybe()
	}
	client.EXPECT().CallContract(mock.Anything, mock.Anything, mock.Anything).Return(nil, errExecReverted).Maybe()
	for addr, code := range f.code {
		client.EXPECT().CodeAt(mock.Anything, addr, mock.Anything).Return(code, nil).Maybe()
	}
	client.EXPECT().CodeAt(mock.Anything, mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	return client
}

func factoryConfig(mode Mode, committee common.Address) Config {
	return Config{
		Mode: mode,
		EVMSender: chaingersender.EVMConfig{
			GlobalExitRootL2Addr:   factoryGERAddr,
			AggOracleCommitteeAddr: committee,
			WaitPeriodMonitorTx:    cfgtypes.NewDuration(time.Millisecond),
		},
		CommitteeV2: CommitteeV2Config{
			RequestTimeout:       cfgtypes.NewDuration(time.Second),
			CollectRetryInterval: cfgtypes.NewDuration(time.Second),
			MaxInjectAttempts:    3,
		},
	}
}

func TestResolveSubmission_ExplicitModes(t *testing.T) {
	tests := []struct {
		name          string
		cfg           Config
		fixture       func(f *l2Fixture)
		expectedMode  chaingersender.GERMode
		expectedAddr  common.Address
		expectedError string
	}{
		{
			name:         "direct is used as configured, without reading the L2",
			cfg:          factoryConfig(ModeDirect, common.Address{}),
			fixture:      func(f *l2Fixture) {},
			expectedMode: chaingersender.DirectInjectionMode,
		},
		{
			name:         "committee without address takes the GER updater",
			cfg:          factoryConfig(ModeCommittee, common.Address{}),
			fixture:      func(f *l2Fixture) { f.withUpdater(factoryCommittee) },
			expectedMode: chaingersender.AggOracleCommitteeV2Mode,
			expectedAddr: factoryCommittee,
		},
		{
			name:         "committee with the address of the GER updater",
			cfg:          factoryConfig(ModeCommittee, factoryCommittee),
			fixture:      func(f *l2Fixture) { f.withUpdater(factoryCommittee) },
			expectedMode: chaingersender.AggOracleCommitteeV2Mode,
			expectedAddr: factoryCommittee,
		},
		{
			name:          "committee with an address that is not the GER updater",
			cfg:           factoryConfig(ModeCommittee, factoryCommittee),
			fixture:       func(f *l2Fixture) { f.withUpdater(factoryEOA) },
			expectedError: "configured committee is " + factoryCommittee.Hex(),
		},
		{
			name:          "committee but the GER updater is the zero address",
			cfg:           factoryConfig(ModeCommittee, common.Address{}),
			fixture:       func(f *l2Fixture) { f.withUpdater(common.Address{}) },
			expectedError: "there is no committee",
		},
		{
			name:          "committee when the GER updater can't be read",
			cfg:           factoryConfig(ModeCommittee, common.Address{}),
			fixture:       func(f *l2Fixture) {},
			expectedError: "failed to read globalExitRootUpdater",
		},
		{
			name:          "the legacy mode was removed",
			cfg:           factoryConfig("legacy", factoryCommittee),
			fixture:       func(f *l2Fixture) {},
			expectedError: "invalid AggOracle.Mode",
		},
		{
			name:          "invalid mode",
			cfg:           factoryConfig("bogus", common.Address{}),
			fixture:       func(f *l2Fixture) {},
			expectedError: "invalid AggOracle.Mode",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newL2Fixture(t)
			tc.fixture(fixture)
			// The mock of the L2 client has no expectation for the calls that must not happen
			// when the mode is explicit: the catch-all makes them revert, and the tests assert the result
			submission, err := resolveSubmission(context.Background(), tc.cfg, fixture.mock())
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
				require.Nil(t, submission)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expectedMode, submission.mode)
			require.Equal(t, tc.expectedAddr, submission.committee)
			require.NotEmpty(t, submission.reason)
			require.Equal(t, tc.cfg.Mode, submission.requested)
		})
	}
}

// The log of the mode says what was configured and, for auto, what it resolved to
func TestGERSubmission_Describe(t *testing.T) {
	gerManager := common.HexToAddress("0x1234")
	tests := []struct {
		name       string
		submission gerSubmission
		expected   string
	}{
		{
			name: "direct",
			submission: gerSubmission{
				requested: ModeDirect, mode: chaingersender.DirectInjectionMode, reason: "why",
			},
			expected: `AggOracle.Mode is "direct": direct_injection mode (why)`,
		},
		{
			name: "committee",
			submission: gerSubmission{
				requested: ModeCommittee, mode: chaingersender.AggOracleCommitteeV2Mode, reason: "why",
			},
			expected: `AggOracle.Mode is "committee": aggoracle_committee_v2 mode (why)`,
		},
		{
			name: "auto",
			submission: gerSubmission{
				requested: ModeAuto, mode: chaingersender.AggOracleCommitteeV2Mode, reason: "why",
			},
			expected: `AggOracle.Mode is "auto", resolved to aggoracle_committee_v2 mode by reading the GER updater ` +
				`of the L2 GER manager ` + gerManager.Hex() + `: why`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, tc.submission.describe(gerManager))
		})
	}
}

func TestResolveSubmission_Auto(t *testing.T) {
	tests := []struct {
		name          string
		fixture       func(f *l2Fixture)
		committeeCfg  common.Address
		expectedMode  chaingersender.GERMode
		expectedAddr  common.Address
		expectedError string
	}{
		{
			name:         "EOA updater: direct",
			fixture:      func(f *l2Fixture) { f.withUpdater(factoryEOA) },
			expectedMode: chaingersender.DirectInjectionMode,
		},
		{
			name:         "zero updater: direct",
			fixture:      func(f *l2Fixture) { f.withUpdater(common.Address{}) },
			expectedMode: chaingersender.DirectInjectionMode,
		},
		{
			name:         "committee",
			fixture:      func(f *l2Fixture) { f.withUpdater(factoryCommittee).asCommitteeV2(factoryCommittee) },
			expectedMode: chaingersender.AggOracleCommitteeV2Mode,
			expectedAddr: factoryCommittee,
		},
		{
			name:          "an AggOracleCommittee v1 is not supported anymore",
			fixture:       func(f *l2Fixture) { f.withUpdater(factoryCommittee).asCommitteeV1(factoryCommittee) },
			committeeCfg:  factoryCommittee,
			expectedError: "no longer supported",
		},
		{
			name: "a contract that is not a committee",
			fixture: func(f *l2Fixture) {
				f.withUpdater(factoryCommittee)
				f.code[factoryCommittee] = []byte{0x60, 0x80}
			},
			expectedError: "the mode can't be detected",
		},
		{
			// A leftover AggOracleCommitteeAddr (e.g. of a v1 committee) doesn't stop a chain with direct injection
			name:         "a committee is configured but the GER updater is an EOA",
			fixture:      func(f *l2Fixture) { f.withUpdater(factoryEOA) },
			committeeCfg: factoryCommittee,
			expectedMode: chaingersender.DirectInjectionMode,
		},
		{
			name:          "the L2 can't be read",
			fixture:       func(f *l2Fixture) {},
			expectedError: "the mode can't be detected",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newL2Fixture(t)
			tc.fixture(fixture)
			submission, err := resolveSubmission(context.Background(), factoryConfig(ModeAuto, tc.committeeCfg), fixture.mock())
			if tc.expectedError != "" {
				require.ErrorContains(t, err, tc.expectedError)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expectedMode, submission.mode)
			require.Equal(t, tc.expectedAddr, submission.committee)
			require.Equal(t, ModeAuto, submission.requested)
		})
	}
}

func TestNewEVMChainSender(t *testing.T) {
	t.Run("auto with an EOA creates the direct sender", func(t *testing.T) {
		client := newL2Fixture(t).withUpdater(factoryProposer).mock()
		gerManager := mocks.NewL2GERManagerContract(t)
		ethTxMan := mocks.NewEthTxManager(t)
		// The direct sender checks that the account of the EthTxManager is the GER updater
		ethTxMan.EXPECT().From().Return(factoryProposer)
		gerManager.EXPECT().GlobalExitRootUpdater(mock.Anything).Return(factoryProposer, nil)

		sender, err := NewEVMChainSender(context.Background(), log.GetDefaultLogger(),
			factoryConfig(ModeAuto, common.Address{}), client, gerManager, ethTxMan)
		require.NoError(t, err)
		require.IsType(t, &chaingersender.EVMChainGERSender{}, sender)

		// ChainSender: IsGERInjected goes to the L2 GER manager
		gerManager.EXPECT().GlobalExitRootMap(mock.Anything, [32]byte{1}).Return(big.NewInt(1), nil).Once()
		injected, err := sender.IsGERInjected(common.Hash{1})
		require.NoError(t, err)
		require.True(t, injected)
	})

	t.Run("direct mode", func(t *testing.T) {
		gerManager := mocks.NewL2GERManagerContract(t)
		ethTxMan := mocks.NewEthTxManager(t)
		ethTxMan.EXPECT().From().Return(factoryProposer)
		gerManager.EXPECT().GlobalExitRootUpdater(mock.Anything).Return(factoryProposer, nil)

		sender, err := NewEVMChainSender(context.Background(), log.GetDefaultLogger(),
			factoryConfig(ModeDirect, common.Address{}), newL2Fixture(t).mock(), gerManager, ethTxMan)
		require.NoError(t, err)
		require.IsType(t, &chaingersender.EVMChainGERSender{}, sender)
	})

	t.Run("direct mode with an account that is not the GER updater", func(t *testing.T) {
		gerManager := mocks.NewL2GERManagerContract(t)
		ethTxMan := mocks.NewEthTxManager(t)
		ethTxMan.EXPECT().From().Return(factoryProposer)
		gerManager.EXPECT().GlobalExitRootUpdater(mock.Anything).Return(factoryEOA, nil)

		sender, err := NewEVMChainSender(context.Background(), log.GetDefaultLogger(),
			factoryConfig(ModeDirect, common.Address{}), newL2Fixture(t).mock(), gerManager, ethTxMan)
		require.ErrorContains(t, err, "invalid GER sender")
		require.Nil(t, sender)
	})

	t.Run("an invalid configuration fails before reading anything", func(t *testing.T) {
		// The legacy mode (AggOracleCommittee v1) was removed
		cfg := factoryConfig("legacy", factoryCommittee)

		sender, err := NewEVMChainSender(context.Background(), log.GetDefaultLogger(), cfg,
			typesmocks.NewBaseEthereumClienter(t), mocks.NewL2GERManagerContract(t), mocks.NewEthTxManager(t))
		require.ErrorContains(t, err, "invalid AggOracle.Mode")
		require.Nil(t, sender)
	})

	t.Run("auto that finds an AggOracleCommittee v1 says it is not supported", func(t *testing.T) {
		fixture := newL2Fixture(t).withUpdater(factoryCommittee).asCommitteeV1(factoryCommittee)

		sender, err := NewEVMChainSender(context.Background(), log.GetDefaultLogger(),
			factoryConfig(ModeAuto, common.Address{}), fixture.mock(), mocks.NewL2GERManagerContract(t), mocks.NewEthTxManager(t))
		require.ErrorIs(t, err, chaingersender.ErrLegacyCommitteeNotSupported)
		require.Nil(t, sender)
	})

	t.Run("committee with an invalid TLS configuration", func(t *testing.T) {
		cfg := factoryConfig(ModeCommittee, common.Address{})
		cfg.CommitteeV2.TLS.CACertFile = "/does/not/exist.pem"
		client := newL2Fixture(t).withUpdater(factoryCommittee).mock()

		sender, err := NewEVMChainSender(context.Background(), log.GetDefaultLogger(), cfg, client,
			mocks.NewL2GERManagerContract(t), mocks.NewEthTxManager(t))
		require.ErrorContains(t, err, "failed to create the client of the GER validators")
		require.Nil(t, sender)
	})

	t.Run("auto that can't detect the mode", func(t *testing.T) {
		fixture := newL2Fixture(t).withUpdater(factoryCommittee)
		fixture.code[factoryCommittee] = []byte{0x60, 0x80}

		sender, err := NewEVMChainSender(context.Background(), log.GetDefaultLogger(),
			factoryConfig(ModeAuto, common.Address{}), fixture.mock(), mocks.NewL2GERManagerContract(t), mocks.NewEthTxManager(t))
		require.ErrorIs(t, err, chaingersender.ErrUnknownGERUpdaterContract)
		require.Nil(t, sender)
	})
}
