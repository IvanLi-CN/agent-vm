import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { tmpdir } from "node:os";

const root = resolve(import.meta.dir, "../../..");
const read = (path: string) => readFileSync(resolve(root, path), "utf8");
const json = (path: string) => JSON.parse(read(path));
const run = (command: string[], options: Record<string, unknown> = {}) => Bun.spawnSync(command, {
  cwd: root,
  stdout: "pipe",
  stderr: "pipe",
  ...options,
});

const canonicalJson = (value: unknown): string => {
  if (value === null) return "null";
  if (typeof value === "string" || typeof value === "boolean") return JSON.stringify(value);
  if (typeof value === "number") return JSON.stringify(value);
  if (Array.isArray(value)) return `[${value.map(canonicalJson).join(",")}]`;
  if (typeof value === "object") {
    const object = value as Record<string, unknown>;
    return `{${Object.keys(object).sort().map((key) => `${JSON.stringify(key)}:${canonicalJson(object[key])}`).join(",")}}`;
  }
  throw new Error("unsupported canonical JSON value");
};

function createEvidenceSigner(directory: string): { privateKey: string; publicKey: string } {
  const privateKey = join(directory, "evidence-private.pem");
  const publicKey = join(directory, "evidence-public.pem");
  expect(run(["openssl", "genpkey", "-algorithm", "RSA", "-pkeyopt", "rsa_keygen_bits:2048", "-out", privateKey]).exitCode).toBe(0);
  expect(run(["openssl", "pkey", "-in", privateKey, "-pubout", "-out", publicKey]).exitCode).toBe(0);
  chmodSync(privateKey, 0o600);
  chmodSync(publicKey, 0o600);
  return { privateKey, publicKey };
}

function signedEvidence(path: string, payload: Record<string, unknown>, privateKey: string): void {
  const canonicalPath = `${path}.canonical`;
  const signaturePath = `${path}.sig`;
  writeFileSync(canonicalPath, canonicalJson(payload), { mode: 0o600 });
  const result = run(["openssl", "dgst", "-sha256", "-sign", privateKey, "-out", signaturePath, canonicalPath]);
  expect(result.exitCode).toBe(0);
  writeFileSync(path, JSON.stringify({ payload, signature: readFileSync(signaturePath).toString("base64") }), { mode: 0o600 });
}

function evidencePayload(source: string, evidenceId: string, overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    schema_version: 1,
    producer: "agent-vm-control",
    evidence_id: evidenceId,
    state_write_fenced: true,
    workers_quiescent: true,
    sqlite_writers_closed: true,
    release_fence_path: "/run/agent-vm-native/release-activation.fence",
    fence_generation: 1,
    state_epoch: "epoch-1",
    state_generation: "6728b2001bc842af236929770c506c5dca42faca834859e693d7b9ff7d969cf6",
    trusted_commit: "commit-1",
    observed_at: new Date(Date.now() - 1000).toISOString(),
    expires_at: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
    source_sha256: createHash("sha256").update(readFileSync(source)).digest("hex"),
    source_size: statSync(source).size,
    ...overrides,
  };
}

test("blue-green deployment metadata and static validator stay pinned", () => {
  const metadata = json("deploy/assets/blue-green/deployment-components.json");
  expect(metadata.caddy.version).toBe("2.11.7");
  expect(metadata.rqlite.version).toBe("10.5.2");
  expect(metadata.rqlite.supported_architectures).toEqual(["amd64", "arm64"]);
  expect(metadata.policy.automatic_install).toBe(false);
  expect(metadata.caddy.artifacts[0].sha512).toHaveLength(128);
  expect(metadata.rqlite.artifacts).toHaveLength(2);
  expect(metadata.rqlite.artifacts[1].arch).toBe("arm64");
  expect(metadata.rqlite.artifacts[1].sha256).toHaveLength(64);
  expect(json(".github/release-contract.json").deployment_artifacts.components).toHaveLength(2);

  const result = run([process.execPath, resolve(root, "deploy/scripts/validate_blue_green_deployment.ts")]);
  expect(result.exitCode).toBe(0);
  const output = JSON.parse(new TextDecoder().decode(result.stdout));
  expect(output.verdict).toBe("pass");
  expect(output.isolated_runtime_required).toBe(true);
});

