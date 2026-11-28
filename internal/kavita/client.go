package kavita

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	pluginName     = "kavita-upload-manager"
	requestTimeout = 10 * time.Second
)

// Client triggers Kavita library scans via the Kavita REST API.
type Client struct {
	baseURL    string
	apiKey     string
	libraryID  int
	httpClient *http.Client
	logger     *slog.Logger
}

// New creates a Kavita client. If baseURL or apiKey is empty, Enabled() returns false.
func New(baseURL, apiKey string, libraryID int, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Client{
		baseURL:   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		apiKey:    strings.TrimSpace(apiKey),
		libraryID: libraryID,
		httpClient: &http.Client{
			Timeout: requestTimeout,
		},
		logger: logger,
	}
}

// Enabled reports whether Kavita scan integration is configured.
func (c *Client) Enabled() bool {
	return c != nil && c.baseURL != "" && c.apiKey != ""
}

// TriggerScan sends a library scan request to Kavita.
// It tries the modern x-api-key header first and falls back to JWT exchange
// via /api/Plugin/authenticate if Kavita returns 401 Unauthorized.
func (c *Client) TriggerScan(ctx context.Context) error {
	if !c.Enabled() {
		return nil
	}

	endpoint := c.scanEndpoint()

	status, err := c.postScan(ctx, endpoint, "x-api-key", c.apiKey)
	if err != nil {
		return err
	}
	if status >= 200 && status < 300 {
		return nil
	}

	if status == http.StatusUnauthorized {
		token, err := c.authenticatePlugin(ctx)
		if err != nil {
			return fmt.Errorf("kavita plugin auth fallback failed: %w", err)
		}
		status, err = c.postScan(ctx, endpoint, "Authorization", "Bearer "+token)
		if err != nil {
			return err
		}
		if status >= 200 && status < 300 {
			return nil
		}
	}

	return fmt.Errorf("kavita scan request failed with HTTP %d", status)
}

// TriggerScanAsync triggers a Kavita scan in a background goroutine so HTTP
// upload/delete responses are not blocked by Kavita availability.
func (c *Client) TriggerScanAsync() {
	if !c.Enabled() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
		defer cancel()

		if err := c.TriggerScan(ctx); err != nil {
			c.logger.Warn("kavita library scan failed", "error", err)
			return
		}
		c.logger.Info("kavita library scan triggered", "library_id", c.libraryID)
	}()
}

func (c *Client) scanEndpoint() string {
	if c.libraryID > 0 {
		return fmt.Sprintf("%s/api/Library/scan?libraryId=%d", c.baseURL, c.libraryID)
	}
	return fmt.Sprintf("%s/api/Library/scan-all", c.baseURL)
}

func (c *Client) postScan(ctx context.Context, endpoint, headerName, headerVal string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, http.NoBody)
	if err != nil {
		return 0, fmt.Errorf("build kavita scan request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(headerName, headerVal)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("send kavita scan request: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	return resp.StatusCode, nil
}

func (c *Client) authenticatePlugin(ctx context.Context) (string, error) {
	q := url.Values{}
	q.Set("apiKey", c.apiKey)
	q.Set("pluginName", pluginName)
	authURL := fmt.Sprintf("%s/api/Plugin/authenticate?%s", c.baseURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, authURL, http.NoBody)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("authenticate returned HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&payload); err != nil {
		return "", fmt.Errorf("decode auth response: %w", err)
	}
	if payload.Token == "" {
		return "", fmt.Errorf("empty token in auth response")
	}
	return payload.Token, nil
}
