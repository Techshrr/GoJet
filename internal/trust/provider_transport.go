package trust

import (
	"context"
	"net"
	"net/http"
	"time"
)

const bundledProviderEndpoint = "https://webrisk.internal:9443/v1/check"

// NewSemanticProviderHTTPClient permits only the bundled, server-configured
// provider to use loopback. Target URLs are request data, never dial addresses.
// All other endpoints retain the public-address inspection policy.
func NewSemanticProviderHTTPClient(endpoint string) *http.Client {
	if endpoint != bundledProviderEndpoint {
		return NewInspectionHTTPClient(nil, nil)
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", "127.0.0.1:9443")
		},
		TLSHandshakeTimeout: 5 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout: 30 * time.Second,
	}
	return &http.Client{
		Transport: bundledProviderTransport{base: transport},
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type bundledProviderTransport struct{ base http.RoundTripper }

func (t bundledProviderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil || req.URL.String() != bundledProviderEndpoint || req.Method != http.MethodPost || (req.Host != "" && req.Host != req.URL.Host) {
		return nil, ErrUnsafeInspectionTarget
	}
	// Default TLS verification remains enabled, including the webrisk.internal
	// hostname and the private CA installed by the bundle.
	return t.base.RoundTrip(req)
}