test("deployment examples keep the edge and state boundaries fail-closed", () => {
  const caddy = read("deploy/assets/blue-green/Caddyfile.example");
  expect(caddy).toContain("admin off");
  expect(caddy).toContain("\tlog default");
  expect(caddy).toContain("reverse_proxy unix//var/lib/agent-vm-native/active/app.sock");
  expect(caddy).toContain("request>uri regexp");
  expect(caddy).not.toContain("tls_insecure_skip_verify");
  expect(caddy).toContain("@internal path /internal/v1/*");
  expect(caddy).toContain("respond 404");

  const rqlite = read("deploy/assets/systemd/agent-vm-rqlite.service");
  expect(rqlite).toContain("User=agent-vm-rqlite");
  expect(rqlite).toContain("SupplementaryGroups=agent-vm-web");
  expect(rqlite).toContain("-http-addr 127.0.0.1:4001");
  expect(rqlite).toContain("-auth /etc/agent-vm-native/rqlite/auth.json");
  expect(rqlite).not.toContain("0.0.0.0");

  const slot = read("deploy/assets/systemd/agent-vm-native@.service");
  expect(slot).toContain("ExecStart=/var/lib/agent-vm-native/slots/%i/bin/agent-vm-server");
  expect(slot).toContain("--manifest /var/lib/agent-vm-native/slots/%i/release-manifest.json");
  expect(slot).toContain("Environment=HOME=/var/lib/agent-vm-native");
  expect(slot).not.toContain("BindReadOnlyPaths=");
  const deployd = read("deploy/assets/systemd/agent-vm-deployd.service");
  expect(deployd).toContain("agent-vm-deploy serve --config /etc/agent-vm-native/deployd.json");
  expect(deployd).toContain("ReadWritePaths=/var/lib/agent-vm-native /run/agent-vm-native");
  expect(deployd).not.toContain("Requires=agent-vm-rqlite.service");
  expect(deployd).not.toContain("RuntimeDirectory=agent-vm-native");
  expect(deployd).not.toContain("Wants=agent-vm-native@blue.service agent-vm-native@green.service");
  expect(deployd).toContain("After=agent-vm-native@blue.service agent-vm-native@green.service");
  // The adapter lives in bin/ before account migration and in maintenance/
  // after; the unit resolves it, so assert the command rather than the path.
  expect(slot).toContain("wait-authority --slot %i --timeout 55");
  expect(slot).toContain("wait-process --slot %i --timeout 55");
  expect(slot).toContain("/opt/agent-vm-native/maintenance/agent-vm-deploy");
  expect(slot).toContain("/opt/agent-vm-native/bin/agent-vm-deploy");
  const deploydConfig = json("deploy/assets/deployd.json.example");
  expect(deploydConfig.migration.legacy_unit).toBe("agent-vm-native.service");
  expect(deploydConfig.migration.rqlite_unit).toBe("agent-vm-rqlite.service");
  expect(deploydConfig.migration.rqlite_url).toBe("https://127.0.0.1:4001");
  expect(deploydConfig.migration.rqlite_ca_file).toBe("/etc/agent-vm-native/tls/rqlite/server.crt");
  expect(deploydConfig.migration.rqlite_auth_file).toBe("/etc/agent-vm-native/rqlite/auth.json");
  const caddyUnit = read("deploy/assets/systemd/agent-vm-caddy.service");
  expect(caddyUnit).toContain("User=caddy");
  expect(caddyUnit).toContain("ConditionPathExists=/var/lib/agent-vm-native/active/app.sock");
  expect(caddyUnit).toContain("ExecStartPre=/usr/bin/test -S /var/lib/agent-vm-native/active/app.sock");
  const sysusers = read("deploy/assets/sysusers.d/agent-vm-native.conf");
  expect(sysusers).toContain("u caddy");
});

