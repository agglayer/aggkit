package flows

import (
	"context"
	"fmt"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/aggchainfep"
	"github.com/agglayer/aggkit/aggkit/aggsender/config"
	"github.com/agglayer/aggkit/aggkit/aggsender/query"
	"github.com/agglayer/aggkit/aggkit/aggsender/types"
	"github.com/agglayer/aggkit/aggkit/aggsender/validator"
	claimsynctypes "github.com/agglayer/aggkit/aggkit/claimsync/types"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/opnode"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	"github.com/ethereum/go-ethereum/common"
)

// NewVerifierFlow creates a new verifier flow based on the provided configuration.
func NewVerifierFlow(
	ctx context.Context,
	cfg validator.Config,
	logger *log.Logger,
	l1Client aggkittypes.BaseEthereumClienter,
	l2Client aggkittypes.BaseEthereumClienter,
	l1InfoTreeSyncer types.L1InfoTreeSyncer,
	l2Syncer types.L2BridgeSyncer,
	l2ClaimSycer claimsynctypes.ClaimSyncer,
	rollupDataQuerier types.RollupDataQuerier,
	committeeQuerier types.MultisigQuerier,
	initialLER common.Hash,
) (types.AggsenderVerifierFlow, *CommonFlowComponents, error) {
	switch cfg.Mode {
	case types.PessimisticProofMode:
		commonFlowComponents, err := CreateCommonFlowComponents(
			ctx, logger,
			nil, // storage is not used in validator,
			l1Client, l2Client, l1InfoTreeSyncer, l2Syncer, l2ClaimSycer, rollupDataQuerier, committeeQuerier, 0, false,
			cfg.MaxCertSize, cfg.DelayBetweenRetries.Duration, cfg.Signer,
			true, // full claims are (eventually) needed in validator mode
			cfg.RequireCommitteeMembershipCheck,
			cfg.AgglayerBridgeL2Addr,
			cfg.UnsetClaimsMaxLogBlockRange,
			cfg.GlobalExitRootL1Addr,
			cfg.BlockFinalityForL1InfoTree,
			nil, // certQuerier not used in validator mode
			initialLER,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create common flow components: %w", err)
		}

		builderFlow := NewPPBuilderFlow(
			logger,
			commonFlowComponents.BaseFlow,
			nil, // storage is not used in validator
			commonFlowComponents.L1InfoTreeDataQuerier,
			commonFlowComponents.L2BridgeQuerier,
			commonFlowComponents.Signer,
			cfg.PPConfig.RequireOneBridgeInPPCertificate,
			cfg.MaxL2BlockNumber,
			cfg.MaxL2BlockRange,
		)

		return NewPPVerifierFlow(builderFlow), commonFlowComponents, nil
	case types.AggchainProofMode:
		commonFlowComponents, err := CreateCommonFlowComponents(
			ctx, logger,
			nil, // storage is not used in validator,
			l1Client, l2Client, l1InfoTreeSyncer, l2Syncer, l2ClaimSycer, rollupDataQuerier, committeeQuerier,
			0, cfg.FEPConfig.RequireNoBlockGap,
			cfg.MaxCertSize,
			cfg.DelayBetweenRetries.Duration, cfg.Signer,
			true, // full claims are (eventually) needed in validator mode
			cfg.RequireCommitteeMembershipCheck,
			cfg.AgglayerBridgeL2Addr,
			cfg.UnsetClaimsMaxLogBlockRange,
			cfg.GlobalExitRootL1Addr,
			cfg.BlockFinalityForL1InfoTree,
			nil, // certQuerier not used in validator mode
			initialLER,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create common flow components: %w", err)
		}

		fepInputsQuery, err := newFEPInputsQuerier(
			cfg.FEPConfig.SovereignRollupAddr,
			l1Client,
			cfg.FEPConfig.OpNodeURL,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create FEPInputsQuery: %w", err)
		}

		builderFlow := NewAggchainProverBuilderFlow(
			logger,
			NewAggchainProverFlowConfig(cfg.MaxL2BlockNumber, cfg.MaxL2BlockRange),
			commonFlowComponents.BaseFlow,
			nil, // storage is not used in validator
			commonFlowComponents.L1InfoTreeDataQuerier,
			commonFlowComponents.L2BridgeQuerier,
			commonFlowComponents.Signer,
			nil, // we don't query optimistic mode in validator
			nil, // we don't query the prover in validator mode
		)

		return NewAggchainProverVerifierFlow(builderFlow, fepInputsQuery), commonFlowComponents, nil
	default:
		return nil, nil, fmt.Errorf("unsupported Aggsender Validator mode: %s", cfg.Mode)
	}
}

// NewLocalVerifier creates a new local verifier flow based on the provided configuration.
func NewLocalVerifier(
	ctx context.Context,
	cfg config.Config,
	l1Client aggkittypes.BaseEthereumClienter,
	builderFlow types.AggsenderBuilderFlow,
) (types.AggsenderVerifierFlow, error) {
	switch cfg.Mode {
	case types.PessimisticProofMode:
		ppBuilderFlow, ok := builderFlow.(*PPBuilderFlow)
		if !ok {
			return nil,
				fmt.Errorf("expected PPBuilderFlow for PessimisticProofMode mode, got %T", builderFlow)
		}

		return NewPPVerifierFlow(ppBuilderFlow), nil
	case types.AggchainProofMode:
		if err := cfg.OptimisticModeConfig.Validate(); err != nil {
			return nil, fmt.Errorf("invalid optimistic mode config: %w", err)
		}
		builderFlow, ok := builderFlow.(*AggchainProverBuilderFlow)
		if !ok {
			return nil,
				fmt.Errorf("expected AggchainProverBuilderFlow for AggchainProofMode mode, got %T", builderFlow)
		}

		fepInputsQuery, err := newFEPInputsQuerier(
			cfg.SovereignRollupAddr,
			l1Client,
			cfg.OptimisticModeConfig.OpNodeURL,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to create FEPInputsQuery: %w", err)
		}

		return NewAggchainProverVerifierFlow(builderFlow, fepInputsQuery), nil
	default:
		return nil, fmt.Errorf("unsupported Aggsender Validator mode: %s", cfg.Mode)
	}
}

// newFEPInputsQuerier creates a new instance of FEPInputsQuery
func newFEPInputsQuerier(
	aggchainFEPContractAddr common.Address,
	l1Client aggkittypes.BaseEthereumClienter,
	opNodeURL string,
) (types.FEPInputsQuerier, error) {
	aggChainFEPContract, err := aggchainfep.NewAggchainfepCaller(aggchainFEPContractAddr, l1Client)
	if err != nil {
		return nil, fmt.Errorf("aggchainProverFlow - error creating AggchainFEP rollup caller (%s): %w",
			aggchainFEPContractAddr.String(), err)
	}

	fepInputsQuery := query.NewFEPInputsQuery(
		aggChainFEPContract,
		aggchainFEPContractAddr,
		opnode.NewOpNodeClient(opNodeURL),
	)

	return fepInputsQuery, nil
}
