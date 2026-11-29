#!/usr/bin/env python3
"""Release-manifest parsing and compatibility checks for Agent VM releases.

This standard-library-only module supplies the Python release tools with the
same artifact and unit policy as release-manifest.ts. TypeScript syntax checks
require the fixed, trusted Bun executable and never execute candidate modules.
"""

from __future__ import annotations

from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import stat
import struct
import subprocess
from typing import Any, Mapping


MANIFEST_FORMAT = 1
PROTOCOL_VERSION = 4
SOURCE_REVISION_RE = re.compile(r"^[0-9a-f]{40}$")
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
RELEASE_ID_RE = SOURCE_REVISION_RE
LEGACY_RELEASE_ID = "legacy-protocol-4"
MANIFEST_NAME = "release-manifest.json"
CLIENT_SIDECAR_NAME = "client-release.json"
BUN_PATH = "/usr/local/bin/bun"
CLIENT_DEPENDENCY_MODES = {
    "byte-fs.ts": 0o644,
    "client-io.ts": 0o644,
    "client-release.ts": 0o644,
    "client.ts": 0o644,
    "guest-source.ts": 0o644,
    "host-config.ts": 0o644,
    "sync-native.ts": 0o644,
    "sync_worktree.ts": 0o755,
}
CLIENT_PACKAGE_MODES = {"agent_vm.ts": 0o755, **CLIENT_DEPENDENCY_MODES}
TYPESCRIPT_SUPPORT_ARTIFACT_NAMES = (
    "control-types.ts",
    "control-store.ts",
    "control-native.ts",
    "control-core.ts",
    "control-observation.ts",
    "control-resources.ts",
    "control-systemd.ts",
    "control-lifecycle.ts",
    "release-manifest.ts",
    "guest-root-growth.ts",
    *CLIENT_DEPENDENCY_MODES,
)
SUPPORT_ARTIFACT_NAMES = frozenset({
    "release_manifest.py",
    *TYPESCRIPT_SUPPORT_ARTIFACT_NAMES,
})
SUPPORT_ARTIFACT_MODES = {name: CLIENT_DEPENDENCY_MODES.get(name, 0o644) for name in SUPPORT_ARTIFACT_NAMES}

# Only this trusted program is evaluated. Candidate source is stdin data;
# transformSync parses it without importing modules or running its output.
TYPESCRIPT_SYNTAX_CHECK = (
    "const source = await Bun.stdin.text();\n"
    'new Bun.Transpiler({loader: "ts", target: "bun"}).transformSync(source);\n'
)

# Keep this list in sync with the one-shot control dispatch table.  The list is
# intentionally explicit: JSON parseability must never make a new action
# executable on an old control process.
ACTION_NAMES = (
    "acquire",
    "admin-gc",
    "admin-metrics",
    "admin-reconcile", "admin-reconcile-session", "admin-reconcile-history",
    "admin-session-list",
    "admin-status",
    "destroy",
    "doctor",
    "image-list",
    "drain-enter",
    "drain-exit",
    "drain-status",
    "pin",
    "port-add",
    "port-list",
    "port-remove",
    "release",
    "renew",
    "resize",
    "restart",
    "ssh-info",
    "status",
    "timer-age-gc",
    "timer-expire",
    "timer-reconcile",
    "unpin",
)
LEGACY_ACTION_NAMES = tuple(action for action in ACTION_NAMES if action != "image-list")
LEGACY_ACTION_SETS = (
    set(LEGACY_ACTION_NAMES),
    set(LEGACY_ACTION_NAMES) - {"pin", "unpin"},
)
HISTORICAL_GO_ACTION_NAMES = tuple(action for action in ACTION_NAMES if action != "admin-reconcile-session")

UNIT_EXEC_START = {
    "agent-vm-native-age-gc.service":
        "ExecStart=/usr/local/bin/bun /opt/agent-vm-native/agent_vm_control.ts --timer-age-gc",
    "agent-vm-native-expire@.service":
        "ExecStart=/usr/local/bin/bun /opt/agent-vm-native/agent_vm_control.ts --timer-expire %i",
    "agent-vm-native-reconcile.service":
        "ExecStart=/usr/local/bin/bun /opt/agent-vm-native/agent_vm_control.ts --timer-reconcile",
}

# Unit files are deployment policy, not caller-provided configuration.  The
# wrapper and publisher both require these exact bytes in addition to the
# manifest checksum so a modified manifest cannot authorize new scheduling or
# control commands.
UNIT_CONTENT_SHA256 = {
    "agent-vm-native-age-gc.service": "6a6387459c3f4b5f888fc7d4fe6d49cf571ff4eabd3a96edde72a05d37588460",
    "agent-vm-native-age-gc.timer": "4eb1c7b012fc3251ef4427c56b8c1b0236deff28762cc4293278f56d02c4cb4b",
    "agent-vm-native-expire@.service": "e0cfb3c7eaf4aaadcfe5e296a0698f0cb235c4bbecd22275ad5c6826d7cbd3e2",
    "agent-vm-native-reconcile.service": "76ac0a8e730ffdfa4c0fe0b0c0cd6ad75dd11e627b747e843ded9fae5fd8ddc8",
}

FIXED_ARTIFACTS = frozenset({
    ("agent_vm.ts", "agent_vm.ts", "client", 0o755),
    ("agent_vm_control.ts", "agent_vm_control.ts", "control", 0o755),
    *{(name, name, "support", mode) for name, mode in SUPPORT_ARTIFACT_MODES.items()},
    ("unit:agent-vm-native-age-gc.service", "systemd/agent-vm-native-age-gc.service", "unit", 0o644),
    ("unit:agent-vm-native-age-gc.timer", "systemd/agent-vm-native-age-gc.timer", "unit", 0o644),
    ("unit:agent-vm-native-expire@.service", "systemd/agent-vm-native-expire@.service", "unit", 0o644),
    ("unit:agent-vm-native-reconcile.service", "systemd/agent-vm-native-reconcile.service", "unit", 0o644),
})

# Format 2 is the immutable Go control publication.  It deliberately lives
# beside the format-1 validator so Python release tooling can inspect either
# supported client view without importing or executing candidate artifacts.
GO_MANIFEST_FORMAT = 2
GO_TOOLCHAIN = "go1.27.3"
GO_TARGETS = ("linux/amd64", "linux/arm64")
GO_CLIENT_TRANSPORTS = ("legacy-bun", "go-request", "https")
HTTPS_TRANSPORT_UNAVAILABLE = "https transport is validation-only until bundled client HTTPS support is integrated"
GO_RETIRED_UNITS = (
    "agent-vm-native-age-gc.service",
    "agent-vm-native-age-gc.timer",
    "agent-vm-native-expire@.service",
    "agent-vm-native-reconcile.service",
)
LEGACY_GO_UNIT_EXEC_START = {
    "agent-vm-native.service":
        "ExecStart=/opt/agent-vm-native/bin/agent-vm-control serve --config /etc/agent-vm-native/config.json --manifest /opt/agent-vm-native/release-manifest.json",
    "agent-vm-native@.service":
        "ExecStart=/var/lib/agent-vm-native/slots/%i/bin/agent-vm-control serve --config /etc/agent-vm-native/slots/%i/config.json --manifest /var/lib/agent-vm-native/slots/%i/release-manifest.json",
    "agent-vm-deployd.service":
        "ExecStart=/opt/agent-vm-native/bin/agent-vm-deployd --config /etc/agent-vm-native/deployd.json",
}
LEGACY_GO_UNIT_CONTENT_SHA256 = {
    "agent-vm-native.service": "c7537077f0299c259e1f32eb4365db2da07fd2e8911dba0164364481e55396cc",
    "agent-vm-native@.service": "f194a5fbc0f4c1aa42007f94b83b8a58ce30fb2dec06964e0bf600074cbc1083",
    "agent-vm-deployd.service": "9de191f383a3fe40d58b4cb737327e7d16e92f2b624f8fa4efb2d6a9a83e3f09",
}
GO_UNIT_EXEC_START = {
    "agent-vm-native.service":
        "ExecStart=/opt/agent-vm-native/bin/agent-vm-server serve --config /etc/agent-vm-native/config.json --manifest /opt/agent-vm-native/release-manifest.json",
    "agent-vm-native@.service":
        "ExecStart=/var/lib/agent-vm-native/slots/%i/bin/agent-vm-server serve --config /etc/agent-vm-native/slots/%i/config.json --manifest /var/lib/agent-vm-native/slots/%i/release-manifest.json",
    "agent-vm-deployd.service":
        "ExecStart=/opt/agent-vm-native/bin/agent-vm-deploy serve --config /etc/agent-vm-native/deployd.json",
}
GO_UNIT_CONTENT_SHA256 = {'agent-vm-native@.service': 'cc9ecc0f20c8736feb45da00a8fdf7f46122df398623d3e339217d635e8bdb76', 'agent-vm-native.service': 'e7478fbca22fab14cab7f4888a3eba1f49250f6953911a1d3e8ac5ef8c5e58f1', 'agent-vm-deployd.service': '4dc20420f19703a659011bf5ed4a4309791d189e8ab2a3ef955ff3f3b41d2770'}

