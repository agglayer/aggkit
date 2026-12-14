package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/agglayer/aggkit/aggkit/log"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// forgetRecordingRegistry is a fakeSupervisedRegistry that records, safely across goroutines
// (the WebSocket handler runs on the test server's), every id it is asked to Forget
type forgetRecordingRegistry struct {
	fakeSupervisedRegistry
	mu        sync.Mutex
	forgotten []domain.TrackingID
}

func (f *forgetRecordingRegistry) Forget(id domain.TrackingID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgotten = append(f.forgotten, id)
}

func (f *forgetRecordingRegistry) forgottenIDs() []domain.TrackingID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.TrackingID(nil), f.forgotten...)
}

// TestFlushCacheRequested pins the developer-mode gate shared by the three endpoints that accept
// flush_cache: only flush_cache=true in developer mode flushes
func TestFlushCacheRequested(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		query         string
		developerMode bool
		want          bool
	}{
		{query: "?flush_cache=true", developerMode: true, want: true},
		{query: "?flush_cache=true", developerMode: false, want: false},
		{query: "?flush_cache=false", developerMode: true, want: false},
		{query: "", developerMode: true, want: false},
		{query: "", developerMode: false, want: false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
		require.Equal(t, tc.want, flushCacheRequested(c, tc.developerMode),
			"query %q developerMode %v", tc.query, tc.developerMode)
	}
}

// TestGetTxStatusFlushCacheDeveloperMode verifies the tx status endpoint forgets the tracker's
// entry for flush_cache=true only in developer mode, and otherwise serves the request normally
func TestGetTxStatusFlushCacheDeveloperMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, developerMode := range []bool{true, false} {
		registry := &recordingSupervisedRegistry{}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/?flush_cache=true", nil)
		c.Params = gin.Params{
			{Key: networkIDParam, Value: "1"},
			{Key: txHashParam, Value: testGetTxStatusHash},
		}
		cmd := &getTxStatusCommand{supervised: registry, developerMode: developerMode}

		code, _, errData := cmd.Execute(c)
		require.Nil(t, errData)
		require.Equal(t, http.StatusOK, code)
		require.Len(t, registry.awaited, 1, "the request is served either way")
		if developerMode {
			require.Equal(t, registry.awaited, registry.forgotten)
		} else {
			require.Empty(t, registry.forgotten, "flush_cache is ignored outside developer mode")
		}
	}
}

// TestTxStatusWSFlushCacheDeveloperMode verifies the WebSocket endpoint forgets the tracker's
// entry for flush_cache=true only in developer mode
func TestTxStatusWSFlushCacheDeveloperMode(t *testing.T) {
	for _, developerMode := range []bool{true, false} {
		// a Subscribe error makes the handler answer with an "error" message and close right
		// after the flush decision, so the test does not need a live subscription
		registry := &forgetRecordingRegistry{
			fakeSupervisedRegistry: fakeSupervisedRegistry{subscribeErr: errors.New("subscribe failed")},
		}
		handler := newWSHandler(log.NewLoggerNil(), registry, aggkitcommon.CORSConfig{}, developerMode, nil)

		gin.SetMode(gin.TestMode)
		router := gin.New()
		router.GET("/ws/:"+networkIDParam+"/:"+txHashParam, handler.TxStatusWSHandler)
		server := httptest.NewServer(router)

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/1/" + testGetTxStatusHash + "?flush_cache=true"
		conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
		require.NoError(t, err)
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(wsTestReadTimeout)))
		_, _, err = conn.ReadMessage() // the "error" message, sent after the flush decision
		require.NoError(t, err)
		conn.Close()
		server.Close()

		if developerMode {
			require.Len(t, registry.forgottenIDs(), 1)
		} else {
			require.Empty(t, registry.forgottenIDs(), "flush_cache is ignored outside developer mode")
		}
	}
}

// TestActivityFlushCacheDeveloperMode verifies the activity endpoint flushes the address's cached
// activity for flush_cache=true only in developer mode, and otherwise serves the request normally
func TestActivityFlushCacheDeveloperMode(t *testing.T) {
	for _, developerMode := range []bool{true, false} {
		registry := newETagTestRegistry(etagTestRevision)
		cmd := &activityCommand{kind: domain.ActivityLookupFrom, registry: registry, developerMode: developerMode}

		code, _, errCode, _ := executeActivity(cmd, "flush_cache=true")
		require.Zero(t, errCode)
		require.Equal(t, http.StatusOK, code, "the request is served either way")
		if developerMode {
			require.Contains(t, registry.calls, "FlushActivity")
			require.Equal(t, domain.FromOwner(testActivityFromAddress), registry.lastFlushOwner)
		} else {
			require.NotContains(t, registry.calls, "FlushActivity", "flush_cache is ignored outside developer mode")
		}
	}
}
