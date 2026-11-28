package main

import (
	"bytes"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-playground/form/v4"

	"csjhuang.net/kavita-upload-manager/internal/config"
	"csjhuang.net/kavita-upload-manager/internal/kavita"
	"csjhuang.net/kavita-upload-manager/internal/storage"
)

func newTestApp(t *testing.T, cfgMod func(*config.Config)) *application {
	t.Helper()

	root := t.TempDir()
	cfg := config.Config{
		Port:              "8080",
		RepoDir:           root,
		TempDir:           filepath.Join(root, ".uploads-tmp"),
		AllowedExtensions: []string{".epub", ".cbz", ".pdf"},
	}
	if cfgMod != nil {
		cfgMod(&cfg)
	}

	store, err := storage.New(cfg.RepoDir, cfg.TempDir, cfg.AllowedExtensions, cfg.AllowAllExtensions, cfg.MaxFileSizeBytes)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}

	cache, err := newTemplateCache()
	if err != nil {
		t.Fatalf("newTemplateCache: %v", err)
	}

	logger := slog.New(slog.DiscardHandler)
	return &application{
		logger:        logger,
		config:        cfg,
		storage:       store,
		kavita:        kavita.New(cfg.KavitaURL, cfg.KavitaAPIKey, cfg.KavitaLibraryID, logger),
		templateCache: cache,
		formDecoder:   form.NewDecoder(),
	}
}

func TestDashboardAndStaticAssets(t *testing.T) {
	app := newTestApp(t, nil)
	handler := app.routes()

	// Seed a book so listing renders it
	if _, err := app.storage.SaveStream("", "Dune.epub", strings.NewReader("epub-bytes"), false); err != nil {
		t.Fatal(err)
	}

	// Dashboard HTML
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Kavita Upload Manager") || !strings.Contains(body, "Dune.epub") {
		t.Errorf("dashboard missing expected content: %s", body)
	}
	if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing X-Content-Type-Options header")
	}

	// Embedded static CSS
	req = httptest.NewRequest(http.MethodGet, "/static/css/main.css", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "--accent") {
		t.Fatalf("GET /static/css/main.css failed: status=%d", rr.Code)
	}
}

func TestBasicAuthProtectsDashboardButLeavesHealthzOpen(t *testing.T) {
	app := newTestApp(t, func(c *config.Config) {
		c.AdminUser = "admin"
		c.AdminPass = "secret"
	})
	handler := app.routes()

	// /healthz remains accessible without credentials
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", rr.Code)
	}

	// Dashboard without auth -> 401
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET / status = %d, want 401", rr.Code)
	}
	if rr.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("expected WWW-Authenticate header on 401")
	}

	// Dashboard with wrong auth -> 401
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetBasicAuth("admin", "wrong")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong credentials GET / status = %d, want 401", rr.Code)
	}

	// Dashboard with valid auth -> 200
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetBasicAuth("admin", "secret")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("valid credentials GET / status = %d, want 200", rr.Code)
	}
}

func TestStreamingMultipartUploadAndKavitaScan(t *testing.T) {
	var scanHits atomic.Int32
	kavitaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/Library/scan-all" {
			scanHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer kavitaSrv.Close()

	app := newTestApp(t, func(c *config.Config) {
		c.KavitaURL = kavitaSrv.URL
		c.KavitaAPIKey = "test-key"
	})
	handler := app.routes()

	// Create subfolder first
	formVals := url.Values{"dir": {""}, "name": {"Manga"}}
	req := httptest.NewRequest(http.MethodPost, "/mkdir", strings.NewReader(formVals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("POST /mkdir status = %d, want 303", rr.Code)
	}

	// Stream multipart body with io.Pipe containing 1 valid book + 1 disallowed file
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		defer func() { _ = pw.Close() }()
		_ = mw.WriteField("overwrite", "1")

		p1, err := mw.CreateFormFile("files", "Vol01.cbz")
		if err == nil {
			_, _ = p1.Write(bytes.Repeat([]byte("Z"), 64*1024))
		}
		p2, err := mw.CreateFormFile("files", "readme.txt")
		if err == nil {
			_, _ = p2.Write([]byte("not a book"))
		}
		_ = mw.Close()
	}()

	req = httptest.NewRequest(http.MethodPost, "/upload?dir=Manga", pr)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("POST /upload status = %d, want 303 (body=%s)", rr.Code, rr.Body.String())
	}
	loc := rr.Header().Get("Location")
	if !strings.Contains(loc, "Vol01.cbz") || !strings.Contains(loc, "readme.txt") {
		t.Errorf("unexpected redirect location: %q", loc)
	}

	// Verify saved book exists on disk and temp dir is clean
	savedPath := filepath.Join(app.storage.RootDir(), "Manga", "Vol01.cbz")
	fi, err := os.Stat(savedPath)
	if err != nil || fi.Size() != 64*1024 {
		t.Fatalf("expected Vol01.cbz (65536 bytes), got stat=(%v, %v)", fi, err)
	}
	tmpEntries, err := os.ReadDir(app.storage.TempDir())
	if err != nil || len(tmpEntries) != 0 {
		t.Errorf("expected empty temp dir, got %d files (err=%v)", len(tmpEntries), err)
	}

	// Delete uploaded book
	delVals := url.Values{"dir": {"Manga"}, "target": {"Manga/Vol01.cbz"}}
	req = httptest.NewRequest(http.MethodPost, "/delete", strings.NewReader(delVals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("POST /delete status = %d, want 303", rr.Code)
	}
	if _, err := os.Stat(savedPath); !os.IsNotExist(err) {
		t.Errorf("expected Vol01.cbz to be deleted, stat err=%v", err)
	}

	// Manual scan button
	scanVals := url.Values{"dir": {"Manga"}}
	req = httptest.NewRequest(http.MethodPost, "/scan", strings.NewReader(scanVals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("POST /scan status = %d, want 303", rr.Code)
	}
	if scanHits.Load() < 1 {
		t.Errorf("expected Kavita scan endpoint to be called")
	}
}

func TestRecoverPanicMiddleware(t *testing.T) {
	app := newTestApp(t, nil)
	h := app.recoverPanic(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rr.Code)
	}
	if rr.Header().Get("Connection") != "close" {
		t.Errorf("expected Connection: close header")
	}
}