PRODUCT_UNIT_EXEC_START = {
    "agent-vm-native.service": GO_UNIT_EXEC_START["agent-vm-native.service"],
    "agent-vm-native@.service": GO_UNIT_EXEC_START["agent-vm-native@.service"],
    "agent-vm-deployd.service": GO_UNIT_EXEC_START["agent-vm-deployd.service"],
}
PRODUCT_UNIT_CONTENT_SHA256 = {
    "agent-vm-native.service": GO_UNIT_CONTENT_SHA256["agent-vm-native.service"],
    "agent-vm-native@.service": GO_UNIT_CONTENT_SHA256["agent-vm-native@.service"],
    "agent-vm-deployd.service": GO_UNIT_CONTENT_SHA256["agent-vm-deployd.service"],
}
HISTORICAL_PRODUCT_UNIT_EXEC_START = {
    **LEGACY_GO_UNIT_EXEC_START,
    "agent-vm-web.service": "ExecStart=/opt/agent-vm-native/bin/agent-vm-control web --config /etc/agent-vm-native/web.json",
}
HISTORICAL_GO_UNIT_CONTENT_SHA256 = {
    "agent-vm-native@.service": (
        "e5f4466bdc697aabb51b1bd4927c2dd2db76ad243d837f6c770e835823ee1ad0",
        "2f8b3f360bd43aaf13c7dd30aa2c618aa1f4522b5e179ec3b04a604bddf8455a",
        "ca12ae977aca62872921c03ea70795a2864859b8b9c963d2a9024321068fa057",
        "a014ff37ba6e96d5e7ef0cf2aa6c99b6bb66ebd61bad327afeb510cde02ab887",
        "1c5306d7643fcb0a5c8c570b8d95bf7fe8c1808eb8e7a9db03f753556aeb73e5",
    ),
    "agent-vm-native.service": (
        "b2a51821a26ce6b54f8cd7e1244896de27b08892ec239400b38ed36bfcad44d4",
        "834cd02f2afbc10d463d79375e8a1aa9d1e2e94157bfaed96476295744817cc6",
        "447f9c09e9378919673708944a45c06d8498308d5613849ff6497103dd1577bb",
    ),
    "agent-vm-deployd.service": (
        "d82ab839539aff06507777f6f77dc8eba83ecabde9e86a3e285534588a5cdd79",
        "fd376fdb7733fd7e18503b9681ec8227c39b552107f4bfefae4017c927a0f20c",
        "b2f3034f4bcd26172ae046487ca2c2510d79f4e1e13582a7e5a313c1077276cd",
        "d52f19a9bc53a8cbf66be7e47e02c7586b09d87925497327d6fd1187185d4191",
        "e967e6ac33ba63adb460ad84b75ad2af6043f89d438a0915477c1e930426d921",
    ),
}
HISTORICAL_PRODUCT_UNIT_CONTENT_SHA256 = {
    "agent-vm-native@.service": HISTORICAL_GO_UNIT_CONTENT_SHA256["agent-vm-native@.service"],
    "agent-vm-native.service": HISTORICAL_GO_UNIT_CONTENT_SHA256["agent-vm-native.service"],
    "agent-vm-deployd.service": HISTORICAL_GO_UNIT_CONTENT_SHA256["agent-vm-deployd.service"],
    "agent-vm-web.service": (
        "50eecb2b8dd88f0532b4546fb5555e069f3ef557e9228d45ff84e56e6a356d0d",
        "f7dd481311850d4d1349000b920867208fb43a5b9da16a4f4f617e6f15d28b7b",
    ),
}
for _unit, _digest in LEGACY_GO_UNIT_CONTENT_SHA256.items():
    HISTORICAL_GO_UNIT_CONTENT_SHA256[_unit] = (*HISTORICAL_GO_UNIT_CONTENT_SHA256.get(_unit, ()), _digest)
    HISTORICAL_PRODUCT_UNIT_CONTENT_SHA256[_unit] = (*HISTORICAL_PRODUCT_UNIT_CONTENT_SHA256.get(_unit, ()), _digest)

LEGACY_GO_ARTIFACTS = frozenset({
    ("agent_vm.ts", "agent_vm.ts", "client", 0o755),
    ("byte-fs.ts", "byte-fs.ts", "support", 0o644),
    ("client-io.ts", "client-io.ts", "support", 0o644),
    ("client-release.ts", "client-release.ts", "support", 0o644),
    ("client.ts", "client.ts", "support", 0o644),
    ("guest-source.ts", "guest-source.ts", "support", 0o644), ("host-config.ts", "host-config.ts", "support", 0o644),
    ("sync-native.ts", "sync-native.ts", "support", 0o644),
    ("sync_worktree.ts", "sync_worktree.ts", "support", 0o755),
    ("agent_vm_control_bridge.ts", "agent_vm_control_bridge.ts", "control", 0o755),
    ("agent-vm-control", "bin/agent-vm-control", "control", 0o755),
    ("unit:agent-vm-native@.service", "systemd/agent-vm-native@.service", "unit", 0o644),
    ("agent-vm-deployd", "bin/agent-vm-deployd", "control", 0o755),
    ("agent-vm-deploy", "bin/agent-vm-deploy", "control", 0o755),
    ("unit:agent-vm-native.service", "systemd/agent-vm-native.service", "unit", 0o644),
    ("unit:agent-vm-deployd.service", "systemd/agent-vm-deployd.service", "unit", 0o644),
})

def consolidated_artifacts(legacy):
    return frozenset(("agent-vm-server", "bin/agent-vm-server", role, mode) if path == "bin/agent-vm-control" else (name, path, role, mode) for name, path, role, mode in legacy if path != "bin/agent-vm-deployd")
GO_FIXED_ARTIFACTS = consolidated_artifacts(LEGACY_GO_ARTIFACTS)

# Format 3 remains a read-only product format. Format 4 adds the resident
# management API and the state capability declaration. The standalone Web
# unit remains accepted only when re-verifying an older retained release.
LEGACY_PRODUCT_MANIFEST_FORMAT = 3
PRODUCT_MANIFEST_FORMAT = 4
STATE_CAPABILITY_MARKERS = (
    "browser-session-idle@1",
    "legacy-agent-vm-core@1",
    "managed-image-catalog@1",
    "management-operation-audit@1",
    "oidc-return-path@1",
    "principal-identity@1",
    "session-image-binding@1",
    "token-revocation@1",
    "vm-hold@1",
)
PRODUCT_BUN_TOOLCHAIN = "1.4.4"
PRODUCT_GO_TOOLCHAIN = "go1.27.3"
SEMVER_RE = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$")
PRODUCT_CLIENT_ARTIFACTS = frozenset({
    ("agent_vm.ts", "agent_vm.ts", "client", 0o755),
    *( (name, name, "support", mode) for name, mode in CLIENT_DEPENDENCY_MODES.items() ),
})
PRODUCT_LINUX_LEGACY_ARTIFACTS = frozenset({
    ("agent_vm.ts", "agent_vm.ts", "client", 0o755),
    ("byte-fs.ts", "byte-fs.ts", "support", 0o644),
    ("client-io.ts", "client-io.ts", "support", 0o644),
    ("client-release.ts", "client-release.ts", "support", 0o644),
    ("client.ts", "client.ts", "support", 0o644),
    ("guest-source.ts", "guest-source.ts", "support", 0o644), ("host-config.ts", "host-config.ts", "support", 0o644),
    ("sync-native.ts", "sync-native.ts", "support", 0o644),
    ("sync_worktree.ts", "sync_worktree.ts", "support", 0o755),
    ("agent_vm_control_bridge.ts", "agent_vm_control_bridge.ts", "control", 0o755),
    ("agent-vm-control", "bin/agent-vm-control", "control", 0o755),
    ("unit:agent-vm-native.service", "systemd/agent-vm-native.service", "unit", 0o644),
})
PRODUCT_LINUX_ARTIFACTS = frozenset({
    *GO_FIXED_ARTIFACTS,
})
HISTORICAL_PRODUCT_LINUX_ARTIFACTS = frozenset({
    *LEGACY_GO_ARTIFACTS,
    ("unit:agent-vm-web.service", "systemd/agent-vm-web.service", "unit", 0o644),
    ("web-config-example", "config/agent-vm-web.json.example", "support", 0o640),
    ("web-assets-manifest", "web-assets.manifest.json", "support", 0o644),
})
LEGACY_NATIVE_LINUX_ARTIFACTS = frozenset(item for item in LEGACY_GO_ARTIFACTS if item[1].startswith(("bin/", "systemd/")))
PRODUCT_NATIVE_LINUX_ARTIFACTS = consolidated_artifacts(LEGACY_NATIVE_LINUX_ARTIFACTS)