test("CA generation and state preflight require operator evidence", () => {
  const temporaryRoot = mkdtempSync(join(tmpdir(), "agent-vm-blue-green-test-"));
  try {
    const caDir = join(temporaryRoot, "ca");
    const ca = run(["bash", resolve(root, "deploy/scripts/generate_deployment_ca.sh"), "--output-dir", caDir, "--hostname", "localhost"]);
    expect(ca.exitCode).toBe(0);
    expect(existsSync(join(caDir, "ca.crt"))).toBe(true);
    expect(statSync(join(caDir, "ca.key")).mode & 0o777).toBe(0o600);
    expect(statSync(join(caDir, "caddy/server.key")).mode & 0o777).toBe(0o600);

    const source = join(temporaryRoot, "state.sqlite3");
    const database = run(["python3", "-c", "import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.execute(\"CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)\"); c.execute(\"CREATE TABLE tasks (session_id TEXT NOT NULL, generation INTEGER NOT NULL)\"); c.execute(\"INSERT INTO meta VALUES ('state_epoch','epoch-1')\"); c.execute(\"INSERT INTO tasks VALUES ('session-1',7)\"); c.commit(); c.close()", source]);
    expect(database.exitCode).toBe(0);
    const signer = createEvidenceSigner(temporaryRoot);
    const invalidEvidence = join(temporaryRoot, "invalid.json");
    signedEvidence(invalidEvidence, evidencePayload(source, "invalid-0001", { workers_quiescent: false }), signer.privateKey);
    const rejected = run([process.execPath, resolve(root, "skills/agent-vm-ops/scripts/agent_vm_state_migration.ts"), "preflight", "--source", source, "--evidence", invalidEvidence, "--evidence-public-key", signer.publicKey, "--output-dir", join(temporaryRoot, "rejected")]);
    expect(rejected.exitCode).not.toBe(0);

    const evidence = join(temporaryRoot, "evidence.json");
    signedEvidence(evidence, evidencePayload(source, "valid-0001"), signer.privateKey);
    const reservedOutput = join(temporaryRoot, "reserved-output");
    mkdirSync(reservedOutput);
    writeFileSync(join(reservedOutput, ".agent-vm-state-migration.lock"), '{"pid":1}\n', { mode: 0o600 });
    const reserved = run([process.execPath, resolve(root, "skills/agent-vm-ops/scripts/agent_vm_state_migration.ts"), "preflight", "--source", source, "--evidence", evidence, "--evidence-public-key", signer.publicKey, "--output-dir", reservedOutput]);
    expect(reserved.exitCode).not.toBe(0);
    expect(new TextDecoder().decode(reserved.stderr)).toContain("output-dir is already reserved");
    const tamperedEvidence = join(temporaryRoot, "tampered-evidence.json");
    const tampered = JSON.parse(readFileSync(evidence, "utf8"));
    tampered.payload.trusted_commit = "forged-commit";
    writeFileSync(tamperedEvidence, JSON.stringify(tampered), { mode: 0o600 });
    const tamperedResult = run([process.execPath, resolve(root, "skills/agent-vm-ops/scripts/agent_vm_state_migration.ts"), "preflight", "--source", source, "--evidence", tamperedEvidence, "--evidence-public-key", signer.publicKey, "--output-dir", join(temporaryRoot, "tampered-output")]);
    expect(tamperedResult.exitCode).not.toBe(0);
    const migrationDir = join(temporaryRoot, "migration");
    const preflight = run([process.execPath, resolve(root, "skills/agent-vm-ops/scripts/agent_vm_state_migration.ts"), "preflight", "--source", source, "--evidence", evidence, "--evidence-public-key", signer.publicKey, "--output-dir", migrationDir]);
    expect(preflight.exitCode).toBe(0);
    expect(existsSync(join(migrationDir, "state.sqlite3"))).toBe(true);
    expect(existsSync(join(migrationDir, ".agent-vm-state-migration.lock"))).toBe(false);
    const manifest = JSON.parse(readFileSync(join(migrationDir, "snapshot-manifest.json"), "utf8"));
    expect(manifest.fence.sqlite_writers_closed).toBe(true);
    expect(manifest.state_epoch).toBe("epoch-1");

    // The deploy/ compatibility entrypoint imports the Skill implementation and
    // then re-runs it as a child process, so one preflight must stay one
    // preflight and keep the reserved directory empty only until it writes.
    const wrappedDir = join(temporaryRoot, "wrapped-migration");
    const wrapped = run([process.execPath, resolve(root, "deploy/scripts/agent_vm_state_migration.ts"), "preflight", "--source", source, "--evidence", evidence, "--evidence-public-key", signer.publicKey, "--output-dir", wrappedDir]);
    expect(new TextDecoder().decode(wrapped.stderr)).not.toContain("output-dir must be empty");
    expect(wrapped.exitCode).toBe(0);
    expect(existsSync(join(wrappedDir, "snapshot-manifest.json"))).toBe(true);
    expect(existsSync(join(wrappedDir, ".agent-vm-state-migration.lock"))).toBe(false);

    const blockedSource = join(temporaryRoot, "blocked.sqlite3");
    const blockedDatabase = run(["python3", "-c", "import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.executescript(\"CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL); INSERT INTO meta VALUES ('state_epoch','epoch-1'); CREATE TABLE tasks (session_id TEXT NOT NULL, generation INTEGER NOT NULL); INSERT INTO tasks VALUES ('session-1',7); CREATE TABLE operations (operation_id TEXT, response_json TEXT); INSERT INTO operations VALUES ('lifecycle-pending', '{\\\"outcome\\\":\\\"pending\\\"}'); CREATE TABLE management_operations (operation_id TEXT, status TEXT); INSERT INTO management_operations VALUES ('blocked-upload','awaiting_upload');\"); c.commit(); c.close()", blockedSource]);
    expect(blockedDatabase.exitCode).toBe(0);
    const blockedEvidence = join(temporaryRoot, "blocked-evidence.json");
    signedEvidence(blockedEvidence, evidencePayload(blockedSource, "blocked-0001"), signer.privateKey);
    const blocked = run([process.execPath, resolve(root, "skills/agent-vm-ops/scripts/agent_vm_state_migration.ts"), "preflight", "--source", blockedSource, "--evidence", blockedEvidence, "--evidence-public-key", signer.publicKey, "--output-dir", join(temporaryRoot, "blocked-output")]);
    expect(blocked.exitCode).not.toBe(0);

    // An operator-reconciled unknown row no longer blocks the preflight; the same
    // row without the marker still does.
    const reconciledSource = join(temporaryRoot, "reconciled-unknown.sqlite3");
    const reconciledDatabase = run(["python3", "-c", "import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.executescript(\"CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL); INSERT INTO meta VALUES ('state_epoch','epoch-1'); CREATE TABLE tasks (session_id TEXT NOT NULL, generation INTEGER NOT NULL); INSERT INTO tasks VALUES ('session-1',7); CREATE TABLE operations (operation_id TEXT, response_json TEXT); INSERT INTO operations VALUES ('unknown-reconciled', '{\\\"outcome\\\":\\\"error\\\",\\\"error\\\":{\\\"code\\\":\\\"operation_outcome_unknown\\\"},\\\"_historical_reconciled\\\":{\\\"status\\\":\\\"reconciled\\\"}}');\"); c.commit(); c.close()", reconciledSource]);
    expect(reconciledDatabase.exitCode).toBe(0);
    const reconciledEvidence = join(temporaryRoot, "reconciled-evidence.json");
    signedEvidence(reconciledEvidence, evidencePayload(reconciledSource, "reconciled-0001"), signer.privateKey);
    const reconciled = run([process.execPath, resolve(root, "skills/agent-vm-ops/scripts/agent_vm_state_migration.ts"), "preflight", "--source", reconciledSource, "--evidence", reconciledEvidence, "--evidence-public-key", signer.publicKey, "--output-dir", join(temporaryRoot, "reconciled-output")]);
    expect(reconciled.exitCode).toBe(0);

    const unreconciledSource = join(temporaryRoot, "unreconciled-unknown.sqlite3");
    const unreconciledDatabase = run(["python3", "-c", "import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.executescript(\"CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL); INSERT INTO meta VALUES ('state_epoch','epoch-1'); CREATE TABLE tasks (session_id TEXT NOT NULL, generation INTEGER NOT NULL); INSERT INTO tasks VALUES ('session-1',7); CREATE TABLE operations (operation_id TEXT, response_json TEXT); INSERT INTO operations VALUES ('unknown-unreconciled', '{\\\"outcome\\\":\\\"error\\\",\\\"error\\\":{\\\"code\\\":\\\"operation_outcome_unknown\\\"}}');\"); c.commit(); c.close()", unreconciledSource]);
    expect(unreconciledDatabase.exitCode).toBe(0);
    const unreconciledEvidence = join(temporaryRoot, "unreconciled-evidence.json");
    signedEvidence(unreconciledEvidence, evidencePayload(unreconciledSource, "unreconciled-0001"), signer.privateKey);
    const unreconciled = run([process.execPath, resolve(root, "skills/agent-vm-ops/scripts/agent_vm_state_migration.ts"), "preflight", "--source", unreconciledSource, "--evidence", unreconciledEvidence, "--evidence-public-key", signer.publicKey, "--output-dir", join(temporaryRoot, "unreconciled-output")]);
    expect(unreconciled.exitCode).not.toBe(0);
  } finally {
    rmSync(temporaryRoot, { recursive: true, force: true });
  }
});

