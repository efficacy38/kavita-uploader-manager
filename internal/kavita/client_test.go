package kavita

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDisabledClientIsNoop(t *testing.T) {
	c := New("", "", 0, nil)
	if c.Enabled() {
		t.Fatal("expected disabled client")
	}
	if err := c.TriggerScan(context.Background()); err != nil {
		t.Fatalf("expected nil error on disabled client, got %v", err)
	}
}

func TestTriggerScanAPIKeyDirect(t *testing.T) {
	var gotPath, gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		gotKey = r.Header.Get("x-api-key")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "my-secret-key", 0, nil)
	if err := c.TriggerScan(context.Background()); err != nil {
		t.Fatalf("TriggerScan failed: %v", err)
	}
	if gotPath != "/api/Library/scan-all" {
		t.Errorf("path = %q, want /api/Library/scan-all", gotPath)
	}
	if gotKey != "my-secret-key" {
		t.Errorf("x-api-key = %q, want my-secret-key", gotKey)
	}
}

func TestTriggerScanSpecificLibraryID(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := New(srv.URL, "key", 7, nil)
	if err := c.TriggerScan(context.Background()); err != nil {
		t.Fatalf("TriggerScan failed: %v", err)
	}
	if gotPath != "/api/Library/scan?libraryId=7" {
		t.Errorf("path = %q, want /api/Library/scan?libraryId=7", gotPath)
	}
}

func TestTriggerScanJWTFallbackOn401(t *testing.T) {
	var authCalled, bearerSeen bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/Plugin/authenticate":
			authCalled = true
			if r.URL.Query().Get("apiKey") != "legacy-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "jwt-abc"})
		case "/api/Library/scan-all":
			if r.Header.Get("Authorization") == "Bearer jwt-abc" {
				bearerSeen = true
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "legacy-key", 0, nil)
	if err := c.TriggerScan(context.Background()); err != nil {
		t.Fatalf("TriggerScan JWT fallback failed: %v", err)
	}
	if !authCalled || !bearerSeen {
		t.Errorf("expected JWT fallback (authCalled=%v, bearerSeen=%v)", authCalled, bearerSeen)
	}
}

func TestTriggerScanServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := New(srv.URL, "key", 0, nil)
	if err := c.TriggerScan(context.Background()); err == nil {
		t.Fatal("expected error on 500 response")
	}
}