class ManifestError(Exception):
    """A fail-closed manifest or artifact validation error."""

    def __init__(self, code: str, message: str, detail: Any = None):
        super().__init__(message)
        self.code = code
        self.message = message
        self.detail = detail

    def as_dict(self) -> dict[str, Any]:
        result: dict[str, Any] = {"code": self.code, "message": self.message}
        if self.detail is not None:
            result["detail"] = self.detail
        return result


def _error(code: str, message: str, detail: Any = None) -> ManifestError:
    return ManifestError(code, message, detail)


def verify_typescript_syntax(root: Path, manifest: Mapping[str, Any], *, bun_path: str | None = None) -> None:
    """Parse candidate TypeScript as data; the protected wrapper fixes bun_path."""
    executable = bun_path or shutil.which("bun")
    if executable is None:
        raise _error("typescript_syntax_unverified", "Bun is required to verify TypeScript syntax")
    for item in manifest["artifacts"]:
        if item["role"] not in {"client", "control", "support"}:
            continue
        relative = PurePosixPath(item["path"])
        if relative.suffix != ".ts":
            continue
        path = root / Path(*relative.parts)
        try:
            source = path.read_text(encoding="utf-8").encode("utf-8")
        except (OSError, UnicodeError) as exc:
            raise _error(
                "typescript_syntax_invalid",
                f"TypeScript artifact cannot be read: {item['path']}",
            ) from exc
        try:
            process = subprocess.run(
                [executable, "--no-macros", "--eval", TYPESCRIPT_SYNTAX_CHECK],
                input=source,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.PIPE,
                check=False,
                timeout=30,
                cwd="/",
                # Do not inherit preloads, runtime options, or candidate config.
                env={"PATH": "/usr/local/bin:/usr/bin:/bin"},
            )
        except (OSError, subprocess.TimeoutExpired) as exc:
            raise _error(
                "typescript_syntax_unverified",
                "fixed Bun transpiler could not verify TypeScript syntax",
                {"path": item["path"]},
            ) from exc
        if process.returncode != 0:
            raise _error(
                "typescript_syntax_invalid",
                f"TypeScript artifact cannot be transpiled: {item['path']}",
            )


def _require_mapping(value: Any, label: str) -> Mapping[str, Any]:
    if not isinstance(value, Mapping):
        raise _error("manifest_invalid", f"{label} must be an object")
    return value


def _require_string(value: Any, label: str, pattern: re.Pattern[str] | None = None) -> str:
    if not isinstance(value, str) or not value:
        raise _error("manifest_invalid", f"{label} must be a non-empty string")
    if pattern is not None and pattern.fullmatch(value) is None:
        raise _error("manifest_invalid", f"{label} has an invalid value")
    return value


def _require_int(value: Any, label: str, minimum: int | None = None, maximum: int | None = None) -> int:
    if isinstance(value, bool) or not isinstance(value, int):
        raise _error("manifest_invalid", f"{label} must be an integer")
    if minimum is not None and value < minimum:
        raise _error("manifest_invalid", f"{label} is below its minimum")
    if maximum is not None and value > maximum:
        raise _error("manifest_invalid", f"{label} is above its maximum")
    return value


def _safe_relative_path(value: Any, label: str) -> str:
    path = _require_string(value, label)
    if "\\" in path or "\x00" in path:
        raise _error("manifest_path_invalid", f"{label} contains an unsupported separator")
    parsed = PurePosixPath(path)
    if parsed.is_absolute() or any(part in {"", ".", ".."} for part in parsed.parts):
        raise _error("manifest_path_invalid", f"{label} must be a relative regular-file path")
    return parsed.as_posix()


def _window(value: Any, label: str) -> dict[str, int]:
    raw = _require_mapping(value, label)
    expected = ("schema_min", "schema_max", "semantic_min", "semantic_max")
    if set(raw) != set(expected):
        raise _error("manifest_invalid", f"{label} must declare schema and semantic min/max")
    result = {
        key: _require_int(raw[key], f"{label}.{key}", 1)
        for key in expected
    }
    if result["schema_min"] > result["schema_max"] or result["semantic_min"] > result["semantic_max"]:
        raise _error("manifest_invalid", f"{label} has an inverted compatibility window")
    return result


def _schema(value: Any, label: str) -> dict[str, int]:
    raw = _require_mapping(value, label)
    if set(raw) != {"schema", "semantic_revision"}:
        raise _error("manifest_invalid", f"{label} must declare schema and semantic_revision")
    return {
        "schema": _require_int(raw["schema"], f"{label}.schema", 1),
        "semantic_revision": _require_int(raw["semantic_revision"], f"{label}.semantic_revision", 1),
    }


def operation_spec(
    *,
    request_schema: int = 1,
    response_schema: int = 1,
    request_semantic_revision: int = 1,
    response_semantic_revision: int = 1,
    client_to_control: Mapping[str, int] | None = None,
    control_to_client: Mapping[str, int] | None = None,
) -> dict[str, Any]:
    """Create one explicit action compatibility declaration."""
    c2c = dict(client_to_control or {
        "schema_min": request_schema,
        "schema_max": request_schema,
        "semantic_min": request_semantic_revision,
        "semantic_max": request_semantic_revision,
    })
    c2l = dict(control_to_client or {
        "schema_min": response_schema,
        "schema_max": response_schema,
        "semantic_min": response_semantic_revision,
        "semantic_max": response_semantic_revision,
    })
    return {
        "request": {"schema": request_schema, "semantic_revision": request_semantic_revision},
        "response": {"schema": response_schema, "semantic_revision": response_semantic_revision},
        "client_to_control": c2c,
        "control_to_client": c2l,
    }


def default_operations() -> dict[str, dict[str, Any]]:
    return {action: operation_spec() for action in ACTION_NAMES}


def legacy_operations() -> dict[str, dict[str, Any]]:
    return {action: operation_spec() for action in LEGACY_ACTION_NAMES}


def legacy_manifest() -> dict[str, Any]:
    """Return the explicit protocol-4 fallback used by pre-manifest installs."""
    artifacts = [
        {"name": name, "path": path, "role": role, "sha256": "0" * 64, "mode": mode}
        for name, path, role, mode in sorted(FIXED_ARTIFACTS)
    ]
    actions = legacy_operations()
    return {
        "format": MANIFEST_FORMAT,
        "release_id": "0" * 40,
        "source_revision": "0" * 40,
        "protocol": PROTOCOL_VERSION,
        "artifacts": artifacts,
        "actions": actions,
        "client_view": {
            "release_id": "0" * 40,
            "source_revision": "0" * 40,
            "protocol": PROTOCOL_VERSION,
            "actions": actions,
        },
    }


def build_manifest(
    source_revision: str,
    artifacts: list[Mapping[str, Any]],
    *,
    operations: Mapping[str, Mapping[str, Any]] | None = None,
) -> dict[str, Any]:
    """Build and validate a release manifest without self-referencing it."""
    manifest: dict[str, Any] = {
        "format": MANIFEST_FORMAT,
        "release_id": source_revision,
        "source_revision": source_revision,
        "protocol": PROTOCOL_VERSION,
        "artifacts": [dict(item) for item in artifacts],
        "actions": {key: dict(value) for key, value in (operations or legacy_operations()).items()},
    }
    manifest["client_view"] = {
        "release_id": source_revision,
        "source_revision": source_revision,
        "protocol": PROTOCOL_VERSION,
        "actions": manifest["actions"],
    }
    return validate_manifest(manifest)


