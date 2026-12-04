package common

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

const testHeaderSecret = "s3cr3t-value"

func TestHTTPHeadersValidate(t *testing.T) {
	testCases := []struct {
		name    string
		headers HTTPHeaders
		wantErr string
	}{
		{name: "nil", headers: nil},
		{name: "empty", headers: HTTPHeaders{}},
		{name: "valid", headers: HTTPHeaders{"X-API-Key": testHeaderSecret, "authorization": "Bearer " + testHeaderSecret}},
		{name: "empty name", headers: HTTPHeaders{"": testHeaderSecret}, wantErr: "invalid HTTP header name"},
		{name: "name with space", headers: HTTPHeaders{"X API Key": testHeaderSecret}, wantErr: "invalid HTTP header name"},
		{name: "name with colon", headers: HTTPHeaders{"X-API-Key:": testHeaderSecret}, wantErr: "invalid HTTP header name"},
		{name: "empty value", headers: HTTPHeaders{"X-API-Key": ""}, wantErr: "empty value"},
		{name: "trailing newline", headers: HTTPHeaders{"X-API-Key": testHeaderSecret + "\n"}, wantErr: "invalid value"},
		{name: "header injection", headers: HTTPHeaders{"X-API-Key": testHeaderSecret + "\r\nX-Other: 1"}, wantErr: "invalid value"},
		{name: "surrounding space", headers: HTTPHeaders{"X-API-Key": " " + testHeaderSecret}, wantErr: "invalid value"},
		{name: "host", headers: HTTPHeaders{"host": "other.example.com"}, wantErr: `"Host" cannot be set`},
		{name: "content-length", headers: HTTPHeaders{"Content-Length": "1"}, wantErr: "cannot be set"},
		{name: "content-type", headers: HTTPHeaders{"content-type": "application/json"}, wantErr: `"Content-Type" cannot be set`},
		{name: "cache-control is allowed", headers: HTTPHeaders{"Cache-Control": "no-cache"}},
		{
			name:    "same header twice",
			headers: HTTPHeaders{"X-API-Key": testHeaderSecret, "x-api-key": testHeaderSecret},
			wantErr: `"X-Api-Key" is set twice (as "X-API-Key" and "x-api-key")`,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.headers.Validate()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
			require.NotContains(t, err.Error(), testHeaderSecret, "an error must never carry a header value")
		})
	}
}

func TestHTTPHeadersNeverPrintValues(t *testing.T) {
	headers := HTTPHeaders{"x-api-key": testHeaderSecret, "X-Other": testHeaderSecret}
	type wrapper struct {
		Name    string
		Headers HTTPHeaders
		ByNet   map[uint32]HTTPHeaders
	}
	w := wrapper{Name: "cfg", Headers: headers, ByNet: map[uint32]HTTPHeaders{1: headers}}

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		for _, value := range []any{headers, &headers, w, &w} {
			out := fmt.Sprintf(verb, value)
			require.NotContains(t, out, testHeaderSecret, "verb %s of %T", verb, value)
			require.NotContains(t, out, fmt.Sprintf("%x", testHeaderSecret), "verb %s of %T", verb, value)
			require.NotContains(t, out, fmt.Sprintf("%X", testHeaderSecret), "verb %s of %T", verb, value)
		}
	}
	require.Equal(t, "map[X-Api-Key:*** X-Other:***]", headers.String())
	require.Equal(t, "map[X-Api-Key:*** X-Other:***]", fmt.Sprintf("%v", headers))
	require.Equal(t, "map[]", HTTPHeaders(nil).String())

	data, err := json.Marshal(w)
	require.NoError(t, err)
	require.NotContains(t, string(data), testHeaderSecret)
	require.JSONEq(t, `{"Name":"cfg",
		"Headers":{"X-Api-Key":"***","X-Other":"***"},
		"ByNet":{"1":{"X-Api-Key":"***","X-Other":"***"}}}`, string(data))

	text, err := headers.MarshalText()
	require.NoError(t, err)
	require.NotContains(t, string(text), testHeaderSecret)
}

func TestHTTPHeadersApplyAndClone(t *testing.T) {
	headers := HTTPHeaders{"x-api-key": testHeaderSecret}

	dst := http.Header{}
	dst.Add("X-Api-Key", "from-the-client")
	dst.Add("X-Api-Key", "another-one")
	dst.Set("Accept", "application/json")
	headers.Apply(dst)
	require.Equal(t, []string{testHeaderSecret}, dst.Values("X-API-Key"), "Apply replaces, in canonical form")
	require.Equal(t, "application/json", dst.Get("Accept"))

	HTTPHeaders(nil).Apply(dst) // a nil set is a no-op
	require.Len(t, dst, 2)

	clone := headers.Clone()
	require.Equal(t, headers, clone)
	clone["x-api-key"] = "changed"
	require.Equal(t, testHeaderSecret, headers["x-api-key"])
	require.Nil(t, HTTPHeaders{}.Clone())
	require.Equal(t, []string{"X-Api-Key"}, headers.Names())
}

func TestRefuseCrossOriginRedirect(t *testing.T) {
	var otherOriginHits int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherOriginHits++
		require.Empty(t, r.Header.Get("X-API-Key"))
	}))
	defer other.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("/same", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/landed", http.StatusFound)
	})
	mux.HandleFunc("/landed", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, testHeaderSecret, r.Header.Get("X-API-Key"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	origin := httptest.NewServer(mux)
	defer origin.Close()

	client := &http.Client{CheckRedirect: RefuseCrossOriginRedirect}
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL+path, http.NoBody)
		require.NoError(t, err)
		HTTPHeaders{"X-API-Key": testHeaderSecret}.Apply(req.Header)
		return client.Do(req)
	}

	resp, err := get("/same")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode, "a redirect within the origin is followed")

	_, err = get("/other") //nolint:bodyclose // no response on error
	require.ErrorIs(t, err, ErrCrossOriginRedirect)
	require.Zero(t, otherOriginHits, "the other origin must never be contacted")

	_, err = get("/loop") //nolint:bodyclose // no response on error
	require.ErrorContains(t, err, "stopped after 10 redirects")
}
