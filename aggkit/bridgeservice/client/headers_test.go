package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
	"github.com/stretchr/testify/require"
)

const (
	testAPIKeyHeader = "X-API-Key"
	testAPIKey       = "s3cr3t-value"
)

// requestRecorder is a bridge service stand-in that records the headers of every request and
// answers them all with an empty JSON object
type requestRecorder struct {
	mu       sync.Mutex
	requests []*http.Request
}

func (r *requestRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.requests = append(r.requests, req.Clone(context.Background()))
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{}`))
}

func (r *requestRecorder) recorded() []*http.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*http.Request(nil), r.requests...)
}

// callEveryMethod calls every exported method of c that takes a context first, with zero-value
// arguments (pointers to structs are allocated), and returns how many it called. The results do
// not matter: the point is the request each one sends
func callEveryMethod(t *testing.T, c *Client) int {
	t.Helper()
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	value := reflect.ValueOf(c)
	called := 0
	for i := 0; i < value.NumMethod(); i++ {
		method := value.Method(i)
		methodType := method.Type()
		if methodType.NumIn() == 0 || !methodType.In(0).Implements(ctxType) {
			continue
		}
		args := []reflect.Value{reflect.ValueOf(t.Context())}
		for j := 1; j < methodType.NumIn(); j++ {
			in := methodType.In(j)
			if in.Kind() == reflect.Pointer && in.Elem().Kind() == reflect.Struct {
				args = append(args, reflect.New(in.Elem()))
				continue
			}
			args = append(args, reflect.Zero(in))
		}
		method.Call(args)
		called++
	}
	return called
}

func TestClientSendsConfiguredHeadersOnEveryMethod(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder)
	defer server.Close()

	headers := aggkitcommon.HTTPHeaders{"x-api-key": testAPIKey, "X-Tenant": "tenant-1"}
	c := New(Config{BaseURL: server.URL + "/prefix/", Headers: headers})
	headers["x-api-key"] = "changed-after-new" // the client keeps its own copy

	called := callEveryMethod(t, c)
	require.Greater(t, called, 10, "every client method is expected to be exercised")

	requests := recorder.recorded()
	require.Len(t, requests, called, "every method sends exactly one request")
	for _, req := range requests {
		require.Equal(t, []string{testAPIKey}, req.Header.Values(testAPIKeyHeader), "%s", req.URL.Path)
		require.Equal(t, "tenant-1", req.Header.Get("X-Tenant"), "%s", req.URL.Path)
		require.Equal(t, "application/json", req.Header.Get("Accept"), "%s", req.URL.Path)
		require.Contains(t, req.URL.Path, "/prefix/", "the path prefix of the base URL is kept")
	}
}

func TestClientWithoutHeadersSendsNone(t *testing.T) {
	recorder := &requestRecorder{}
	server := httptest.NewServer(recorder)
	defer server.Close()

	c := New(Config{BaseURL: server.URL})
	require.Nil(t, c.httpClient.CheckRedirect, "no headers: redirects are followed as before")

	called := callEveryMethod(t, c)
	requests := recorder.recorded()
	require.Len(t, requests, called)
	for _, req := range requests {
		require.Empty(t, req.Header.Values(testAPIKeyHeader), "%s", req.URL.Path)
		// exactly the headers the client always sent, plus the ones net/http adds on its own
		for name := range req.Header {
			require.Contains(t, []string{"Accept", "Content-Type", "User-Agent", "Accept-Encoding"}, name)
		}
	}
}

func TestClientWithHeadersRefusesCrossOriginRedirect(t *testing.T) {
	other := &requestRecorder{}
	otherServer := httptest.NewServer(other)
	defer otherServer.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherServer.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	c := New(Config{BaseURL: server.URL, Headers: aggkitcommon.HTTPHeaders{testAPIKeyHeader: testAPIKey}})
	_, err := c.GetSyncStatus(t.Context())
	require.ErrorIs(t, err, aggkitcommon.ErrCrossOriginRedirect)
	require.NotContains(t, err.Error(), testAPIKey)
	require.Empty(t, other.recorded(), "the headers must not follow a redirect to another origin")
}

func TestClientAuthenticatedBridgeService(t *testing.T) {
	// what an authenticating reverse proxy does: 401 on every route without the key
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(testAPIKeyHeader) != testAPIKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	_, err := New(Config{BaseURL: server.URL}).GetSyncStatus(t.Context())
	var statusErr *HTTPStatusError
	require.ErrorAs(t, err, &statusErr)
	require.Equal(t, http.StatusUnauthorized, statusErr.StatusCode)

	wrongKey := New(Config{BaseURL: server.URL, Headers: aggkitcommon.HTTPHeaders{testAPIKeyHeader: "wrong"}})
	_, err = wrongKey.GetSyncStatus(t.Context())
	require.ErrorAs(t, err, &statusErr)
	require.Equal(t, http.StatusUnauthorized, statusErr.StatusCode)

	withKey := New(Config{BaseURL: server.URL, Headers: aggkitcommon.HTTPHeaders{testAPIKeyHeader: testAPIKey}})
	_, err = withKey.GetSyncStatus(t.Context())
	require.NoError(t, err)
}
