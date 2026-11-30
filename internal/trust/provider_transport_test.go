package trust

import (
	"net/http"
	"testing"
)

type providerTransportSpy struct { called bool }
func (s *providerTransportSpy) RoundTrip(*http.Request) (*http.Response, error) { s.called = true; return &http.Response{StatusCode: 200}, nil }

func TestBundledTransportIsBoundToPostEndpoint(t *testing.T) {
	for _, url := range []string{"http://webrisk.internal:9443/v1/check", "https://127.0.0.1:9443/v1/check", "https://webrisk.internal:9443/admin", "https://169.254.169.254/", bundledProviderEndpoint+"?url=x"} {
		spy := &providerTransportSpy{}
		req, _ := http.NewRequest(http.MethodPost, url, nil)
		if _, err := (bundledProviderTransport{spy}).RoundTrip(req); err == nil || spy.called { t.Fatalf("accepted %s", url) }
	}
	spy := &providerTransportSpy{}
	req, _ := http.NewRequest(http.MethodPost, bundledProviderEndpoint, nil)
	if _, err := (bundledProviderTransport{spy}).RoundTrip(req); err != nil || !spy.called { t.Fatal("bundled endpoint rejected") }
	req.Method = http.MethodGet
	if _, err := (bundledProviderTransport{spy}).RoundTrip(req); err == nil { t.Fatal("GET accepted") }
}

func TestProviderTransportKeepsTLSAndRedirectRestrictions(t *testing.T) {
	c := NewSemanticProviderHTTPClient(bundledProviderEndpoint)
	transport := c.Transport.(bundledProviderTransport).base.(*http.Transport)
	if transport.Proxy != nil || (transport.TLSClientConfig != nil && transport.TLSClientConfig.InsecureSkipVerify) { t.Fatal("unsafe TLS/proxy configuration") }
	if c.CheckRedirect(nil,nil) != http.ErrUseLastResponse { t.Fatal("provider redirects permitted") }
	if _, special := NewSemanticProviderHTTPClient("https://example.com/check").Transport.(bundledProviderTransport); special { t.Fatal("external endpoint got loopback access") }
}
