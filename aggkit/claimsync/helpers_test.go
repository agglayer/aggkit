package claimsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	cfgtypes "github.com/agglayer/aggkit/aggkit/config/types"
	"github.com/agglayer/aggkit/aggkit/etherman"
	ethermanconfig "github.com/agglayer/aggkit/aggkit/etherman/config"
	"github.com/agglayer/aggkit/aggkit/log"
	aggkittypes "github.com/agglayer/aggkit/aggkit/types"
	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gethReadyTimeout is how long startGeth waits for the node to answer
const gethReadyTimeout = time.Minute

// startGeth is a test helper function that starts the Geth Docker image and creates a single account that is pre-funded.
// Every call has its own compose project and a port that Docker chooses, so it doesn't depend on what else is running.
func startGeth(t *testing.T, ctx context.Context, cancelFn context.CancelFunc) (aggkittypes.EthClienter, *bind.TransactOpts) {
	t.Helper()

	project := fmt.Sprintf("claimsync-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		cancelFn()
		// down keeps the containers that run creates
		runDocker(t, "rm", "--force", "--volumes", project)
		runDocker(t, "compose", "-p", project, "down", "--volumes")
		log.Debug("Geth docker container is shutted down")
	})

	log.Debug("starting Geth docker container")
	runDocker(t, "compose", "-p", project, "run", "--detach", "--name", project,
		"--publish", "127.0.0.1::8545", "test-claimdata-l1")
	address := runDocker(t, "port", project, "8545/tcp")
	log.Debug("Geth docker container is started")

	cfgClient := &ethermanconfig.RPCClientConfig{
		URL: "http://" + address,
		RetryPolicyGenericConfig: aggkitcommon.RetryPolicyGenericConfig{
			MaxRetries:        10,
			InitialBackoff:    cfgtypes.NewDuration(time.Second),
			MaxBackoff:        cfgtypes.NewDuration(2 * time.Second),
			BackoffMultiplier: 2.0,
		},
	}

	client, err := etherman.DialWithRetry(t.Context(), nil, cfgClient)
	require.NoError(t, err)

	// The port is open before the node listens on it
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := client.ChainID(ctx)
		require.NoError(c, err)
	}, gethReadyTimeout, 100*time.Millisecond, "geth is not ready")

	auth := createAuth(t, ctx, "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80", client)

	return client, auth
}

// runDocker runs a docker command and returns what it writes to the standard output
func runDocker(t *testing.T, args ...string) string {
	t.Helper()

	var stdout, stderr bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Run(), "docker %v: %s", args, &stderr)

	return strings.TrimSpace(stdout.String())
}

// createAuth generates a TransactOpts instance for signing Ethereum transactions.
// It derives an ECDSA key from the given private key and binds it to the client's chain ID.
func createAuth(t *testing.T, ctx context.Context, rawPrivateKey string, client aggkittypes.EthClienter) *bind.TransactOpts {
	t.Helper()

	chainID, err := client.ChainID(ctx)
	require.NoError(t, err)

	privateKey, err := crypto.HexToECDSA(rawPrivateKey)
	require.NoError(t, err)

	auth, err := bind.NewKeyedTransactorWithChainID(privateKey, chainID)
	require.NoError(t, err)

	return auth
}

// waitForReceipt waits for the given transaction to get included in a block (namely there should be a receipt for it).
// In case it fails for predefined number of times an error is propagated.
func waitForReceipt(ctx context.Context, client aggkittypes.EthClienter, txHash common.Hash, maxAttempts int) (*types.Receipt, error) {
	var (
		receipt  *types.Receipt
		err      error
		attempts int
	)

	for receipt == nil {
		if attempts == maxAttempts {
			return nil, fmt.Errorf("receipt not found for %s tx after %d attempts", txHash, maxAttempts)
		}
		receipt, err = client.TransactionReceipt(ctx, txHash)
		if errors.Is(err, ethereum.NotFound) {
			time.Sleep(500 * time.Millisecond)
			attempts++
			continue
		} else if err != nil {
			return nil, err
		}
		return receipt, nil
	}

	return receipt, nil
}