def validate_manifest(value: Any) -> dict[str, Any]:
    """Validate the complete manifest and return a JSON-safe copy."""
    root = _require_mapping(value, "manifest")
    required = {"format", "release_id", "source_revision", "protocol", "artifacts", "actions", "client_view"}
    if not required.issubset(root):
        raise _error("manifest_invalid", "manifest is missing required fields", {"missing": sorted(required - set(root))})
    allowed = required
    if set(root) - allowed:
        raise _error("manifest_invalid", "manifest contains unknown fields", {"fields": sorted(set(root) - allowed)})
    if _require_int(root["format"], "format", 1) != MANIFEST_FORMAT:
        raise _error("manifest_format_unsupported", f"manifest format must be {MANIFEST_FORMAT}")
    source_revision = _require_string(root["source_revision"], "source_revision", SOURCE_REVISION_RE)
    release_id = _require_string(root["release_id"], "release_id", RELEASE_ID_RE)
    if release_id != source_revision:
        raise _error("manifest_invalid", "release_id must equal source_revision")
    if _require_int(root["protocol"], "protocol", 1) != PROTOCOL_VERSION:
        raise _error("protocol_unsupported", f"manifest protocol must be {PROTOCOL_VERSION}")

    raw_artifacts = root["artifacts"]
    if not isinstance(raw_artifacts, list) or not raw_artifacts:
        raise _error("manifest_invalid", "artifacts must be a non-empty list")
    artifacts: list[dict[str, Any]] = []
    names: set[str] = set()
    paths: set[str] = set()
    for index, raw in enumerate(raw_artifacts):
        item = _require_mapping(raw, f"artifacts[{index}]")
        if set(item) != {"name", "path", "role", "sha256", "mode"}:
            raise _error("manifest_invalid", f"artifacts[{index}] has an unexpected shape")
        name = _require_string(item["name"], f"artifacts[{index}].name", re.compile(r"^[A-Za-z0-9_.:@-]{1,120}$"))
        path = _safe_relative_path(item["path"], f"artifacts[{index}].path")
        role = _require_string(item["role"], f"artifacts[{index}].role", re.compile(r"^(client|control|support|unit)$"))
        digest = _require_string(item["sha256"], f"artifacts[{index}].sha256", SHA256_RE)
        mode = _require_int(item["mode"], f"artifacts[{index}].mode", 0, 0o777)
        if name in names or path in paths:
            raise _error("manifest_invalid", "artifact names and paths must be unique")
        if path in {MANIFEST_NAME, CLIENT_SIDECAR_NAME}:
            raise _error("manifest_self_reference", "release metadata cannot checksum itself")
        names.add(name)
        paths.add(path)
        artifacts.append({"name": name, "path": path, "role": role, "sha256": digest, "mode": mode})
    actual_artifacts = {(item["name"], item["path"], item["role"], item["mode"]) for item in artifacts}
    if actual_artifacts != FIXED_ARTIFACTS:
        raise _error(
            "manifest_artifact_set_invalid",
            "manifest artifact set differs from the fixed release allowlist",
            {"expected": sorted(FIXED_ARTIFACTS), "actual": sorted(actual_artifacts)},
        )

    raw_actions = _require_mapping(root["actions"], "actions")
    unsupported_actions = set(raw_actions) - set(ACTION_NAMES)
    if unsupported_actions:
        raise _error(
            "manifest_action_unsupported",
            "manifest declares an unsupported action",
            {"actions": sorted(unsupported_actions)},
        )
    if set(raw_actions) not in LEGACY_ACTION_SETS:
        raise _error(
            "manifest_action_set_invalid",
            "manifest action set differs from the fixed control surface",
            {"expected": list(LEGACY_ACTION_NAMES), "actual": sorted(raw_actions)},
        )
    actions: dict[str, dict[str, Any]] = {}
    for action, raw_spec in raw_actions.items():
        action_name = _require_string(action, "action", re.compile(r"^[a-z][a-z0-9-]{0,63}$"))
        if action_name not in ACTION_NAMES:
            raise _error("manifest_action_unsupported", f"manifest declares an unsupported action: {action_name}")
        spec = _require_mapping(raw_spec, f"actions.{action_name}")
        expected = {"request", "response", "client_to_control", "control_to_client"}
        if set(spec) != expected:
            raise _error("manifest_invalid", f"actions.{action_name} has an unexpected shape")
        request = _schema(spec["request"], f"actions.{action_name}.request")
        response = _schema(spec["response"], f"actions.{action_name}.response")
        c2c = _window(spec["client_to_control"], f"actions.{action_name}.client_to_control")
        c2l = _window(spec["control_to_client"], f"actions.{action_name}.control_to_client")
        if not c2c["schema_min"] <= request["schema"] <= c2c["schema_max"] or not c2c["semantic_min"] <= request["semantic_revision"] <= c2c["semantic_max"]:
            raise _error("manifest_invalid", f"actions.{action_name} request is outside its declared window")
        if not c2l["schema_min"] <= response["schema"] <= c2l["schema_max"] or not c2l["semantic_min"] <= response["semantic_revision"] <= c2l["semantic_max"]:
            raise _error("manifest_invalid", f"actions.{action_name} response is outside its declared window")
        actions[action_name] = {
            "request": request,
            "response": response,
            "client_to_control": c2c,
            "control_to_client": c2l,
        }

    result: dict[str, Any] = {
        "format": MANIFEST_FORMAT,
        "release_id": release_id,
        "source_revision": source_revision,
        "protocol": PROTOCOL_VERSION,
        "artifacts": artifacts,
        "actions": actions,
    }
    client_view = _require_mapping(root["client_view"], "client_view")
    expected_view = {"release_id", "source_revision", "protocol", "actions"}
    if set(client_view) != expected_view:
        raise _error("manifest_invalid", "client_view has an unexpected shape")
    if client_view["release_id"] != release_id or client_view["source_revision"] != source_revision or client_view["protocol"] != PROTOCOL_VERSION:
        raise _error("manifest_invalid", "client_view identity does not match manifest")
    view_actions = _require_mapping(client_view["actions"], "client_view.actions")
    if dict(view_actions) != actions:
        raise _error("manifest_invalid", "client_view actions do not match manifest actions")
    result["client_view"] = {
        "release_id": release_id,
        "source_revision": source_revision,
        "protocol": PROTOCOL_VERSION,
        "actions": actions,
    }
    return result


def _validate_go_actions(value: Any, *, allow_historical_action_set: bool = False) -> dict[str, dict[str, Any]]:
    raw_actions = _require_mapping(value, "actions")
    full_actions = set(ACTION_NAMES)
    accepted_action_sets = [
        full_actions - removed
        for removed in (set(), {"image-list"}, {"pin", "unpin"}, {"image-list", "pin", "unpin"})
    ]
    if allow_historical_action_set:
        accepted_action_sets.extend(
            actions - {"admin-reconcile-session"} for actions in list(accepted_action_sets)
        )
        accepted_action_sets.append(set(HISTORICAL_GO_ACTION_NAMES))
    if set(raw_actions) not in accepted_action_sets:
        raise _error(
            "manifest_action_set_invalid",
            "Go manifest action set differs from the fixed control surface",
            {"expected": list(ACTION_NAMES), "actual": sorted(raw_actions)},
        )
    actions: dict[str, dict[str, Any]] = {}
    expected = {"request", "response", "client_to_control", "control_to_client"}
    for action, raw_spec in raw_actions.items():
        action_name = _require_string(action, "action", re.compile(r"^[a-z][a-z0-9-]{0,63}$"))
        spec = _require_mapping(raw_spec, f"actions.{action_name}")
        if set(spec) != expected:
            raise _error("manifest_invalid", f"actions.{action_name} has an unexpected shape")
        request = _schema(spec["request"], f"actions.{action_name}.request")
        response = _schema(spec["response"], f"actions.{action_name}.response")
        c2c = _window(spec["client_to_control"], f"actions.{action_name}.client_to_control")
        c2l = _window(spec["control_to_client"], f"actions.{action_name}.control_to_client")
        if not c2c["schema_min"] <= request["schema"] <= c2c["schema_max"] or not c2c["semantic_min"] <= request["semantic_revision"] <= c2c["semantic_max"]:
            raise _error("manifest_invalid", f"actions.{action_name} request is outside its declared window")
        if not c2l["schema_min"] <= response["schema"] <= c2l["schema_max"] or not c2l["semantic_min"] <= response["semantic_revision"] <= c2l["semantic_max"]:
            raise _error("manifest_invalid", f"actions.{action_name} response is outside its declared window")
        actions[action_name] = {
            "request": request,
            "response": response,
            "client_to_control": c2c,
            "control_to_client": c2l,
        }
    return actions


