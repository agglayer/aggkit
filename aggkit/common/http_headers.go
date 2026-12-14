package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// MaskedSecret is what is printed in place of a secret value (see HTTPHeaders)
const MaskedSecret = "***"

// forbiddenHTTPHeaders are the header names HTTPHeaders.Validate rejects. Most describe the
// connection or the framing of the message, which the HTTP client owns. The Content-* ones describe
// a request body, which the requests these headers are for (GET, HEAD) do not have; and since a
// response carries them too, with what would often be the same value, a consumer that keeps a
// configured value from being echoed back (the proxy) could not tell the echo from the response's
// own metadata
var forbiddenHTTPHeaders = map[string]struct{}{
	"Content-Type":      {},
	"Content-Encoding":  {},
	"Content-Language":  {},
	"Content-Location":  {},
	"Host":              {},
	"Content-Length":    {},
	"Transfer-Encoding": {},
	"Connection":        {},
	"Keep-Alive":        {},
	"Proxy-Connection":  {},
	"Te":                {},
	"Trailer":           {},
	"Upgrade":           {},
}

// HTTPHeaders is a set of extra HTTP request headers, name -> value, sent to a service that sits
// behind an authenticating reverse proxy (e.g. "X-API-Key").
//
// The values are secrets. Every way of printing or serializing the type (the fmt verbs, JSON) shows
// the header names with their values replaced by MaskedSecret, so a config dump, a log line or a
// config fingerprint never carries a value. The names are not secret.
//
// Names are case-insensitive, as HTTP header names are: they are sent in their canonical form
// (http.CanonicalHeaderKey, e.g. "x-api-key" -> "X-Api-Key"). Use Validate before using a set.
type HTTPHeaders map[string]string

// Validate checks that every header can be sent: a valid, not connection-level name, used once,
// and a non-empty value without control characters. Error messages never include a value.
//
// An empty value is rejected on purpose: it is what a secret that failed to be templated in looks
// like, and sending an empty credential would only surface later as a 401 from the service
func (h HTTPHeaders) Validate() error {
	seen := make(map[string]string, len(h))
	for name, value := range h {
		if !validHTTPHeaderName(name) {
			return fmt.Errorf("invalid HTTP header name %q", name)
		}
		canonical := http.CanonicalHeaderKey(name)
		if _, forbidden := forbiddenHTTPHeaders[canonical]; forbidden {
			return fmt.Errorf("HTTP header %q cannot be set", canonical)
		}
		if previous, duplicated := seen[canonical]; duplicated {
			first, second := previous, name
			if first > second {
				first, second = second, first
			}
			return fmt.Errorf("HTTP header %q is set twice (as %q and %q)", canonical, first, second)
		}
		seen[canonical] = name
		if value == "" {
			return fmt.Errorf("HTTP header %q has an empty value", canonical)
		}
		if !validHTTPHeaderValue(value) {
			return fmt.Errorf("HTTP header %q has an invalid value: it contains control characters "+
				"(e.g. a trailing newline) or leading/trailing whitespace", canonical)
		}
	}
	return nil
}

// Apply sets every header on dst, replacing any value dst already has for that name
func (h HTTPHeaders) Apply(dst http.Header) {
	for name, value := range h {
		dst.Set(name, value)
	}
}

// Clone returns a copy of h (nil for an empty set)
func (h HTTPHeaders) Clone() HTTPHeaders {
	if len(h) == 0 {
		return nil
	}
	clone := make(HTTPHeaders, len(h))
	for name, value := range h {
		clone[name] = value
	}
	return clone
}

// Names returns the canonical header names, sorted
func (h HTTPHeaders) Names() []string {
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, http.CanonicalHeaderKey(name))
	}
	sort.Strings(names)
	return names
}

// String implements fmt.Stringer: the header names with their values masked
func (h HTTPHeaders) String() string {
	var sb strings.Builder
	sb.WriteString("map[")
	for i, name := range h.Names() {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(name)
		sb.WriteByte(':')
		sb.WriteString(MaskedSecret)
	}
	sb.WriteByte(']')
	return sb.String()
}

// GoString implements fmt.GoStringer (the %#v verb): the header names with their values masked
func (h HTTPHeaders) GoString() string {
	return "common.HTTPHeaders" + h.String()
}

// Format implements fmt.Formatter, so that no verb at all reaches the values: without it, a verb
// that is not meant for strings (e.g. %d) skips String and prints the map as it is
func (h HTTPHeaders) Format(f fmt.State, verb rune) {
	out := h.String()
	switch {
	case verb == 'v' && f.Flag('#'):
		out = h.GoString()
	case verb == 'q':
		out = fmt.Sprintf("%q", out)
	}
	_, _ = f.Write([]byte(out))
}

// MarshalJSON implements json.Marshaler: the header names with their values masked
func (h HTTPHeaders) MarshalJSON() ([]byte, error) {
	masked := make(map[string]string, len(h))
	for _, name := range h.Names() {
		masked[name] = MaskedSecret
	}
	return json.Marshal(masked)
}

// MarshalText implements encoding.TextMarshaler, for the encoders that prefer it (e.g. TOML): the
// header names with their values masked
func (h HTTPHeaders) MarshalText() ([]byte, error) {
	return []byte(h.String()), nil
}

// ErrCrossOriginRedirect is returned by RefuseCrossOriginRedirect
var ErrCrossOriginRedirect = errors.New("redirect to another origin refused: the request carries secret headers")

// RefuseCrossOriginRedirect is an http.Client.CheckRedirect for requests carrying HTTPHeaders. Go
// copies the headers of a request to the request that follows a redirect, whatever its target (only
// a few well-known ones, such as Authorization, are dropped when the host changes), so a redirect
// would hand the secret headers to whoever the service points at. It lets a redirect through only
// when it stays on the scheme and host of the original request
func RefuseCrossOriginRedirect(req *http.Request, via []*http.Request) error {
	const maxRedirects = 10 // net/http's own default limit
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if len(via) == 0 {
		return nil
	}
	origin := via[0].URL
	if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
		return ErrCrossOriginRedirect
	}
	return nil
}

// validHTTPHeaderName reports whether name is an RFC 9110 token
func validHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validHTTPHeaderValue reports whether value can be sent as a header value: no control characters
// (tab aside) and no surrounding whitespace
func validHTTPHeaderValue(value string) bool {
	const del = 0x7f
	for i := 0; i < len(value); i++ {
		if c := value[i]; (c < ' ' && c != '\t') || c == del {
			return false
		}
	}
	return strings.TrimSpace(value) == value
}
