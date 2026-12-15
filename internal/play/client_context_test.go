// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package play

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// The provider builds its client with the context of ConfigureProvider, which
// Terraform cancels once configuration is done. Every later request, and every
// token the credentials fetch for it, must still work. User credentials (what
// `gcloud auth application-default login` writes) fetch their tokens from
// Google's fixed token endpoint, so the test answers it through
// http.DefaultTransport.
func TestClientOutlivesTheContextItWasBuiltWith(t *testing.T) {
	var tokens atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"users":[]}`))
	}))
	defer api.Close()

	defaultTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "oauth2.googleapis.com" {
			return defaultTransport.RoundTrip(r)
		}
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		tokens.Add(1)
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		_, _ = rec.WriteString(`{"access_token":"test-token","token_type":"Bearer","expires_in":3600}`)
		return rec.Result(), nil
	})
	defer func() { http.DefaultTransport = defaultTransport }()

	// Application default credentials, as the provider finds them when its
	// credentials argument is unset.
	adc := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(adc, []byte(`{"type":"authorized_user","client_id":"id","client_secret":"secret","refresh_token":"refresh"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adc)

	ctx, cancel := context.WithCancel(context.Background())
	client, err := NewClient(ctx, Config{DeveloperID: "42"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	cancel()
	client.Service.BasePath = api.URL + "/"

	if _, err := client.Service.Users.List("developers/42").PageSize(-1).Context(context.Background()).Do(); err != nil {
		t.Fatalf("a request after the build context was cancelled failed: %v", err)
	}
	if tokens.Load() == 0 {
		t.Fatal("no token was fetched")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