def _go_artifact(value: Any, index: int) -> dict[str, Any]:
    item = _require_mapping(value, f"artifacts[{index}]")
    if set(item) != {"name", "path", "role", "sha256", "mode"}:
        raise _error("manifest_invalid", f"artifacts[{index}] has an unexpected shape")
    name = _require_string(item["name"], f"artifacts[{index}].name", re.compile(r"^[A-Za-z0-9_.:@-]{1,120}$"))
    path = _safe_relative_path(item["path"], f"artifacts[{index}].path")
    role = _require_string(item["role"], f"artifacts[{index}].role", re.compile(r"^(client|control|support|unit)$"))
    digest = _require_string(item["sha256"], f"artifacts[{index}].sha256", SHA256_RE)
    mode = _require_int(item["mode"], f"artifacts[{index}].mode", 0, 0o777)
    return {"name": name, "path": path, "role": role, "sha256": digest, "mode": mode}


def validate_go_manifest(value: Any, *, allow_historical_action_set: bool = False) -> dict[str, Any]:
    """Validate a format-2 Go control manifest without running its artifacts."""
    root = _require_mapping(value, "manifest")
    required = {"format", "release_id", "source_revision", "protocol", "target", "toolchain", "artifacts", "actions", "client_view", "retired_units"}
    if set(root) != required:
        raise _error("manifest_invalid", "Go manifest has an unexpected shape", {"fields": sorted(set(root) ^ required)})
    if _require_int(root["format"], "format", 1) != GO_MANIFEST_FORMAT:
        raise _error("manifest_format_unsupported", "manifest format must be 2")
    source_revision = _require_string(root["source_revision"], "source_revision", SOURCE_REVISION_RE)
    if root["release_id"] != source_revision or _require_int(root["protocol"], "protocol", 1) != PROTOCOL_VERSION:
        raise _error("manifest_invalid", "Go manifest identity or protocol is invalid")

    target = _require_mapping(root["target"], "target")
    if set(target) != {"os", "arch"} or target["os"] != "linux" or target["arch"] not in {"amd64", "arm64"}:
        raise _error("manifest_invalid", "target must be linux/amd64 or linux/arm64")
    toolchain = _require_mapping(root["toolchain"], "toolchain")
    if set(toolchain) != {"go", "cgo_enabled"} or toolchain["go"] != GO_TOOLCHAIN or toolchain["cgo_enabled"] is not False:
        raise _error("manifest_invalid", "Go toolchain declaration is invalid")
    retired_units = root["retired_units"]
    if retired_units != list(GO_RETIRED_UNITS):
        raise _error("manifest_invalid", "retired unit set differs from the fixed transition set")

    raw_artifacts = root["artifacts"]
    if not isinstance(raw_artifacts, list) or len(raw_artifacts) not in {len(GO_FIXED_ARTIFACTS), len(LEGACY_GO_ARTIFACTS)}:
        raise _error("manifest_artifact_set_invalid", "Go artifact set is incomplete")
    artifacts = [_go_artifact(item, index) for index, item in enumerate(raw_artifacts)]
    actual = {(item["name"], item["path"], item["role"], item["mode"]) for item in artifacts}
    if actual not in {GO_FIXED_ARTIFACTS, LEGACY_GO_ARTIFACTS}:
        raise _error("manifest_artifact_set_invalid", "Go artifact set differs from the fixed release allowlist", {"expected": sorted(GO_FIXED_ARTIFACTS), "actual": sorted(actual)})
    if len({item["name"] for item in artifacts}) != len(artifacts) or len({item["path"] for item in artifacts}) != len(artifacts):
        raise _error("manifest_invalid", "Go artifact names and paths must be unique")

    actions = _validate_go_actions(root["actions"], allow_historical_action_set=allow_historical_action_set)
    client_view = _require_mapping(root["client_view"], "client_view")
    if set(client_view) != {"release_id", "source_revision", "protocol", "transport", "actions"}:
        raise _error("manifest_invalid", "Go client_view has an unexpected shape")
    transport = client_view["transport"]
    if client_view["release_id"] != source_revision or client_view["source_revision"] != source_revision or _require_int(client_view["protocol"], "client_view.protocol", 1) != PROTOCOL_VERSION or transport not in GO_CLIENT_TRANSPORTS:
        raise _error("manifest_invalid", "Go client_view identity or transport is invalid")
    if json.dumps(client_view["actions"], sort_keys=True, separators=(",", ":")) != json.dumps(actions, sort_keys=True, separators=(",", ":")):
        raise _error("manifest_invalid", "Go client_view actions differ from manifest actions")
    return {
        "format": GO_MANIFEST_FORMAT,
        "release_id": source_revision,
        "source_revision": source_revision,
        "protocol": PROTOCOL_VERSION,
        "target": {"os": "linux", "arch": target["arch"]},
        "toolchain": {"go": GO_TOOLCHAIN, "cgo_enabled": False},
        "artifacts": artifacts,
        "actions": actions,
        "client_view": {"release_id": source_revision, "source_revision": source_revision, "protocol": PROTOCOL_VERSION, "transport": transport, "actions": actions},
        "retired_units": list(GO_RETIRED_UNITS),
    }


