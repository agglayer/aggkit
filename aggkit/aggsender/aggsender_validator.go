package aggsender

import (
	"context"

	"github.com/agglayer/aggkit/aggkit/agglayer"
	"github.com/agglayer/aggkit/aggkit/aggsender/metrics"
	"github.com/agglayer/aggkit/aggkit/aggsender/types"
	"github.com/agglayer/aggkit/aggkit/aggsender/validator"
	v1 "github.com/agglayer/aggkit/aggkit/aggsender/validator/proto/v1"
	claimsynctypes "github.com/agglayer/aggkit/aggkit/claimsync/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	configtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/grpc"
	signertypes "github.com/agglayer/go_signer/signer/types"
	ethcommon "github.com/ethereum/go-ethereum/common"
)

type AggsenderValidator struct {
	log                           aggkitcommon.Logger
	validator                     types.CertificateValidator
	validatorService              *grpc.Server
	initialBlockClaimSyncerSetter types.InitialBlockClaimSyncerSetter
	l2ClaimSyncer                 claimsynctypes.ClaimSyncer
	cfg                           validator.Config
}

func NewAggsenderValidator(ctx context.Context,
	logger aggkitcommon.Logger,
	cfg validator.Config,
	l2ClaimSyncer claimsynctypes.ClaimSyncer,
	flow types.AggsenderVerifierFlow,
	l1InfoTreeDataQuerier validator.L1InfoTreeRootByLeafQuerier,
	aggLayerClient agglayer.AggLayerClientCertificateIDQuerier,
	certQuerier types.CertificateQuerier,
	aggchainFEPQuerier types.AggchainFEPRollupQuerier,
	initialLER ethcommon.Hash,
	signer signertypes.Signer,
	initialBlockClaimSyncerSetter types.InitialBlockClaimSyncerSetter,
	committeeQuerier types.MultisigQuerier) (*AggsenderValidator, error) {
	validatorCert := validator.NewAggsenderValidator(
		logger, flow, l1InfoTreeDataQuerier, certQuerier, initialLER)
	grpcServer, err := grpc.NewServer(cfg.ServerConfig)
	if err != nil {
		return nil, err
	}

	proposerQuery := validator.NewCommitteeProposerAddressProvider(committeeQuerier)
	v1.RegisterAggsenderValidatorServer(grpcServer.GRPC(), validator.NewValidatorService(
		logger,
		validatorCert,
		aggLayerClient,
		signer,
		proposerQuery,
		cfg.ProposerRequestMaxClockSkew.Duration,
	))
	return &AggsenderValidator{
		log:                           logger,
		validator:                     validatorCert,
		validatorService:              grpcServer,
		cfg:                           cfg,
		l2ClaimSyncer:                 l2ClaimSyncer,
		initialBlockClaimSyncerSetter: initialBlockClaimSyncerSetter,
	}, nil
}

// Start starts the AggsenderValidator service.
func (a *AggsenderValidator) Start(ctx context.Context) {
	metrics.Register()
	// The validator only attempts once: if it fails, it stops.
	rh := aggkitcommon.NewRetryHandler([]configtypes.Duration{{Duration: a.cfg.DelayBetweenRetries.Duration}},
		1)
	err := a.initialBlockClaimSyncerSetter.SetClaimSyncerNextRequiredBlock(ctx, a.l2ClaimSyncer, rh)
	if err != nil {
		a.log.Panicf("failed to set claim syncer next required block: %v", err)
	}
	a.validatorService.Start(ctx)
}

// ValidateCertificate validates the incoming certificate against the previous one.
func (a *AggsenderValidator) ValidateCertificate(ctx context.Context, params types.VerifyIncomingRequest) error {
	return a.validator.ValidateCertificate(ctx, params)
}
