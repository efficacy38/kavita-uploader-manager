package main

import (
	"net/http"

	"github.com/justinas/alice"

	"csjhuang.net/kavita-upload-manager/assets"
)

func (app *application) routes() http.Handler {
	mux := http.NewServeMux()

	mux.Handle("GET /static/", http.FileServerFS(assets.Files))
	mux.HandleFunc("GET /healthz", app.healthz)

	protected := alice.New(app.basicAuth)

	mux.Handle("GET /{$}", protected.ThenFunc(app.dashboard))
	mux.Handle("POST /upload", protected.ThenFunc(app.uploadBooks))
	mux.Handle("POST /mkdir", protected.ThenFunc(app.createDir))
	mux.Handle("POST /rename", protected.ThenFunc(app.renameEntry))
	mux.Handle("POST /move", protected.ThenFunc(app.moveEntry))
	mux.Handle("POST /delete", protected.ThenFunc(app.deleteEntry))
	mux.Handle("POST /scan", protected.ThenFunc(app.triggerScan))

	standard := alice.New(app.recoverPanic, app.logRequest, commonHeaders)
	return standard.Then(mux)
}
