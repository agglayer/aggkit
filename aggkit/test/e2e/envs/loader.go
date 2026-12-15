package envs

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayerbridge"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayerbridgel2"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayergerl2"
	"github.com/0xPolygon/cdk-contracts-tooling/contracts/aggchain-multisig/agglayermanager"
	"github.com/agglayer/aggkit/aggkit/bridgeservice/client"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/agglayer/aggkit/aggkit/test/contracts/mintableerc20"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// ENVName represents a valid E2E test environment name
type ENVName string

const (
	// EnvOpPP is a testing env that has a single OP-PP network deployed
	EnvOpPP ENVName = "op-pp"

	// EnvOpPP2Chains is a testing env that has two OP-PP L2 networks deployed (L2A + L2B)
	EnvOpPP2Chains ENVName = "op-pp-2chains"

	// EnvAnvil2Chains is a testing env that has two anvil-backed L2 networks deployed (L2A + L2B),
	// settling against an anvil L1, sourced from a kurtosis-cdk anvil snapshot bundle.
	EnvAnvil2Chains ENVName = "anvil-2chains"

	// l2NetworkKeyA is the summary.json key of the primary L2 network (L2A).
	l2NetworkKeyA = "001"
	// l2NetworkKeyB is the summary.json key of the secondary L2 network (L2B), present
	// only in multi-chain envs such as EnvOpPP2Chains.
	l2NetworkKeyB = "002"

	// Constants for string parsing and timeouts
	decimalBase          = 10
	serviceReadyTimeout  = 4 * time.Minute
	serviceCheckTimeout  = 5 * time.Second
	serviceCheckInterval = 2 * time.Second
)

// Env represents a loaded E2E test environment
type Env struct {
	L1 L1Config
	L2 L2Config
	// L2B is the secondary L2 network (L2B). It is nil for single-chain envs (EnvOpPP)
	// and populated for multi-chain envs (EnvOpPP2Chains).
	L2B              *L2Config
	Clients          ClientsConfig
	Keys             KeysConfig
	EnvDir           string
	AggsenderAPIURL  string // External URL of the aggkit PublicREST API endpoint
	envName          ENVName
	bridgeServiceURL string // Used by StartAggkit to wait for bridge readiness
	aggkitDataDir    string // Host path of the aggkit container's /tmp bind-mount
}

// KeysConfig exposes key pools and special keys for tests
type KeysConfig struct {
	L1Keys         *KeyPool
	L2Keys         *KeyPool
	AggOracle      *ecdsa.PrivateKey
	SovereignAdmin *ecdsa.PrivateKey
}

// KeyPool is a mutex-guarded pool of pre-funded private keys for parallel tests
type KeyPool struct {
	mu        sync.Mutex
	available []*ecdsa.PrivateKey
	inUse     map[common.Address]*ecdsa.PrivateKey
	chainID   *big.Int
}

// L1Config contains L1 network configuration
type L1Config struct {
	ChainID    *big.Int
	Contracts  L1Contracts
	Transactor *bind.TransactOpts
}

// L1Contracts contains initialized L1 contract bindings
type L1Contracts struct {
	RollupManager *agglayermanager.Agglayermanager
	Bridge        *agglayerbridge.Agglayerbridge
	// BridgeAddress is the address of Bridge, the canonical L1 bridge contract
	BridgeAddress common.Address
}

// L2Config contains L2 network configuration
type L2Config struct {
	ChainID    *big.Int
	NetworkID  uint32
	Contracts  L2Contracts
	Transactor *bind.TransactOpts
	// Client is the ethclient dialed against this L2's op-geth RPC. For the primary
	// network (L2A) this is the same client stored in Env.Clients.L2. It is set here
	// so each L2 (including L2B) carries its own client for multi-chain tests.
	Client *ethclient.Client
	// BridgeService is the bridge-service REST client scoped to this L2 network.
	// In op-pp envs all networks may share a single bridge service; this field lets
	// each L2 reference the correct endpoint.
	BridgeService *client.Client
	// BridgeServiceURL is the external REST URL of this L2's bridge service.
	BridgeServiceURL string
	// Keys is the pool of pre-funded keys for this L2 network.
	Keys *KeyPool
	// AggsenderAPIURL is the external base URL of this L2 network's aggkit PublicREST API.
	AggsenderAPIURL string
}

// L2Contracts contains initialized L2 contract bindings
type L2Contracts struct {
	L2Bridge             *agglayerbridgel2.Agglayerbridgel2
	L2BridgeAddress      common.Address
	GlobalExitRoot       *agglayergerl2.Agglayergerl2
	MintableERC20        *mintableerc20.Mintableerc20
	MintableERC20Address common.Address
}

// ClientsConfig contains RPC clients
type ClientsConfig struct {
	L1            *ethclient.Client
	L2            *ethclient.Client
	BridgeService *client.Client
	// BridgeServiceProxy is the aggkit-proxy REST client of the envs that publish one, nil
	// otherwise. The proxy serves the same /bridge/v1/* API as a bridge service and routes every
	// request to the right per-network bridge service by the network_id parameter, so one client
	// stands in for each of the per-L2 BridgeService clients above.
	BridgeServiceProxy *client.Client
	// BridgeServiceProxyURL is the external REST URL behind BridgeServiceProxy ("" when absent).
	BridgeServiceProxyURL string
}

// ClaimBridgeService returns the client the bridge/claim helpers should read bridge and claim
// proof data from: this env's aggkit-proxy when it publishes one, and direct otherwise (the
// per-L2 bridge service the caller would have used). Routing through the proxy exercises the
// path production uses for a proxy-fronted deployment, and works for every network a helper
// queries because the proxy resolves the network_id of each request itself.
func (e *Env) ClaimBridgeService(direct *client.Client) *client.Client {
	if e.Clients.BridgeServiceProxy != nil {
		return e.Clients.BridgeServiceProxy
	}
	return direct
}