def validate_product_manifest(
    value: Any,
    *,
    allow_historical_web_config_mode: bool = False,
    allow_historical_state_compatibility: bool = False,
) -> dict[str, Any]:
    """Validate the SemVer product manifest without executing its artifacts."""
    root = _require_mapping(value, "manifest")
    format_value = _require_int(root.get("format"), "format", 1)
    if format_value not in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}:
        raise _error("manifest_format_unsupported", "manifest format must be 3 or 4")
    required = {"format", "version", "release_id", "source_revision", "protocol", "target", "toolchain", "artifacts", "actions", "client_view"}
    if format_value == PRODUCT_MANIFEST_FORMAT:
        required.add("state_compatibility")
    if set(root) != required:
        raise _error("manifest_invalid", "product manifest has an unexpected shape", {"fields": sorted(set(root) ^ required)})
    version = _require_string(root["version"], "version")
    if SEMVER_RE.fullmatch(version) is None:
        raise _error("manifest_invalid", "product version must be valid SemVer 2.0.0")
    release_id = _require_string(root["release_id"], "release_id", RELEASE_ID_RE)
    source_revision = _require_string(root["source_revision"], "source_revision", SOURCE_REVISION_RE)
    if release_id != source_revision:
        raise _error("manifest_invalid", "release_id must equal source_revision")
    if _require_int(root["protocol"], "protocol", 1) != PROTOCOL_VERSION:
        raise _error("protocol_unsupported", f"manifest protocol must be {PROTOCOL_VERSION}")
    target = _require_mapping(root["target"], "target")
    if set(target) != {"os", "arch"} or not ((target["os"] == "source" and target["arch"] == "any") or (target["os"] == "linux" and target["arch"] in {"amd64", "arm64"})):
        raise _error("manifest_invalid", "target must be source/any or linux/amd64 or linux/arm64")
    if format_value == PRODUCT_MANIFEST_FORMAT and target["os"] == "source":
        raise _error("manifest_target_format_mismatch", "format 4 management packages must target a Linux control plane")
    toolchain = _require_mapping(root["toolchain"], "toolchain")
    if set(toolchain) != {"bun", "go", "cgo_enabled"} or toolchain["bun"] != PRODUCT_BUN_TOOLCHAIN or toolchain["go"] != PRODUCT_GO_TOOLCHAIN or toolchain["cgo_enabled"] is not False:
        raise _error("manifest_invalid", "product toolchain declaration is invalid")

    raw_artifacts = root["artifacts"]
    expected_artifacts = PRODUCT_CLIENT_ARTIFACTS if target["os"] == "source" else (PRODUCT_LINUX_LEGACY_ARTIFACTS if format_value == LEGACY_PRODUCT_MANIFEST_FORMAT else PRODUCT_LINUX_ARTIFACTS)
    historical_artifacts = (
        HISTORICAL_PRODUCT_LINUX_ARTIFACTS
        if format_value == PRODUCT_MANIFEST_FORMAT and target["os"] == "linux"
        else None
    )
    allowed_lengths = {len(expected_artifacts)}
    if format_value == LEGACY_PRODUCT_MANIFEST_FORMAT and target["os"] == "linux":
        allowed_lengths.add(len(PRODUCT_LINUX_ARTIFACTS))
    if historical_artifacts is not None:
        allowed_lengths.update(map(len, (historical_artifacts, LEGACY_GO_ARTIFACTS, LEGACY_NATIVE_LINUX_ARTIFACTS, PRODUCT_NATIVE_LINUX_ARTIFACTS)))
    if not isinstance(raw_artifacts, list) or len(raw_artifacts) not in allowed_lengths:
        raise _error("manifest_artifact_set_invalid", "product artifact set is incomplete")
    artifacts: list[dict[str, Any]] = []
    names: set[str] = set()
    paths: set[str] = set()
    for index, raw in enumerate(raw_artifacts):
        item = _go_artifact(raw, index)
        if item["path"] in {MANIFEST_NAME, CLIENT_SIDECAR_NAME} or item["name"] in names or item["path"] in paths:
            raise _error("manifest_invalid", "product artifact names and paths must be unique and cannot self-reference")
        names.add(item["name"])
        paths.add(item["path"])
        artifacts.append(item)
    actual_shape = {(item["name"], item["path"], item["role"], item["mode"]) for item in artifacts}
    accepted_shapes = {frozenset(expected_artifacts)}
    if format_value == LEGACY_PRODUCT_MANIFEST_FORMAT and target["os"] == "linux":
        accepted_shapes.add(PRODUCT_LINUX_ARTIFACTS)
    if historical_artifacts is not None:
        accepted_shapes.update((HISTORICAL_PRODUCT_LINUX_ARTIFACTS, LEGACY_GO_ARTIFACTS, LEGACY_NATIVE_LINUX_ARTIFACTS, PRODUCT_NATIVE_LINUX_ARTIFACTS))
        if allow_historical_web_config_mode:
            accepted_shapes.add(frozenset({
                *HISTORICAL_PRODUCT_LINUX_ARTIFACTS,
                ("web-config-example", "config/agent-vm-web.json.example", "support", 0o644),
            } - {("web-config-example", "config/agent-vm-web.json.example", "support", 0o640)}))
    if frozenset(actual_shape) not in accepted_shapes:
        raise _error("manifest_artifact_set_invalid", "product artifact set differs from the fixed target allowlist", {"expected": sorted(expected_artifacts), "actual": sorted(actual_shape)})

    actions = _validate_go_actions(
        root["actions"],
        allow_historical_action_set=allow_historical_state_compatibility,
    )
    client_view = _require_mapping(root["client_view"], "client_view")
    if set(client_view) != {"version", "source_revision", "protocol", "transport", "actions"}:
        raise _error("manifest_invalid", "product client_view has an unexpected shape")
    transport = client_view["transport"]
    if client_view["version"] != version or client_view["source_revision"] != source_revision or _require_int(client_view["protocol"], "client_view.protocol", 1) != PROTOCOL_VERSION or transport not in GO_CLIENT_TRANSPORTS:
        raise _error("manifest_invalid", "product client_view identity or transport is invalid")
    if json.dumps(client_view["actions"], sort_keys=True, separators=(",", ":")) != json.dumps(actions, sort_keys=True, separators=(",", ":")):
        raise _error("manifest_invalid", "product client_view actions differ from manifest actions")
    result = {
        "format": format_value,
        "version": version,
        "release_id": release_id,
        "source_revision": source_revision,
        "protocol": PROTOCOL_VERSION,
        "target": {"os": target["os"], "arch": target["arch"]},
        "toolchain": {"bun": PRODUCT_BUN_TOOLCHAIN, "go": PRODUCT_GO_TOOLCHAIN, "cgo_enabled": False},
        "artifacts": artifacts,
        "actions": actions,
        "client_view": {"version": version, "source_revision": source_revision, "protocol": PROTOCOL_VERSION, "transport": transport, "actions": actions},
    }
    if format_value == PRODUCT_MANIFEST_FORMAT:
        compatibility = _require_mapping(root["state_compatibility"], "state_compatibility")
        if set(compatibility) != {"reads", "writes"}:
            raise _error("manifest_state_compatibility_invalid", "state_compatibility has an unexpected shape")
        historical_compatibility: dict[str, list[str]] | None = None
        for key in ("reads", "writes"):
            declared = compatibility[key]
            if declared == list(STATE_CAPABILITY_MARKERS):
                continue
            if (
                allow_historical_state_compatibility
                and isinstance(declared, list)
                and declared
                and declared == [marker for marker in STATE_CAPABILITY_MARKERS if marker in declared]
            ):
                if historical_compatibility is None:
                    historical_compatibility = {}
                historical_compatibility[key] = list(declared)
                continue
            if declared != list(STATE_CAPABILITY_MARKERS):
                raise _error("manifest_state_compatibility_invalid", f"state_compatibility.{key} must declare all state capability markers in order")
        result["state_compatibility"] = historical_compatibility or {"reads": list(STATE_CAPABILITY_MARKERS), "writes": list(STATE_CAPABILITY_MARKERS)}
    return result


def build_go_manifest(
    source_revision: str,
    artifacts: list[Mapping[str, Any]],
    *,
    target: Mapping[str, str] | None = None,
    transport: str = "go-request",
    operations: Mapping[str, Mapping[str, Any]] | None = None,
) -> dict[str, Any]:
    revision = _require_string(source_revision, "source_revision", SOURCE_REVISION_RE)
    selected_target = dict(target or {"os": "linux", "arch": "amd64"})
    if selected_target.get("os") == "linux" and transport == "legacy-bun":
        raise _error("manifest_transport_target_mismatch", "new Linux Go releases require go-request or https transport")
    if transport == "https":
        raise _error("manifest_transport_unavailable", HTTPS_TRANSPORT_UNAVAILABLE)
    actions = {key: dict(value) for key, value in (operations or default_operations()).items()}
    return validate_go_manifest({
        "format": GO_MANIFEST_FORMAT,
        "release_id": revision,
        "source_revision": revision,
        "protocol": PROTOCOL_VERSION,
        "target": selected_target,
        "toolchain": {"go": GO_TOOLCHAIN, "cgo_enabled": False},
        "artifacts": [dict(item) for item in artifacts],
        "actions": actions,
        "client_view": {"release_id": revision, "source_revision": revision, "protocol": PROTOCOL_VERSION, "transport": transport, "actions": actions},
        "retired_units": list(GO_RETIRED_UNITS),
    })


def load_manifest(path: Path) -> dict[str, Any]:
    try:
        info = path.lstat()
        if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode):
            raise _error("manifest_unverified", "release manifest is not a regular file")
        with path.open("r", encoding="utf-8") as handle:
            value = json.load(handle)
    except FileNotFoundError as exc:
        raise _error("manifest_missing", "release manifest is missing") from exc
    except ManifestError:
        raise
    except (OSError, UnicodeError, json.JSONDecodeError) as exc:
        raise _error("manifest_invalid", "release manifest is not valid UTF-8 JSON") from exc
    return validate_manifest(value)


def load_release_manifest(
    path: Path,
    *,
    allow_historical_web_config_mode: bool = False,
    allow_historical_state_compatibility: bool = False,
) -> dict[str, Any]:
    """Load either supported release format; legacy callers keep load_manifest."""
    try:
        info = path.lstat()
        if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode):
            raise _error("manifest_unverified", "release manifest is not a regular file")
        with path.open("r", encoding="utf-8") as handle:
            value = json.load(handle)
    except FileNotFoundError as exc:
        raise _error("manifest_missing", "release manifest is missing") from exc
    except ManifestError:
        raise
    except (OSError, UnicodeError, json.JSONDecodeError) as exc:
        raise _error("manifest_invalid", "release manifest is not valid UTF-8 JSON") from exc
    if isinstance(value, Mapping) and value.get("format") in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}:
        return validate_product_manifest(
            value,
            allow_historical_web_config_mode=allow_historical_web_config_mode,
            allow_historical_state_compatibility=allow_historical_state_compatibility,
        )
    if isinstance(value, Mapping) and value.get("format") == GO_MANIFEST_FORMAT:
        return validate_go_manifest(value, allow_historical_action_set=allow_historical_state_compatibility)
    return validate_manifest(value)


def validate_release_manifest(value: Any) -> dict[str, Any]:
    """Validate either supported release format without executing artifacts."""
    if isinstance(value, Mapping) and value.get("format") in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}:
        return validate_product_manifest(value)
    if isinstance(value, Mapping) and value.get("format") == GO_MANIFEST_FORMAT:
        return validate_go_manifest(value)
    return validate_manifest(value)


