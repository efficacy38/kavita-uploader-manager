# Kavita Upload Manager

A lightweight Go + `html/template` web dashboard for uploading and managing books in a [Kavita](https://www.kavitareader.com/) repository directory.

## Features

- **Zero-RAM-buffering streaming uploads**: Uses Go's `r.MultipartReader()` to stream `multipart/form-data` uploads directly to a disk staging directory (`<REPO_DIR>/.uploads-tmp`) with a fixed 32 KiB buffer before atomically moving files into place.
- **Single self-contained binary**: All HTML templates (`base`, `pages`, `partial`) and static assets (`css`, `img`, `js`) are embedded via `assets/efs.go` (`//go:embed`).
- **Admin dashboard**:
  - Multi-file book upload (with optional overwrite toggle and live progress bar; works 100% without JavaScript).
  - Browse and create library/series subdirectories matching Kavita's folder structure, with breadcrumbs and `..` parent navigation.
  - Inline rename for books and folders, plus drag-and-drop move onto subfolders, `..`, or breadcrumbs (protected from escaping `REPO_DIR`).
  - List books and folders with size and upload date, sortable by name or upload date.
  - Delete books or empty subdirectories safely (protected against path traversal and symlink escapes).
- **Optional HTTP Basic Auth**: Protect the dashboard with `ADMIN_USER` / `ADMIN_PASS` while keeping `/healthz` open for healthchecks.
- **Optional Kavita API scan trigger**: Automatically triggers a Kavita library scan after upload/delete (plus a manual **Scan Kavita Now** button). Supports both modern `x-api-key` auth and legacy `/api/Plugin/authenticate` JWT fallback.

## Project Structure

```text
.
├── assets/
│   ├── efs.go
│   ├── html/
│   │   ├── base.tmpl.html
│   │   ├── pages/
│   │   └── partial/
│   └── static/
│       ├── css/
│       ├── img/
│       └── js/
├── cmd/web/                # application struct, routes (alice), handlers, templates
├── internal/
│   ├── config/             # environment configuration
│   ├── kavita/             # optional Kavita REST API client
│   └── storage/            # path-safe disk-buffered streaming storage
├── Dockerfile
├── docker-compose.yml
└── .env.example
```

## Configuration

Copy `.env.example` or set environment variables directly:

| Variable | Default | Description |
|---|---|---|
| `PORT` | `8080` | HTTP listen port |
| `REPO_DIR` | `./books` | Root directory of Kavita's book repository |
| `TEMP_DIR` | `<REPO_DIR>/.uploads-tmp` | Disk staging directory for streaming uploads |
| `ALLOWED_EXTENSIONS` | `.epub,.pdf,.cbz,.cbr,.cb7,.cbt,.zip` | Allowed file extensions (`*` allows all) |
| `MAX_FILE_SIZE_MB` | `0` | Max size per uploaded file in MB (`0` = unlimited) |
| `ADMIN_USER` / `ADMIN_PASS` | *(empty)* | Enable HTTP Basic Auth when both are set |
| `KAVITA_URL` | *(empty)* | Kavita server URL (e.g. `http://kavita:5000`) |
| `KAVITA_API_KEY` | *(empty)* | Kavita User Auth Key (*User Settings -> Manage Auth Keys*) |
| `KAVITA_LIBRARY_ID` | *(empty)* | Specific library ID to scan (scans all libraries if omitted) |

## Local Development

Using the included Nix flake dev shell (which provides `go`, `gotools`, `golangci-lint`, `just`, and `entr`):

```bash
nix develop
just run          # run the server (defaults REPO_DIR=./tmp-books)
just watch        # auto-restart on Go/template/static asset changes via entr
```

Format, lint, build, and test:

```bash
just fmt          # gofmt + goimports
just lint         # go vet + golangci-lint
just short-test   # fast unit & handler tests (skips Docker-backed Kavita integration tests)
just test         # full test suite including Kavita integration tests via testcontainers-go
just build        # build ./bin/kavita-upload-manager
```

## Nix Flake & NixOS Module

Build, run, or verify directly with Nix flakes:

```bash
nix build                                                 # builds ./result/bin/kavita-upload-manager and runs Go unit/handler tests
REPO_DIR=./tmp-books nix run                              # runs kavita-upload-manager directly
nix build .#checks.x86_64-linux.nixos-integration -L      # runs the end-to-end NixOS VM integration test with Kavita
nix flake check                                           # verifies flake outputs, package tests, and NixOS integration test
```

### NixOS Service Module

Import `nixosModules.default` in your NixOS configuration. Enable `kavita.enable = true` to also run a self-bootstrapped `kavita.service` that shares `/srv/kavita` and `kavita:kavita` without touching `/var/lib/kavita/config/appsettings.json`:

```nix
{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    kavita-uploader-manager.url = "github:<owner>/kavita-uploader-manager";
  };

  outputs = { nixpkgs, kavita-uploader-manager, ... }: {
    nixosConfigurations.my-host = nixpkgs.lib.nixosSystem {
      system = "x86_64-linux";
      modules = [
        kavita-uploader-manager.nixosModules.default
        {
          services.kavita-upload-manager = {
            enable = true;
            port = 8080;
            repoDir = "/srv/kavita";

            # Optional HTTP Basic Auth (secret loaded via systemd LoadCredential)
            adminUser = "admin";
            adminPasswordFile = "/run/secrets/kavita-upload-manager-pass";

            # Optional Kavita API scan trigger (secret loaded via systemd LoadCredential)
            kavitaApiKeyFile = "/run/secrets/kavita-api-key";

            # Optional self-bootstrapped Kavita server (does not overwrite appsettings.json)
            kavita.enable = true;
          };
        }
      ];
    };
  };
}
```

## Docker Deployment

```bash
docker compose up -d --build
```

The upload manager will be available at `http://localhost:8080` and shares `./data/books` with Kavita.
