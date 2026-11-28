package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"csjhuang.net/kavita-upload-manager/internal/storage"
)

type mkdirForm struct {
	Dir  string `form:"dir"`
	Name string `form:"name"`
}

type deleteForm struct {
	Dir    string `form:"dir"`
	Target string `form:"target"`
}

type renameForm struct {
	Dir     string `form:"dir"`
	Target  string `form:"target"`
	NewName string `form:"new_name"`
}

type moveForm struct {
	Dir    string `form:"dir"`
	Source string `form:"source"`
	Dest   string `form:"dest"`
}

type scanForm struct {
	Dir string `form:"dir"`
}

func (app *application) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func (app *application) dashboard(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dir := strings.TrimSpace(q.Get("dir"))
	sortBy := q.Get("sort")
	if sortBy != "name" && sortBy != "date" {
		sortBy = "date"
	}
	order := q.Get("order")
	if order != "asc" && order != "desc" {
		if sortBy == "name" {
			order = "asc"
		} else {
			order = "desc"
		}
	}

	entries, err := app.storage.List(dir, sortBy, order)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrInvalidPath) || errors.Is(err, storage.ErrProtectedPath) {
			app.redirectWithFlash(w, r, "", "", "Requested folder is invalid or no longer exists.")
			return
		}
		app.serverError(w, r, err)
		return
	}

	var folderCount, fileCount int
	var totalSize int64
	for _, e := range entries {
		if e.IsDir {
			folderCount++
		} else {
			fileCount++
			totalSize += e.Size
		}
	}

	allowedLabel := "All files (*)"
	acceptAttr := ""
	if !app.config.AllowAllExtensions {
		allowedLabel = strings.Join(app.config.AllowedExtensions, ", ")
		acceptAttr = strings.Join(app.config.AllowedExtensions, ",")
	}

	cleanDir := strings.Trim(dir, "/")
	if cleanDir == "." {
		cleanDir = ""
	}
	var parentDir string
	hasParent := cleanDir != ""
	if hasParent {
		parentDir = path.Dir(cleanDir)
		if parentDir == "." {
			parentDir = ""
		}
	}

	data := templateData{
		CurrentDir:       cleanDir,
		ParentDir:        parentDir,
		HasParent:        hasParent,
		Breadcrumbs:      buildBreadcrumbs(cleanDir),
		Entries:          entries,
		FolderCount:      folderCount,
		FileCount:        fileCount,
		TotalSize:        totalSize,
		SortBy:           sortBy,
		Order:            order,
		FlashMsg:         q.Get("msg"),
		FlashErr:         q.Get("err"),
		AllowedExtsLabel: allowedLabel,
		AcceptAttr:       acceptAttr,
		MaxFileSizeMB:    app.config.MaxFileSizeMB,
		KavitaEnabled:    app.kavita.Enabled(),
	}

	app.render(w, r, http.StatusOK, "dashboard.tmpl.html", data)
}

// uploadBooks streams multipart/form-data parts directly to disk via r.MultipartReader
// without buffering uploaded books in RAM.
func (app *application) uploadBooks(w http.ResponseWriter, r *http.Request) {
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if _, err := app.storage.ResolveSafePath(dir); err != nil {
		app.clientError(w, http.StatusBadRequest, "invalid target directory")
		return
	}

	overwrite := r.URL.Query().Get("overwrite") == "1"

	mr, err := r.MultipartReader()
	if err != nil {
		app.clientError(w, http.StatusBadRequest, "expected multipart/form-data upload")
		return
	}

	var uploaded []string
	var uploadErrors []string

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			app.logger.Warn("multipart stream read error", "error", err)
			uploadErrors = append(uploadErrors, fmt.Sprintf("upload stream interrupted: %v", err))
			break
		}

		// Handle small non-file form fields (such as the overwrite checkbox).
		if part.FileName() == "" {
			if part.FormName() == "overwrite" {
				raw, _ := io.ReadAll(io.LimitReader(part, 1024))
				val := strings.ToLower(strings.TrimSpace(string(raw)))
				overwrite = val == "1" || val == "true" || val == "on"
			}
			_ = part.Close()
			continue
		}

		filename := part.FileName()
		entry, saveErr := app.storage.SaveStream(dir, filename, part, overwrite)
		_ = part.Close()

		if saveErr != nil {
			uploadErrors = append(uploadErrors, describeStorageError(filename, saveErr))
			continue
		}
		uploaded = append(uploaded, entry.Name)
	}

	if len(uploaded) == 0 && len(uploadErrors) == 0 {
		app.redirectWithFlash(w, r, dir, "", "No files were selected for upload.")
		return
	}

	var msg string
	if len(uploaded) > 0 {
		app.kavita.TriggerScanAsync()
		if len(uploaded) == 1 {
			msg = fmt.Sprintf("Uploaded %q.", uploaded[0])
		} else {
			msg = fmt.Sprintf("Uploaded %d books: %s.", len(uploaded), strings.Join(uploaded, ", "))
		}
	}

	errMsg := strings.Join(uploadErrors, " | ")
	app.redirectWithFlash(w, r, dir, msg, errMsg)
}

