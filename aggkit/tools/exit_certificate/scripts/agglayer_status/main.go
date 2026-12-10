// Command agglayer_status prints the status and height of the latest agglayer
// certificate for an L2 network, using the same agglayer gRPC client as the
// exit_certificate tool. With -wait it polls until the latest certificate settles.
//
// Connection info is taken from the environment (AGGLAYER_GRPC_URL) so it composes
// with tools/exit_certificate/scripts/export_kurtosis_env.sh. It is normally invoked
// through the agglayer_certificate_status.sh wrapper.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agglayer/aggkit/aggkit/agglayer"
	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	aggkitgrpc "github.com/agglayer/aggkit/aggkit/grpc"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/ethereum/go-ethereum/common"
)

const (
	// defaultPollInterval is how often -wait polls the agglayer for settlement.
	defaultPollInterval = 5 * time.Second
	// defaultWaitTimeout is the maximum time -wait blocks before giving up.
	defaultWaitTimeout = 10 * time.Minute
)

// clientFactory builds an agglayer client. It matches agglayer.NewAgglayerClient and is
// injectable so run can be exercised in tests without a live endpoint.
type clientFactory func(agglayer.ClientConfig, aggkitcommon.Logger) (agglayer.AgglayerClientInterface, error)

func main() {
	if err := run(os.Args[1:], agglayer.NewAgglayerClient); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, newClient clientFactory) error {
	fs := flag.NewFlagSet("agglayer_status", flag.ContinueOnError)

	defGRPC := os.Getenv("AGGLAYER_GRPC_URL")
	defNetwork := uint(1)
	if v := os.Getenv("NETWORK_INDEX"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 32); err == nil {
			defNetwork = uint(n)
		}
	}

	grpcURL := fs.String("grpc", defGRPC, "agglayer gRPC endpoint (default: $AGGLAYER_GRPC_URL)")
	networkID := fs.Uint("network", defNetwork, "L2 network id (default: $NETWORK_INDEX or 1)")
	useTLS := fs.Bool("tls", false, "use TLS for the gRPC connection")
	wait := fs.Bool("wait", false, "poll until the latest certificate is Settled")
	interval := fs.Duration("interval", defaultPollInterval, "poll interval when -wait is set")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "max time to wait with -wait (0 = no limit)")
	expectedLERFlag := fs.String("expected-ler", "",
		"with -wait: keep polling until the latest settled certificate's NewLocalExitRoot equals this "+
			"0x-prefixed 32-byte hash (defeats the settlement race where no pending certificate exists yet)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *grpcURL == "" {
		return errors.New("agglayer gRPC URL is required (set AGGLAYER_GRPC_URL or pass -grpc)")
	}

	var expectedLER common.Hash
	if *expectedLERFlag != "" {
		if !isHexHash(*expectedLERFlag) {
			return fmt.Errorf("invalid -expected-ler %q: must be a 0x-prefixed 32-byte hex hash", *expectedLERFlag)
		}
		expectedLER = common.HexToHash(*expectedLERFlag)
	}

	logger := log.WithFields("module", "agglayer_status")

	grpcCfg := aggkitgrpc.DefaultConfig()
	grpcCfg.URL = *grpcURL
	grpcCfg.UseTLS = *useTLS

	client, err := newClient(agglayer.ClientConfig{GRPC: grpcCfg}, logger)
	if err != nil {
		return fmt.Errorf("create agglayer client: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	netID := uint32(*networkID)
	fmt.Printf("Agglayer gRPC: %s\n", *grpcURL)
	fmt.Printf("Network id:    %d\n", netID)

	if !*wait {
		return printStatus(ctx, client, netID)
	}

	return waitForSettled(ctx, client, netID, *interval, *timeout, expectedLER)
}

// printStatus shows the latest certificate (pending if any, otherwise settled).
func printStatus(ctx context.Context, client agglayer.AgglayerClientInterface, netID uint32) error {
	header, label, err := latestHeader(ctx, client, netID)
	if err != nil {
		return err
	}
	if header == nil {
		fmt.Printf("No certificate found for network %d yet.\n", netID)
	} else {
		printHeader(header, label)
	}
	return nil
}

// latestHeader returns the latest pending certificate header if one exists, else the
// latest settled one. The returned label describes which was found.
func latestHeader(
	ctx context.Context, client agglayer.AgglayerClientInterface, netID uint32,
) (*agglayertypes.CertificateHeader, string, error) {
	pending, err := client.GetLatestPendingCertificateHeader(ctx, netID)
	if err != nil {
		return nil, "", fmt.Errorf("get latest pending certificate header: %w", err)
	}
	if pending != nil {
		return pending, "Latest certificate (pending):", nil
	}
	settled, err := client.GetLatestSettledCertificateHeader(ctx, netID)
	if err != nil {
		return nil, "", fmt.Errorf("get latest settled certificate header: %w", err)
	}
	if settled != nil {
		return settled, "Latest certificate (settled):", nil
	}
	return nil, "", nil
}

func printHeader(h *agglayertypes.CertificateHeader, label string) {
	fmt.Println(label)
	fmt.Printf("  Status:               %s\n", h.Status.String())
	fmt.Printf("  Height:               %d\n", h.Height)
	fmt.Printf("  Certificate ID:       %s\n", h.CertificateID.Hex())
	fmt.Printf("  Epoch / Index:        %s / %s\n", u64ptr(h.EpochNumber), u64ptr(h.CertificateIndex))
	fmt.Printf("  New local exit root:  %s\n", h.NewLocalExitRoot.Hex())
	if h.PreviousLocalExitRoot != nil {
		fmt.Printf("  Prev local exit root: %s\n", h.PreviousLocalExitRoot.Hex())
	}
	if h.SettlementTxHash != nil {
		fmt.Printf("  Settlement tx hash:   %s\n", h.SettlementTxHash.Hex())
	}
	if h.Error != nil {
		fmt.Printf("  Error:                %s\n", h.Error.Error())
	}
}

// waitForSettled polls GetNetworkInfo until the pending pipeline is drained (no open pending
// certificate, or the latest pending is settled). When expectedLER is non-zero it additionally
// requires the latest settled certificate's NewLocalExitRoot to equal it — this closes the
// settlement race where, right after a bridge, no pending certificate exists yet (the aggsender
// has not submitted it), so a plain "no pending == settled" check would return prematurely and
// leave the L2 bridge LER ahead of the agglayer's settled LER. Returns an error if a pending
// certificate is in error state or the timeout elapses.
func waitForSettled(
	ctx context.Context, client agglayer.AgglayerClientInterface,
	netID uint32, interval, timeout time.Duration, expectedLER common.Hash,
) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	if expectedLER != (common.Hash{}) {
		fmt.Printf("Waiting until the settled local exit root is %s (interval=%s, timeout=%s)...\n",
			expectedLER.Hex(), interval, durStr(timeout))
	} else {
		fmt.Printf("Waiting until the latest certificate is settled (interval=%s, timeout=%s)...\n",
			interval, durStr(timeout))
	}

	start := time.Now()
	for {
		info, err := client.GetNetworkInfo(ctx, netID)
		elapsed := time.Since(start).Round(time.Second)
		if err != nil {
			// Right after the network starts, the agglayer cannot yet classify the
			// network and GetNetworkInfo fails with "Network type could not be
			// determined". That is transient — keep polling instead of aborting.
			if isNetworkTypeUndetermined(err) {
				fmt.Printf("  network type not determined yet — still waiting... (%s elapsed)\n", elapsed)
				select {
				case <-ctx.Done():
					return fmt.Errorf("timed out waiting for settlement after %s", durStr(timeout))
				case <-time.After(interval):
				}
				continue
			}
			return fmt.Errorf("get network info: %w", err)
		}

		// A pending certificate in error is terminal regardless of the expected LER.
		if info.LatestPendingStatus != nil && info.LatestPendingStatus.IsInError() {
			return fmt.Errorf("latest certificate (height %s) is in error state", u64ptr(info.LatestPendingHeight))
		}

		done, err := settlementReached(ctx, client, netID, info, expectedLER)
		if err != nil {
			return err
		}
		if done {
			fmt.Printf("Settlement reached. (%s elapsed)\n", elapsed)
			return printStatus(ctx, client, netID)
		}

		if info.LatestPendingStatus != nil {
			fmt.Printf("  height=%s status=%s — still waiting... (%s elapsed)\n",
				u64ptr(info.LatestPendingHeight), info.LatestPendingStatus.String(), elapsed)
		} else {
			fmt.Printf("  settled LER not yet %s — still waiting... (%s elapsed)\n", expectedLER.Hex(), elapsed)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for settlement after %s", durStr(timeout))
		case <-time.After(interval):
		}
	}
}

