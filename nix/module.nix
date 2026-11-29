{ self }:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.kavita-upload-manager;
  defaultPkg = self.packages.${pkgs.stdenv.hostPlatform.system}.kavita-upload-manager;
in
{
  options.services.kavita-upload-manager = {
    enable = lib.mkEnableOption "Kavita Upload Manager web dashboard";

    package = lib.mkOption {
      type = lib.types.package;
      default = defaultPkg;
      defaultText = lib.literalExpression "kavita-upload-manager.packages.\${pkgs.stdenv.hostPlatform.system}.kavita-upload-manager";
      description = "The kavita-upload-manager package to use.";
    };

    port = lib.mkOption {
      type = lib.types.port;
      default = 8080;
      description = "HTTP listen port for the upload manager (`PORT`).";
    };

    openFirewall = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Whether to open `port` in the NixOS firewall.";
    };

    user = lib.mkOption {
      type = lib.types.str;
      default = "kavita";
      description = "System user under which kavita-upload-manager (and Kavita when enabled) runs.";
    };

    group = lib.mkOption {
      type = lib.types.str;
      default = "kavita";
      description = "System group under which kavita-upload-manager (and Kavita when enabled) runs.";
    };

    repoDir = lib.mkOption {
      type = lib.types.str;
      default = "/srv/kavita";
      description = "Root directory of Kavita's book repository (`REPO_DIR`).";
    };

    tempDir = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = ''
        Optional disk staging directory for in-flight uploads (`TEMP_DIR`).
        When null, defaults to `<repoDir>/.uploads-tmp` so uploads stay on the
        same filesystem for atomic moves.
      '';
    };

    allowedExtensions = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [
        ".epub"
        ".pdf"
        ".cbz"
        ".cbr"
        ".cb7"
        ".cbt"
        ".zip"
      ];
      description = ''
        Allowed book file extensions (`ALLOWED_EXTENSIONS`).
        Set to `[ "*" ]` to allow all file extensions.
      '';
    };

    maxFileSizeMB = lib.mkOption {
      type = lib.types.ints.unsigned;
      default = 0;
      description = "Maximum size per uploaded file in MB (`MAX_FILE_SIZE_MB`; 0 means unlimited).";
    };

    adminUser = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = "Optional HTTP Basic Auth username (`ADMIN_USER`). Must be set together with `adminPasswordFile`.";
    };

    adminPasswordFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "/run/secrets/kavita-upload-manager-admin-pass";
      description = ''
        Path to a file containing the HTTP Basic Auth password (`ADMIN_PASS`).
        Loaded at service start via systemd `LoadCredential`, so the file may remain `0400 root:root`.
      '';
    };

    kavitaUrl = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = if cfg.kavita.enable then "http://127.0.0.1:${toString cfg.kavita.port}" else null;
      defaultText = lib.literalExpression ''
        if config.services.kavita-upload-manager.kavita.enable
        then "http://127.0.0.1:''${toString config.services.kavita-upload-manager.kavita.port}"
        else null
      '';
      description = "Kavita server base URL (`KAVITA_URL`) used to trigger library scans.";
    };

    kavitaApiKeyFile = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "/run/secrets/kavita-api-key";
      description = ''
        Path to a file containing the Kavita User Auth Key (`KAVITA_API_KEY`).
        Loaded at service start via systemd `LoadCredential`, so the file may remain `0400 root:root`.
      '';
    };

    kavitaLibraryId = lib.mkOption {
      type = lib.types.nullOr lib.types.ints.positive;
      default = null;
      description = "Optional specific Kavita library ID to scan (`KAVITA_LIBRARY_ID`). Scans all libraries when null.";
    };

    kavita = {
      enable = lib.mkEnableOption "self-bootstrapped Kavita reading server (leaves appsettings.json unmanaged)";

      package = lib.mkPackageOption pkgs "kavita" { };

      dataDir = lib.mkOption {
        type = lib.types.str;
        default = "/var/lib/kavita";
        description = ''
          Working and state directory for Kavita. Kavita manages its own
          `config/appsettings.json` inside this directory; this module never
          creates or modifies `appsettings.json`.
        '';
      };

      port = lib.mkOption {
        type = lib.types.port;
        default = 5000;
        description = ''
          Port Kavita is configured to listen on, used only for `kavita.openFirewall`
          and the default `kavitaUrl`. Does NOT modify Kavita's `appsettings.json`.
        '';
      };

      openFirewall = lib.mkOption {
        type = lib.types.bool;
        default = false;
        description = "Whether to open `kavita.port` in the NixOS firewall.";
      };
    };
  };

  config = lib.mkIf (cfg.enable || cfg.kavita.enable) {
    assertions = [
      {
        assertion = !cfg.enable || ((cfg.adminUser != null) == (cfg.adminPasswordFile != null));
        message = "services.kavita-upload-manager: `adminUser` and `adminPasswordFile` must both be set when enabling HTTP Basic Auth.";
      }
      {
        assertion = !(cfg.kavita.enable && config.services.kavita.enable);
        message = "services.kavita-upload-manager.kavita.enable cannot be enabled at the same time as nixpkgs' services.kavita.enable.";
      }
    ];

    users.users = lib.mkIf (cfg.user == "kavita") {
      kavita = {
        isSystemUser = true;
        group = cfg.group;
        home = cfg.kavita.dataDir;
      };
    };

    users.groups = lib.mkIf (cfg.group == "kavita") {
      kavita = { };
    };

    systemd.tmpfiles.rules = [
      "d ${cfg.repoDir} 0755 ${cfg.user} ${cfg.group} -"
    ]
    ++ lib.optional (
      cfg.enable && cfg.tempDir != null
    ) "d ${cfg.tempDir} 0750 ${cfg.user} ${cfg.group} -"
    ++ lib.optional (
      cfg.kavita.enable && cfg.kavita.dataDir != "/var/lib/kavita"
    ) "d ${cfg.kavita.dataDir} 0750 ${cfg.user} ${cfg.group} -";

    networking.firewall.allowedTCPPorts =
      lib.optional (cfg.enable && cfg.openFirewall) cfg.port
      ++ lib.optional (cfg.kavita.enable && cfg.kavita.openFirewall) cfg.kavita.port;

    # Kavita manages its own config in <dataDir>/config/appsettings.json.
    # Do not write or overwrite appsettings.json here.
    systemd.services.kavita = lib.mkIf cfg.kavita.enable {
      description = "Kavita reading server";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" ];
      serviceConfig = {
        Type = "simple";
        User = cfg.user;
        Group = cfg.group;
        WorkingDirectory = cfg.kavita.dataDir;
        ExecStart = lib.getExe cfg.kavita.package;
        Restart = "always";
        RestartSec = 5;
        KillMode = "process";
        TimeoutStopSec = 20;
      }
      // lib.optionalAttrs (cfg.kavita.dataDir == "/var/lib/kavita") {
        StateDirectory = "kavita";
        StateDirectoryMode = "0750";
      };
    };

    systemd.services.kavita-upload-manager = lib.mkIf cfg.enable {
      description = "Kavita Upload Manager web dashboard";
      wantedBy = [ "multi-user.target" ];
      after = [
        "network.target"
        "systemd-tmpfiles-setup.service"
      ]
      ++ lib.optional cfg.kavita.enable "kavita.service";
      wants = lib.optional cfg.kavita.enable "kavita.service";

      environment = {
        PORT = toString cfg.port;
        REPO_DIR = cfg.repoDir;
        ALLOWED_EXTENSIONS = lib.concatStringsSep "," cfg.allowedExtensions;
        MAX_FILE_SIZE_MB = toString cfg.maxFileSizeMB;
      }
      // lib.optionalAttrs (cfg.tempDir != null) {
        TEMP_DIR = cfg.tempDir;
      }
      // lib.optionalAttrs (cfg.adminUser != null) {
        ADMIN_USER = cfg.adminUser;
      }
      // lib.optionalAttrs (cfg.kavitaUrl != null) {
        KAVITA_URL = cfg.kavitaUrl;
      }
      // lib.optionalAttrs (cfg.kavitaLibraryId != null) {
        KAVITA_LIBRARY_ID = toString cfg.kavitaLibraryId;
      };

      script = ''
        ${lib.optionalString (cfg.adminPasswordFile != null) ''
          export ADMIN_PASS="$(< "$CREDENTIALS_DIRECTORY/admin-password")"
        ''}
        ${lib.optionalString (cfg.kavitaApiKeyFile != null) ''
          export KAVITA_API_KEY="$(< "$CREDENTIALS_DIRECTORY/kavita-api-key")"
        ''}
        exec ${lib.getExe cfg.package}
      '';

      serviceConfig = {
        Type = "simple";
        User = cfg.user;
        Group = cfg.group;
        Restart = "on-failure";
        RestartSec = 5;
        LoadCredential =
          lib.optional (cfg.adminPasswordFile != null) "admin-password:${cfg.adminPasswordFile}"
          ++ lib.optional (cfg.kavitaApiKeyFile != null) "kavita-api-key:${cfg.kavitaApiKeyFile}";
        UMask = "0022";
        NoNewPrivileges = true;
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectSystem = "strict";
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        LockPersonality = true;
        RestrictRealtime = true;
        RestrictSUIDSGID = true;
        ReadWritePaths = [ cfg.repoDir ] ++ lib.optional (cfg.tempDir != null) cfg.tempDir;
      };
    };
  };
}