// summaryJSON represents the structure of summary.json
type summaryJSON struct {
	Networks struct {
		L1 struct {
			ChainID   string `json:"chain_id"`
			Contracts struct {
				RollupManager string `json:"rollup_manager"`
				Bridge        string `json:"bridge"`
			} `json:"contracts"`
			Services struct {
				Geth struct {
					HTTPRpc struct {
						External string `json:"external"`
					} `json:"http_rpc"`
				} `json:"geth"`
			} `json:"services"`
			Accounts []struct {
				Address    string  `json:"address"`
				PrivateKey *string `json:"private_key"`
			} `json:"accounts"`
		} `json:"l1"`
		L2Networks map[string]summaryL2Network `json:"l2_networks"`
		// AggkitProxy is the shared aggkit-proxy fronting this env's bridge services. Only the
		// envs that actually run one carry this entry (anvil-2chains, op-pp-2chains); op-pp's
		// summary.json has none, so its absence is what marks an env as proxy-less.
		AggkitProxy struct {
			RESTAPI struct {
				Internal string `json:"internal"`
				External string `json:"external"`
			} `json:"rest_api"`
		} `json:"aggkit_proxy"`
	} `json:"networks"`
}

// summaryL2Network represents a single L2 network entry in summary.json.
type summaryL2Network struct {
	ChainID   string `json:"chain_id"`
	Contracts struct {
		L2Bridge       string `json:"l2_bridge"`
		GlobalExitRoot string `json:"global_exit_root"`
	} `json:"contracts"`
	Services struct {
		// OpGeth and OpReth are alternative L2 execution clients. A given snapshot exposes
		// one of them (op-pp uses op-geth, op-pp-2chains uses op-reth). Use l2RPCExternal()
		// to read the active client's external RPC URL regardless of which is set.
		OpGeth struct {
			HTTPRpc struct {
				External string `json:"external"`
			} `json:"http_rpc"`
		} `json:"op-geth"`
		OpReth struct {
			HTTPRpc struct {
				External string `json:"external"`
			} `json:"http_rpc"`
		} `json:"op-reth"`
		Aggkit struct {
			// RESTAPI is the external base URL of the aggkit REST server. It serves the
			// bridge service, the aggsender and the claim sync APIs.
			RESTAPI struct {
				External string `json:"external"`
			} `json:"rest_api"`
		} `json:"aggkit"`
	} `json:"services"`
	Accounts []struct {
		Address    string  `json:"address"`
		PrivateKey *string `json:"private_key"`
	} `json:"accounts"`
}

// l2RPCExternal returns the external HTTP RPC URL of this L2 network's execution client,
// transparently supporting both op-geth (op-pp) and op-reth (op-pp-2chains) snapshots.
func (n summaryL2Network) l2RPCExternal() string {
	if n.Services.OpGeth.HTTPRpc.External != "" {
		return n.Services.OpGeth.HTTPRpc.External
	}
	return n.Services.OpReth.HTTPRpc.External
}

// parseChainID parses a decimal chain ID string into a *big.Int.
func parseChainID(s string) (*big.Int, error) {
	id := new(big.Int)
	if _, ok := id.SetString(s, decimalBase); !ok {
		return nil, fmt.Errorf("parse chain ID: %s", s)
	}
	return id, nil
}

// FindEnvsDir finds the envs directory dynamically
// Works when running from repo root (Makefile) or from test package directory (IDE)
func FindEnvsDir() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory: %w", err)
	}

	// Walk up the directory tree to find repo root (go.mod)
	dir := cwd
	for {
		goModPath := filepath.Join(dir, "go.mod")
		if _, err := os.Stat(goModPath); err == nil {
			// Found repo root, construct path to envs directory
			envsDir := filepath.Join(dir, "test", "e2e", "envs")
			if _, err := os.Stat(envsDir); err == nil {
				return envsDir, nil
			}
			return "", fmt.Errorf("envs directory not found at %s", envsDir)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			// Reached filesystem root without finding go.mod
			break
		}
		dir = parent
	}

	return "", fmt.Errorf("could not find repo root (go.mod) from working directory: %s", cwd)
}

