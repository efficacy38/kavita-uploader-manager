set dotenv-load := true

repo_dir := env_var_or_default("REPO_DIR", "./tmp-books")
module := "csjhuang.net/kavita-upload-manager"

# List available recipes
default:
    @just --list

# Run the web application once
run:
    REPO_DIR="{{repo_dir}}" go run ./cmd/web

# Build the self-contained server binary to bin/kavita-upload-manager
build:
    CGO_ENABLED=0 go build -o bin/kavita-upload-manager ./cmd/web

# Watch Go sources and embedded assets with entr and restart the app on changes
watch:
    #!/usr/bin/env bash
    set -euo pipefail
    while true; do
        status=0
        find cmd internal assets -type f \
            \( -name '*.go' -o -name '*.html' -o -name '*.css' -o -name '*.js' -o -name '*.svg' \) \
            | REPO_DIR="{{repo_dir}}" entr -dr go run ./cmd/web || status=$?
        # entr -d exits with status 2 when a new file is added to a watched directory
        if [ "$status" -ne 2 ]; then
            exit "$status"
        fi
    done

# Format Go source files with gofmt and goimports
fmt:
    gofmt -s -w .
    goimports -w -local {{module}} .

# Run Go static analysis and linters
lint:
    go vet ./...
    golangci-lint run ./...

# Run all tests including Kavita integration tests (requires Docker)
test:
    go test -v -race ./...

# Run fast unit and handler tests only (skips Kavita integration tests)
short-test:
    go test -short -v -race ./...