def _resolve_regular(root: Path, relative_path: str) -> Path:
    candidate = root / Path(*PurePosixPath(relative_path).parts)
    cursor = root
    parts = PurePosixPath(relative_path).parts
    for index, part in enumerate(parts):
        cursor = cursor / part
        try:
            info = cursor.lstat()
        except FileNotFoundError as exc:
            raise _error("artifact_missing", f"artifact is missing: {relative_path}") from exc
        except OSError as exc:
            raise _error("artifact_unverified", f"artifact cannot be inspected: {relative_path}") from exc
        if stat.S_ISLNK(info.st_mode):
            raise _error("artifact_unverified", f"artifact path contains a symlink: {relative_path}")
        if index < len(parts) - 1 and not stat.S_ISDIR(info.st_mode):
            raise _error("artifact_unverified", f"artifact path contains a non-directory parent: {relative_path}")
    try:
        candidate.resolve().relative_to(root)
    except ValueError as exc:
        raise _error("artifact_path_invalid", "artifact escapes bundle root") from exc
    try:
        info = candidate.lstat()
    except FileNotFoundError as exc:
        raise _error("artifact_missing", f"artifact is missing: {relative_path}") from exc
    except OSError as exc:
        raise _error("artifact_unverified", f"artifact cannot be inspected: {relative_path}") from exc
    if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode):
        raise _error("artifact_unverified", f"artifact is not a regular file: {relative_path}")
    return candidate


def sha256_file(path: Path) -> str:
    digest = sha256()
    try:
        with path.open("rb") as handle:
            for chunk in iter(lambda: handle.read(1024 * 1024), b""):
                digest.update(chunk)
    except OSError as exc:
        raise _error("artifact_unverified", f"artifact cannot be read: {path.name}") from exc
    return digest.hexdigest()


def verify_bundle(root: Path, manifest: Mapping[str, Any] | None = None) -> dict[str, Any]:
    """Verify exact artifact bytes, regular-file type, and declared modes."""
    root = root.resolve()
    if not root.is_dir():
        raise _error("bundle_invalid", "bundle root is not a directory")
    candidate = manifest if manifest is not None else load_release_manifest(root / MANIFEST_NAME)
    if candidate.get("format") in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}:
        return verify_product_bundle(root, candidate)
    checked = validate_manifest(candidate)
    for item in checked["artifacts"]:
        _verify_artifact_file(_resolve_regular(root, item["path"]), item)
    return checked


def verify_go_bundle(
    root: Path,
    manifest: Mapping[str, Any] | None = None,
    *,
    allow_historical_action_set: bool = False,
) -> dict[str, Any]:
    """Verify format-2 Go artifacts without executing the candidate binary."""
    root = root.resolve()
    if not root.is_dir():
        raise _error("bundle_invalid", "bundle root is not a directory")
    checked = validate_go_manifest(
        manifest if manifest is not None else load_release_manifest(root / MANIFEST_NAME),
        allow_historical_action_set=allow_historical_action_set,
    )
    if checked["client_view"]["transport"] == "https":
        raise _error("manifest_transport_unavailable", HTTPS_TRANSPORT_UNAVAILABLE)
    for item in checked["artifacts"]:
        artifact = _resolve_regular(root, item["path"])
        _verify_artifact_file(artifact, item)
        if item["path"] in {"bin/agent-vm-server", "bin/agent-vm-control", "bin/agent-vm-deployd", "bin/agent-vm-deploy"}:
            _verify_elf_target(artifact, checked["target"])
    return checked


def verify_product_bundle(
    root: Path,
    manifest: Mapping[str, Any] | None = None,
    *,
    allow_historical_web_config_mode: bool = False,
    allow_historical_state_compatibility: bool = False,
) -> dict[str, Any]:
    """Verify product artifact bytes, modes, and target ELF headers."""
    root = root.resolve()
    if not root.is_dir():
        raise _error("bundle_invalid", "bundle root is not a directory")
    checked = validate_product_manifest(
        manifest if manifest is not None else load_release_manifest(root / MANIFEST_NAME),
        allow_historical_web_config_mode=allow_historical_web_config_mode,
        allow_historical_state_compatibility=allow_historical_state_compatibility,
    )
    if checked["client_view"]["transport"] == "https":
        raise _error("manifest_transport_unavailable", HTTPS_TRANSPORT_UNAVAILABLE)
    for item in checked["artifacts"]:
        artifact = _resolve_regular(root, item["path"])
        _verify_artifact_file(artifact, item)
        if item["path"] in {"bin/agent-vm-server", "bin/agent-vm-control", "bin/agent-vm-deployd", "bin/agent-vm-deploy"}:
            _verify_elf_target(artifact, checked["target"])
    return checked


def _verify_elf_target(path: Path, target: Mapping[str, Any]) -> None:
    """Validate the static candidate's ELF class and machine without running it."""
    try:
        header = path.read_bytes()[:64]
    except OSError as exc:
        raise _error("artifact_unverified", "Go control binary cannot be read") from exc
    if len(header) < 20 or header[:4] != b"\x7fELF":
        raise _error("binary_format_mismatch", "Go control artifact is not an ELF executable")
    if header[4] != 2 or header[5] != 1:
        raise _error("binary_format_mismatch", "Go control artifact must be little-endian ELF64")
    machine = struct.unpack_from("<H", header, 18)[0]
    expected = {"amd64": 62, "arm64": 183}[target["arch"]]
    if machine != expected:
        raise _error(
            "binary_arch_mismatch",
            "Go control artifact architecture does not match the manifest target",
            {"expected": target["arch"], "machine": machine},
        )


def _verify_artifact_file(path: Path, item: Mapping[str, Any]) -> None:
    try:
        info = path.lstat()
    except FileNotFoundError as exc:
        raise _error("artifact_missing", f"artifact is missing: {item['path']}") from exc
    except OSError as exc:
        raise _error("artifact_unverified", f"artifact cannot be inspected: {item['path']}") from exc
    if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode):
        raise _error("artifact_unverified", f"artifact is not a regular file: {item['path']}")
    actual_mode = stat.S_IMODE(info.st_mode)
    if actual_mode != item["mode"]:
        raise _error("artifact_mode_mismatch", f"artifact mode differs: {item['path']}", {"expected": item["mode"], "actual": actual_mode})
    actual_digest = sha256_file(path)
    if actual_digest != item["sha256"]:
        raise _error("artifact_checksum_mismatch", f"artifact checksum differs: {item['path']}", {"expected": item["sha256"], "actual": actual_digest})


def verify_runtime_bundle(manifest: Mapping[str, Any], artifact_paths: Mapping[str, Path]) -> dict[str, Any]:
    """Verify installed artifacts whose runtime paths differ from bundle paths."""
    checked = validate_release_manifest(manifest)
    for item in checked["artifacts"]:
        path = artifact_paths.get(item["path"])
        if path is None:
            raise _error("artifact_missing", f"runtime artifact path is not configured: {item['path']}")
        _verify_artifact_file(path, item)
    return checked


