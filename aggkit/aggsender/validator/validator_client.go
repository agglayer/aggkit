package validator

import (
	"context"
	"errors"
	"fmt"

	nodev1 "buf.build/gen/go/agglayer/agglayer/protocolbuffers/go/agglayer/node/types/v1"
	typesv1 "buf.build/gen/go/agglayer/interop/protocolbuffers/go/agglayer/interop/types/v1"
	agglayergrpc "github.com/agglayer/aggkit/aggkit/agglayer/grpc"
	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	"github.com/agglayer/aggkit/aggkit/aggsender/types"
	v1 "github.com/agglayer/aggkit/aggkit/aggsender/validator/proto/v1"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/grpc"
	"github.com/ethereum/go-ethereum/common"
	"google.golang.org/protobuf/types/known/emptypb"
)

var _ types.ValidatorClient = (*ValidatorClient)(nil)

// ValidatorClient encapsulates the gRPC client and configuration
// required to interact with the AggsenderValidator service.
type ValidatorClient struct {
	client        v1.AggsenderValidatorClient
	grpcClientCfg *grpc.ClientConfig
}

// NewValidatorClient initializes a new ValidatorClient with the provided gRPC client configuration.
// It returns an error if the gRPC client cannot be created.
func NewValidatorClient(cfg *grpc.ClientConfig) (*ValidatorClient, error) {
	grpcClient, err := grpc.NewClient(cfg)
	if err != nil {
		return nil, err
	}

	return &ValidatorClient{
		client:        v1.NewAggsenderValidatorClient(grpcClient.Conn()),
		grpcClientCfg: cfg,
	}, nil
}

func (v *ValidatorClient) HealthCheck(ctx context.Context) (*types.HealthCheckResponse, error) {
	response, err := v.client.HealthCheck(ctx, &emptypb.Empty{})
	if err != nil {
		return nil, fmt.Errorf("aggsender validator failed to get status: %w", err)
	}
	return &types.HealthCheckResponse{
		Status:       response.Status,
		StatusReason: response.Reason,
		Version:      response.Version,
	}, nil
}

// ValidateCertificate sends a certificate to the AggsenderValidator service for validation.
func (v *ValidatorClient) ValidateCertificate(
	ctx context.Context,
	previousCertificateID *common.Hash, // can be nil if there is no previous certificate
	certificate *agglayertypes.Certificate,
	lastL2BlockInCert uint64,
	proposerSignature []byte,
	requestTimestamp uint64,
) ([]byte, error) {
	protoCert, err := agglayergrpc.ConvertCertToProtoCertificate(certificate)
	if err != nil {
		return nil, err
	}

	request := &v1.ValidateCertificateRequest{
		PreviousCertificateId: certIDToProtoNullable(previousCertificateID),
		Certificate:           protoCert,
		LastL2BlockInCert:     lastL2BlockInCert,
		RequestTimestamp:      requestTimestamp,
	}
	if len(proposerSignature) > 0 {
		request.ProposerSignature = &typesv1.FixedBytes65{Value: proposerSignature}
	}

	response, err := v.client.ValidateCertificate(ctx, request)

	if err != nil {
		return nil, fmt.Errorf("aggsender validator failed to successfully validate certificate: %w", err)
	}

	if response.GetSignature() == nil {
		return nil, errors.New("aggsender validator returned a response without signature")
	}

	signature := response.GetSignature().GetValue()
	// fail at the client boundary with a clear message instead of relying on later checks
	if len(signature) != aggkitcommon.SignatureSize {
		return nil, fmt.Errorf("aggsender validator returned a signature of invalid length: expected %d bytes, got %d",
			aggkitcommon.SignatureSize, len(signature))
	}

	return signature, nil
}

// certIDToProtoNullable converts a common.Hash pointer to a nodev1.CertificateId proto message.
func certIDToProtoNullable(certID *common.Hash) *nodev1.CertificateId {
	if certID == nil {
		return nil
	}

	return &nodev1.CertificateId{
		Value: &typesv1.FixedBytes32{
			Value: certID.Bytes(),
		},
	}
}