// LoadEnv loads an E2E test environment by name
func LoadEnv(ctx context.Context, envName ENVName) (*Env, error) {
	// Find the envs directory dynamically
	envsDir, err := FindEnvsDir()
	if err != nil {
		return nil, fmt.Errorf("find envs directory: %w", err)
	}

	// Construct path to environment directory
	envDir := filepath.Join(envsDir, string(envName))
	summaryPath := filepath.Join(envDir, "summary.json")

	// Read and parse summary.json
	data, err := os.ReadFile(summaryPath)
	if err != nil {
		return nil, fmt.Errorf("read summary.json: %w", err)
	}

	var summary summaryJSON
	if err := json.Unmarshal(data, &summary); err != nil {
		return nil, fmt.Errorf("parse summary.json: %w", err)
	}
	isDockerRunning := os.Getenv("E2E_DOCKER_IS_RUNNING") == "1"
	if !isDockerRunning {
		// Ensure containers are down and data dir is clean, then start fresh
		if err := ensureDockerComposeRunning(ctx, envDir); err != nil {
			return nil, fmt.Errorf("start docker compose: %w", err)
		}
	}
	// Wait for services to be ready
	if err := waitForServices(ctx, &summary); err != nil {
		_ = stopDockerCompose(context.Background(), envDir)
		return nil, fmt.Errorf("wait for services: %w", err)
	}

	// Parse L1 chain ID
	l1ChainID := new(big.Int)
	if _, ok := l1ChainID.SetString(summary.Networks.L1.ChainID, decimalBase); !ok {
		return nil, fmt.Errorf("parse L1 chain ID: %s", summary.Networks.L1.ChainID)
	}

	// Create L1 client
	l1Client, err := ethclient.DialContext(ctx, summary.Networks.L1.Services.Geth.HTTPRpc.External)
	if err != nil {
		return nil, fmt.Errorf("dial L1 client: %w", err)
	}

	// Initialize L1 contracts
	rollupManagerAddr := common.HexToAddress(summary.Networks.L1.Contracts.RollupManager)
	rollupManager, err := agglayermanager.NewAgglayermanager(rollupManagerAddr, l1Client)
	if err != nil {
		return nil, fmt.Errorf("initialize rollup manager contract: %w", err)
	}

	bridgeAddr := common.HexToAddress(summary.Networks.L1.Contracts.Bridge)
	bridgeContract, err := agglayerbridge.NewAgglayerbridge(bridgeAddr, l1Client)
	if err != nil {
		return nil, fmt.Errorf("initialize bridge contract: %w", err)
	}

	// Load primary L2 network (L2A, key "001"). Required for every env.
	l2A, err := loadL2Config(ctx, summary, l2NetworkKeyA)
	if err != nil {
		return nil, fmt.Errorf("load L2 network %s: %w", l2NetworkKeyA, err)
	}

	// Load secondary L2 network (L2B, key "002") only for multi-chain envs, detected by the
	// presence of the "002" key in summary.json rather than by env name. This generalizes to any
	// multi-chain env (present and future) without adding a name to a list.
	var l2B *L2Config
	if _, ok := summary.Networks.L2Networks[l2NetworkKeyB]; ok {
		l2B, err = loadL2Config(ctx, summary, l2NetworkKeyB)
		if err != nil {
			return nil, fmt.Errorf("load L2 network %s: %w", l2NetworkKeyB, err)
		}
	}

	// Collect all L1 keys with private_key for the pool (deduplicate by address)
	seenL1Addr := make(map[common.Address]bool)
	var l1Keys []*ecdsa.PrivateKey
	for _, account := range summary.Networks.L1.Accounts {
		if account.PrivateKey != nil && *account.PrivateKey != "" {
			pk, err := parsePrivateKey(*account.PrivateKey)
			if err != nil {
				return nil, fmt.Errorf("parse L1 private key: %w", err)
			}
			addr := crypto.PubkeyToAddress(pk.PublicKey)
			if seenL1Addr[addr] {
				continue
			}
			seenL1Addr[addr] = true
			l1Keys = append(l1Keys, pk)
		}
	}
	if len(l1Keys) == 0 {
		return nil, fmt.Errorf("no L1 account with private key found")
	}
	l1KeyPool := newKeyPool(l1Keys, l1ChainID)
	l1Transactor, err := bind.NewKeyedTransactorWithChainID(l1Keys[0], l1ChainID)
	if err != nil {
		return nil, fmt.Errorf("create L1 transactor: %w", err)
	}

	// Load aggoracle and sovereign admin from keystores (fallback to hardcoded test keys)
	const keystorePassword = "pSnv6Dh5s9ahuzGzH9RoCDrKAMddaX3m"
	aggoracleKey, err := loadAggOracleKey(envDir, keystorePassword)
	if err != nil {
		return nil, fmt.Errorf("load aggoracle key: %w", err)
	}
	sovereignAdminKey, err := loadSovereignAdminKey(envDir, keystorePassword)
	if err != nil {
		return nil, fmt.Errorf("load sovereign admin key: %w", err)
	}

	// The aggkit-proxy is optional infrastructure: anvil-2chains and op-pp-2chains run one,
	// op-pp does not. Its REST URL is published in summary.json, so a missing entry is what
	// tells the bridge helpers to keep talking to the per-L2 bridge service directly.
	var proxyBridgeServiceClient *client.Client
	proxyBridgeServiceURL := summary.Networks.AggkitProxy.RESTAPI.External
	if proxyBridgeServiceURL != "" {
		proxyBridgeServiceClient = client.New(client.Config{BaseURL: proxyBridgeServiceURL})
		log.Debugf("env %s is fronted by an aggkit-proxy at %s", envName, proxyBridgeServiceURL)
	}

	return &Env{
		L1: L1Config{
			ChainID: l1ChainID,
			Contracts: L1Contracts{
				RollupManager: rollupManager,
				Bridge:        bridgeContract,
				BridgeAddress: bridgeAddr,
			},
			Transactor: l1Transactor,
		},
		L2:  *l2A,
		L2B: l2B,
		Clients: ClientsConfig{
			L1:                    l1Client,
			L2:                    l2A.Client,
			BridgeService:         l2A.BridgeService,
			BridgeServiceProxy:    proxyBridgeServiceClient,
			BridgeServiceProxyURL: proxyBridgeServiceURL,
		},
		Keys: KeysConfig{
			L1Keys:         l1KeyPool,
			L2Keys:         l2A.Keys,
			AggOracle:      aggoracleKey,
			SovereignAdmin: sovereignAdminKey,
		},
		EnvDir:           envDir,
		AggsenderAPIURL:  l2A.AggsenderAPIURL,
		envName:          envName,
		bridgeServiceURL: l2A.BridgeServiceURL,
		aggkitDataDir:    aggkit001DataDir(envDir),
	}, nil
}

