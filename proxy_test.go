package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestResolveSiteMapURLSkipsHTTP(t *testing.T) {
	tw := &Twsnmp{}
	t.Cleanup(tw.closeAllProxies)

	u, err := url.Parse("http://example.test:8080/?user=admin")
	if err != nil {
		t.Fatal(err)
	}
	got := tw.resolveSiteMapURL("site-http", u)
	if got != u.String() {
		t.Fatalf("expected %q, got %q", u.String(), got)
	}
	if _, ok := tw.proxies.Load("site-http"); ok {
		t.Fatal("expected no proxy to be started for http URL")
	}
}

func TestShouldUseTLSProxy(t *testing.T) {
	httpURL, _ := url.Parse("http://example.test")
	if shouldUseTLSProxy(httpURL) {
		t.Fatal("expected false for http URL")
	}
	if shouldUseTLSProxy(nil) {
		t.Fatal("expected false for nil URL")
	}
}

func TestSiteReverseProxyRewriteModifyResponseAndError(t *testing.T) {
	targetOrigin, _ := url.Parse("https://twsnmp.local:8443")
	localAddr := "127.0.0.1:54321"

	proxy := newSiteReverseProxy(targetOrigin, localAddr)
	var capturedReq *http.Request
	var mockErr error
	proxy.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		capturedReq = r
		if mockErr != nil {
			return nil, mockErr
		}
		if r.URL.Path == "/redirect" {
			h := make(http.Header)
			h.Set("Location", "https://twsnmp.local:8443/dashboard")
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}
		h := make(http.Header)
		h.Add("Set-Cookie", "sid=abc; Path=/; HttpOnly; Secure; Domain=twsnmp.local")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     h,
			Body:       io.NopCloser(strings.NewReader("ok:" + r.URL.RawQuery)),
		}, nil
	})

	// 1. Normal request: headers rewritten and Set-Cookie sanitized
	req := httptest.NewRequest(http.MethodGet, "http://"+localAddr+"/?user=twsnmp&token=t1", nil)
	req.Header.Set("Origin", "http://"+localAddr)
	req.Header.Set("Referer", "http://"+localAddr+"/login")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Body.String() != "ok:user=twsnmp&token=t1" {
		t.Fatalf("unexpected body: %q", rec.Body.String())
	}
	if capturedReq.URL.Scheme != "https" || capturedReq.URL.Host != "twsnmp.local:8443" {
		t.Fatalf("unexpected target URL: %s", capturedReq.URL.String())
	}
	if got := capturedReq.Header.Get("Origin"); got != "https://twsnmp.local:8443" {
		t.Fatalf("expected rewritten Origin, got %q", got)
	}
	if got := capturedReq.Header.Get("Referer"); got != "https://twsnmp.local:8443/login" {
		t.Fatalf("expected rewritten Referer, got %q", got)
	}
	cookie := rec.Header().Get("Set-Cookie")
	if strings.Contains(strings.ToLower(cookie), "secure") || strings.Contains(strings.ToLower(cookie), "domain=") {
		t.Fatalf("expected Secure and Domain to be stripped from Set-Cookie, got %q", cookie)
	}

	// 2. Redirect response: Location rewritten back to localAddr
	redirReq := httptest.NewRequest(http.MethodGet, "http://"+localAddr+"/redirect", nil)
	redirRec := httptest.NewRecorder()
	proxy.ServeHTTP(redirRec, redirReq)
	if loc := redirRec.Header().Get("Location"); loc != "http://"+localAddr+"/dashboard" {
		t.Fatalf("expected rewritten Location, got %q", loc)
	}

	// 3. Upstream error: returns 502 HTML page so WebView finishes navigation and opens window
	mockErr = errors.New("tls: bad certificate")
	errReq := httptest.NewRequest(http.MethodGet, "http://"+localAddr+"/", nil)
	errRec := httptest.NewRecorder()
	proxy.ServeHTTP(errRec, errReq)
	if errRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", errRec.Code)
	}
	if ct := errRec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("expected text/html Content-Type, got %q", ct)
	}
}

func TestResolveSiteMapURLReusesProxy(t *testing.T) {
	origCheck := checkTLSNeedsProxy
	checkTLSNeedsProxy = func(u *url.URL) bool { return true }
	t.Cleanup(func() { checkTLSNeedsProxy = origCheck })

	tw := &Twsnmp{}
	t.Cleanup(tw.closeAllProxies)

	u1, _ := url.Parse("https://192.0.2.10:8080/?user=twsnmp")
	got1 := tw.resolveSiteMapURL("site-1", u1)
	if !strings.HasPrefix(got1, "http://127.0.0.1:") {
		t.Fatalf("expected http://127.0.0.1:... URL, got %q", got1)
	}
	got2 := tw.resolveSiteMapURL("site-1", u1)
	if got1 != got2 {
		t.Fatalf("expected same proxy URL on reuse, got %q vs %q", got1, got2)
	}

	// Changing target URL should replace the proxy
	u2, _ := url.Parse("https://192.0.2.11:8080/?user=twsnmp")
	got3 := tw.resolveSiteMapURL("site-1", u2)
	if !strings.HasPrefix(got3, "http://127.0.0.1:") || got3 == got1 {
		t.Fatalf("expected new proxy URL for new target, got %q (prev %q)", got3, got1)
	}
}