func TestRenameAndMoveHandlers(t *testing.T) {
	app := newTestApp(t, nil)
	handler := app.routes()

	if _, err := app.storage.CreateDir("", "SeriesA"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.storage.SaveStream("", "draft.epub", strings.NewReader("epub"), false); err != nil {
		t.Fatal(err)
	}

	// Rename book
	vals := url.Values{
		"dir":      {""},
		"target":   {"draft.epub"},
		"new_name": {"final.epub"},
	}
	req := httptest.NewRequest(http.MethodPost, "/rename", strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("POST /rename status = %d, want 303", rr.Code)
	}
	if _, err := os.Stat(filepath.Join(app.storage.RootDir(), "final.epub")); err != nil {
		t.Fatalf("expected final.epub on disk: %v", err)
	}

	// Move book into SeriesA
	moveVals := url.Values{
		"dir":    {""},
		"source": {"final.epub"},
		"dest":   {"SeriesA"},
	}
	req = httptest.NewRequest(http.MethodPost, "/move", strings.NewReader(moveVals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("POST /move status = %d, want 303", rr.Code)
	}
	if _, err := os.Stat(filepath.Join(app.storage.RootDir(), "SeriesA", "final.epub")); err != nil {
		t.Fatalf("expected SeriesA/final.epub on disk: %v", err)
	}

	// Moving folder into itself redirects with error flash
	badMove := url.Values{
		"dir":    {""},
		"source": {"SeriesA"},
		"dest":   {"SeriesA"},
	}
	req = httptest.NewRequest(http.MethodPost, "/move", strings.NewReader(badMove.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther || !strings.Contains(rr.Header().Get("Location"), "err=") {
		t.Fatalf("expected redirect with err flash, got status=%d loc=%q", rr.Code, rr.Header().Get("Location"))
	}

	// Root dashboard must NOT render a ".." parent row
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if strings.Contains(rr.Body.String(), `class="parent-row"`) {
		t.Errorf("root dashboard should not render a .. parent row")
	}

	// Subfolder dashboard MUST render a ".." parent row targeting root ("")
	req = httptest.NewRequest(http.MethodGet, "/?dir=SeriesA", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if !strings.Contains(rr.Body.String(), `class="parent-row" data-drop-dir=""`) {
		t.Errorf("subfolder dashboard missing .. parent drop row targeting root")
	}

	// Nested subfolder links must be single-encoded (test1%2Ftest, never test1%252Ftest)
	if _, err := app.storage.CreateDir("", "test1"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.storage.CreateDir("test1", "test"); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/?dir=test1", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /?dir=test1 status = %d, want 200", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "%252F") {
		t.Errorf("detected double-encoded URL in nested folder link: %s", rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `href="/?dir=test1%2ftest"`) && !strings.Contains(rr.Body.String(), `href="/?dir=test1%2Ftest"`) {
		t.Errorf("expected properly encoded nested folder link in HTML")
	}
	req = httptest.NewRequest(http.MethodGet, "/?dir=test1%2Ftest", nil)
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /?dir=test1%%2Ftest status = %d, want 200", rr.Code)
	}

	// Moving above REPO_DIR via dest=".." must be rejected
	escapeMove := url.Values{
		"dir":    {""},
		"source": {"SeriesA/final.epub"},
		"dest":   {".."},
	}
	req = httptest.NewRequest(http.MethodPost, "/move", strings.NewReader(escapeMove.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther || !strings.Contains(rr.Header().Get("Location"), "err=") {
		t.Fatalf("expected error flash when moving to .., got status=%d loc=%q", rr.Code, rr.Header().Get("Location"))
	}
	if _, err := os.Stat(filepath.Join(app.storage.RootDir(), "SeriesA", "final.epub")); err != nil {
		t.Fatalf("book should remain in SeriesA after rejected escape move: %v", err)
	}
}