test("cutover dry-run accepts only a verified blue or green layout", () => {
  expect(read("deploy/scripts/agent_vm_cutover.sh")).toContain("mv -Tf --");
  const temporaryRoot = mkdtempSync(join(tmpdir(), "agent-vm-cutover-test-"));
  try {
    const layout = join(temporaryRoot, "layout");
    const runtime = join(temporaryRoot, "runtime");
    mkdirSync(join(layout, "slots/blue"), { recursive: true });
    mkdirSync(join(runtime, "blue"), { recursive: true });
    writeFileSync(join(layout, "slots/blue/release-manifest.json"), "{}\n");
    symlinkSync(join(runtime, "blue/app.sock"), join(layout, "slots/blue/app.sock"));
    const accepted = run(["bash", resolve(root, "deploy/scripts/agent_vm_cutover.sh"), "--root", layout, "--runtime-root", runtime, "--slot", "blue", "--dry-run"]);
    expect(accepted.exitCode).toBe(0);
    expect(JSON.parse(new TextDecoder().decode(accepted.stdout)).candidate).toBe("blue");
    const rejected = run(["bash", resolve(root, "deploy/scripts/agent_vm_cutover.sh"), "--root", layout, "--runtime-root", runtime, "--slot", "red", "--dry-run"]);
    expect(rejected.exitCode).not.toBe(0);
  } finally {
    rmSync(temporaryRoot, { recursive: true, force: true });
  }
});