// loadL2Config dials and wires a single L2 network identified by its summary.json key
// (e.g. "001" for L2A, "002" for L2B). It creates the op-geth client and bridge-service
// client, initializes the L2 bridge and global-exit-root contracts, deploys a
// MintableERC20 (L2-native tokens bypass the Local Balance Tree underflow check), and
// builds the per-network key pool and transactor. It performs network calls (RPC dial,
// NetworkID read, contract deploy) and therefore requires a live enclave.
func loadL2Config(ctx context.Context, summary summaryJSON, networkKey string) (*L2Config, error) {
	l2Network, ok := summary.Networks.L2Networks[networkKey]
	if !ok {
		return nil, fmt.Errorf("L2 network %s not found in summary.json", networkKey)
	}

	l2ChainID, err := parseChainID(l2Network.ChainID)
	if err != nil {
		return nil, fmt.Errorf("parse L2 chain ID: %w", err)
	}

	// Create L2 client
	l2Client, err := ethclient.DialContext(ctx, l2Network.l2RPCExternal())
	if err != nil {
		return nil, fmt.Errorf("dial L2 client: %w", err)
	}

	// Create bridge service client scoped to this L2 network
	bridgeServiceClient := client.New(client.Config{
		BaseURL: l2Network.Services.Aggkit.RESTAPI.External,
	})

	// Initialize L2 contracts
	l2BridgeAddr := common.HexToAddress(l2Network.Contracts.L2Bridge)
	l2Bridge, err := agglayerbridgel2.NewAgglayerbridgel2(l2BridgeAddr, l2Client)
	if err != nil {
		return nil, fmt.Errorf("initialize L2 bridge contract: %w", err)
	}

	l2NetworkID, err := l2Bridge.NetworkID(&bind.CallOpts{Context: ctx})
	if err != nil {
		return nil, fmt.Errorf("fetch L2 network ID from bridge contract: %w", err)
	}

	globalExitRootAddr := common.HexToAddress(l2Network.Contracts.GlobalExitRoot)
	globalExitRoot, err := agglayergerl2.NewAgglayergerl2(globalExitRootAddr, l2Client)
	if err != nil {
		return nil, fmt.Errorf("initialize global exit root contract: %w", err)
	}

	// Deploy MintableERC20 on L2 for use in tests that need to bridge L2-native tokens.
	// L2-native tokens bypass the Local Balance Tree underflow check in AgglayerBridgeL2.
	var deployerKey *ecdsa.PrivateKey
	for _, account := range l2Network.Accounts {
		if account.PrivateKey != nil && *account.PrivateKey != "" {
			deployerKey, err = parsePrivateKey(*account.PrivateKey)
			if err != nil {
				return nil, fmt.Errorf("parse deployer key for MintableERC20: %w", err)
			}
			break
		}
	}
	if deployerKey == nil {
		return nil, fmt.Errorf("no L2 account with private key found for MintableERC20 deployment")
	}
	deployerAuth, err := bind.NewKeyedTransactorWithChainID(deployerKey, l2ChainID)
	if err != nil {
		return nil, fmt.Errorf("create deployer transactor for MintableERC20: %w", err)
	}
	erc20Addr, erc20Tx, erc20Contract, err := mintableerc20.DeployMintableerc20(deployerAuth, l2Client, "TestToken", "TEST")
	if err != nil {
		return nil, fmt.Errorf("deploy MintableERC20: %w", err)
	}
	if _, err := bind.WaitMined(ctx, l2Client, erc20Tx); err != nil {
		return nil, fmt.Errorf("wait for MintableERC20 deployment: %w", err)
	}
	log.Infof("[LoadEnv] MintableERC20 for L2 network %s deployed at %s", networkKey, erc20Addr.Hex())

	// Collect all L2 keys with private_key for the pool (deduplicate by address)
	seenL2Addr := make(map[common.Address]bool)
	var l2Keys []*ecdsa.PrivateKey
	for _, account := range l2Network.Accounts {
		if account.PrivateKey != nil && *account.PrivateKey != "" {
			pk, err := parsePrivateKey(*account.PrivateKey)
			if err != nil {
				return nil, fmt.Errorf("parse L2 private key: %w", err)
			}
			addr := crypto.PubkeyToAddress(pk.PublicKey)
			if seenL2Addr[addr] {
				continue
			}
			seenL2Addr[addr] = true
			l2Keys = append(l2Keys, pk)
		}
	}
	if len(l2Keys) == 0 {
		return nil, fmt.Errorf("no L2 account with private key found")
	}
	l2KeyPool := newKeyPool(l2Keys, l2ChainID)
	l2Transactor, err := bind.NewKeyedTransactorWithChainID(l2Keys[0], l2ChainID)
	if err != nil {
		return nil, fmt.Errorf("create L2 transactor: %w", err)
	}

	return &L2Config{
		ChainID:   l2ChainID,
		NetworkID: l2NetworkID,
		Contracts: L2Contracts{
			L2Bridge:             l2Bridge,
			L2BridgeAddress:      l2BridgeAddr,
			GlobalExitRoot:       globalExitRoot,
			MintableERC20:        erc20Contract,
			MintableERC20Address: erc20Addr,
		},
		Transactor:       l2Transactor,
		Client:           l2Client,
		BridgeService:    bridgeServiceClient,
		BridgeServiceURL: l2Network.Services.Aggkit.RESTAPI.External,
		Keys:             l2KeyPool,
		AggsenderAPIURL:  l2Network.Services.Aggkit.RESTAPI.External,
	}, nil
}

// loadAggOracleKey loads aggoracle key from keystore or falls back to known test key
func loadAggOracleKey(envDir, password string) (*ecdsa.PrivateKey, error) {
	path := filepath.Join(envDir, "config", "001", "aggoracle.keystore")
	key, err := loadKeystoreKey(path, password)
	if err == nil {
		return key, nil
	}
	// Fallback to hardcoded test key from runbook
	return parsePrivateKey("0x6d1d3ef5765cf34176d42276edd7a479ed5dc8dbf35182dfdb12e8aafe0a4919")
}