func (app *application) createDir(w http.ResponseWriter, r *http.Request) {
	var f mkdirForm
	if err := app.decodePostForm(w, r, &f); err != nil {
		app.clientError(w, http.StatusBadRequest, "invalid form submission")
		return
	}

	dir := strings.TrimSpace(f.Dir)
	created, err := app.storage.CreateDir(dir, f.Name)
	if err != nil {
		app.redirectWithFlash(w, r, dir, "", describeStorageError(f.Name, err))
		return
	}

	app.redirectWithFlash(w, r, dir, fmt.Sprintf("Created folder %q.", created), "")
}

func (app *application) deleteEntry(w http.ResponseWriter, r *http.Request) {
	var f deleteForm
	if err := app.decodePostForm(w, r, &f); err != nil {
		app.clientError(w, http.StatusBadRequest, "invalid form submission")
		return
	}

	dir := strings.TrimSpace(f.Dir)
	target := strings.TrimSpace(f.Target)
	if err := app.storage.Delete(target); err != nil {
		app.redirectWithFlash(w, r, dir, "", describeStorageError(target, err))
		return
	}

	app.kavita.TriggerScanAsync()
	app.redirectWithFlash(w, r, dir, fmt.Sprintf("Deleted %q.", target), "")
}

func (app *application) renameEntry(w http.ResponseWriter, r *http.Request) {
	var f renameForm
	if err := app.decodePostForm(w, r, &f); err != nil {
		app.clientError(w, http.StatusBadRequest, "invalid form submission")
		return
	}

	dir := strings.TrimSpace(f.Dir)
	target := strings.TrimSpace(f.Target)
	newName := strings.TrimSpace(f.NewName)

	renamed, err := app.storage.Rename(target, newName)
	if err != nil {
		app.redirectWithFlash(w, r, dir, "", describeStorageError(target, err))
		return
	}

	app.kavita.TriggerScanAsync()
	app.redirectWithFlash(w, r, dir, fmt.Sprintf("Renamed %q to %q.", target, renamed), "")
}

func (app *application) moveEntry(w http.ResponseWriter, r *http.Request) {
	var f moveForm
	if err := app.decodePostForm(w, r, &f); err != nil {
		app.clientError(w, http.StatusBadRequest, "invalid form submission")
		return
	}

	dir := strings.TrimSpace(f.Dir)
	source := strings.TrimSpace(f.Source)
	dest := strings.TrimSpace(f.Dest)

	moved, err := app.storage.Move(source, dest)
	if err != nil {
		app.redirectWithFlash(w, r, dir, "", describeStorageError(source, err))
		return
	}

	app.kavita.TriggerScanAsync()
	destLabel := "/" + dest
	if dest == "" {
		destLabel = "Root"
	}
	app.redirectWithFlash(w, r, dir, fmt.Sprintf("Moved %q to %s (%s).", source, destLabel, moved), "")
}

func (app *application) triggerScan(w http.ResponseWriter, r *http.Request) {
	var f scanForm
	if err := app.decodePostForm(w, r, &f); err != nil {
		app.clientError(w, http.StatusBadRequest, "invalid form submission")
		return
	}

	dir := strings.TrimSpace(f.Dir)
	if !app.kavita.Enabled() {
		app.redirectWithFlash(w, r, dir, "", "Kavita API integration is not configured.")
		return
	}

	if err := app.kavita.TriggerScan(r.Context()); err != nil {
		app.logger.Warn("manual kavita scan failed", "error", err)
		app.redirectWithFlash(w, r, dir, "", fmt.Sprintf("Kavita scan failed: %v", err))
		return
	}

	app.redirectWithFlash(w, r, dir, "Triggered Kavita library scan.", "")
}
