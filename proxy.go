package main

import (
	"crypto/tls"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

type siteProxy struct {
	targetOrigin string
	localAddr    string
	server       *http.Server
	listener     net.Listener
}

func (p *siteProxy) close() {
	if p.server != nil {
		_ = p.server.Close()
	}
	if p.listener != nil {
		_ = p.listener.Close()
	}
}

var checkTLSNeedsProxy = shouldUseTLSProxy

func shouldUseTLSProxy(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: 1500 * time.Millisecond}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: host})
	if err == nil {
		_ = conn.Close()
		return false
	}
	// 自己署名証明書などのTLS検証エラーや接続エラー時はローカルプロキシ経由で表示する
	return true
}

func (t *Twsnmp) resolveSiteMapURL(siteID string, target *url.URL) string {
	if !checkTLSNeedsProxy(target) {
		return target.String()
	}
	sp, err := t.ensureSiteProxy(siteID, target)
	if err != nil {
		log.Printf("proxy start err=%v", err)
		return target.String()
	}
	proxyURL := *target
	proxyURL.Scheme = "http"
	proxyURL.Host = sp.localAddr
	return proxyURL.String()
}

func (t *Twsnmp) ensureSiteProxy(siteID string, target *url.URL) (*siteProxy, error) {
	targetOrigin := &url.URL{
		Scheme: target.Scheme,
		Host:   target.Host,
	}
	originStr := targetOrigin.String()

	t.proxyMu.Lock()
	defer t.proxyMu.Unlock()

	if v, ok := t.proxies.Load(siteID); ok {
		if existing, ok := v.(*siteProxy); ok && existing.targetOrigin == originStr {
			return existing, nil
		}
	}
	t.closeProxyLocked(siteID)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	localAddr := ln.Addr().String()
	proxy := newSiteReverseProxy(targetOrigin, localAddr)
	srv := &http.Server{
		Handler:           proxy,
		ReadHeaderTimeout: 10 * time.Second,
	}
	sp := &siteProxy{
		targetOrigin: originStr,
		localAddr:    localAddr,
		server:       srv,
		listener:     ln,
	}
	t.proxies.Store(siteID, sp)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("site proxy serve err=%v", err)
		}
	}()
	return sp, nil
}

func newSiteReverseProxy(targetOrigin *url.URL, localAddr string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(targetOrigin)
			pr.SetXForwarded()
			if origin := pr.Out.Header.Get("Origin"); origin != "" {
				pr.Out.Header.Set("Origin", targetOrigin.String())
			}
			if ref := pr.Out.Header.Get("Referer"); ref != "" {
				if refURL, err := url.Parse(ref); err == nil {
					refURL.Scheme = targetOrigin.Scheme
					refURL.Host = targetOrigin.Host
					pr.Out.Header.Set("Referer", refURL.String())
				}
			}
		},
		Transport: insecureTransport,
		ModifyResponse: func(resp *http.Response) error {
			if loc := resp.Header.Get("Location"); loc != "" {
				if locURL, err := url.Parse(loc); err == nil && strings.EqualFold(locURL.Host, targetOrigin.Host) {
					locURL.Scheme = "http"
					locURL.Host = localAddr
					resp.Header.Set("Location", locURL.String())
				}
			}
			cookies := resp.Header.Values("Set-Cookie")
			if len(cookies) > 0 {
				resp.Header.Del("Set-Cookie")
				for _, c := range cookies {
					resp.Header.Add("Set-Cookie", sanitizeProxySetCookie(c))
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, "<html><body><h2>接続エラー</h2><p>%s への接続に失敗しました。</p><pre>%s</pre></body></html>",
				html.EscapeString(targetOrigin.String()), html.EscapeString(err.Error()))
		},
	}
}

func sanitizeProxySetCookie(raw string) string {
	parts := strings.Split(raw, ";")
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if i > 0 {
			lower := strings.ToLower(trimmed)
			if lower == "secure" || strings.HasPrefix(lower, "domain=") {
				continue
			}
		}
		out = append(out, trimmed)
	}
	return strings.Join(out, "; ")
}

func (t *Twsnmp) closeProxy(siteID string) {
	t.proxyMu.Lock()
	defer t.proxyMu.Unlock()
	t.closeProxyLocked(siteID)
}

func (t *Twsnmp) closeProxyLocked(siteID string) {
	if v, ok := t.proxies.LoadAndDelete(siteID); ok {
		if sp, ok := v.(*siteProxy); ok {
			sp.close()
		}
	}
}

func (t *Twsnmp) closeAllProxies() {
	t.proxyMu.Lock()
	defer t.proxyMu.Unlock()
	t.proxies.Range(func(k, v any) bool {
		if sp, ok := v.(*siteProxy); ok {
			sp.close()
		}
		t.proxies.Delete(k)
		return true
	})
}