// loadSovereignAdminKey loads sovereign admin key from keystore or falls back to known test key
func loadSovereignAdminKey(envDir, password string) (*ecdsa.PrivateKey, error) {
	path := filepath.Join(envDir, "config", "001", "sovereignadmin.keystore")
	key, err := loadKeystoreKey(path, password)
	if err == nil {
		return key, nil
	}
	// Fallback to hardcoded test key from runbook
	return parsePrivateKey("0xa574853f4757bfdcbb59b03635324463750b27e16df897f3d00dc6bef2997ae0")
}

// parsePrivateKey parses a private key from hex string (with or without 0x prefix)
func parsePrivateKey(privateKeyHex string) (*ecdsa.PrivateKey, error) {
	// Remove 0x prefix if present
	if len(privateKeyHex) >= 2 && privateKeyHex[:2] == "0x" {
		privateKeyHex = privateKeyHex[2:]
	}

	privateKey, err := crypto.HexToECDSA(privateKeyHex)
	if err != nil {
		return nil, fmt.Errorf("convert hex to ECDSA: %w", err)
	}

	return privateKey, nil
}

// loadKeystoreKey decrypts a keystore file and returns the private key
func loadKeystoreKey(keystorePath, password string) (*ecdsa.PrivateKey, error) {
	contents, err := os.ReadFile(filepath.Clean(keystorePath))
	if err != nil {
		return nil, err
	}
	key, err := keystore.DecryptKey(contents, password)
	if err != nil {
		return nil, err
	}
	return key.PrivateKey, nil
}

// Checkout removes a key from the pool and returns transact opts and the key; caller must Return the key when done
func (p *KeyPool) Checkout() (*bind.TransactOpts, *ecdsa.PrivateKey, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.available) == 0 {
		return nil, nil, fmt.Errorf("no keys available in pool")
	}
	key := p.available[len(p.available)-1]
	p.available = p.available[:len(p.available)-1]
	addr := crypto.PubkeyToAddress(key.PublicKey)
	if p.inUse == nil {
		p.inUse = make(map[common.Address]*ecdsa.PrivateKey)
	}
	p.inUse[addr] = key
	opts, err := bind.NewKeyedTransactorWithChainID(key, p.chainID)
	if err != nil {
		p.available = append(p.available, key)
		delete(p.inUse, addr)
		return nil, nil, err
	}
	return opts, key, nil
}

// Return returns a key to the pool so it can be checked out again
func (p *KeyPool) Return(key *ecdsa.PrivateKey) {
	if key == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	addr := crypto.PubkeyToAddress(key.PublicKey)
	if p.inUse != nil {
		delete(p.inUse, addr)
	}
	p.available = append(p.available, key)
}

// newKeyPool builds a KeyPool from a list of private keys and chain ID
func newKeyPool(keys []*ecdsa.PrivateKey, chainID *big.Int) *KeyPool {
	available := make([]*ecdsa.PrivateKey, len(keys))
	copy(available, keys)
	return &KeyPool{
		available: available,
		inUse:     make(map[common.Address]*ecdsa.PrivateKey),
		chainID:   chainID,
	}
}

// Stop stops the E2E test environment by running docker compose down
func (e *Env) Stop(ctx context.Context) error {
	return stopDockerCompose(ctx, e.EnvDir)
}

const aggkitServiceName = "aggkit-001"

func dockerComposeUserEnv(ctx context.Context) (string, string) {
	cmd := exec.CommandContext(ctx, "docker", "info", "--format", "{{json .SecurityOptions}}")
	out, err := cmd.Output()
	if err == nil && strings.Contains(string(out), "rootless") {
		return "0", "0"
	}

	return fmt.Sprintf("%d", os.Getuid()), fmt.Sprintf("%d", os.Getgid())
}

// newDockerComposeCmd creates a docker compose command with the correct working directory.
// It injects UID and GID into the command environment so docker-compose.yml can choose a
// host-compatible user for bind-mounted writes. Under rootless Docker we use container
// root, which maps back to the host user; otherwise we use the current host UID/GID.
func newDockerComposeCmd(ctx context.Context, envDir string, args ...string) *exec.Cmd {
	uid, gid := dockerComposeUserEnv(ctx)
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose"}, args...)...)
	cmd.Dir = envDir
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("UID=%s", uid),
		fmt.Sprintf("GID=%s", gid),
	)
	return cmd
}

// StopAggkit stops only the aggkit service so the test can use the aggoracle key without conflicting with the running aggkit.
func (e *Env) StopAggkit(ctx context.Context) error {
	cmd := newDockerComposeCmd(ctx, e.EnvDir, "stop", aggkitServiceName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose stop %s: %w\nOutput:\n%s", aggkitServiceName, err, string(output))
	}
	if len(output) > 0 {
		log.Debugf("docker compose stop %s output:\n%s\n", aggkitServiceName, string(output))
	}
	return nil
}

// StartAggkit starts the aggkit service and waits for the bridge service to be ready.
func (e *Env) StartAggkit(ctx context.Context) error {
	cmd := newDockerComposeCmd(ctx, e.EnvDir, "start", aggkitServiceName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose start %s: %w\nOutput:\n%s", aggkitServiceName, err, string(output))
	}
	if len(output) > 0 {
		log.Debugf("docker compose start %s output:\n%s\n", aggkitServiceName, string(output))
	}
	if err := waitForBridgeService(ctx, e.bridgeServiceURL); err != nil {
		return fmt.Errorf("wait for bridge service after start: %w", err)
	}
	return nil
}

// GetAggkitConfigPath returns the path to the aggkit config file on the host.
func (e *Env) GetAggkitConfigPath() string {
	return filepath.Join(e.EnvDir, "config", "001", "aggkit-config.toml")
}

// GetAggsenderDBPath returns the host path to the aggsender SQLite database file.
// This is accessible because the aggkit container's /tmp is bind-mounted to the host.
func (e *Env) GetAggsenderDBPath() string {
	return filepath.Join(e.aggkitDataDir, "aggsender.sqlite")
}

