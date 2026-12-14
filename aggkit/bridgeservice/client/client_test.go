package client

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgeservice/feeestimate"
	"github.com/agglayer/aggkit/aggkit/bridgeservice/types"
	"github.com/agglayer/aggkit/aggkit/bridgesync"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

func TestNew(t *testing.T) {
	t.Run("creates client with default timeout", func(t *testing.T) {
		client := New(Config{
			BaseURL: "http://localhost:8080",
		})

		require.NotNil(t, client)
		require.Equal(t, "http://localhost:8080", client.baseURL)
		require.Equal(t, 30*time.Second, client.httpClient.Timeout)
	})

	t.Run("creates client with custom timeout", func(t *testing.T) {
		client := New(Config{
			BaseURL: "http://localhost:8080",
			Timeout: 10 * time.Second,
		})

		require.NotNil(t, client)
		require.Equal(t, 10*time.Second, client.httpClient.Timeout)
	})

	t.Run("trims trailing slash from base URL", func(t *testing.T) {
		client := New(Config{
			BaseURL: "http://localhost:8080/",
		})

		require.Equal(t, "http://localhost:8080", client.baseURL)
	})
}

func TestHealthCheck(t *testing.T) {
	t.Run("successful health check", func(t *testing.T) {
		expectedResp := &types.HealthCheckResponse{
			Status:      "OK",
			Time:        time.Now(),
			Version:     "1.0.0",
			APIRevision: 3,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/", r.URL.Path)

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.HealthCheck(context.Background())

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, expectedResp.Status, resp.Status)
		require.Equal(t, expectedResp.Version, resp.Version)
		require.Equal(t, expectedResp.APIRevision, resp.APIRevision)
	})

	t.Run("handles server error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal error"))
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.HealthCheck(context.Background())

		require.Error(t, err)
		require.Nil(t, resp)
		require.Contains(t, err.Error(), "500")
	})

	t.Run("handles context cancellation", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(100 * time.Millisecond)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		resp, err := client.HealthCheck(ctx)

		require.Error(t, err)
		require.Nil(t, resp)
	})
}

