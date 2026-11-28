package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"csjhuang.net/kavita-upload-manager/internal/config"
	"csjhuang.net/kavita-upload-manager/internal/kavita"
)

const defaultKavitaImage = "jvmilazz0/kavita:latest"

func TestKavitaIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Kavita integration test in -short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	// Create a shared host directory bind-mounted into Kavita as /books.
	// Use 0o755 so the container UID can traverse and read uploaded books.
	booksDir := t.TempDir()
	if err := os.Chmod(booksDir, 0o755); err != nil {
		t.Fatalf("chmod booksDir: %v", err)
	}
	mangaDir := filepath.Join(booksDir, "Manga")
	if err := os.MkdirAll(mangaDir, 0o755); err != nil {
		t.Fatalf("mkdir Manga: %v", err)
	}

	baseURL := startKavitaContainer(t, ctx, booksDir)
	jwtToken, apiKey, libraryID := bootstrapKavita(t, ctx, baseURL)

	logger := slog.New(slog.DiscardHandler)

	t.Run("TriggerScanAll", func(t *testing.T) {
		client := kavita.New(baseURL, apiKey, 0, logger)
		if err := client.TriggerScan(ctx); err != nil {
			t.Fatalf("TriggerScan (scan-all) failed: %v", err)
		}
	})

	t.Run("TriggerScanSpecificLibrary", func(t *testing.T) {
		client := kavita.New(baseURL, apiKey, libraryID, logger)
		if err := client.TriggerScan(ctx); err != nil {
			t.Fatalf("TriggerScan (libraryId=%d) failed: %v", libraryID, err)
		}
	})

	t.Run("InvalidAPIKeyReturnsError", func(t *testing.T) {
		client := kavita.New(baseURL, "invalid-api-key-for-test", libraryID, logger)
		if err := client.TriggerScan(ctx); err == nil {
			t.Fatal("expected error when triggering scan with invalid API key, got nil")
		}
	})

	// Shared application wired to the live Kavita container and bind-mounted booksDir.
	app := newTestApp(t, func(c *config.Config) {
		c.RepoDir = booksDir
		c.TempDir = filepath.Join(booksDir, ".uploads-tmp")
		c.KavitaURL = baseURL
		c.KavitaAPIKey = apiKey
		c.KavitaLibraryID = libraryID
	})
	handler := app.routes()

	const (
		keeperSeries = "KeeperSeries"
		seriesName   = "IntegrationTestSeries"
		seriesDir    = "Manga/" + seriesName
		bookFile     = seriesName + " v01.cbz"
	)

	// Seed a second series so /books/Manga is never completely empty after deleting
	// IntegrationTestSeries (Kavita intentionally aborts scans on 0-file libraries
	// to protect against unmounted network drives).
	keeperDir := filepath.Join(mangaDir, keeperSeries)
	if err := os.MkdirAll(keeperDir, 0o755); err != nil {
		t.Fatalf("mkdir keeper series: %v", err)
	}
	if err := os.WriteFile(filepath.Join(keeperDir, keeperSeries+" v01.cbz"), buildSampleCBZ(t), 0o644); err != nil {
		t.Fatalf("write keeper cbz: %v", err)
	}

	t.Run("UploadBookAndScanIndexesInKavita", func(t *testing.T) {
		// Create series folder inside Manga/
		mkdirVals := url.Values{"dir": {"Manga"}, "name": {seriesName}}
		req := httptest.NewRequest(http.MethodPost, "/mkdir", strings.NewReader(mkdirVals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusSeeOther {
			t.Fatalf("POST /mkdir status = %d, want 303 (body=%s)", rr.Code, rr.Body.String())
		}

		// Upload a valid minimal CBZ book via streaming multipart upload
		cbzBytes := buildSampleCBZ(t)
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, err := mw.CreateFormFile("files", bookFile)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := part.Write(cbzBytes); err != nil {
			t.Fatalf("write cbz part: %v", err)
		}
		if err := mw.Close(); err != nil {
			t.Fatalf("close multipart writer: %v", err)
		}

		uploadURL := "/upload?dir=" + url.QueryEscape(seriesDir)
		req = httptest.NewRequest(http.MethodPost, uploadURL, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusSeeOther {
			t.Fatalf("POST /upload status = %d, want 303 (body=%s)", rr.Code, rr.Body.String())
		}
		if loc := rr.Header().Get("Location"); strings.Contains(loc, "err=") {
			t.Fatalf("POST /upload redirected with error: %q", loc)
		}

		// Trigger synchronous Kavita scan through the web handler
		scanVals := url.Values{"dir": {seriesDir}}
		req = httptest.NewRequest(http.MethodPost, "/scan", strings.NewReader(scanVals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusSeeOther {
			t.Fatalf("POST /scan status = %d, want 303", rr.Code)
		}
		if loc := rr.Header().Get("Location"); strings.Contains(loc, "err=") {
			t.Fatalf("POST /scan redirected with error: %q", loc)
		}

		// Poll Kavita until both the keeper and uploaded series are indexed
		waitForSeriesState(t, ctx, baseURL, jwtToken, seriesName, true, 45*time.Second)
		waitForSeriesState(t, ctx, baseURL, jwtToken, keeperSeries, true, 15*time.Second)
	})

	t.Run("DeleteBookAndScanRemovesFromKavita", func(t *testing.T) {
		// Allow filesystem mtime to advance past Kavita's previous LastScanned timestamp
		// and let any prior background scan finish before deleting.
		time.Sleep(2 * time.Second)

		// Delete the uploaded CBZ file via the web handler
		delFileVals := url.Values{
			"dir":    {seriesDir},
			"target": {seriesDir + "/" + bookFile},
		}
		req := httptest.NewRequest(http.MethodPost, "/delete", strings.NewReader(delFileVals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusSeeOther {
			t.Fatalf("POST /delete (file) status = %d, want 303", rr.Code)
		}
		if loc := rr.Header().Get("Location"); strings.Contains(loc, "err=") {
			t.Fatalf("POST /delete (file) redirected with error: %q", loc)
		}

		// Delete the now-empty series folder as well
		delDirVals := url.Values{
			"dir":    {"Manga"},
			"target": {seriesDir},
		}
		req = httptest.NewRequest(http.MethodPost, "/delete", strings.NewReader(delDirVals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusSeeOther {
			t.Fatalf("POST /delete (dir) status = %d, want 303", rr.Code)
		}
		if loc := rr.Header().Get("Location"); strings.Contains(loc, "err=") {
			t.Fatalf("POST /delete (dir) redirected with error: %q", loc)
		}

		// Wait for Kavita to prune the deleted series while retaining KeeperSeries
		waitForSeriesState(t, ctx, baseURL, jwtToken, seriesName, false, 45*time.Second)
		waitForSeriesState(t, ctx, baseURL, jwtToken, keeperSeries, true, 10*time.Second)
	})
}

func startKavitaContainer(t *testing.T, ctx context.Context, booksDir string) string {
	t.Helper()

	imageName := strings.TrimSpace(os.Getenv("KAVITA_TEST_IMAGE"))
	if imageName == "" {
		imageName = defaultKavitaImage
	}

	absBooks, err := filepath.Abs(booksDir)
	if err != nil {
		t.Fatalf("abs booksDir: %v", err)
	}

	ctr, err := testcontainers.Run(
		ctx,
		imageName,
		testcontainers.WithExposedPorts("5000/tcp"),
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.Binds = append(hc.Binds, absBooks+":/books")
		}),
		testcontainers.WithWaitStrategy(
			wait.ForHTTP("/").
				WithPort("5000/tcp").
				WithStartupTimeout(2*time.Minute),
		),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start kavita container (%s): %v", imageName, err)
	}

	endpoint, err := ctr.Endpoint(ctx, "http")
	if err != nil {
		t.Fatalf("get kavita container endpoint: %v", err)
	}
	return endpoint
}

func bootstrapKavita(t *testing.T, ctx context.Context, baseURL string) (jwtToken, apiKey string, libraryID int) {
	t.Helper()

	httpClient := &http.Client{Timeout: 15 * time.Second}

	// 1. Register the initial admin account on the fresh Kavita instance.
	regPayload := map[string]string{
		"username": "kavitaadmin",
		"email":    "admin@example.com",
		"password": "KavitaTestPassword123!",
	}
	regBody := doKavitaJSON(t, ctx, httpClient, http.MethodPost, baseURL+"/api/Account/register", "", regPayload)

	var userResp struct {
		Token  string `json:"token"`
		APIKey string `json:"apiKey"`
	}
	if err := json.Unmarshal(regBody, &userResp); err != nil {
		t.Fatalf("decode /api/Account/register response: %v (body=%s)", err, string(regBody))
	}
	if userResp.Token == "" {
		t.Fatalf("empty JWT token in /api/Account/register response: %s", string(regBody))
	}
	jwtToken = userResp.Token
	apiKey = userResp.APIKey

	// 2. If Kavita uses named Auth Keys rather than a legacy inline apiKey, fetch or create one.
	if apiKey == "" {
		apiKey = createOrFetchKavitaAuthKey(t, ctx, httpClient, baseURL, jwtToken)
	}

	// 3. Create a Manga library backed by /books/Manga.
	createLibPayload := map[string]any{
		"name":                            "TestManga",
		"type":                            0, // Manga
		"folders":                         []string{"/books/Manga"},
		"folderWatching":                  false,
		"includeInDashboard":              true,
		"includeInRecommended":            true,
		"includeInSearch":                 true,
		"manageCollections":               true,
		"manageReadingLists":              true,
		"allowScrobbling":                 false,
		"collapseSeriesRelationships":     false,
		"fileGroupTypes":                  []int{1, 2, 3, 4},
		"excludePatterns":                 []string{},
		"allowMetadataMatching":           false,
		"enableMetadata":                  false,
		"metadataProvider":                3,
		"removePrefixForSortName":         false,
		"inheritWebLinksFromFirstChapter": false,
	}
	_ = doKavitaJSON(t, ctx, httpClient, http.MethodPost, baseURL+"/api/Library/create", jwtToken, createLibPayload)

	// 4. Query libraries to obtain the numeric ID of TestManga.
	libsBody := doKavitaJSON(t, ctx, httpClient, http.MethodGet, baseURL+"/api/Library/libraries", jwtToken, nil)
	var libs []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(libsBody, &libs); err != nil {
		t.Fatalf("decode /api/Library/libraries response: %v (body=%s)", err, string(libsBody))
	}
	for _, lib := range libs {
		if lib.Name == "TestManga" {
			libraryID = lib.ID
			break
		}
	}
	if libraryID == 0 {
		t.Fatalf("created library TestManga not found in /api/Library/libraries: %s", string(libsBody))
	}

	return jwtToken, apiKey, libraryID
}

func createOrFetchKavitaAuthKey(t *testing.T, ctx context.Context, httpClient *http.Client, baseURL, jwtToken string) string {
	t.Helper()

	payload := map[string]any{
		"name":       "integration-test",
		"keyLength":  16,
		"expiresUtc": nil,
	}
	body := doKavitaJSON(t, ctx, httpClient, http.MethodPost, baseURL+"/api/Account/create-auth-key", jwtToken, payload)

	var keyResp struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &keyResp); err == nil && keyResp.Key != "" {
		return keyResp.Key
	}

	// Fallback: response may be a raw JSON string or plain text key.
	var rawKey string
	if err := json.Unmarshal(body, &rawKey); err == nil && rawKey != "" {
		return rawKey
	}
	if trimmed := strings.TrimSpace(string(body)); trimmed != "" && !strings.HasPrefix(trimmed, "{") {
		return trimmed
	}

	t.Fatalf("could not extract auth key from /api/Account/create-auth-key response: %s", string(body))
	return ""
}

func waitForSeriesState(t *testing.T, ctx context.Context, baseURL, jwtToken, seriesName string, wantPresent bool, timeout time.Duration) {
	t.Helper()

	httpClient := &http.Client{Timeout: 10 * time.Second}
	deadline := time.Now().Add(timeout)

	var lastErr error
	for time.Now().Before(deadline) {
		found, err := seriesExistsInKavita(ctx, httpClient, baseURL, jwtToken, seriesName)
		if err == nil && found == wantPresent {
			return
		}
		lastErr = err

		select {
		case <-ctx.Done():
			t.Fatalf("context canceled while waiting for series %q (wantPresent=%v): %v", seriesName, wantPresent, ctx.Err())
		case <-time.After(1 * time.Second):
		}
	}

	t.Fatalf("timed out after %s waiting for series %q in Kavita (wantPresent=%v, lastErr=%v)", timeout, seriesName, wantPresent, lastErr)
}

func seriesExistsInKavita(ctx context.Context, httpClient *http.Client, baseURL, jwtToken, seriesName string) (bool, error) {
	searchURL := fmt.Sprintf("%s/api/Search/search?queryString=%s", baseURL, url.QueryEscape(seriesName))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, http.NoBody)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+jwtToken)

	resp, err := httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return false, fmt.Errorf("search returned HTTP %d: %s", resp.StatusCode, string(raw))
	}

	var result struct {
		Series []struct {
			Name string `json:"name"`
		} `json:"series"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return false, fmt.Errorf("decode search response: %w", err)
	}
	for _, s := range result.Series {
		if strings.EqualFold(s.Name, seriesName) {
			return true, nil
		}
	}
	return false, nil
}

func doKavitaJSON(t *testing.T, ctx context.Context, httpClient *http.Client, method, endpoint, jwtToken string, payload any) []byte {
	t.Helper()

	var bodyReader io.Reader = http.NoBody
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload for %s %s: %v", method, endpoint, err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		t.Fatalf("build request %s %s: %v", method, endpoint, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if jwtToken != "" {
		req.Header.Set("Authorization", "Bearer "+jwtToken)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("execute request %s %s: %v", method, endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		t.Fatalf("read response %s %s: %v", method, endpoint, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("%s %s returned HTTP %d: %s", method, endpoint, resp.StatusCode, string(respBody))
	}
	return respBody
}

func buildSampleCBZ(t *testing.T) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("encode sample png: %v", err)
	}

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f, err := zw.Create("page01.png")
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	if _, err := f.Write(pngBuf.Bytes()); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}

	return zipBuf.Bytes()
}
