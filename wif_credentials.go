package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/yandex-cloud/go-sdk/v2/credentials"
)

// Workload Identity Federation credentials: the pod's projected
// ServiceAccount token is exchanged for a Yandex Cloud IAM token via the
// OAuth 2.0 token exchange endpoint (RFC 8693), so no static authorized key
// has to exist anywhere. Requires a workload identity federation whose
// binding maps this pod's ServiceAccount subject to the target Yandex Cloud
// service account.
//
// Configuration (environment):
//
//	YC_WIF_SA_ID      - target service account ID (used as exchange audience);
//	                    presence of this variable enables the WIF path.
//	YC_WIF_TOKEN_FILE - path to the projected ServiceAccount token
//	                    (default /var/run/secrets/tokens/yc-wif/token).
//	YC_WIF_TOKEN_URL  - token exchange endpoint
//	                    (default https://auth.yandex.cloud/oauth/token).
const (
	envWIFServiceAccountID = "YC_WIF_SA_ID"
	envWIFTokenFile        = "YC_WIF_TOKEN_FILE"
	envWIFTokenURL         = "YC_WIF_TOKEN_URL"

	defaultWIFTokenFile = "/var/run/secrets/tokens/yc-wif/token"
	defaultWIFTokenURL  = "https://auth.yandex.cloud/oauth/token"

	// Refresh the cached IAM token this long before its expiry so in-flight
	// requests never race the deadline.
	wifRefreshMargin = 5 * time.Minute
)

var _ credentials.NonExchangeableCredentials = (*wifCredentials)(nil)

type wifCredentials struct {
	serviceAccountID string
	tokenFile        string
	tokenURL         string
	httpClient       *http.Client

	mu     sync.Mutex
	cached credentials.CredentialsToken
}

func newWIFCredentialsFromEnv() *wifCredentials {
	tokenFile := os.Getenv(envWIFTokenFile)
	if tokenFile == "" {
		tokenFile = defaultWIFTokenFile
	}
	tokenURL := os.Getenv(envWIFTokenURL)
	if tokenURL == "" {
		tokenURL = defaultWIFTokenURL
	}
	return &wifCredentials{
		serviceAccountID: os.Getenv(envWIFServiceAccountID),
		tokenFile:        tokenFile,
		tokenURL:         tokenURL,
		httpClient:       &http.Client{Timeout: 10 * time.Second},
	}
}

func (w *wifCredentials) YandexCloudAPICredentials() {}

// IAMToken returns a cached IAM token, exchanging the projected
// ServiceAccount token for a fresh one when the cache is empty or close to
// expiry. The SDK re-invokes this method based on the returned ExpiresAt.
func (w *wifCredentials) IAMToken(ctx context.Context) (*credentials.CredentialsToken, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.cached.Token != "" && time.Until(w.cached.ExpiresAt) > wifRefreshMargin {
		token := w.cached
		return &token, nil
	}

	subject, err := os.ReadFile(w.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("wif: reading projected token %q: %w", w.tokenFile, err)
	}

	form := url.Values{
		"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"requested_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"subject_token_type":   {"urn:ietf:params:oauth:token-type:id_token"},
		"subject_token":        {strings.TrimSpace(string(subject))},
		"audience":             {w.serviceAccountID},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("wif: building exchange request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := w.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("wif: token exchange request to %s: %w", w.tokenURL, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return nil, fmt.Errorf("wif: reading exchange response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		// The body never carries the subject token, so it is safe to surface.
		return nil, fmt.Errorf("wif: token exchange failed: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}

	var payload struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("wif: decoding exchange response: %w", err)
	}
	if payload.AccessToken == "" {
		return nil, fmt.Errorf("wif: exchange response carries no access_token")
	}

	w.cached = credentials.CredentialsToken{
		Token:     payload.AccessToken,
		ExpiresAt: time.Now().Add(time.Duration(payload.ExpiresIn) * time.Second),
	}
	token := w.cached
	return &token, nil
}
