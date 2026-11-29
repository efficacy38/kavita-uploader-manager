{
  lib,
  buildGoModule,
  go,
}:
(buildGoModule.override { inherit go; }) {
  pname = "kavita-upload-manager";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ./..;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../assets
      ../cmd
      ../internal
    ];
  };

  vendorHash = "sha256-aqITLpPizJxIfcJHzu4X0CynJoZkfmWAHLAK4sYLYxg=";

  subPackages = [ "cmd/web" ];

  env.CGO_ENABLED = 0;

  ldflags = [
    "-s"
    "-w"
  ];

  # Run unit & handler tests across all packages while skipping Docker-backed
  # testcontainers-go integration tests inside the Nix build sandbox.
  checkPhase = ''
    runHook preCheck
    go test -short ./...
    runHook postCheck
  '';

  postInstall = ''
    mv "$out/bin/web" "$out/bin/kavita-upload-manager"
  '';

  meta = {
    description = "Lightweight web dashboard for uploading and managing books in a Kavita repository";
    mainProgram = "kavita-upload-manager";
    platforms = lib.platforms.unix;
  };
}
