package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
)

func withMockTransport(t *testing.T, fn roundTripFunc) {
	t.Helper()
	orig := insecureClient.Transport
	insecureClient.Transport = fn
	t.Cleanup(func() {
		insecureClient.Transport = orig
	})
}

func jsonResponse(status int, v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(bytes.NewReader(b)),
		Header:     make(http.Header),
	}
}

func TestApiGetStateTransitionsToUnknownOnServerStop(t *testing.T) {
	var serverUp atomic.Bool
	serverUp.Store(true)

	withMockTransport(t, func(r *http.Request) (*http.Response, error) {
		if !serverUp.Load() {
			return nil, errors.New("connection refused")
		}
		switch r.URL.Path {
		case "/api/login":
			return jsonResponse(http.StatusOK, loginResp{Token: "neo-token"}), nil
		case "/api/nodes":
			return jsonResponse(http.StatusOK, []nodeEnt{
				{Name: "n1", State: "normal"},
			}), nil
		default:
			return jsonResponse(http.StatusNotFound, map[string]string{}), nil
		}
	})

	tw := &Twsnmp{}
	site := &Site{
		Id:       "site-1",
		Name:     "Test Site",
		Url:      "http://example.test",
		User:     "admin",
		Password: "password",
		Type:     "neo",
	}
	api := &Api{
		Id:   site.Id,
		Url:  site.Url,
		Type: site.Type,
	}
	tw.Sites.Store(site.Id, site)
	tw.api.Store(site.Id, api)

	// 1. Server is running -> normal
	tw.checkOneSite(site)
	if api.State != "normal" {
		t.Fatalf("expected state normal, got %q", api.State)
	}

	// 2. Server goes down (connection refused / timeout) -> unknown
	serverUp.Store(false)
	tw.checkOneSite(site)
	if api.State != "unknown" {
		t.Fatalf("expected state unknown after server stop, got %q", api.State)
	}

	// 3. Server comes back up -> normal
	serverUp.Store(true)
	tw.checkOneSite(site)
	if api.State != "normal" {
		t.Fatalf("expected state normal after server recovery, got %q", api.State)
	}
}

func TestApiGetStateTransitionsToUnknownOnInvalidJSON(t *testing.T) {
	withMockTransport(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewBufferString("not-json")),
			Header:     make(http.Header),
		}, nil
	})

	api := &Api{
		Id:    "site-1",
		Url:   "http://example.test",
		Token: "test-token",
		State: "normal",
		Type:  "neo",
	}
	api.GetState()
	if api.State != "unknown" {
		t.Fatalf("expected state unknown on invalid JSON, got %q", api.State)
	}
}

func TestApiLoginAutoDoesNotFallbackOnNetworkError(t *testing.T) {
	var paths []string
	withMockTransport(t, func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		return nil, errors.New("connection refused")
	})

	api := &Api{
		Id:   "site-1",
		Url:  "http://example.test",
		Type: "auto",
	}
	if api.login("admin", "password") {
		t.Fatal("expected login to fail when server is down")
	}
	if len(paths) != 1 || paths[0] != "/api/login" {
		t.Fatalf("expected only /api/login to be called, got %v", paths)
	}
}