// GetAggkitDataDir returns the host path of the aggkit container's /tmp bind-mount directory.
// Files written by the container to /tmp (e.g. aggsender.sqlite, certificates/) are accessible
// at this path on the host.
func (e *Env) GetAggkitDataDir() string {
	return e.aggkitDataDir
}

// DockerComposeLogs runs "docker compose logs" with the given extra args for this environment,
// injecting AGGKIT_DATA_DIR so compose can resolve the bind-mount variable.
func (e *Env) DockerComposeLogs(ctx context.Context, args ...string) ([]byte, error) {
	cmd := newDockerComposeCmd(ctx, e.EnvDir, append([]string{"logs"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker compose logs: %w\nOutput:\n%s", err, string(out))
	}
	return out, nil
}

// ComposeServices returns every service name defined in this environment's docker-compose.yml, by
// shelling out to "docker compose config --services". This is used instead of a hardcoded per-env
// service list (which cannot stay in sync across envs, and summary.json's schema has no key for
// services like beacon/validator/op-node) so log collection covers every service in any env,
// present or future, with zero per-env code.
func (e *Env) ComposeServices(ctx context.Context) ([]string, error) {
	cmd := newDockerComposeCmd(ctx, e.EnvDir, "config", "--services")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker compose config --services: %w\nOutput:\n%s", err, string(out))
	}
	var services []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			services = append(services, line)
		}
	}
	return services, nil
}

// cleanAggkitDataDir removes the aggkit data directory and recreates it with /tmp-like
// permissions so bind-mounts remain writable even under rootless Docker, where the
// mount may appear as root:root inside the container.
func cleanAggkitDataDir(_ context.Context, dataDir string) error {
	if err := os.RemoveAll(dataDir); err != nil {
		return fmt.Errorf("remove dir: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o1777); err != nil {
		return fmt.Errorf("create dir: %w", err)
	}
	if err := os.Chmod(dataDir, 0o1777); err != nil {
		return fmt.Errorf("chmod dir: %w", err)
	}
	return nil
}

// aggkit001DataDir returns the host directory that is bind-mounted into the aggkit-001
// container as /tmp. It lives next to the docker-compose.yml file, at
// <envDir>/aggkit-001-data, which matches the hardcoded ./aggkit-001-data volume path
// in docker-compose.yml.
func aggkit001DataDir(envDir string) string {
	return filepath.Join(envDir, "aggkit-001-data")
}

// StopAggkitAndEditConfig stops aggkit and calls editFn with the config file path.
// The caller is responsible for restarting aggkit after editing the config.
func (e *Env) StopAggkitAndEditConfig(ctx context.Context, editFn func(configPath string) error) error {
	if err := e.StopAggkit(ctx); err != nil {
		return fmt.Errorf("stop aggkit: %w", err)
	}
	configPath := e.GetAggkitConfigPath()
	if err := editFn(configPath); err != nil {
		return fmt.Errorf("edit aggkit config %s: %w", configPath, err)
	}
	return nil
}

// RestartAggkitWithConfig stops aggkit, calls editFn to modify the config, then starts aggkit.
// Waits for the bridge service to be ready before returning.
func (e *Env) RestartAggkitWithConfig(ctx context.Context, editFn func(configPath string) error) error {
	if err := e.StopAggkitAndEditConfig(ctx, editFn); err != nil {
		return err
	}
	return e.StartAggkit(ctx)
}

// aggkitServiceForNetwork returns the docker-compose service name of the aggkit node for the given
// L2 network key ("001" for L2A, "002" for L2B).
func aggkitServiceForNetwork(networkKey string) string {
	return "aggkit-" + networkKey
}

// GetAggkitConfigPathForNetwork returns the host path to the aggkit config file for the given L2
// network key ("001", "002"). GetAggkitConfigPath is the "001" special case kept for callers that
// only ever target the primary network.
func (e *Env) GetAggkitConfigPathForNetwork(networkKey string) string {
	return filepath.Join(e.EnvDir, "config", networkKey, "aggkit-config.toml")
}

// bridgeServiceURLForNetwork returns the external bridge-service URL used to gate readiness after a
// restart of the given L2 network's aggkit node.
func (e *Env) bridgeServiceURLForNetwork(networkKey string) string {
	if networkKey == l2NetworkKeyB && e.L2B != nil {
		return e.L2B.BridgeServiceURL
	}
	return e.bridgeServiceURL
}

// StopAggkitService stops only the aggkit node of the given L2 network key so a test can rewrite its
// config without racing the running process. Generalizes StopAggkit (which targets "001").
func (e *Env) StopAggkitService(ctx context.Context, networkKey string) error {
	service := aggkitServiceForNetwork(networkKey)
	cmd := newDockerComposeCmd(ctx, e.EnvDir, "stop", service)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose stop %s: %w\nOutput:\n%s", service, err, string(output))
	}
	if len(output) > 0 {
		log.Debugf("docker compose stop %s output:\n%s\n", service, string(output))
	}
	return nil
}

// StartAggkitService starts the aggkit node of the given L2 network key and waits for that network's
// bridge service to be ready. Generalizes StartAggkit (which targets "001").
func (e *Env) StartAggkitService(ctx context.Context, networkKey string) error {
	service := aggkitServiceForNetwork(networkKey)
	cmd := newDockerComposeCmd(ctx, e.EnvDir, "start", service)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose start %s: %w\nOutput:\n%s", service, err, string(output))
	}
	if len(output) > 0 {
		log.Debugf("docker compose start %s output:\n%s\n", service, string(output))
	}
	if err := waitForBridgeService(ctx, e.bridgeServiceURLForNetwork(networkKey)); err != nil {
		return fmt.Errorf("wait for bridge service after start of %s: %w", service, err)
	}
	return nil
}