func TestGetBridges(t *testing.T) {
	t.Run("successful request with minimal params", func(t *testing.T) {
		expectedResp := &types.BridgesResult{
			Bridges: []*types.BridgeResponse{
				{
					BlockNum:     100,
					DepositCount: 1,
				},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/bridges", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("network_id"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetBridges(context.Background(), GetBridgesParams{
			NetworkID: 1,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
		require.Len(t, resp.Bridges, 1)
	})

	t.Run("successful request with all params", func(t *testing.T) {
		pageNum := uint32(2)
		pageSize := uint32(50)
		depositCount := uint64(10)
		fromAddr := "0x1234567890123456789012345678901234567890"
		txnSender := "0xabcdefabcdefabcdefabcdefabcdefabcdefabcd"

		expectedResp := &types.BridgesResult{
			Bridges: []*types.BridgeResponse{},
			Count:   0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "1", r.URL.Query().Get("network_id"))
			require.Equal(t, "2", r.URL.Query().Get("page_number"))
			require.Equal(t, "50", r.URL.Query().Get("page_size"))
			require.Equal(t, "10", r.URL.Query().Get("deposit_count"))
			require.Equal(t, fromAddr, r.URL.Query().Get("from_address"))
			require.Equal(t, txnSender, r.URL.Query().Get("txn_sender"))
			require.Equal(t, "2,3", r.URL.Query().Get("network_ids"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetBridges(context.Background(), GetBridgesParams{
			NetworkID:    1,
			PageNumber:   &pageNum,
			PageSize:     &pageSize,
			DepositCount: &depositCount,
			FromAddress:  &fromAddr,
			TxnSender:    &txnSender,
			NetworkIDs:   []uint32{2, 3},
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})

	t.Run("handles bad request", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("invalid network_id"))
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetBridges(context.Background(), GetBridgesParams{
			NetworkID: 0,
		})

		require.Error(t, err)
		require.Nil(t, resp)
		require.Contains(t, err.Error(), "400")
	})
}

func TestGetClaims(t *testing.T) {
	//nolint:dupl
	t.Run("successful request with minimal params", func(t *testing.T) {
		expectedResp := &types.ClaimsResult{
			Claims: []*types.ClaimResponse{
				{
					BlockNum: 100,
				},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/claims", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("network_id"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetClaims(context.Background(), GetClaimsParams{
			NetworkID: 1,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("successful request with all params", func(t *testing.T) {
		pageNum := uint32(1)
		pageSize := uint32(20)
		includeAll := true
		globalIndex := big.NewInt(123)

		expectedResp := &types.ClaimsResult{
			Claims: []*types.ClaimResponse{},
			Count:  0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "1", r.URL.Query().Get("network_id"))
			require.Equal(t, "1", r.URL.Query().Get("page_number"))
			require.Equal(t, "20", r.URL.Query().Get("page_size"))
			require.Equal(t, "2,3", r.URL.Query().Get("network_ids"))
			require.Equal(t, "true", r.URL.Query().Get("include_all_fields"))
			require.Equal(t, "123", r.URL.Query().Get("global_index"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetClaims(context.Background(), GetClaimsParams{
			NetworkID:        1,
			PageNumber:       &pageNum,
			PageSize:         &pageSize,
			NetworkIDs:       []uint32{2, 3},
			IncludeAllFields: &includeAll,
			GlobalIndex:      globalIndex,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}

//nolint:dupl
func TestGetUnsetClaims(t *testing.T) {
	t.Run("successful request with no params", func(t *testing.T) {
		expectedResp := &types.UnsetClaimsResult{
			UnsetClaims: []*types.UnsetClaimResponse{
				{
					GlobalIndex: "123",
				},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/unset-claims", r.URL.Path)

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetUnsetClaims(context.Background(), GetUnsetClaimsParams{})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("successful request with all params", func(t *testing.T) {
		pageNum := 1
		pageSize := 10
		globalIndex := big.NewInt(456)

		expectedResp := &types.UnsetClaimsResult{
			UnsetClaims: []*types.UnsetClaimResponse{},
			Count:       0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "1", r.URL.Query().Get("page_number"))
			require.Equal(t, "10", r.URL.Query().Get("page_size"))
			require.Equal(t, "456", r.URL.Query().Get("global_index"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetUnsetClaims(context.Background(), GetUnsetClaimsParams{
			PageNumber:  &pageNum,
			PageSize:    &pageSize,
			GlobalIndex: globalIndex,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}

//nolint:dupl
func TestGetSetClaims(t *testing.T) {
	t.Run("successful request with no params", func(t *testing.T) {
		expectedResp := &types.SetClaimsResult{
			SetClaims: []*types.SetClaimResponse{
				{
					GlobalIndex: "789",
				},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/set-claims", r.URL.Path)

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetSetClaims(context.Background(), GetSetClaimsParams{})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("successful request with all params", func(t *testing.T) {
		pageNum := 2
		pageSize := 15
		globalIndex := big.NewInt(999)

		expectedResp := &types.SetClaimsResult{
			SetClaims: []*types.SetClaimResponse{},
			Count:     0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "2", r.URL.Query().Get("page_number"))
			require.Equal(t, "15", r.URL.Query().Get("page_size"))
			require.Equal(t, "999", r.URL.Query().Get("global_index"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetSetClaims(context.Background(), GetSetClaimsParams{
			PageNumber:  &pageNum,
			PageSize:    &pageSize,
			GlobalIndex: globalIndex,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}

func TestGetTokenMappings(t *testing.T) {
	//nolint:dupl
	t.Run("successful request with minimal params", func(t *testing.T) {
		expectedResp := &types.TokenMappingsResult{
			TokenMappings: []*types.TokenMappingResponse{
				{
					OriginNetwork: 1,
				},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/token-mappings", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("network_id"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetTokenMappings(context.Background(), GetTokenMappingsParams{
			NetworkID: 1,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("successful request with all params", func(t *testing.T) {
		pageNum := 1
		pageSize := 25
		tokenAddr := "0xabcdef0123456789abcdef0123456789abcdef01"

		expectedResp := &types.TokenMappingsResult{
			TokenMappings: []*types.TokenMappingResponse{},
			Count:         0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "1", r.URL.Query().Get("network_id"))
			require.Equal(t, "1", r.URL.Query().Get("page_number"))
			require.Equal(t, "25", r.URL.Query().Get("page_size"))
			require.Equal(t, tokenAddr, r.URL.Query().Get("origin_token_address"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetTokenMappings(context.Background(), GetTokenMappingsParams{
			NetworkID:          1,
			PageNumber:         &pageNum,
			PageSize:           &pageSize,
			OriginTokenAddress: &tokenAddr,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}

func TestGetLegacyTokenMigrations(t *testing.T) {
	//nolint:dupl
	t.Run("successful request with minimal params", func(t *testing.T) {
		expectedResp := &types.LegacyTokenMigrationsResult{
			TokenMigrations: []*types.LegacyTokenMigrationResponse{
				{
					BlockNum: 2,
				},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/legacy-token-migrations", r.URL.Path)
			require.Equal(t, "2", r.URL.Query().Get("network_id"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetLegacyTokenMigrations(context.Background(), GetLegacyTokenMigrationsParams{
			NetworkID: 2,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("successful request with all params", func(t *testing.T) {
		pageNum := 3
		pageSize := 30

		expectedResp := &types.LegacyTokenMigrationsResult{
			TokenMigrations: []*types.LegacyTokenMigrationResponse{},
			Count:           0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "2", r.URL.Query().Get("network_id"))
			require.Equal(t, "3", r.URL.Query().Get("page_number"))
			require.Equal(t, "30", r.URL.Query().Get("page_size"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetLegacyTokenMigrations(context.Background(), GetLegacyTokenMigrationsParams{
			NetworkID:  2,
			PageNumber: &pageNum,
			PageSize:   &pageSize,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}

func TestGetL1InfoTreeIndex(t *testing.T) {
	t.Run("successful request", func(t *testing.T) {
		expectedIndex := uint32(42)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/l1-info-tree-index", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("network_id"))
			require.Equal(t, "10", r.URL.Query().Get("deposit_count"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedIndex)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		index, err := client.GetL1InfoTreeIndex(context.Background(), 1, 10)

		require.NoError(t, err)
		require.Equal(t, expectedIndex, index)
	})

	t.Run("returns ErrNotFound on 404", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		index, err := client.GetL1InfoTreeIndex(context.Background(), 1, 999)

		require.Error(t, err)
		require.ErrorIs(t, err, ErrNotFound)
		require.Equal(t, uint32(0), index)
	})

	t.Run("handles server error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("error"))
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		index, err := client.GetL1InfoTreeIndex(context.Background(), 1, 10)

		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNotFound)
		require.Equal(t, uint32(0), index)
	})

	t.Run("surfaces a halted syncer 503 as a plain error, not ErrNotFound", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"a syncer is temporarily inconsistent (reorg being resolved), retry later"}`))
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		index, err := client.GetL1InfoTreeIndex(context.Background(), 1, 10)

		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNotFound)
		require.Contains(t, err.Error(), "503")
		require.Equal(t, uint32(0), index)
	})
}

func TestGetInjectedL1InfoLeaf(t *testing.T) {
	t.Run("successful request", func(t *testing.T) {
		expectedResp := &types.L1InfoTreeLeafResponse{
			L1InfoTreeIndex: 5,
			BlockNumber:     100,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/injected-l1-info-leaf", r.URL.Path)
			require.Equal(t, "2", r.URL.Query().Get("network_id"))
			require.Equal(t, "5", r.URL.Query().Get("leaf_index"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetInjectedL1InfoLeaf(context.Background(), 2, 5)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, uint32(5), resp.L1InfoTreeIndex)
		require.Equal(t, uint64(100), resp.BlockNumber)
	})

	t.Run("returns ErrNotFound when GER not injected yet (404)", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not injected yet"})
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetInjectedL1InfoLeaf(context.Background(), 2, 5)

		require.ErrorIs(t, err, ErrNotFound)
		require.Nil(t, resp)
	})
}

func TestGetL1InfoTreeLeafByGER(t *testing.T) {
	ger := "0xc3a24b0501bd2c13a7e57f2db4369ec4c223447539fc0724a9d55ac4a06ebd4d"

	t.Run("successful request", func(t *testing.T) {
		expectedResp := &types.L1InfoTreeLeafResponse{
			L1InfoTreeIndex: 5,
			BlockNumber:     100,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/l1-info-tree-leaf-by-ger", r.URL.Path)
			require.Equal(t, "0", r.URL.Query().Get("network_id"))
			require.Equal(t, ger, r.URL.Query().Get("global_exit_root"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetL1InfoTreeLeafByGER(context.Background(), ger)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, uint32(5), resp.L1InfoTreeIndex)
		require.Equal(t, uint64(100), resp.BlockNumber)
	})

	t.Run("returns ErrNotFound when GER is not part of the L1 info tree yet (404)", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetL1InfoTreeLeafByGER(context.Background(), ger)

		require.ErrorIs(t, err, ErrNotFound)
		require.Nil(t, resp)
	})
}

func TestGetClaimProof(t *testing.T) {
	t.Run("successful request", func(t *testing.T) {
		var localProof types.Proof
		localProof[0] = "0x1234567890123456789012345678901234567890123456789012345678901234"

		var rollupProof types.Proof
		rollupProof[0] = "0xabcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

		expectedResp := &types.ClaimProof{
			ProofLocalExitRoot:  localProof,
			ProofRollupExitRoot: rollupProof,
			L1InfoTreeLeaf: types.L1InfoTreeLeafResponse{
				L1InfoTreeIndex: 10,
			},
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/claim-proof", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("network_id"))
			require.Equal(t, "10", r.URL.Query().Get("leaf_index"))
			require.Equal(t, "5", r.URL.Query().Get("deposit_count"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetClaimProof(context.Background(), 1, 10, 5)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t,
			types.Hash("0x1234567890123456789012345678901234567890123456789012345678901234"),
			resp.ProofLocalExitRoot[0])
		require.Equal(t, uint32(10), resp.L1InfoTreeLeaf.L1InfoTreeIndex)
	})

	t.Run("returns ErrNotFound on 404", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(
				`{"error":"l1infotreesync has not indexed l1 info tree leaf index 10 yet, retry later"}`))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimProof(context.Background(), 1, 10, 5)

		require.ErrorIs(t, err, ErrNotFound)
		require.Nil(t, resp)
	})

	t.Run("handles server error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("error"))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimProof(context.Background(), 1, 10, 5)

		require.Error(t, err)
		require.Nil(t, resp)
		require.NotErrorIs(t, err, ErrNotFound)
	})

	// a halted syncer (503) must not be mistaken for "not indexed yet" (404)
	t.Run("surfaces a halted syncer 503 as a plain error, not ErrNotFound", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"a syncer is temporarily inconsistent (reorg being resolved), retry later"}`))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimProof(context.Background(), 1, 10, 5)

		require.Error(t, err)
		require.Nil(t, resp)
		require.NotErrorIs(t, err, ErrNotFound)
		require.Contains(t, err.Error(), "503")
	})
}

func TestGetLastReorgEvent(t *testing.T) {
	t.Run("successful request", func(t *testing.T) {
		expectedResp := &bridgesync.LastReorg{
			DetectedAt: 1234567890,
			FromBlock:  500,
			ToBlock:    600,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/last-reorg-event", r.URL.Path)
			require.Equal(t, "0", r.URL.Query().Get("network_id"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetLastReorgEvent(context.Background(), 0)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, uint64(500), resp.FromBlock)
		require.Equal(t, uint64(600), resp.ToBlock)
	})
}

func TestGetSyncStatus(t *testing.T) {
	t.Run("successful request", func(t *testing.T) {
		expectedResp := &types.SyncStatus{
			L1Info: &types.NetworkSyncInfo{
				ContractDepositCount:     100,
				SynchronizedDepositCount: 95,
				IsSynced:                 false,
				IsActive:                 true,
			},
			L2Info: &types.NetworkSyncInfo{
				ContractDepositCount:     50,
				SynchronizedDepositCount: 50,
				IsSynced:                 true,
				IsActive:                 true,
			},
			L2GERInfo: &types.L2GERSyncInfo{
				IsActive:           true,
				LastProcessedBlock: 12345678,
			},
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/sync-status", r.URL.Path)

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetSyncStatus(context.Background())

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.NotNil(t, resp.L1Info)
		require.NotNil(t, resp.L2Info)
		require.Equal(t, uint32(100), resp.L1Info.ContractDepositCount)
		require.Equal(t, uint32(50), resp.L2Info.ContractDepositCount)
		require.False(t, resp.L1Info.IsSynced)
		require.True(t, resp.L2Info.IsSynced)

		// The new l2gersync section must decode correctly via the existing
		// Client.GetSyncStatus - no new client method is introduced for it.
		require.NotNil(t, resp.L2GERInfo)
		require.True(t, resp.L2GERInfo.IsActive)
		require.Equal(t, uint64(12345678), resp.L2GERInfo.LastProcessedBlock)
	})

	t.Run("l2gersync inactive - nil syncer on the server side", func(t *testing.T) {
		expectedResp := &types.SyncStatus{
			L1Info: &types.NetworkSyncInfo{IsActive: true},
			L2Info: &types.NetworkSyncInfo{IsActive: true},
			L2GERInfo: &types.L2GERSyncInfo{
				IsActive: false,
			},
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/sync-status", r.URL.Path)

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetSyncStatus(context.Background())

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.NotNil(t, resp.L2GERInfo)
		require.False(t, resp.L2GERInfo.IsActive)
		require.Equal(t, uint64(0), resp.L2GERInfo.LastProcessedBlock)
	})
}

func TestGetRemoveGEREvents(t *testing.T) {
	t.Run("successful request with no params", func(t *testing.T) {
		expectedResp := &types.RemoveGEREventsResult{
			RemoveGEREvents: []*types.RemoveGEREventResponse{
				{
					GlobalExitRoot: "0xabcd",
					BlockNum:       200,
				},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/removed-gers", r.URL.Path)

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetRemoveGEREvents(context.Background(), GetRemoveGEREventsParams{})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("successful request with all params", func(t *testing.T) {
		ger := "0x1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
		limit := 25

		expectedResp := &types.RemoveGEREventsResult{
			RemoveGEREvents: []*types.RemoveGEREventResponse{},
			Count:           0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, ger, r.URL.Query().Get("global_exit_root"))
			require.Equal(t, "25", r.URL.Query().Get("limit"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetRemoveGEREvents(context.Background(), GetRemoveGEREventsParams{
			GlobalExitRoot: &ger,
			Limit:          &limit,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})
}

func TestDoRequest_Errors(t *testing.T) {
	t.Run("handles malformed JSON response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{invalid json"))
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.HealthCheck(context.Background())

		require.Error(t, err)
		require.Nil(t, resp)
		require.Contains(t, err.Error(), "decode response")
	})

	t.Run("handles network error", func(t *testing.T) {
		client := New(Config{
			BaseURL: "http://invalid-host-that-does-not-exist:9999",
			Timeout: 100 * time.Millisecond,
		})

		resp, err := client.HealthCheck(context.Background())

		require.Error(t, err)
		require.Nil(t, resp)
	})

	t.Run("handles service unavailable", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("service unavailable"))
		}))
		defer server.Close()

		client := New(Config{BaseURL: server.URL})
		resp, err := client.GetBridges(context.Background(), GetBridgesParams{NetworkID: 1})

		require.Error(t, err)
		require.Nil(t, resp)
		require.Contains(t, err.Error(), "503")
	})
}

func TestGetClaimsByGER(t *testing.T) {
	validGER := "0xaabbccdd11223344aabbccdd11223344aabbccdd11223344aabbccdd11223344"

	t.Run("successful request returns claims", func(t *testing.T) {
		expectedResp := &types.ClaimsByGERResult{
			Claims: []*types.ClaimResponse{
				{GlobalIndex: "1"},
			},
			Count: 1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/claims-by-ger", r.URL.Path)
			require.Equal(t, validGER, r.URL.Query().Get("global_exit_root"))
			require.Equal(t, "1", r.URL.Query().Get("network_id"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimsByGER(context.Background(), 1, validGER)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("handles server error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal error"))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimsByGER(context.Background(), 1, validGER)

		require.Error(t, err)
		require.Nil(t, resp)
	})
}

func TestGetBridgeByDepositCount(t *testing.T) {
	t.Run("successful request returns bridge", func(t *testing.T) {
		expectedResp := &types.BridgeResponse{
			DepositCount:  5,
			OriginNetwork: 0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/bridge-by-deposit-count", r.URL.Path)
			require.Equal(t, "5", r.URL.Query().Get("deposit_count"))
			require.Equal(t, "1", r.URL.Query().Get("network_id"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeByDepositCount(context.Background(), 1, 5)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, uint32(5), resp.DepositCount)
	})

	t.Run("returns ErrNotFound on 404", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeByDepositCount(context.Background(), 1, 999)

		require.ErrorIs(t, err, ErrNotFound)
		require.Nil(t, resp)
	})

	t.Run("handles server error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("error"))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeByDepositCount(context.Background(), 1, 5)

		require.Error(t, err)
		require.Nil(t, resp)
		require.NotErrorIs(t, err, ErrNotFound)
	})
}

func TestGetBridgesByContent(t *testing.T) {
	originAddr := "0x1111111111111111111111111111111111111111"
	destAddr := "0x2222222222222222222222222222222222222222"
	amount := big.NewInt(1000)

	t.Run("successful request without metadata", func(t *testing.T) {
		expectedResp := &types.BridgesByContentResult{
			Bridges: []*types.BridgeResponse{{DepositCount: 10}},
			Count:   1,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/bridges-by-content", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("network_id"))
			require.Equal(t, "0", r.URL.Query().Get("leaf_type"))
			require.Equal(t, originAddr, r.URL.Query().Get("origin_address"))
			require.Equal(t, "1000", r.URL.Query().Get("amount"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgesByContent(context.Background(), GetBridgesByContentParams{
			NetworkID:          1,
			LeafType:           0,
			OriginAddress:      originAddr,
			DestinationNetwork: 2,
			DestinationAddress: destAddr,
			Amount:             amount,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, 1, resp.Count)
	})

	t.Run("successful request with metadata", func(t *testing.T) {
		metadata := []byte("testdata")
		expectedResp := &types.BridgesByContentResult{
			Bridges: []*types.BridgeResponse{},
			Count:   0,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Contains(t, r.URL.Query().Get("metadata"), "0x")

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgesByContent(context.Background(), GetBridgesByContentParams{
			NetworkID:          1,
			LeafType:           0,
			OriginAddress:      originAddr,
			DestinationNetwork: 2,
			DestinationAddress: destAddr,
			Amount:             amount,
			Metadata:           metadata,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})

	t.Run("handles nil amount as zero", func(t *testing.T) {
		expectedResp := &types.BridgesByContentResult{Count: 0}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "0", r.URL.Query().Get("amount"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgesByContent(context.Background(), GetBridgesByContentParams{
			NetworkID:          1,
			OriginAddress:      originAddr,
			DestinationAddress: destAddr,
			Amount:             nil,
		})

		require.NoError(t, err)
		require.NotNil(t, resp)
	})

	t.Run("handles server error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("bad request"))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgesByContent(context.Background(), GetBridgesByContentParams{
			NetworkID:          1,
			OriginAddress:      originAddr,
			DestinationAddress: destAddr,
			Amount:             amount,
		})

		require.Error(t, err)
		require.Nil(t, resp)
	})
}

func TestDoRequestAllowNotFound(t *testing.T) {
	t.Run("returns ErrNotFound for 404 status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		// Use GetBridgeByDepositCount which calls doRequestAllowNotFound
		resp, err := c.GetBridgeByDepositCount(context.Background(), 1, 0)

		require.ErrorIs(t, err, ErrNotFound)
		require.Nil(t, resp)
	})

	t.Run("returns error for other non-200 status", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("server error"))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeByDepositCount(context.Background(), 1, 0)

		require.Error(t, err)
		require.Nil(t, resp)
		require.NotErrorIs(t, err, ErrNotFound)
		require.Contains(t, err.Error(), "500")
	})

	t.Run("decodes JSON response on success", func(t *testing.T) {
		expectedResp := &types.BridgeResponse{DepositCount: 42}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeByDepositCount(context.Background(), 1, 42)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, uint32(42), resp.DepositCount)
	})
}

//nolint:dupl
func TestGetClaimFeeEstimate(t *testing.T) {
	wrapperExists := true
	token := common.HexToAddress("0x1234567890abcdef1234567890abcdef12345678")

	t.Run("successful request", func(t *testing.T) {
		baseFee := types.BigIntString("15000000000")
		priorityFee := types.BigIntString("2000000000")
		expectedResp := &feeestimate.ClaimFeeEstimateResponse{
			NetworkID:          1,
			OriginNetwork:      0,
			OriginTokenAddress: types.Address(token.Hex()),
			TokenClass:         feeestimate.WrappedERC20,
			WrapperExists:      &wrapperExists,
			Applicable:         feeestimate.RepeatClaim,
			GasPrice: feeestimate.GasPriceInfo{
				BaseFee:     &baseFee,
				PriorityFee: &priorityFee,
				GasPrice:    types.BigIntString("17000000000"),
				BlockNumber: 123,
			},
			FirstClaim: nil,
			RepeatClaim: &feeestimate.FeeEstimate{
				GasUnits:    110000,
				Cost:        types.BigIntString("1870000000000000"),
				SampleCount: 37,
				Source:      "class",
			},
			Unavailable: map[feeestimate.Applicable]string{
				feeestimate.FirstClaim: "wrapper already deployed; the first-claim estimate does not apply",
			},
			ComputedAt: 1760000000,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/claim-fee-estimate", r.URL.Path)
			require.Equal(t, "1", r.URL.Query().Get("network_id"))
			require.Equal(t, "0", r.URL.Query().Get("origin_network"))
			require.Equal(t, token.Hex(), r.URL.Query().Get("origin_token_address"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimFeeEstimate(context.Background(), 1, 0, token)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, expectedResp, resp)
	})

	t.Run("answers 400 with the service error body for a bad parameter", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid origin_network: not a valid uint32"}`))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimFeeEstimate(context.Background(), 1, 0, token)

		require.Error(t, err)
		require.Nil(t, resp)

		var statusErr *HTTPStatusError
		require.ErrorAs(t, err, &statusErr)
		require.Equal(t, http.StatusBadRequest, statusErr.StatusCode)
		require.Contains(t, statusErr.Error(), "400")
		require.Contains(t, statusErr.Error(), "invalid origin_network")
	})

	t.Run("answers 503 when the estimate is unavailable (fail closed)", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(
				`{"error":"fee estimate unavailable: no samples for token class wrapped_erc20"}`))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetClaimFeeEstimate(context.Background(), 1, 0, token)

		require.Error(t, err)
		require.Nil(t, resp)

		var statusErr *HTTPStatusError
		require.ErrorAs(t, err, &statusErr)
		require.Equal(t, http.StatusServiceUnavailable, statusErr.StatusCode)
		require.Contains(t, statusErr.Error(), "503")
		require.Contains(t, statusErr.Error(), "fee estimate unavailable")
	})
}

//nolint:dupl
func TestGetBridgeFeeEstimate(t *testing.T) {
	t.Run("successful request for the native gas token", func(t *testing.T) {
		// 0x0 is the native gas token; the client must send it as the canonical zero address
		token := common.Address{}
		baseFee := types.BigIntString("15000000000")
		priorityFee := types.BigIntString("2000000000")

		expectedResp := &feeestimate.BridgeFeeEstimateResponse{
			NetworkID:    0,
			TokenAddress: types.Address(token.Hex()),
			Mechanism:    feeestimate.Native,
			GasPrice: feeestimate.GasPriceInfo{
				BaseFee:     &baseFee,
				PriorityFee: &priorityFee,
				GasPrice:    types.BigIntString("17000000000"),
				BlockNumber: 123,
			},
			Estimate: feeestimate.FeeEstimate{
				GasUnits:    65000,
				Cost:        types.BigIntString("1105000000000000"),
				SampleCount: 42,
				Source:      "mechanism",
			},
			ComputedAt: 1760000000,
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/bridge/v1/bridge-fee-estimate", r.URL.Path)
			require.Equal(t, "0", r.URL.Query().Get("network_id"))
			require.Equal(t, "0x0000000000000000000000000000000000000000", r.URL.Query().Get("token_address"))

			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(expectedResp)
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeFeeEstimate(context.Background(), 0, token)

		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Equal(t, expectedResp, resp)
	})

	t.Run("answers 400 with the service error body for a bad parameter", func(t *testing.T) {
		token := common.HexToAddress("0x1234567890abcdef1234567890abcdef12345678")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid token_address: not a valid address"}`))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeFeeEstimate(context.Background(), 1, token)

		require.Error(t, err)
		require.Nil(t, resp)

		var statusErr *HTTPStatusError
		require.ErrorAs(t, err, &statusErr)
		require.Equal(t, http.StatusBadRequest, statusErr.StatusCode)
		require.Contains(t, statusErr.Error(), "400")
		require.Contains(t, statusErr.Error(), "invalid token_address")
	})

	t.Run("answers 503 when the estimate is unavailable (fail closed)", func(t *testing.T) {
		token := common.HexToAddress("0x1234567890abcdef1234567890abcdef12345678")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(
				`{"error":"fee estimate unavailable: no samples for mechanism erc20_lock"}`))
		}))
		defer server.Close()

		c := New(Config{BaseURL: server.URL})
		resp, err := c.GetBridgeFeeEstimate(context.Background(), 1, token)

		require.Error(t, err)
		require.Nil(t, resp)

		var statusErr *HTTPStatusError
		require.ErrorAs(t, err, &statusErr)
		require.Equal(t, http.StatusServiceUnavailable, statusErr.StatusCode)
		require.Contains(t, statusErr.Error(), "503")
		require.Contains(t, statusErr.Error(), "fee estimate unavailable")
	})
}
