package exit_certificate

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"

	node "buf.build/gen/go/agglayer/agglayer/grpc/go/agglayer/node/v1/nodev1grpc"
	v1 "buf.build/gen/go/agglayer/agglayer/protocolbuffers/go/agglayer/node/v1"
	"github.com/agglayer/aggkit/aggkit/agglayer"
	"github.com/agglayer/aggkit/aggkit/agglayer/mocks"
	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	aggkitgrpc "github.com/agglayer/aggkit/aggkit/grpc"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// TestRunStepSubmitDryRun: with --dry-run the step does its checks (pending certificate, latest L1 block)
// and fails with ErrDryRun instead of sending the certificate: the mock has no SendCertificate expectation.
func TestRunStepSubmitDryRun(t *testing.T) {
	t.Parallel()
	l1 := newRPCStub(t, func(method string, _ []any) (json.RawMessage, *jsonRPCError) {
		require.Equal(t, rpcMethodEthBlockNumber, method)
		return quoted("0x1a4"), nil
	})
	cert := &agglayertypes.Certificate{NetworkID: 1, Height: 4, NewLocalExitRoot: common.HexToHash("0xabc")}
	cfg := submitConfig(l1.URL)
	cfg.Options.DryRun = true

	client := mocks.NewAgglayerClientMock(t)
	client.EXPECT().GetLatestPendingCertificateHeader(mock.Anything, uint32(1)).Return(nil, nil).Once()

	res, err := runStepSubmit(context.Background(), cfg, client, cert)
	require.Nil(t, res)
	require.ErrorIs(t, err, ErrDryRun)
	require.EqualError(t, err, "dry-run: certificate "+cert.CertificateID().Hex()+" not sent to the agglayer")
}

// TestRunStepSubmitDryRunKeepsTheChecks: a dry run fails with the error the real submission would give.
func TestRunStepSubmitDryRunKeepsTheChecks(t *testing.T) {
	t.Parallel()
	cfg := submitConfig("http://l1")
	cfg.Options.DryRun = true
	client := mocks.NewAgglayerClientMock(t)
	client.EXPECT().GetLatestPendingCertificateHeader(mock.Anything, uint32(1)).
		Return(&agglayertypes.CertificateHeader{Status: agglayertypes.Pending}, nil).Once()

	_, err := runStepSubmit(context.Background(), cfg, client, &agglayertypes.Certificate{})
	require.ErrorContains(t, err, "already has a pending certificate")
	require.NotErrorIs(t, err, ErrDryRun)
}

// fakeAgglayer is a gRPC agglayer that counts the calls the submit and wait steps make.
type fakeAgglayer struct {
	node.UnimplementedNodeStateServiceServer
	node.UnimplementedCertificateSubmissionServiceServer
	pendingQueries, submissions, headerQueries atomic.Int32
}

func (f *fakeAgglayer) GetLatestCertificateHeader(
	context.Context, *v1.GetLatestCertificateHeaderRequest,
) (*v1.GetLatestCertificateHeaderResponse, error) {
	f.pendingQueries.Add(1)
	return &v1.GetLatestCertificateHeaderResponse{}, nil // no pending certificate
}

func (f *fakeAgglayer) GetCertificateHeader(
	ctx context.Context, req *v1.GetCertificateHeaderRequest,
) (*v1.GetCertificateHeaderResponse, error) {
	f.headerQueries.Add(1)
	return f.UnimplementedNodeStateServiceServer.GetCertificateHeader(ctx, req)
}

func (f *fakeAgglayer) SubmitCertificate(
	ctx context.Context, req *v1.SubmitCertificateRequest,
) (*v1.SubmitCertificateResponse, error) {
	f.submissions.Add(1)
	return f.UnimplementedCertificateSubmissionServiceServer.SubmitCertificate(ctx, req)
}

// TestDryRunSubmitWaitStopsAtSubmit runs `--dry-run --step submit,wait` against a gRPC agglayer: submit does
// its reads and fails, nothing is submitted, wait never runs and no step-submit-result.json is written.
func TestDryRunSubmitWaitStopsAtSubmit(t *testing.T) {
	t.Parallel()
	fake := &fakeAgglayer{}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	node.RegisterNodeStateServiceServer(server, fake)
	node.RegisterCertificateSubmissionServiceServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	l1 := newRPCStub(t, func(string, []any) (json.RawMessage, *jsonRPCError) { return quoted("0x1a4"), nil })
	dir := t.TempDir()
	cert := &agglayertypes.Certificate{NetworkID: 1, Height: 4, NewLocalExitRoot: common.HexToHash("0xabc")}
	require.NoError(t, saveJSON(dir, fileSignedCertificate, cert))
	grpcCfg := aggkitgrpc.DefaultConfig().WithURL(listener.Addr().String())
	cfg := &Config{L1RPCURL: l1.URL, L2NetworkID: 1, Options: Options{
		OutputDir: dir, DryRun: true, AgglayerClient: agglayer.ClientConfig{GRPC: &grpcCfg},
	}}

	steps, err := parseStepList("submit,wait")
	require.NoError(t, err)
	err = runStepList(context.Background(), cfg, "submit,wait", steps)
	require.ErrorIs(t, err, ErrDryRun)
	require.ErrorContains(t, err, cert.CertificateID().Hex())

	require.Equal(t, int32(1), fake.pendingQueries.Load(), "submit did its read-only check")
	require.Zero(t, fake.submissions.Load(), "the certificate was not sent")
	require.Zero(t, fake.headerQueries.Load(), "wait did not run")
	require.NoFileExists(t, filepath.Join(dir, fileStepSubmitResult))
	require.NoFileExists(t, filepath.Join(dir, fileStepWaitResult))
}