// RestartAggkitServiceWithConfig stops the given L2 network's aggkit node, calls editFn to rewrite
// its config, then starts it and waits for its bridge service. Generalizes RestartAggkitWithConfig
// to any L2 network in a multi-chain env.
func (e *Env) RestartAggkitServiceWithConfig(
	ctx context.Context, networkKey string, editFn func(configPath string) error,
) error {
	if err := e.StopAggkitService(ctx, networkKey); err != nil {
		return fmt.Errorf("stop aggkit %s: %w", aggkitServiceForNetwork(networkKey), err)
	}
	configPath := e.GetAggkitConfigPathForNetwork(networkKey)
	if err := editFn(configPath); err != nil {
		return fmt.Errorf("edit aggkit config %s: %w", configPath, err)
	}
	return e.StartAggkitService(ctx, networkKey)
}

// aggkitProxyServiceName is the compose service name of the aggkit-proxy in the envs that run
// one. Not every env has a proxy -- the single-chain op-pp env has none -- so callers must check
// for its presence (Env.ClaimBridgeService) rather than assume it exists.
const aggkitProxyServiceName = "aggkit-proxy-001"

// GetAggkitProxyConfigPath returns the host path of the aggkit-proxy config file, bind-mounted
// read-only into the aggkit-proxy container.
func (e *Env) GetAggkitProxyConfigPath() string {
	return filepath.Join(e.EnvDir, "config", "aggkit-proxy", "aggkit-proxy.toml")
}

// RestartService restarts a single compose service of this environment. It does not wait for the
// service to become ready; the caller polls whatever readiness endpoint applies.
func (e *Env) RestartService(ctx context.Context, service string) error {
	cmd := newDockerComposeCmd(ctx, e.EnvDir, "restart", service)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose restart %s: %w\nOutput:\n%s", service, err, string(output))
	}
	if len(output) > 0 {
		log.Debugf("docker compose restart %s output:\n%s\n", service, string(output))
	}
	return nil
}

// StopService stops a single compose service of this environment, keeping its container (and so
// whatever it wrote inside it) for a later StartService.
func (e *Env) StopService(ctx context.Context, service string) error {
	return e.composeServiceCmd(ctx, "stop", service)
}

// StartService starts a compose service stopped with StopService. Like RestartService, it does not
// wait for the service to become ready.
func (e *Env) StartService(ctx context.Context, service string) error {
	return e.composeServiceCmd(ctx, "start", service)
}

// CopyFromService copies a file out of the container of a compose service (running or stopped) to
// hostPath, with "docker compose cp".
func (e *Env) CopyFromService(ctx context.Context, service, containerPath, hostPath string) error {
	return e.composeServiceCmd(ctx, "cp", service+":"+containerPath, hostPath)
}

// RecreateService recreates the container of a single compose service ("docker compose up -d
// --no-deps --force-recreate") with composeEnv ("NAME=value") added to the environment compose
// resolves the variables of docker-compose.yml with. It is how a test runs a service with a config
// file rendered outside the repo (see AGGKIT_001_CONFIG / AGGKIT_PROXY_002_CONFIG in the
// anvil-2chains compose file) without touching the tracked one; called with no composeEnv it puts
// the service back on its defaults. Whatever the old container wrote inside itself is lost; bind
// mounts are kept. It does not wait for the service to become ready.
func (e *Env) RecreateService(ctx context.Context, service string, composeEnv ...string) error {
	cmd := newDockerComposeCmd(ctx, e.EnvDir, "up", "-d", "--no-deps", "--force-recreate", service)
	cmd.Env = append(cmd.Env, composeEnv...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose up --force-recreate %s: %w\nOutput:\n%s", service, err, string(output))
	}
	return nil
}

// WaitForBridgeServiceOfAggkit waits until the bridge service of aggkit-001 answers, e.g. after
// RecreateService.
func (e *Env) WaitForBridgeServiceOfAggkit(ctx context.Context) error {
	return waitForBridgeService(ctx, e.bridgeServiceURL)
}

// composeServiceCmd runs "docker compose <args>" for this environment and returns its output in the
// error when it fails.
func (e *Env) composeServiceCmd(ctx context.Context, args ...string) error {
	cmd := newDockerComposeCmd(ctx, e.EnvDir, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose %s: %w\nOutput:\n%s", strings.Join(args, " "), err, string(output))
	}
	if len(output) > 0 {
		log.Debugf("docker compose %s output:\n%s\n", strings.Join(args, " "), string(output))
	}
	return nil
}

// RestartAggkitProxyWithConfig rewrites the aggkit-proxy config with editFn and restarts the
// aggkit-proxy service so it picks the change up. It does not wait for readiness: callers poll the
// tracker health endpoint (see waitForTrackerReady in the e2e test package).
func (e *Env) RestartAggkitProxyWithConfig(ctx context.Context, editFn func(configPath string) error) error {
	configPath := e.GetAggkitProxyConfigPath()
	if err := editFn(configPath); err != nil {
		return fmt.Errorf("edit aggkit-proxy config %s: %w", configPath, err)
	}
	return e.RestartService(ctx, aggkitProxyServiceName)
}

