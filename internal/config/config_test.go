package config

import (
	"path/filepath"
	"slices"
	"testing"
)

func mapLookup(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

func TestLoadFromDefaults(t *testing.T) {
	cfg, err := LoadFrom(mapLookup(nil))
	if err != nil {
		t.Fatalf("LoadFrom defaults failed: %v", err)
	}

	if cfg.Port != "8080" || cfg.Addr() != ":8080" {
		t.Errorf("unexpected port/addr: %q / %q", cfg.Port, cfg.Addr())
	}
	if !filepath.IsAbs(cfg.RepoDir) {
		t.Errorf("RepoDir should be absolute, got %q", cfg.RepoDir)
	}
	wantTemp := filepath.Join(cfg.RepoDir, ".uploads-tmp")
	if cfg.TempDir != wantTemp {
		t.Errorf("TempDir = %q, want %q", cfg.TempDir, wantTemp)
	}
	if cfg.AllowAllExtensions {
		t.Errorf("AllowAllExtensions should default to false")
	}
	if !slices.Contains(cfg.AllowedExtensions, ".epub") || !slices.Contains(cfg.AllowedExtensions, ".cbz") {
		t.Errorf("AllowedExtensions missing defaults: %v", cfg.AllowedExtensions)
	}
	if cfg.AuthEnabled() {
		t.Errorf("AuthEnabled should default to false")
	}
	if cfg.KavitaEnabled() {
		t.Errorf("KavitaEnabled should default to false")
	}
}

func TestLoadFromCustomValues(t *testing.T) {
	env := map[string]string{
		"PORT":               ":9090",
		"REPO_DIR":           "/data/books",
		"TEMP_DIR":           "/data/tmp",
		"ALLOWED_EXTENSIONS": "EPUB, .pdf, epub, cbz",
		"MAX_FILE_SIZE_MB":   "512",
		"ADMIN_USER":         "admin",
		"ADMIN_PASS":         "s3cr3t",
		"KAVITA_URL":         "http://kavita:5000/",
		"KAVITA_API_KEY":     "key-123",
		"KAVITA_LIBRARY_ID":  "4",
	}

	cfg, err := LoadFrom(mapLookup(env))
	if err != nil {
		t.Fatalf("LoadFrom custom failed: %v", err)
	}

	if cfg.Port != "9090" {
		t.Errorf("Port = %q, want 9090", cfg.Port)
	}
	if cfg.RepoDir != "/data/books" || cfg.TempDir != "/data/tmp" {
		t.Errorf("unexpected dirs: repo=%q temp=%q", cfg.RepoDir, cfg.TempDir)
	}
	wantExts := []string{".epub", ".pdf", ".cbz"}
	if !slices.Equal(cfg.AllowedExtensions, wantExts) {
		t.Errorf("AllowedExtensions = %v, want %v", cfg.AllowedExtensions, wantExts)
	}
	if cfg.MaxFileSizeBytes != 512*1024*1024 {
		t.Errorf("MaxFileSizeBytes = %d, want %d", cfg.MaxFileSizeBytes, 512*1024*1024)
	}
	if !cfg.AuthEnabled() {
		t.Errorf("expected AuthEnabled = true")
	}
	if !cfg.KavitaEnabled() || cfg.KavitaURL != "http://kavita:5000" || cfg.KavitaLibraryID != 4 {
		t.Errorf("unexpected kavita config: %+v", cfg)
	}
}

func TestLoadFromWildcardExtensions(t *testing.T) {
	cfg, err := LoadFrom(mapLookup(map[string]string{
		"ALLOWED_EXTENSIONS": "*",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.AllowAllExtensions {
		t.Errorf("expected AllowAllExtensions = true")
	}
}

func TestLoadFromValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "negative max size",
			env:  map[string]string{"MAX_FILE_SIZE_MB": "-5"},
		},
		{
			name: "non-numeric max size",
			env:  map[string]string{"MAX_FILE_SIZE_MB": "abc"},
		},
		{
			name: "partial auth user only",
			env:  map[string]string{"ADMIN_USER": "admin"},
		},
		{
			name: "partial auth pass only",
			env:  map[string]string{"ADMIN_PASS": "secret"},
		},
		{
			name: "invalid kavita library id",
			env:  map[string]string{"KAVITA_LIBRARY_ID": "0"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadFrom(mapLookup(tc.env)); err == nil {
				t.Errorf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
