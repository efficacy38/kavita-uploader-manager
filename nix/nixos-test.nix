{
  pkgs,
  self,
}:
let
  # Small stdlib-only Python helper executed inside the VM to drive HTTP
  # interactions with kavita-upload-manager and Kavita without complex shell
  # quoting in testScript.
  integrationHelper =
    pkgs.writers.writePython3 "kavita-nixos-test-helper"
      {
        flakeIgnore = [ "E501" ];
      }
      ''
        import base64
        import io
        import json
        import os
        import struct
        import sys
        import time
        import urllib.error
        import urllib.parse
        import urllib.request
        import zipfile
        import zlib

        UPLOAD_URL = "http://127.0.0.1:8080"
        KAVITA_URL = "http://127.0.0.1:5000"
        ADMIN_USER = "admin"
        ADMIN_PASS = "SuperSecretPass123!"
        SERIES_NAME = "NixOSTestSeries"
        BOOK_FILE = f"{SERIES_NAME} v01.cbz"


        class NoRedirect(urllib.request.HTTPRedirectHandler):
            def redirect_request(self, req, fp, code, msg, headers, newurl):
                return None


        NO_REDIRECT_OPENER = urllib.request.build_opener(NoRedirect)


        def basic_auth_header(user: str, password: str) -> str:
            token = base64.b64encode(f"{user}:{password}".encode()).decode()
            return f"Basic {token}"


        def http_request(
            url: str,
            method: str = "GET",
            data: bytes | None = None,
            headers: dict[str, str] | None = None,
            follow_redirects: bool = True,
        ) -> tuple[int, dict[str, str], bytes]:
            req = urllib.request.Request(url, data=data, headers=headers or {}, method=method)
            open_fn = urllib.request.urlopen if follow_redirects else NO_REDIRECT_OPENER.open
            try:
                with open_fn(req, timeout=20) as resp:
                    return resp.status, dict(resp.headers.items()), resp.read()
            except urllib.error.HTTPError as e:
                return e.code, dict(e.headers.items()), e.read()


        def build_sample_cbz() -> bytes:
            def png_chunk(chunk_type: bytes, data: bytes) -> bytes:
                crc = zlib.crc32(chunk_type + data) & 0xFFFFFFFF
                return struct.pack(">I", len(data)) + chunk_type + data + struct.pack(">I", crc)

            width, height = 16, 16
            raw_rows = b"".join(b"\x00" + (b"\x28\x78\xc8" * width) for _ in range(height))
            ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
            png_bytes = b"".join(
                [
                    b"\x89PNG\r\n\x1a\n",
                    png_chunk(b"IHDR", ihdr),
                    png_chunk(b"IDAT", zlib.compress(raw_rows)),
                    png_chunk(b"IEND", b""),
                ]
            )

            buf = io.BytesIO()
            with zipfile.ZipFile(buf, "w", compression=zipfile.ZIP_STORED) as zf:
                zf.writestr("page01.png", png_bytes)
            return buf.getvalue()


        def verify_auth_and_create_manga_dir() -> None:
            status, _, body = http_request(f"{UPLOAD_URL}/healthz")
            assert status == 200, f"GET /healthz failed: {status} {body!r}"

            status, _, _ = http_request(f"{UPLOAD_URL}/")
            assert status == 401, f"unauthenticated GET / expected 401, got {status}"

            auth = {"Authorization": basic_auth_header(ADMIN_USER, ADMIN_PASS)}
            status, _, body = http_request(f"{UPLOAD_URL}/", headers=auth)
            assert status == 200 and b"Kavita Upload Manager" in body, (
                f"authenticated GET / failed: {status}"
            )

            # Create /srv/kavita/Manga before registering Kavita library.
            form = urllib.parse.urlencode({"dir": "", "name": "Manga"}).encode()
            status, headers, body = http_request(
                f"{UPLOAD_URL}/mkdir",
                method="POST",
                data=form,
                headers={**auth, "Content-Type": "application/x-www-form-urlencoded"},
                follow_redirects=False,
            )
            assert status == 303 and "err=" not in headers.get("Location", ""), (
                f"POST /mkdir Manga failed: status={status} headers={headers} body={body!r}"
            )


        def bootstrap_kavita() -> None:
            # 1. Register initial admin account.
            reg_payload = json.dumps(
                {
                    "username": "kavitaadmin",
                    "email": "admin@example.com",
                    "password": "KavitaTestPassword123!",
                }
            ).encode()
            status, _, body = http_request(
                f"{KAVITA_URL}/api/Account/register",
                method="POST",
                data=reg_payload,
                headers={"Content-Type": "application/json"},
            )
            assert 200 <= status < 300, f"Kavita register failed: {status} {body!r}"
            reg = json.loads(body)
            jwt_token = reg.get("token", "")
            api_key = reg.get("apiKey", "")
            assert jwt_token, f"missing JWT token in register response: {reg}"

            auth_headers = {
                "Authorization": f"Bearer {jwt_token}",
                "Content-Type": "application/json",
            }

            # 2. Create a named Auth Key if inline apiKey is absent (modern Kavita).
            if not api_key:
                key_payload = json.dumps(
                    {"name": "nixos-test", "keyLength": 16, "expiresUtc": None}
                ).encode()
                status, _, body = http_request(
                    f"{KAVITA_URL}/api/Account/create-auth-key",
                    method="POST",
                    data=key_payload,
                    headers=auth_headers,
                )
                assert 200 <= status < 300, f"create-auth-key failed: {status} {body!r}"
                try:
                    parsed = json.loads(body)
                    api_key = parsed.get("key", "") if isinstance(parsed, dict) else str(parsed)
                except json.JSONDecodeError:
                    api_key = body.decode().strip()
            assert api_key, "failed to obtain Kavita API key"

            # 3. Create Manga library backed by /srv/kavita/Manga.
            lib_payload = json.dumps(
                {
                    "name": "TestManga",
                    "type": 0,
                    "folders": ["/srv/kavita/Manga"],
                    "folderWatching": False,
                    "includeInDashboard": True,
                    "includeInRecommended": True,
                    "includeInSearch": True,
                    "manageCollections": True,
                    "manageReadingLists": True,
                    "allowScrobbling": False,
                    "collapseSeriesRelationships": False,
                    "fileGroupTypes": [1, 2, 3, 4],
                    "excludePatterns": [],
                    "allowMetadataMatching": False,
                    "enableMetadata": False,
                    "metadataProvider": 3,
                    "removePrefixForSortName": False,
                    "inheritWebLinksFromFirstChapter": False,
                }
            ).encode()
            status, _, body = http_request(
                f"{KAVITA_URL}/api/Library/create",
                method="POST",
                data=lib_payload,
                headers=auth_headers,
            )
            assert 200 <= status < 300, f"Library/create failed: {status} {body!r}"

            # Save API key to root-only secret file for LoadCredential and JWT for polling.
            with open("/run/secrets/kavita-api-key", "w", encoding="utf-8") as f:
                f.write(api_key + "\n")
            os.chmod("/run/secrets/kavita-api-key", 0o400)

            with open("/run/kavita-test-jwt", "w", encoding="utf-8") as f:
                f.write(jwt_token)


        def upload_and_verify_indexed() -> None:
            auth = {"Authorization": basic_auth_header(ADMIN_USER, ADMIN_PASS)}

            # 1. Create series directory via upload manager.
            form = urllib.parse.urlencode({"dir": "Manga", "name": SERIES_NAME}).encode()
            status, headers, body = http_request(
                f"{UPLOAD_URL}/mkdir",
                method="POST",
                data=form,
                headers={**auth, "Content-Type": "application/x-www-form-urlencoded"},
                follow_redirects=False,
            )
            assert status == 303 and "err=" not in headers.get("Location", ""), (
                f"POST /mkdir {SERIES_NAME} failed: status={status} headers={headers} body={body!r}"
            )

            # 2. Upload minimal valid CBZ book via multipart/form-data.
            boundary = "----NixOSKavitaTestBoundary"
            cbz_bytes = build_sample_cbz()
            multipart_body = (
                f"--{boundary}\r\n"
                f'Content-Disposition: form-data; name="files"; filename="{BOOK_FILE}"\r\n'
                f"Content-Type: application/vnd.comicbook+zip\r\n\r\n"
            ).encode() + cbz_bytes + f"\r\n--{boundary}--\r\n".encode()

            upload_url = f"{UPLOAD_URL}/upload?dir={urllib.parse.quote(f'Manga/{SERIES_NAME}')}"
            status, headers, body = http_request(
                upload_url,
                method="POST",
                data=multipart_body,
                headers={
                    **auth,
                    "Content-Type": f"multipart/form-data; boundary={boundary}",
                },
                follow_redirects=False,
            )
            assert status == 303 and "err=" not in headers.get("Location", ""), (
                f"POST /upload failed: status={status} headers={headers} body={body!r}"
            )

            # 3. Trigger Kavita scan explicitly through kavita-upload-manager.
            scan_form = urllib.parse.urlencode({"dir": f"Manga/{SERIES_NAME}"}).encode()
            status, headers, body = http_request(
                f"{UPLOAD_URL}/scan",
                method="POST",
                data=scan_form,
                headers={**auth, "Content-Type": "application/x-www-form-urlencoded"},
                follow_redirects=False,
            )
            assert status == 303 and "err=" not in headers.get("Location", ""), (
                f"POST /scan failed: status={status} headers={headers} body={body!r}"
            )

            # 4. Poll Kavita search API until the uploaded series is indexed.
            with open("/run/kavita-test-jwt", encoding="utf-8") as f:
                jwt_token = f.read().strip()

            search_url = (
                f"{KAVITA_URL}/api/Search/search?queryString={urllib.parse.quote(SERIES_NAME)}"
            )
            deadline = time.monotonic() + 90
            last_body = b""
            while time.monotonic() < deadline:
                status, _, body = http_request(
                    search_url,
                    headers={"Authorization": f"Bearer {jwt_token}"},
                )
                last_body = body
                if 200 <= status < 300:
                    result = json.loads(body)
                    names = [s.get("name", "") for s in result.get("series", [])]
                    if any(name.lower() == SERIES_NAME.lower() for name in names):
                        print(f"Found indexed series {SERIES_NAME!r} in Kavita: {names}")
                        return
                time.sleep(2)

            raise AssertionError(
                f"Timed out waiting for {SERIES_NAME!r} in Kavita search; last response: {last_body!r}"
            )


        if __name__ == "__main__":
            step = sys.argv[1]
            if step == "verify-auth":
                verify_auth_and_create_manga_dir()
            elif step == "bootstrap-kavita":
                bootstrap_kavita()
            elif step == "upload-and-verify":
                upload_and_verify_indexed()
            else:
                raise SystemExit(f"unknown step: {step}")
      '';