// ensureDockerComposeRunning brings down any running containers, cleans the aggkit data
// directory, then starts docker compose fresh. This guarantees a predictable initial state
// on every test run.
func ensureDockerComposeRunning(ctx context.Context, envDir string) error {
	projectName := filepath.Base(envDir)
	networkName := projectName + "_default"

	// Step 1: Bring down any running containers from this project (idempotent)
	cleanupCmd := newDockerComposeCmd(ctx, envDir, "down", "-v", "--remove-orphans")
	if cleanupOutput, err := cleanupCmd.CombinedOutput(); err != nil {
		log.Debugf("docker compose down (ignored): %v\nOutput:\n%s\n", err, string(cleanupOutput))
	} else if len(cleanupOutput) > 0 {
		log.Debugf("docker compose down output:\n%s\n", string(cleanupOutput))
	}

	// Step 2: Find and remove all networks with the project name (by ID to handle duplicates)
	listNetworksCmd := exec.CommandContext(ctx, "docker", "network", "ls", "--filter", "name="+networkName, "--format", "{{.ID}}")
	networkIDs, err := listNetworksCmd.Output()
	if err == nil && len(networkIDs) > 0 {
		for _, networkID := range strings.Split(strings.TrimSpace(string(networkIDs)), "\n") {
			if networkID != "" {
				removeNetworkCmd := exec.CommandContext(ctx, "docker", "network", "rm", networkID)
				if networkOutput, err := removeNetworkCmd.CombinedOutput(); err != nil {
					log.Debugf("docker network cleanup for %s (ignored): %v\nOutput:\n%s\n", networkID, err, string(networkOutput))
				} else {
					log.Debugf("removed network %s\n", networkID)
				}
			}
		}
	}

	// Step 3: Remove any leftover containers with the same names (force remove)
	listContainersCmd := exec.CommandContext(ctx, "docker", "ps", "-a", "--filter", "name="+projectName, "--format", "{{.ID}}")
	containerIDs, err := listContainersCmd.Output()
	if err == nil && len(containerIDs) > 0 {
		for _, containerID := range strings.Split(strings.TrimSpace(string(containerIDs)), "\n") {
			if containerID != "" {
				removeContainerCmd := exec.CommandContext(ctx, "docker", "rm", "-f", containerID)
				if containerOutput, err := removeContainerCmd.CombinedOutput(); err != nil {
					log.Debugf("docker container cleanup for %s (ignored): %v\nOutput:\n%s\n", containerID, err, string(containerOutput))
				} else {
					log.Debugf("removed container %s\n", containerID)
				}
			}
		}
	}

	// Step 4: Clean the aggkit data directory for a fresh state
	dataDir := aggkit001DataDir(envDir)
	if err := cleanAggkitDataDir(ctx, dataDir); err != nil {
		return fmt.Errorf("clean aggkit data dir %s: %w", dataDir, err)
	}
	log.Debugf("prepared aggkit data dir: %s\n", dataDir)

	// Step 5: Start fresh
	log.Debugf("running docker compose up -d for %s\n", projectName)
	cmd := newDockerComposeCmd(ctx, envDir, "up", "-d")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose up: %w\nOutput:\n%s", err, string(output))
	}
	if len(output) > 0 {
		log.Debugf("docker compose up output:\n%s\n", string(output))
	}
	return nil
}

// stopDockerCompose stops the docker compose environment
func stopDockerCompose(ctx context.Context, envDir string) error {
	cmd := newDockerComposeCmd(ctx, envDir, "down", "-v", "--remove-orphans")

	// Capture output to include in error messages if the command fails
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose down: %w\nOutput:\n%s", err, string(output))
	}

	// Log the output on success for debugging
	if len(output) > 0 {
		log.Debugf("docker compose down output:\n%s\n", string(output))
	}

	return nil
}

// waitForServices waits for all services to be ready
func waitForServices(ctx context.Context, summary *summaryJSON) error {
	// Wait for L1 geth to be ready
	if err := waitForEthereumService(ctx, summary.Networks.L1.Services.Geth.HTTPRpc.External); err != nil {
		return fmt.Errorf("wait for L1 geth: %w", err)
	}

	// Wait for every L2 network's op-geth and bridge service to be ready. For single-chain
	// envs (op-pp) this is just network "001"; for multi-chain envs (op-pp-2chains) it
	// covers both "001" and "002".
	for key, l2Network := range summary.Networks.L2Networks {
		if err := waitForEthereumService(ctx, l2Network.l2RPCExternal()); err != nil {
			return fmt.Errorf("wait for L2 execution client (network %s): %w", key, err)
		}

		// Wait for bridge service to be ready
		if err := waitForBridgeService(ctx, l2Network.Services.Aggkit.RESTAPI.External); err != nil {
			return fmt.Errorf("wait for bridge service (network %s): %w", key, err)
		}
	}

	return nil
}

// waitForEthereumService waits for an Ethereum RPC service to be ready
func waitForEthereumService(ctx context.Context, url string) error {
	timeout := serviceReadyTimeout
	deadline := time.Now().Add(timeout)

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		client, err := ethclient.DialContext(ctx, url)
		if err == nil {
			// Try to get chain ID to verify service is responsive
			checkCtx, cancel := context.WithTimeout(ctx, serviceCheckTimeout)
			_, err := client.ChainID(checkCtx)
			cancel()
			client.Close()

			if err == nil {
				return nil
			}
		}

		time.Sleep(serviceCheckInterval)
	}

	return fmt.Errorf("ethereum service at %s did not become ready within %v", url, timeout)
}

// waitForBridgeService waits for the bridge service to be ready
func waitForBridgeService(ctx context.Context, url string) error {
	timeout := serviceReadyTimeout
	deadline := time.Now().Add(timeout)

	bridgeClient := client.New(client.Config{
		BaseURL: url,
		Timeout: serviceCheckTimeout,
	})

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// Try to call HealthCheck to verify service is responsive
		checkCtx, cancel := context.WithTimeout(ctx, serviceCheckTimeout)
		_, err := bridgeClient.HealthCheck(checkCtx)
		cancel()

		if err == nil {
			return nil
		}

		time.Sleep(serviceCheckInterval)
	}

	return fmt.Errorf("bridge service at %s did not become ready within %v", url, timeout)
}
