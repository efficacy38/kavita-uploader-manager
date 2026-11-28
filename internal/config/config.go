package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const DefaultAllowedExtensions = ".epub,.pdf,.cbz,.cbr,.cb7,.cbt,.zip"

// Config holds all runtime configuration loaded from environment variables.
type Config struct {
	Port               string
	RepoDir            string
	TempDir            string
	AllowedExtensions  []string
	AllowAllExtensions bool
	MaxFileSizeMB      int64
	MaxFileSizeBytes   int64
	AdminUser          string
	AdminPass          string
	KavitaURL          string
	KavitaAPIKey       string
	KavitaLibraryID    int
}

// Addr returns the HTTP listen address (e.g., ":8080").
func (c Config) Addr() string {
	return ":" + c.Port
}

// AuthEnabled reports whether Basic Auth is configured.
func (c Config) AuthEnabled() bool {
	return c.AdminUser != "" && c.AdminPass != ""
}

// KavitaEnabled reports whether Kavita API scan integration is configured.
func (c Config) KavitaEnabled() bool {
	return c.KavitaURL != "" && c.KavitaAPIKey != ""
}

// Load reads configuration from the process environment using os.LookupEnv.
func Load() (Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LoadFrom reads and validates configuration using the provided lookup function.
func LoadFrom(lookup func(string) (string, bool)) (Config, error) {
	get := func(key, fallback string) string {
		if v, ok := lookup(key); ok {
			v = strings.TrimSpace(v)
			if v != "" {
				return v
			}
		}
		return fallback
	}

	port := strings.TrimPrefix(get("PORT", "8080"), ":")
	if port == "" {
		return Config{}, errors.New("PORT cannot be empty")
	}

	repoRaw := get("REPO_DIR", "./books")
	repoDir, err := filepath.Abs(repoRaw)
	if err != nil {
		return Config{}, fmt.Errorf("resolve REPO_DIR: %w", err)
	}

	tempRaw := get("TEMP_DIR", filepath.Join(repoDir, ".uploads-tmp"))
	tempDir, err := filepath.Abs(tempRaw)
	if err != nil {
		return Config{}, fmt.Errorf("resolve TEMP_DIR: %w", err)
	}

	extRaw := get("ALLOWED_EXTENSIONS", DefaultAllowedExtensions)
	exts, allowAll := parseExtensions(extRaw)

	var maxSizeMB int64
	if raw := get("MAX_FILE_SIZE_MB", "0"); raw != "0" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("invalid MAX_FILE_SIZE_MB %q: must be a non-negative integer", raw)
		}
		maxSizeMB = n
	}

	adminUser := get("ADMIN_USER", "")
	adminPass := get("ADMIN_PASS", "")
	if (adminUser == "") != (adminPass == "") {
		return Config{}, errors.New("ADMIN_USER and ADMIN_PASS must both be set when enabling authentication")
	}

	kavitaURL := strings.TrimRight(get("KAVITA_URL", ""), "/")
	kavitaKey := get("KAVITA_API_KEY", "")
	var kavitaLibID int
	if raw := get("KAVITA_LIBRARY_ID", ""); raw != "" {
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 {
			return Config{}, fmt.Errorf("invalid KAVITA_LIBRARY_ID %q: must be a positive integer", raw)
		}
		kavitaLibID = id
	}

	return Config{
		Port:               port,
		RepoDir:            repoDir,
		TempDir:            tempDir,
		AllowedExtensions:  exts,
		AllowAllExtensions: allowAll,
		MaxFileSizeMB:      maxSizeMB,
		MaxFileSizeBytes:   maxSizeMB * 1024 * 1024,
		AdminUser:          adminUser,
		AdminPass:          adminPass,
		KavitaURL:          kavitaURL,
		KavitaAPIKey:       kavitaKey,
		KavitaLibraryID:    kavitaLibID,
	}, nil
}

func parseExtensions(raw string) ([]string, bool) {
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	var out []string
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if p == "*" {
			return nil, true
		}
		if !strings.HasPrefix(p, ".") {
			p = "." + p
		}
		if _, exists := seen[p]; exists {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out, false
}