in
pkgs.testers.runNixOSTest {
  name = "kavita-upload-manager-integration";

  nodes.machine =
    { ... }:
    {
      imports = [ self.nixosModules.default ];

      virtualisation = {
        memorySize = 2048;
        cores = 2;
      };

      # Root-owned secret files loaded via systemd LoadCredential.
      systemd.tmpfiles.rules = [
        "d /run/secrets 0700 root root -"
        "f+ /run/secrets/upload-admin-pass 0400 root root - SuperSecretPass123!"
        "f /run/secrets/kavita-api-key 0400 root root -"
      ];

      services.kavita-upload-manager = {
        enable = true;
        adminUser = "admin";
        adminPasswordFile = "/run/secrets/upload-admin-pass";
        kavitaApiKeyFile = "/run/secrets/kavita-api-key";
        kavita.enable = true;
      };
    };

  testScript = ''
    machine.start()

    with subtest("Services start and listen on expected ports"):
        machine.wait_for_unit("kavita.service")
        machine.wait_for_unit("kavita-upload-manager.service")
        machine.wait_for_open_port(5000)
        machine.wait_for_open_port(8080)

    with subtest("Shared /srv/kavita ownership and unmanaged Kavita appsettings.json"):
        owner = machine.succeed("stat -c '%U:%G' /srv/kavita").strip()
        assert owner == "kavita:kavita", f"expected kavita:kavita on /srv/kavita, got {owner}"

        # Module must NOT generate or symlink appsettings.json.
        machine.succeed("test ! -e /var/lib/kavita/config/appsettings.json")

        # Simulate user bootstrapping Kavita's appsettings.json themselves, then
        # verify restarting kavita.service preserves it untouched.
        machine.succeed(
            "install -d -o kavita -g kavita -m 0750 /var/lib/kavita/config && "
            "cat > /var/lib/kavita/config/appsettings.json <<'EOF'\n"
            "{\n"
            "  \"TokenKey\": \"nixos-integration-test-kavita-token-key-at-least-64-bytes-long-0123456789\",\n"
            "  \"Port\": 5000,\n"
            "  \"IpAddresses\": \"0.0.0.0,::\"\n"
            "}\n"
            "EOF\n"
            "chown kavita:kavita /var/lib/kavita/config/appsettings.json && "
            "chmod 0640 /var/lib/kavita/config/appsettings.json"
        )
        before_hash = machine.succeed("sha256sum /var/lib/kavita/config/appsettings.json").strip()
        machine.succeed("systemctl restart kavita.service")
        machine.wait_for_unit("kavita.service")
        machine.wait_for_open_port(5000)
        machine.succeed("test ! -L /var/lib/kavita/config/appsettings.json")
        after_hash = machine.succeed("sha256sum /var/lib/kavita/config/appsettings.json").strip()
        assert before_hash == after_hash, (
            f"appsettings.json changed unexpectedly on restart: {before_hash} != {after_hash}"
        )

    with subtest("Upload manager Basic Auth via LoadCredential and directory creation"):
        machine.succeed("${integrationHelper} verify-auth")

    with subtest("Bootstrap Kavita and reload kavita-upload-manager API key credential"):
        machine.succeed("${integrationHelper} bootstrap-kavita")
        machine.succeed("systemctl restart kavita-upload-manager.service")
        machine.wait_for_unit("kavita-upload-manager.service")
        machine.wait_for_open_port(8080)

    with subtest("Upload CBZ book via upload manager and verify Kavita indexes it"):
        machine.succeed("${integrationHelper} upload-and-verify")
        book_owner = machine.succeed(
            "stat -c '%U:%G' '/srv/kavita/Manga/NixOSTestSeries/NixOSTestSeries v01.cbz'"
        ).strip()
        assert book_owner == "kavita:kavita", f"unexpected uploaded book owner: {book_owner}"
  '';
}
