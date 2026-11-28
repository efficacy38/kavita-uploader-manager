package main

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"path/filepath"
	"time"

	"csjhuang.net/kavita-upload-manager/assets"
	"csjhuang.net/kavita-upload-manager/internal/storage"
)

// Breadcrumb represents a clickable path segment in the dashboard navigation bar.
type Breadcrumb struct {
	Name string
	Path string
}

// templateData carries all view state passed to HTML templates.
type templateData struct {
	CurrentDir       string
	ParentDir        string
	HasParent        bool
	Breadcrumbs      []Breadcrumb
	Entries          []storage.Entry
	FolderCount      int
	FileCount        int
	TotalSize        int64
	SortBy           string
	Order            string
	FlashMsg         string
	FlashErr         string
	AllowedExtsLabel string
	AcceptAttr       string
	MaxFileSizeMB    int64
	KavitaEnabled    bool
}

var templateFuncs = template.FuncMap{
	"humanSize":  humanSize,
	"formatDate": formatDate,
	"nextOrder":  nextOrder,
	"sortArrow":  sortArrow,
}

func newTemplateCache() (map[string]*template.Template, error) {
	cache := map[string]*template.Template{}

	pages, err := fs.Glob(assets.Files, "html/pages/*.tmpl.html")
	if err != nil {
		return nil, err
	}

	for _, page := range pages {
		name := filepath.Base(page)

		patterns := []string{
			"html/base.tmpl.html",
			"html/partial/*.tmpl.html",
			page,
		}

		ts, err := template.New(name).Funcs(templateFuncs).ParseFS(assets.Files, patterns...)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", name, err)
		}

		cache[name] = ts
	}

	return cache, nil
}

func (app *application) render(w http.ResponseWriter, r *http.Request, status int, page string, data templateData) {
	ts, ok := app.templateCache[page]
	if !ok {
		app.serverError(w, r, fmt.Errorf("template %q does not exist", page))
		return
	}

	var buf bytes.Buffer
	if err := ts.ExecuteTemplate(&buf, "base", data); err != nil {
		app.serverError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func humanSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(size)/float64(div), "KMGTPE"[exp])
}

func formatDate(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func nextOrder(col, curSort, curOrder string) string {
	if col == curSort {
		if curOrder == "asc" {
			return "desc"
		}
		return "asc"
	}
	if col == "name" {
		return "asc"
	}
	return "desc"
}

func sortArrow(col, curSort, curOrder string) string {
	if col != curSort {
		return ""
	}
	if curOrder == "asc" {
		return "↑"
	}
	return "↓"
}
