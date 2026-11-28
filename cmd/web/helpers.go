package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"strings"

	"github.com/go-playground/form/v4"

	"csjhuang.net/kavita-upload-manager/internal/storage"
)

const maxSmallFormBytes = 64 * 1024

func (app *application) serverError(w http.ResponseWriter, r *http.Request, err error) {
	app.logger.Error(err.Error(),
		"method", r.Method,
		"uri", r.URL.RequestURI(),
		"trace", string(debug.Stack()),
	)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func (app *application) clientError(w http.ResponseWriter, status int, msg string) {
	if msg == "" {
		msg = http.StatusText(status)
	}
	http.Error(w, msg, status)
}

// decodePostForm decodes small URL-encoded forms (never used for file uploads).
func (app *application) decodePostForm(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxSmallFormBytes)
	if err := r.ParseForm(); err != nil {
		return err
	}

	err := app.formDecoder.Decode(dst, r.PostForm)
	if err != nil {
		var invalidDecoderError *form.InvalidDecoderError
		if errors.As(err, &invalidDecoderError) {
			panic(err)
		}
		return err
	}
	return nil
}

func (app *application) redirectWithFlash(w http.ResponseWriter, r *http.Request, dir, msg, errMsg string) {
	q := url.Values{}
	if dir != "" {
		q.Set("dir", dir)
	}
	if msg != "" {
		q.Set("msg", msg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}

	target := "/"
	if encoded := q.Encode(); encoded != "" {
		target = "/?" + encoded
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func buildBreadcrumbs(relDir string) []Breadcrumb {
	relDir = strings.Trim(relDir, "/")
	if relDir == "" {
		return nil
	}

	parts := strings.Split(relDir, "/")
	crumbs := make([]Breadcrumb, 0, len(parts))
	acc := ""
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		if acc == "" {
			acc = seg
		} else {
			acc = path.Join(acc, seg)
		}
		crumbs = append(crumbs, Breadcrumb{
			Name: seg,
			Path: acc,
		})
	}
	return crumbs
}

func describeStorageError(name string, err error) string {
	switch {
	case errors.Is(err, storage.ErrDisallowedExtension):
		return fmt.Sprintf("%s: file extension not allowed", name)
	case errors.Is(err, storage.ErrAlreadyExists):
		return fmt.Sprintf("%s: already exists (enable overwrite to replace)", name)
	case errors.Is(err, storage.ErrFileTooLarge):
		return fmt.Sprintf("%s: exceeds maximum allowed file size", name)
	case errors.Is(err, storage.ErrInvalidName):
		return fmt.Sprintf("%s: invalid filename", name)
	case errors.Is(err, storage.ErrNotEmpty):
		return fmt.Sprintf("%s: folder is not empty", name)
	case errors.Is(err, storage.ErrNotFound):
		return fmt.Sprintf("%s: not found", name)
	case errors.Is(err, storage.ErrMoveIntoSelf):
		return fmt.Sprintf("%s: cannot move a folder into itself", name)
	case errors.Is(err, storage.ErrProtectedPath), errors.Is(err, storage.ErrInvalidPath):
		return fmt.Sprintf("%s: invalid or protected path", name)
	default:
		return fmt.Sprintf("%s: %v", name, err)
	}
}