// settlementReached reports whether settlement is complete: the pending pipeline is drained (no
// open pending certificate, or the latest pending is settled) and — when expectedLER is non-zero —
// the latest settled certificate's NewLocalExitRoot equals it.
func settlementReached(
	ctx context.Context, client agglayer.AgglayerClientInterface,
	netID uint32, info agglayertypes.NetworkInfo, expectedLER common.Hash,
) (bool, error) {
	drained := info.LatestPendingStatus == nil || info.LatestPendingStatus.IsSettled()
	if !drained {
		return false, nil
	}
	if expectedLER == (common.Hash{}) {
		return true, nil
	}
	settled, err := client.GetLatestSettledCertificateHeader(ctx, netID)
	if err != nil {
		return false, fmt.Errorf("get latest settled certificate header: %w", err)
	}
	if settled == nil {
		return false, nil
	}
	return settled.NewLocalExitRoot == expectedLER, nil
}

// isHexHash reports whether s is a 0x-prefixed 32-byte (64 hex digit) hash.
func isHexHash(s string) bool {
	if !strings.HasPrefix(s, "0x") && !strings.HasPrefix(s, "0X") {
		return false
	}
	hexPart := s[2:]
	if len(hexPart) != common.HashLength*2 {
		return false
	}
	for _, c := range hexPart {
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

// isNetworkTypeUndetermined reports whether err is the transient agglayer error
// raised before the node has classified the network ("Network type could not be
// determined"), which is expected right after the network starts.
func isNetworkTypeUndetermined(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Network type could not be determined")
}

func u64ptr(p *uint64) string {
	if p == nil {
		return "—"
	}
	return strconv.FormatUint(*p, 10)
}

func durStr(d time.Duration) string {
	if d == 0 {
		return "none"
	}
	return d.String()
}