def verify_client_sidecar(
    root: Path,
    manifest: Mapping[str, Any] | None = None,
    *,
    allow_historical_web_config_mode: bool = False,
    allow_historical_state_compatibility: bool = False,
) -> dict[str, Any]:
    """Verify the derived client-only sidecar without making it an artifact."""
    root = root.resolve()
    candidate = manifest if manifest is not None else load_release_manifest(
        root / MANIFEST_NAME,
        allow_historical_web_config_mode=allow_historical_web_config_mode,
        allow_historical_state_compatibility=allow_historical_state_compatibility,
    )
    if isinstance(candidate, Mapping) and candidate.get("format") in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}:
        checked = validate_product_manifest(
            candidate,
            allow_historical_web_config_mode=allow_historical_web_config_mode,
            allow_historical_state_compatibility=allow_historical_state_compatibility,
        )
    elif isinstance(candidate, Mapping) and candidate.get("format") == GO_MANIFEST_FORMAT:
        checked = validate_go_manifest(
            candidate,
            allow_historical_action_set=allow_historical_state_compatibility,
        )
    else:
        checked = validate_release_manifest(candidate)
    sidecar_path = _resolve_regular(root, CLIENT_SIDECAR_NAME)
    try:
        with sidecar_path.open("r", encoding="utf-8") as handle:
            value = json.load(handle)
    except (OSError, UnicodeError, json.JSONDecodeError) as exc:
        raise _error("client_sidecar_invalid", "client sidecar is not valid UTF-8 JSON") from exc
    if not isinstance(value, Mapping):
        raise _error("client_sidecar_invalid", "client sidecar root must be an object")
    expected_keys = ({"format", "version", "source_revision", "protocol", "client_artifact", "client_dependencies", "client_view"}
                     if checked["format"] in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}
                     else {"format", "release_id", "source_revision", "protocol", "client_artifact", "client_dependencies", "client_view"})
    if set(value) != expected_keys:
        raise _error("client_sidecar_invalid", "client sidecar has an unexpected shape")
    def same_json(left: Any, right: Any) -> bool:
        # Python equality alone accepts True == 1 and 493.0 == 493. The Bun
        # readers preserve JSON numeric token types; publication must agree.
        return json.dumps(left, sort_keys=True) == json.dumps(right, sort_keys=True)
    if checked["format"] in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}:
        if type(value["format"]) is not int or type(value["protocol"]) is not int or value["format"] != checked["format"] or value["version"] != checked["version"] or value["source_revision"] != checked["source_revision"] or value["protocol"] != checked["protocol"]:
            raise _error("client_sidecar_invalid", "product client sidecar identity does not match manifest")
        client_artifacts = [item for item in checked["artifacts"] if item["role"] == "client"]
        if len(client_artifacts) != 1 or not same_json(value["client_artifact"], client_artifacts[0]):
            raise _error("client_sidecar_invalid", "client sidecar artifact does not match manifest")
        expected_dependencies = [item for item in checked["artifacts"] if item["path"] in CLIENT_DEPENDENCY_MODES]
        dependencies = value["client_dependencies"]
        if (not isinstance(dependencies, list) or len(dependencies) != len(CLIENT_DEPENDENCY_MODES)
                or not same_json(sorted(dependencies, key=lambda item: str(item.get("path", "")) if isinstance(item, dict) else ""),
                                 sorted(expected_dependencies, key=lambda item: item["path"]))):
            raise _error("client_sidecar_invalid", "client sidecar dependencies do not match the complete package")
        if not same_json(value["client_view"], checked["client_view"]):
            raise _error("client_sidecar_invalid", "client sidecar view does not match manifest")
        for item in [client_artifacts[0], *expected_dependencies]:
            _verify_artifact_file(_resolve_regular(root, item["path"]), item)
        return checked
    if type(value["format"]) is not int or type(value["protocol"]) is not int or value["format"] != checked["format"] or value["release_id"] != checked["release_id"] or value["source_revision"] != checked["source_revision"] or value["protocol"] != checked["protocol"]:
        raise _error("client_sidecar_invalid", "client sidecar identity does not match manifest")
    client_artifacts = [item for item in checked["artifacts"] if item["role"] == "client"]
    if len(client_artifacts) != 1 or not same_json(value["client_artifact"], client_artifacts[0]):
        raise _error("client_sidecar_invalid", "client sidecar artifact does not match manifest")
    expected_dependencies = [item for item in checked["artifacts"] if item["path"] in CLIENT_DEPENDENCY_MODES]
    dependencies = value["client_dependencies"]
    if (not isinstance(dependencies, list) or len(dependencies) != len(CLIENT_DEPENDENCY_MODES)
            or not same_json(sorted(dependencies, key=lambda item: str(item.get("path", "")) if isinstance(item, dict) else ""),
                             sorted(expected_dependencies, key=lambda item: item["path"]))):
        raise _error("client_sidecar_invalid", "client sidecar dependencies do not match the complete package")
    for item in [client_artifacts[0], *expected_dependencies]:
        _verify_artifact_file(_resolve_regular(root, item["path"]), item)
    if not same_json(value["client_view"], checked["client_view"]):
        raise _error("client_sidecar_invalid", "client sidecar view does not match manifest")
    return checked


def compatibility_for(manifest: Mapping[str, Any], action: str) -> dict[str, Any]:
    checked = validate_release_manifest(manifest)
    if action not in checked["actions"]:
        raise _error("unknown_action", f"action is not declared in the release manifest: {action}")
    spec = checked["actions"][action]
    return {
        "protocol": checked["protocol"],
        "action": action,
        "request": dict(spec["request"]),
        "response": dict(spec["response"]),
        "client_to_control": dict(spec["client_to_control"]),
        "control_to_client": dict(spec["control_to_client"]),
    }


def legacy_capability(action: str) -> dict[str, Any]:
    if action not in ACTION_NAMES:
        raise _error("unknown_action", f"unsupported legacy action: {action}")
    spec = operation_spec()
    return {
        "release_id": LEGACY_RELEASE_ID,
        "protocol": PROTOCOL_VERSION,
        "action": action,
        "request": dict(spec["request"]),
        "accepted_response": {
            "schema_min": 1,
            "schema_max": 1,
            "semantic_min": 1,
            "semantic_max": 1,
        },
        "legacy": True,
    }


def warning(code: str, action: str | None, message: str, detail: Any = None) -> dict[str, Any]:
    value: dict[str, Any] = {"code": code, "message": message}
    if action is not None:
        value["action"] = action
    if detail is not None:
        value["detail"] = detail
    return value


def check_compatibility(
    manifest: Mapping[str, Any],
    action: str,
    peer: Mapping[str, Any] | None,
) -> list[dict[str, Any]]:
    """Validate a peer capability before any journal or native side effect."""
    checked = validate_release_manifest(manifest)
    local_release = checked["source_revision"] if checked["format"] in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT} else checked["release_id"]
    local = compatibility_for(checked, action)
    if peer is None:
        return [warning("legacy_compatibility", action, "peer omitted release capability; using legacy protocol-4 compatibility")]
    peer_map = _require_mapping(peer, "compatibility")
    protocol = _require_int(peer_map.get("protocol"), "compatibility.protocol", 1)
    if protocol != checked["protocol"]:
        raise _error("protocol_mismatch", "peer protocol is not supported", {"expected": checked["protocol"], "actual": protocol})
    if peer_map.get("action") != action:
        raise _error("compatibility_action_mismatch", "peer capability action does not match request action")
    request = _schema(peer_map.get("request"), "compatibility.request")
    accepted_response = _window(peer_map.get("accepted_response"), "compatibility.accepted_response")
    local_request_window = local["client_to_control"]
    local_response = local["response"]
    if not local_request_window["schema_min"] <= request["schema"] <= local_request_window["schema_max"]:
        raise _error("request_schema_incompatible", "request schema is outside the control compatibility window", {"action": action})
    if not local_request_window["semantic_min"] <= request["semantic_revision"] <= local_request_window["semantic_max"]:
        raise _error("request_semantic_incompatible", "request semantic revision is outside the control compatibility window", {"action": action})
    if not accepted_response["schema_min"] <= local_response["schema"] <= accepted_response["schema_max"]:
        raise _error("response_schema_incompatible", "control response schema is not accepted by the client", {"action": action})
    if not accepted_response["semantic_min"] <= local_response["semantic_revision"] <= accepted_response["semantic_max"]:
        raise _error("response_semantic_incompatible", "control response semantic revision is not accepted by the client", {"action": action})
    if "release_id" not in peer_map:
        raise _error("compatibility_invalid", "compatibility.release_id is required for a present capability")
    peer_release = peer_map["release_id"]
    if not isinstance(peer_release, str) or not peer_release:
        raise _error("compatibility_invalid", "compatibility.release_id must be a string")
    if peer_release != LEGACY_RELEASE_ID and RELEASE_ID_RE.fullmatch(peer_release) is None:
        raise _error("compatibility_invalid", "compatibility.release_id must be a Git revision or legacy-protocol-4")
    if peer_release == local_release:
        return []
    return [warning("compatible_release", action, "peer release differs but the requested operation is explicitly compatible", {"peer_release": peer_release, "control_release": local_release})]


def manifest_metadata(manifest: Mapping[str, Any] | None, *, present: bool, verified: bool, legacy: bool = False) -> dict[str, Any]:
    if legacy or manifest is None:
        return {
            "release_id": LEGACY_RELEASE_ID,
            "source_revision": None,
            "protocol": PROTOCOL_VERSION,
            "manifest_present": present,
            "artifacts_verified": verified,
        }
    checked = validate_release_manifest(manifest)
    if checked["format"] in {LEGACY_PRODUCT_MANIFEST_FORMAT, PRODUCT_MANIFEST_FORMAT}:
        return {
            "release_id": checked["source_revision"],
            "source_revision": checked["source_revision"],
            "version": checked["version"],
            "protocol": checked["protocol"],
            "manifest_present": present,
            "artifacts_verified": verified,
        }
    return {
        "release_id": checked["release_id"],
        "source_revision": checked["source_revision"],
        "protocol": checked["protocol"],
        "manifest_present": present,
        "artifacts_verified": verified,
    }


def load_runtime_manifest(path: Path) -> tuple[dict[str, Any] | None, bool, bool, list[dict[str, Any]]]:
    """Load a local manifest, distinguishing absent legacy installs from bad installs."""
    try:
        info = path.lstat()
    except FileNotFoundError:
        return None, False, True, [warning("legacy_compatibility", None, "release manifest is absent; using legacy protocol-4 compatibility")]
    except OSError as exc:
        raise _error("manifest_unverified", "release manifest cannot be inspected") from exc
    if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode):
        raise _error("manifest_unverified", "release manifest is not a regular file")
    manifest = load_release_manifest(path)
    return manifest, True, True, []
