package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeToken(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWIFExchangeSendsRFC8693Form(t *testing.T) {
	var gotForm map[string]string
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		gotForm = map[string]string{}
		for k := range r.PostForm {
			gotForm[k] = r.PostForm.Get(k)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"t1.iam-token","expires_in":3600,"token_type":"Bearer"}`))
	}))
	defer srv.Close()

	w := &wifCredentials{
		serviceAccountID: "ajeSAMPLE",
		tokenFile:        writeToken(t, "header.payload.sig\n"),
		tokenURL:         srv.URL,
		httpClient:       srv.Client(),
	}

	token, err := w.IAMToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if token.Token != "t1.iam-token" {
		t.Fatalf("token = %q", token.Token)
	}
	if until := time.Until(token.ExpiresAt); until < 55*time.Minute || until > 61*time.Minute {
		t.Fatalf("ExpiresAt %v is not ~1h ahead", token.ExpiresAt)
	}

	want := map[string]string{
		"grant_type":           "urn:ietf:params:oauth:grant-type:token-exchange",
		"requested_token_type": "urn:ietf:params:oauth:token-type:access_token",
		"subject_token_type":   "urn:ietf:params:oauth:token-type:id_token",
		"subject_token":        "header.payload.sig",
		"audience":             "ajeSAMPLE",
	}
	for k, v := range want {
		if gotForm[k] != v {
			t.Errorf("form[%s] = %q, want %q", k, gotForm[k], v)
		}
	}

	// A second call within the expiry window must be served from cache.
	if _, err := w.IAMToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("exchange endpoint hit %d times, want 1 (cache miss)", calls)
	}
}

func TestWIFExchangeRefreshesNearExpiry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		// expires_in below the refresh margin forces an exchange per call.
		_, _ = w.Write([]byte(`{"access_token":"t1.short","expires_in":10}`))
	}))
	defer srv.Close()

	w := &wifCredentials{
		serviceAccountID: "ajeSAMPLE",
		tokenFile:        writeToken(t, "jwt"),
		tokenURL:         srv.URL,
		httpClient:       srv.Client(),
	}

	for i := 0; i < 2; i++ {
		if _, err := w.IAMToken(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("exchange endpoint hit %d times, want 2 (token within refresh margin)", calls)
	}
}

func TestWIFExchangeSurfacesHTTPErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"subject not bound"}`))
	}))
	defer srv.Close()

	w := &wifCredentials{
		serviceAccountID: "ajeSAMPLE",
		tokenFile:        writeToken(t, "jwt"),
		tokenURL:         srv.URL,
		httpClient:       srv.Client(),
	}

	_, err := w.IAMToken(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	for _, fragment := range []string{"401", "subject not bound"} {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("error %q misses %q", err, fragment)
		}
	}
}

func TestWIFMissingTokenFile(t *testing.T) {
	w := &wifCredentials{
		serviceAccountID: "ajeSAMPLE",
		tokenFile:        "/nonexistent/token",
		tokenURL:         "http://unused.invalid",
		httpClient:       http.DefaultClient,
	}
	_, err := w.IAMToken(context.Background())
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/token") {
		t.Fatalf("error %v must name the token path", err)
	}
}

func TestBuildCredentialsChain(t *testing.T) {
	solver := &yandexCloudDNSSolver{}

	t.Setenv(envWIFServiceAccountID, "ajeSAMPLE")
	creds, err := solver.buildCredentials(yandexCloudDNSConfig{}, "ns")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := creds.(*wifCredentials); !ok {
		t.Fatalf("with %s set expected wifCredentials, got %T", envWIFServiceAccountID, creds)
	}

	// The same instance must be reused across challenges (token cache).
	again, err := solver.buildCredentials(yandexCloudDNSConfig{}, "ns")
	if err != nil {
		t.Fatal(err)
	}
	if creds != again {
		t.Fatal("wifCredentials must be shared across challenges")
	}

	t.Setenv(envWIFServiceAccountID, "")
	metadataCreds, err := (&yandexCloudDNSSolver{}).buildCredentials(yandexCloudDNSConfig{}, "ns")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := metadataCreds.(*wifCredentials); ok {
		t.Fatal("without WIF env expected metadata credentials, got wifCredentials")
	}
}
