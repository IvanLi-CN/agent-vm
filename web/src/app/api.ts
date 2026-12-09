import { emptyReferences, mockState, observationForVM } from "./mockData";
import type { ActionPreview, AgentToken, AuditEvent, ImageImportRequest, ManagedImage, ManagedVM, ManagementSession, Operation, Overview, PublicStatus, SystemStatus, TokenCreateResult, TokenPage, TokenRevokePreview, TokenScope, VMObservation, VMPage, VMSortKey, VMSortOrder, VMUsage } from "./types";
import { observationIsStale } from "./format";
import { optionalAuditReason } from "./validation";
import { demoForcedOutcome, demoMutationError, emitDemoChange, getMockState, isDemoRuntime } from "../demo/runtime";

const useRealApi = import.meta.env.VITE_MANAGEMENT_API === "real" && !isDemoRuntime();
export const managementReturnPaths = ["/", "/vms", "/images", "/operations", "/system"] as const;
const managementReturnPathSet = new Set<string>(managementReturnPaths);

type RealRequestOptions = { contentType?: string | null };

export class ManagementRequestError extends Error {
  readonly code: string;
  readonly phase: string | null;
  readonly operationId: string | null;
  readonly safeFields: Record<string, unknown> | null;
  readonly retryable: boolean;

  constructor(code: string, phase: string | null = null, operationId: string | null = null, safeFields: Record<string, unknown> | null = null, retryable = false) {
    super(code);
    this.name = "ManagementRequestError";
    this.code = code;
    this.phase = phase;
    this.operationId = operationId;
    this.safeFields = safeFields;
    this.retryable = retryable;
  }
}

export function isManagementApiEnabled(): boolean {
  return useRealApi;
}

export function normalizeManagementReturnPath(path: string | null | undefined): string {
  return path && managementReturnPathSet.has(path) ? path : "/";
}

export function getManagementLoginHref(path?: string): string {
  const returnTo = normalizeManagementReturnPath(path ?? (typeof window === "undefined" ? "/" : window.location.pathname));
  return `/api/v1/auth/oidc/start?return_to=${encodeURIComponent(returnTo)}`;
}

export function subscribeManagementAuthFailures(listener: ManagementAuthFailureListener): () => void {
  managementAuthFailureListeners.add(listener);
  return () => managementAuthFailureListeners.delete(listener);
}

export function isManagementAuthFailure(error: unknown): error is ManagementRequestError {
  return error instanceof ManagementRequestError && (error.code === "authentication_required" || error.code === "csrf_invalid");
}

export function clearManagementSession(error?: ManagementRequestError): void {
  csrfToken = null;
  csrfExpiresAt = 0;
  managementSession = null;
  managementRequestsEnabled = false;
  if (error) managementAuthFailureListeners.forEach((listener) => listener(error));
}

let csrfToken: string | null = null;
let csrfExpiresAt = 0;
let managementSession: ManagementSession | null = null;
let sessionPromise: Promise<ManagementSession> | null = null;
let managementRequestsEnabled = true;
type ManagementAuthFailureListener = (error: ManagementRequestError) => void;
const managementAuthFailureListeners = new Set<ManagementAuthFailureListener>();
const mockTokenCreates = new Map<string, { metadata: AgentToken; request: string }>();
const mockTokenRevocations = new Map<string, { operation: Operation; request: string }>();
const mockTokenRevocationPreviews = new Map<string, { tokenId: string; targetVersion: string; expiresAt: string }>();

function cloneTokenMetadata(token: AgentToken): AgentToken {
  return { ...token, scopes: [...token.scopes] };
}

function cloneOperation(operation: Operation): Operation {
  return {
    ...operation,
    actor: { ...operation.actor },
    target: { ...operation.target },
    result: operation.result ? { ...operation.result, token_metadata: operation.result.token_metadata ? cloneTokenMetadata(operation.result.token_metadata) : operation.result.token_metadata } : null,
    error: operation.error ? { ...operation.error, safe_fields: operation.error.safe_fields ? { ...operation.error.safe_fields } : operation.error.safe_fields } : null,
  };
}

export function createOperationId(): string {
  const cryptoApi = typeof globalThis !== "undefined" ? globalThis.crypto : undefined;
  if (cryptoApi?.randomUUID) return cryptoApi.randomUUID();
  const bytes = new Uint8Array(16);
  if (cryptoApi && typeof cryptoApi.getRandomValues === "function") cryptoApi.getRandomValues(bytes);
  else for (let index = 0; index < bytes.length; index += 1) bytes[index] = Math.floor(Math.random() * 256);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (value) => value.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

async function requestJSON<T>(path: string, init: RequestInit | undefined, options: RealRequestOptions = {}): Promise<T> {
  const headers = new Headers(init?.headers);
  headers.set("Accept", "application/json");
  if (options.contentType !== null && !headers.has("Content-Type")) headers.set("Content-Type", options.contentType ?? "application/json");
  const response = await fetch(`/api/v1${path}`, { credentials: "same-origin", ...init, headers });
  if (response.ok) return JSON.parse(await response.text()) as T;
  const raw = await response.text();
  let body: (T & { error?: { code?: string; phase?: string; operation_id?: string; retryable?: boolean; safe_fields?: Record<string, unknown> } }) | null = null;
  if (raw) {
    try {
      body = JSON.parse(raw) as T & { error?: { code?: string; phase?: string; operation_id?: string; retryable?: boolean; safe_fields?: Record<string, unknown> } };
    } catch {
      body = null;
    }
  }
  throw new ManagementRequestError(body?.error?.code ?? "internal_error", body?.error?.phase ?? null, body?.error?.operation_id ?? null, body?.error?.safe_fields ?? null, body?.error?.retryable === true);
}

function sessionIsFresh(): boolean {
  return Boolean(csrfToken && managementSession && Date.now() < csrfExpiresAt - 5_000);
}

function isValidManagementSession(value: unknown): value is ManagementSession {
  if (!value || typeof value !== "object") return false;
  const session = value as Partial<ManagementSession>;
  return typeof session.issuer === "string" && session.issuer.length > 0
    && typeof session.subject === "string" && session.subject.length > 0
    && session.role === "administrator"
    && Array.isArray(session.capabilities) && session.capabilities.every((capability) => typeof capability === "string")
    && typeof session.csrf_token === "string" && session.csrf_token.length > 0
    && typeof session.expires_at === "string" && Number.isFinite(Date.parse(session.expires_at))
    && Date.parse(session.expires_at) > Date.now();
}

async function loadManagementSession(): Promise<ManagementSession> {
  if (sessionIsFresh() && managementSession) return managementSession;
  csrfToken = null;
  managementSession = null;
  if (!sessionPromise) {
    sessionPromise = requestJSON<ManagementSession>("/session", undefined)
      .then((session) => {
        if (!isValidManagementSession(session)) throw new ManagementRequestError("state_unavailable", "authentication", null, null, true);
        managementSession = session;
        csrfToken = session.csrf_token;
        csrfExpiresAt = Date.parse(session.expires_at);
        managementRequestsEnabled = true;
        return session;
      })
      .catch((error) => {
        if (isManagementAuthFailure(error)) clearManagementSession(error);
        throw error;
      })
      .finally(() => {
        sessionPromise = null;
      });
  }
  return sessionPromise;
}

async function ensureSession(): Promise<string> {
  if (sessionIsFresh() && csrfToken) return csrfToken;
  csrfToken = null;
  managementSession = null;
  return (await loadManagementSession()).csrf_token;
}

async function realRequest<T>(path: string, init?: RequestInit, options: RealRequestOptions = {}): Promise<T> {
  const method = (init?.method ?? "GET").toUpperCase();
  if (path === "/session" && method === "GET") return loadManagementSession() as Promise<T>;
  if (!managementRequestsEnabled) throw new ManagementRequestError("authentication_required", "authentication");
  const headers = new Headers(init?.headers);
  if (method !== "GET" && method !== "HEAD") headers.set("X-CSRF-Token", await ensureSession());
  else await ensureSession();
  try {
    const result = await requestJSON<T>(path, { ...init, headers }, options);
    return result;
  } catch (error) {
    if (isManagementAuthFailure(error)) clearManagementSession(error);
    throw error;
  }
}

function delay<T>(value: T): Promise<T> {
  return new Promise((resolve) => globalThis.setTimeout(() => resolve(value), 120));
}

function mockStateForRequest(): typeof mockState {
  if (isDemoRuntime()) {
    const mutationError = demoMutationError();
    if (mutationError === "network_unavailable") throw new ManagementRequestError(mutationError);
  }
  return getMockState();
}

function assertMockMutationAllowed(): void {
  if (!isDemoRuntime()) return;
  const error = demoMutationError();
  if (error) throw new ManagementRequestError(error);
}

export async function getManagementSession(): Promise<ManagementSession> {
  if (useRealApi) return realRequest<ManagementSession>("/session");
  return delay(mockState.session);
}

export async function getOverview(): Promise<Overview> {
  return useRealApi ? realRequest<Overview>("/overview") : delay(mockStateForRequest().overview);
}

export async function getPublicStatus(): Promise<PublicStatus> {
  if (useRealApi) return requestJSON<PublicStatus>("/public/status", undefined, { contentType: null });
  const overview = mockStateForRequest().overview;
  const native = overview.sources.find((source) => source.name === "native");
  const ready = overview.admission.ready === true && overview.admission.draining !== true;
  return delay({
    state: overview.admission.ready === null ? "unknown" : ready ? "available" : "degraded",
    active_sessions: overview.task_counts.active,
    observed_at: overview.observed_at,
    observation_state: native?.state ?? "unverified",
    stale_after_seconds: native?.stale_after_seconds ?? 60,
  });
}

export async function listVMs(filters: { q?: string; state?: string; leaseState?: string; hold?: string; cursor?: string; sort?: VMSortKey; order?: VMSortOrder; includeUsage?: boolean } = {}): Promise<VMPage> {
  if (useRealApi) {
    const search = new URLSearchParams({ limit: "25" });
    if (filters.q) search.set("q", filters.q);
    if (filters.state && filters.state !== "all") search.set("state", filters.state);
    if (filters.leaseState && filters.leaseState !== "all") search.set("lease_state", filters.leaseState);
    if (filters.hold && filters.hold !== "all") search.set("hold", filters.hold);
    if (filters.cursor) search.set("cursor", filters.cursor);
    if (filters.sort) search.set("sort", filters.sort);
    if (filters.order) search.set("order", filters.order);
    if (filters.includeUsage) search.set("include", "usage");
    return realRequest<VMPage>(`/vms?${search.toString()}`);
  }
  const normalized = filters.q?.toLowerCase() ?? "";
  const state = mockStateForRequest();
  const filtered = state.vms.filter((vm) => (!normalized || `${vm.task_id} ${vm.session_id}`.toLowerCase().includes(normalized)) && (!filters.state || filters.state === "all" || vm.state === filters.state) && (!filters.leaseState || filters.leaseState === "all" || vm.lease.state === filters.leaseState) && (!filters.hold || filters.hold === "all" || (filters.hold === "held") === Boolean(vm.pinned)));
  const sort = filters.sort ?? "task_id";
  const order = filters.order ?? "asc";
  const items = [...filtered].sort((left, right) => compareMockVMs(left, right, sort, order));
  let usagePartial = false;
  const withUsage = filters.includeUsage ? items.map((vm) => {
    const usage = mockVMUsage(vm);
    if (vm.state === "active" && !mockUsageComplete(usage)) usagePartial = true;
    return { ...vm, usage };
  }) : items;
  let usageUnavailable = false;
  if (filters.includeUsage) {
    const activeUsage = withUsage.filter((vm) => vm.state === "active");
    usageUnavailable = activeUsage.length > 0 && activeUsage.every((vm) => !vm.usage || vm.usage.state !== "available");
  }
  return delay({ items: withUsage, page: { limit: 25, next_cursor: null }, usage_partial: filters.includeUsage ? usagePartial : undefined, usage_unavailable: filters.includeUsage ? usageUnavailable : undefined });
}

function compareMockVMs(left: ManagedVM, right: ManagedVM, sort: VMSortKey, order: VMSortOrder): number {
  const direction = order === "desc" ? -1 : 1;
  const leftValue = mockVMSortValue(left, sort);
  const rightValue = mockVMSortValue(right, sort);
  if (leftValue === null && rightValue !== null) return 1;
  if (rightValue === null && leftValue !== null) return -1;
  if (typeof leftValue === "number" && typeof rightValue === "number" && leftValue !== rightValue) return leftValue < rightValue ? -direction : direction;
  if (typeof leftValue === "string" && typeof rightValue === "string" && leftValue !== rightValue) return leftValue < rightValue ? -direction : direction;
  if (left.task_id === right.task_id) return 0;
  return left.task_id < right.task_id ? -direction : direction;
}

function mockVMSortValue(vm: ManagedVM, sort: VMSortKey): number | string | null {
  switch (sort) {
    case "updated_at": return vm.updated_at;
    case "session_id": return vm.session_id;
    case "state": return vm.state;
    case "lease_expires_at": return vm.lease.expires_at;
    case "cpu": return vm.resources.cpu_vcpu;
    case "memory": return vm.resources.memory_bytes === null ? null : Number(vm.resources.memory_bytes);
    case "disk": return vm.resources.disk_bytes === null ? null : Number(vm.resources.disk_bytes);
    default: return vm.task_id;
  }
}

function mockVMUsage(vm: ManagedVM): VMUsage {
  if (vm.state !== "active") {
    return {
      state: "unavailable", observed_at: null, stale_after_seconds: 30, safe_code: "not_active",
      cpu_usage_percent: { state: "unverified", value: null, observed_at: null },
      memory_used_bytes: { state: "unverified", value_bytes: null, observed_at: null },
      disk_used_bytes: { state: "unverified", value_bytes: null, observed_at: null },
    };
  }
  const observation = observationForVM(vm);
  return {
    state: observation.observation_state,
    observed_at: observation.observed_at,
    stale_after_seconds: observation.stale_after_seconds,
    safe_code: observation.safe_code,
    cpu_usage_percent: observation.metrics.cpu_usage_percent,
    memory_used_bytes: observation.metrics.memory_used_bytes,
    disk_used_bytes: observation.metrics.disk_used_bytes,
  };
}

function mockUsageComplete(usage: VMUsage): boolean {
  if (usage.state !== "available" || !usage.observed_at || observationIsStale(usage.observed_at, usage.stale_after_seconds, Date.now())) return false;
  return [usage.cpu_usage_percent, usage.memory_used_bytes, usage.disk_used_bytes].every((metric) =>
    metric.state === "available" && ("value" in metric ? metric.value !== null : metric.value_bytes !== null));
}

export async function getVMObservation(taskId: string): Promise<VMObservation> {
  if (useRealApi) return realRequest<VMObservation>(`/vms/${encodeURIComponent(taskId)}/observation`);
  const vm = mockStateForRequest().vms.find((candidate) => candidate.task_id === taskId);
  if (!vm) throw new ManagementRequestError("not_found");
  return delay(observationForVM(vm));
}

export async function getVM(taskId: string): Promise<ManagedVM> {
  if (useRealApi) return realRequest<ManagedVM>(`/vms/${encodeURIComponent(taskId)}`);
  const vm = mockStateForRequest().vms.find((candidate) => candidate.task_id === taskId);
  if (!vm) throw new ManagementRequestError("not_found");
  return delay(vm);
}

export async function listImages(query = "", cursor?: string): Promise<{ items: ManagedImage[]; page: { limit: number; next_cursor: string | null }; default_fingerprint: string | null; selection_version: string; catalog_version: string }> {
  if (useRealApi) return realRequest(`/images?limit=25${query ? `&q=${encodeURIComponent(query)}` : ""}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`);
  const normalized = query.toLowerCase();
  const state = mockStateForRequest();
  const items = state.images.filter((image) => !normalized || `${image.name??""} ${image.version_label} ${image.fingerprint}`.toLowerCase().includes(normalized));
  return delay({ items, page: { limit: 25, next_cursor: null }, default_fingerprint: state.images.find((image) => image.is_default)?.fingerprint ?? null, selection_version: state.image_selection_version, catalog_version: state.image_catalog_version });
}

export async function listTokens(cursor?: string): Promise<TokenPage> {
  if (useRealApi) return realRequest<TokenPage>(`/tokens?limit=25${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`);
  const offset = cursor ? Number(/^mock-token:(\d+)$/.exec(cursor)?.[1] ?? NaN) : 0;
  if (!Number.isSafeInteger(offset) || offset < 0) throw new ManagementRequestError("invalid_request", "validation");
  const limit = 25;
  const pageItems = mockState.tokens.slice(offset, offset + limit).map(cloneTokenMetadata);
  const nextOffset = offset + pageItems.length;
  return delay({ items: pageItems, page: { limit, next_cursor: nextOffset < mockState.tokens.length ? `mock-token:${nextOffset}` : null } });
}

export async function getOperation(operationId: string): Promise<Operation> {
  if (useRealApi) return realRequest<Operation>(`/operations/${encodeURIComponent(operationId)}`);
  const operation = mockState.operations.find((candidate) => candidate.operation_id === operationId);
  if (!operation) throw new ManagementRequestError("not_found", "reconciliation", operationId);
  return delay(cloneOperation(operation));
}

export async function createAgentToken(scopes: TokenScope[], expiresAt: string, reason?: string, operationId = createOperationId()): Promise<TokenCreateResult> {
  const providedReason = optionalAuditReason(reason);
  const body = { operation_id: operationId, scopes, expires_at: expiresAt, ...(providedReason !== undefined ? { reason: providedReason } : {}) };
  if (useRealApi) return realRequest<TokenCreateResult>("/tokens", { method: "POST", body: JSON.stringify(body) });
  const request = JSON.stringify({ scopes: [...scopes].sort(), expires_at: expiresAt, reason: providedReason ?? null });
  const previous = mockTokenCreates.get(operationId);
  if (previous) {
    if (previous.request !== request) throw new ManagementRequestError("operation_conflict", "precondition", operationId);
    return delay({ operation_id: operationId, metadata: cloneTokenMetadata(previous.metadata), plaintext_disclosure: "consumed" });
  }
  const tokenId = `tok_${createOperationId().replaceAll("-", "").slice(0, 24)}`;
  const metadata: AgentToken = { token_id: tokenId, resource_version: `token:${tokenId}:revision-1`, scopes: [...scopes], created_at: new Date().toISOString(), expires_at: expiresAt, revoked_at: null };
  const storedMetadata = cloneTokenMetadata(metadata);
  mockState.tokens.unshift(storedMetadata);
  mockTokenCreates.set(operationId, { metadata: cloneTokenMetadata(storedMetadata), request });
  const plaintext = `${createOperationId().replaceAll("-", "")}${createOperationId().replaceAll("-", "")}`;
  const operation = createMockOperation("token_create", { kind: "token", id: tokenId }, providedReason ?? "", "succeeded", operationId);
  operation.result = { token_metadata: cloneTokenMetadata(storedMetadata), plaintext_disclosure: "returned" };
  createMockAudit(operation);
  return delay({ operation_id: operationId, token: plaintext, metadata: cloneTokenMetadata(storedMetadata), plaintext_disclosure: "returned" });
}

export async function previewTokenRevocation(tokenId: string, targetVersion: string): Promise<TokenRevokePreview> {
  if (useRealApi) return realRequest<TokenRevokePreview>(`/tokens/${encodeURIComponent(tokenId)}/revoke/preview`, { method: "POST", body: JSON.stringify({ target_version: targetVersion }) });
  const token = mockState.tokens.find((candidate) => candidate.token_id === tokenId);
  if (!token || token.resource_version !== targetVersion) throw new ManagementRequestError("stale_target", "precondition");
  const confirmationToken = `synthetic-confirmation-${createOperationId()}`;
  const expiresAt = new Date(Date.now() + 5 * 60 * 1000).toISOString();
  mockTokenRevocationPreviews.set(confirmationToken, { tokenId: token.token_id, targetVersion: token.resource_version, expiresAt });
  return delay({ token_id: token.token_id, target_version: token.resource_version, confirmation_token: confirmationToken, expires_at: expiresAt, metadata: { ...token, scopes: [...token.scopes] } });
}

export async function submitTokenRevocation(tokenId: string, reason: string | undefined, preview: TokenRevokePreview, operationId = createOperationId()): Promise<Operation> {
  const providedReason = optionalAuditReason(reason);
  const body = { operation_id: operationId, target_version: preview.target_version, confirmation_token: preview.confirmation_token, ...(providedReason !== undefined ? { reason: providedReason } : {}) };
  if (useRealApi) return realRequest<Operation>(`/tokens/${encodeURIComponent(tokenId)}/revoke`, { method: "POST", body: JSON.stringify(body) });
  const request = JSON.stringify({ token_id: tokenId, target_version: preview.target_version, confirmation_token: preview.confirmation_token, reason: providedReason ?? null });
  const previous = mockTokenRevocations.get(operationId);
  if (previous) {
    if (previous.request !== request) throw new ManagementRequestError("operation_conflict", "precondition", operationId);
    return delay(cloneOperation(previous.operation));
  }
  const token = mockState.tokens.find((candidate) => candidate.token_id === tokenId);
  const previewBinding = mockTokenRevocationPreviews.get(preview.confirmation_token);
  if (!token || preview.token_id !== tokenId || !previewBinding || previewBinding.tokenId !== tokenId || previewBinding.targetVersion !== preview.target_version || token.resource_version !== preview.target_version) throw new ManagementRequestError("stale_target", "precondition");
  if (Date.parse(previewBinding.expiresAt) <= Date.now()) throw new ManagementRequestError("precondition_required", "precondition");
  if (token && !token.revoked_at) {
    token.revoked_at = new Date().toISOString();
    token.resource_version = `${token.resource_version}:revoked`;
  }
  const operation = createMockOperation("token_revoke", { kind: "token", id: tokenId }, providedReason ?? "", "succeeded", operationId);
  mockTokenRevocations.set(operationId, { operation, request });
  mockTokenRevocationPreviews.delete(preview.confirmation_token);
  createMockAudit(operation);
  return delay(cloneOperation(operation));
}

export async function listOperations(status = "all", cursor?: string): Promise<{ items: Operation[]; page: { limit: number; next_cursor: string | null } }> {
  if (useRealApi) return realRequest(`/operations?limit=25${status !== "all" ? `&status=${status}` : ""}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`);
  const state = mockStateForRequest();
  return delay({ items: state.operations.filter((operation) => status === "all" || operation.status === status), page: { limit: 25, next_cursor: null } });
}

export async function listAudit(cursor?: string): Promise<{ items: AuditEvent[]; page: { limit: number; next_cursor: string | null } }> {
  return useRealApi ? realRequest(`/audit?limit=25${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`) : delay({ items: mockStateForRequest().audits, page: { limit: 25, next_cursor: null } });
}

export async function getSystem(): Promise<SystemStatus> {
  return useRealApi ? realRequest<SystemStatus>("/system") : delay(mockStateForRequest().system);
}

export async function previewVMAction(taskId: string, action: string, current?: Pick<ManagedVM, "generation" | "resource_version">, parameters: Record<string, unknown> = {}): Promise<ActionPreview> {
  if (useRealApi) {
    const target = current ?? await getVM(taskId);
    return realRequest(`/vms/${encodeURIComponent(taskId)}/actions/preview`, { method: "POST", body: JSON.stringify({ action, expected_generation: target.generation, target_version: target.resource_version, parameters }) });
  }
  mockStateForRequest();
  assertMockMutationAllowed();
  const state = getMockState();
  const vm = state.vms.find((candidate) => candidate.task_id === taskId);
  if (!vm) throw new ManagementRequestError("not_found");
  if (action === "release" && vm.pinned) throw new ManagementRequestError("lease_pinned", "precondition");
  if (action === "pin" && vm.pinned) throw new ManagementRequestError("already_pinned", "precondition");
  if (action === "unpin" && !vm.pinned) throw new ManagementRequestError("not_pinned", "precondition");
  if (current && (current.resource_version !== vm.resource_version || current.generation !== vm.generation)) throw new ManagementRequestError("stale_target", "precondition", null, { current_target_version: vm.resource_version });
  const changes: Array<{ code: string; count: number; value: string | null }> = [{ code: action === "destroy" ? "session_access_revoked" : action === "pin" || action === "unpin" ? "hold_state_changed" : "native_action", count: 1, value: null }];
  if (action === "destroy" && vm.pinned) changes.push({ code: "pinned_vm_destroyed", count: 1, value: vm.pinned.reason });
  return delay(issueMockPreview(state, { kind: "vm", targetId: taskId, action, targetVersion: vm.resource_version, expectedGeneration: vm.generation, parameters }, { summary_code: vm.pinned ? "pinned_lease_affected" : vm.lease.state === "effective" ? "effective_lease_affected" : "no_active_lease", affected_session_count: vm.pinned || vm.lease.state === "effective" ? 1 : 0, affected_image_references: { ...(state.images.find((image) => image.fingerprint === vm.image.fingerprint)?.references ?? emptyReferences) }, changes }));
}

export async function submitVMAction(taskId: string, action: string, reason: string, preview: ActionPreview, expectedGeneration: string, parameters: Record<string, unknown> = {}, operationId = createOperationId()): Promise<Operation> {
  const providedReason = optionalAuditReason(reason);
  if (useRealApi) return realRequest(`/vms/${encodeURIComponent(taskId)}/actions`, { method: "POST", body: JSON.stringify({ operation_id: operationId, ...(providedReason !== undefined ? { reason: providedReason } : {}), target_version: preview.target_version, action, expected_generation: expectedGeneration, parameters, confirmation_token: preview.confirmation_token }) });
  assertMockMutationAllowed();
  const state = getMockState();
  const mockAction = action as Operation["action"];
  const target = { kind: "vm" as const, id: taskId };
  const normalizedReason = providedReason ?? "";
  if (action === "pin" && !normalizedReason) throw new ManagementRequestError("invalid_request", "precondition");
  if (action === "release" && state.vms.find((vm) => vm.task_id === taskId)?.pinned) throw new ManagementRequestError("lease_pinned", "precondition");
  const requestPayload = { action, taskId, reason: normalizedReason, expectedGeneration, targetVersion: preview.target_version, confirmationToken: preview.confirmation_token, parameters };
  if (state.operations.some((operation) => operation.operation_id === operationId)) return createMockOperation(mockAction, target, normalizedReason, undefined, operationId, requestPayload, parameters);
  const vm = state.vms.find((candidate) => candidate.task_id === taskId);
  if (!vm) throw new ManagementRequestError("not_found", "precondition");
  if (!vm.allowed_actions.includes(action as ManagedVM["allowed_actions"][number])) throw new ManagementRequestError("action_not_allowed", "precondition", operationId);
  if (expectedGeneration !== vm.generation) throw new ManagementRequestError("stale_target", "precondition", operationId);
  assertMockPreviewFresh(state, preview, { kind: "vm", targetId: taskId, action, targetVersion: vm.resource_version, expectedGeneration, parameters }, operationId);
  return createMockOperation(mockAction, target, normalizedReason, undefined, operationId, requestPayload, parameters);
}

export async function startImageImport(request: ImageImportRequest): Promise<Operation> {
  if (useRealApi) return realRequest("/images/imports", { method: "POST", body: JSON.stringify(request) });
  assertMockMutationAllowed();
  const state = getMockState();
  const existing = state.operations.some((operation) => operation.operation_id === request.operation_id);
  if (!existing && request.target_version !== state.image_catalog_version) throw new ManagementRequestError("stale_target", "precondition", request.operation_id, { current_target_version: state.image_catalog_version });
  const initialStatus = request.source.kind === "local_upload" ? "awaiting_upload" : undefined;
  const operation = createMockOperation("image_import", { kind: "image_catalog", id: "image-catalog" }, request.reason ?? "", initialStatus, request.operation_id, request, request as unknown as Record<string, unknown>);
  const imports = mockImageImportRequests.get(state) ?? new Map<string, ImageImportRequest>();
  mockImageImportRequests.set(state, imports);
  imports.set(request.operation_id, request);
  return operation;
}

export async function uploadImageImportContent(operationId: string, content: File | { metadata: File; rootfs: File }): Promise<Operation> {
  if (!useRealApi) {
    assertMockMutationAllowed();
    return continueMockUploadOperation(operationId);
  }
  if ("metadata" in content) {
    const form = new FormData();
    form.append("metadata", content.metadata, content.metadata.name);
    form.append("rootfs", content.rootfs, content.rootfs.name);
    return realRequest(`/images/imports/${encodeURIComponent(operationId)}/content`, { method: "PUT", body: form }, { contentType: null });
  }
  return realRequest(`/images/imports/${encodeURIComponent(operationId)}/content`, { method: "PUT", body: content }, { contentType: "application/octet-stream" });
}

export async function previewImageAction(fingerprint: string, action: "default" | "delete" | "retire", currentResourceVersion?: string): Promise<ActionPreview> {
  if (useRealApi) {
    const targetVersion = currentResourceVersion ?? (await realRequest<ManagedImage>(`/images/${encodeURIComponent(fingerprint)}`)).resource_version;
    const path = action === "default" ? "/images/default/preview" : `/images/${fingerprint}/${action === "delete" ? "delete" : "retire"}/preview`;
    const body = action === "default" ? { fingerprint, target_version: targetVersion } : { target_version: targetVersion };
    return realRequest(path, { method: "POST", body: JSON.stringify(body) });
  }
  mockStateForRequest();
  assertMockMutationAllowed();
  const state = getMockState();
  const image = state.images.find((candidate) => candidate.fingerprint === fingerprint);
  if (!image) throw new ManagementRequestError("not_found");
  const targetVersion = action === "default" ? state.image_selection_version : image.resource_version;
  if (currentResourceVersion !== undefined && currentResourceVersion !== targetVersion) throw new ManagementRequestError("stale_target", "precondition", null, { current_target_version: targetVersion });
  if (action === "default" && (image.state === "retired" || image.verification.suitability !== "passed")) throw new ManagementRequestError("image_not_applicable", "precondition");
  if (action === "retire" && image.is_default) throw new ManagementRequestError("default_image_required", "precondition");
  return delay(issueMockPreview(state, { kind: "image", targetId: fingerprint, action, targetVersion }, { summary_code: action === "delete" && image.references.active + image.references.cached > 0 ? "image_referenced" : "image_change_preview", affected_session_count: image.references.active, affected_image_references: image.references, changes: [{ code: action === "default" ? "new_sessions_use_image" : action === "retire" ? "new_selection_blocked" : "image_removed", count: null, value: image.version_label }] }));
}

export async function submitImageAction(fingerprint: string, action: "default" | "delete" | "retire", reason: string, preview: ActionPreview, operationId = createOperationId()): Promise<Operation> {
  const providedReason = optionalAuditReason(reason);
  if (useRealApi) {
    const path = action === "default" ? "/images/default" : `/images/${fingerprint}/${action === "delete" ? "delete" : "retire"}`;
    const body = action === "default"
      ? { operation_id: operationId, ...(providedReason !== undefined ? { reason: providedReason } : {}), target_version: preview.target_version, fingerprint, confirmation_token: preview.confirmation_token }
      : { operation_id: operationId, ...(providedReason !== undefined ? { reason: providedReason } : {}), target_version: preview.target_version, confirmation_token: preview.confirmation_token };
    return realRequest(path, { method: "POST", body: JSON.stringify(body) });
  }
  assertMockMutationAllowed();
  const state = getMockState();
  const normalizedReason = providedReason ?? "";
  const mockAction = action === "default" ? "default_image_select" : action === "delete" ? "image_delete" : "image_retire";
  const target = { kind: "image" as const, id: fingerprint };
  const requestPayload = { action, fingerprint, reason: normalizedReason, targetVersion: preview.target_version, confirmationToken: preview.confirmation_token };
  if (state.operations.some((operation) => operation.operation_id === operationId)) return createMockOperation(mockAction, target, normalizedReason, undefined, operationId, requestPayload);
  const image = state.images.find((candidate) => candidate.fingerprint === fingerprint);
  if (!image) throw new ManagementRequestError("not_found", "precondition");
  if (action === "default" && (image.state === "retired" || image.verification.suitability !== "passed")) throw new ManagementRequestError("image_not_applicable", "precondition");
  if (action === "retire" && image.is_default) throw new ManagementRequestError("default_image_required", "precondition");
  if (action === "delete" && image.is_default) throw new ManagementRequestError("default_image_required", "precondition");
  if (action === "delete" && image.references.active + image.references.cached + image.references.releasing + image.references.pending_creation + image.references.verification > 0) throw new ManagementRequestError("image_referenced", "precondition");
  const targetVersion = action === "default" ? state.image_selection_version : image.resource_version;
  assertMockPreviewFresh(state, preview, { kind: "image", targetId: fingerprint, action, targetVersion }, operationId);
  return createMockOperation(mockAction, target, normalizedReason, undefined, operationId, requestPayload);
}

export async function previewMaintenance(action: "drain_enter" | "reconcile" | "gc", currentResourceVersion?: string): Promise<ActionPreview> {
  if (useRealApi) {
    const targetVersion = currentResourceVersion ?? (await getSystem()).resource_version;
    return realRequest("/system/maintenance/preview", { method: "POST", body: JSON.stringify({ action, target_version: targetVersion, parameters: { apply: true } }) });
  }
  mockStateForRequest();
  assertMockMutationAllowed();
  const state = getMockState();
  const targetVersion = state.system.resource_version;
  if (currentResourceVersion !== undefined && currentResourceVersion !== targetVersion) throw new ManagementRequestError("stale_target", "precondition", null, { current_target_version: targetVersion });
  return delay(issueMockPreview(state, { kind: "system", targetId: "system", action, targetVersion }, { summary_code: "maintenance_preview", affected_session_count: action === "drain_enter" ? state.overview.task_counts.active : 0, affected_image_references: { default: 0, active: 0, cached: 0, releasing: 0, pending_creation: 0, verification: 0 }, changes: [{ code: action, count: null, value: null }] }));
}

export async function submitMaintenance(action: "drain_enter" | "reconcile" | "gc", reason: string, preview: ActionPreview, operationId = createOperationId()): Promise<Operation> {
  const providedReason = optionalAuditReason(reason);
  if (useRealApi) return realRequest("/system/maintenance", { method: "POST", body: JSON.stringify({ operation_id: operationId, ...(providedReason !== undefined ? { reason: providedReason } : {}), target_version: preview.target_version, action, confirmation_token: preview.confirmation_token, parameters: { apply: true } }) });
  assertMockMutationAllowed();
  const state = getMockState();
  const normalizedReason = providedReason ?? "";
  const target = { kind: "system" as const, id: "system" };
  const requestPayload = { action, reason: normalizedReason, targetVersion: preview.target_version, confirmationToken: preview.confirmation_token };
  if (state.operations.some((operation) => operation.operation_id === operationId)) return createMockOperation(action, target, normalizedReason, undefined, operationId, requestPayload);
  assertMockPreviewFresh(state, preview, { kind: "system", targetId: "system", action, targetVersion: state.system.resource_version }, operationId);
  return createMockOperation(action, target, normalizedReason, undefined, operationId, requestPayload);
}

const mockOperationFingerprints = new WeakMap<object, Map<string, string>>();
const mockImageImportRequests = new WeakMap<object, Map<string, ImageImportRequest>>();
type MockPreviewRecord = { kind: "vm" | "image" | "system"; targetId: string; action: string; targetVersion: string; expectedGeneration?: string; parameters?: unknown; expiresAt?: number };
const mockPreviewRecords = new WeakMap<object, Map<string, MockPreviewRecord>>();

function issueMockPreview(state: object, record: MockPreviewRecord, impact: ActionPreview["impact"]): ActionPreview {
  const confirmationToken = `synthetic-confirmation-${createOperationId()}`;
  const expiresAt = Date.now() + 5 * 60_000;
  const previews = mockPreviewRecords.get(state) ?? new Map<string, MockPreviewRecord>();
  mockPreviewRecords.set(state, previews);
  previews.set(confirmationToken, { ...record, parameters: canonicalize(record.parameters), expiresAt });
  return { target_version: record.targetVersion, confirmation_token: confirmationToken, expires_at: new Date(expiresAt).toISOString(), impact };
}

function assertMockPreviewFresh(state: object, preview: ActionPreview, expected: MockPreviewRecord, operationId?: string): void {
  const record = mockPreviewRecords.get(state)?.get(preview.confirmation_token);
  if (!record || (record.expiresAt !== undefined && Date.now() >= record.expiresAt) || record.kind !== expected.kind || record.targetId !== expected.targetId || record.action !== expected.action || record.targetVersion !== expected.targetVersion || record.targetVersion !== preview.target_version || record.expectedGeneration !== expected.expectedGeneration || JSON.stringify(canonicalize(record.parameters)) !== JSON.stringify(canonicalize(expected.parameters))) {
    throw new ManagementRequestError("stale_target", "precondition", operationId ?? null, { current_target_version: expected.targetVersion });
  }
  mockPreviewRecords.get(state)?.delete(preview.confirmation_token);
}

function canonicalize(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonicalize);
  if (value && typeof value === "object") return Object.fromEntries(Object.entries(value).sort(([left], [right]) => left.localeCompare(right)).map(([key, entry]) => [key, canonicalize(entry)]));
  return value;
}

function createMockOperation(action: Operation["action"], target: Operation["target"], reason: string, status?: Operation["status"], operationId = createOperationId(), requestPayload: unknown = { action, target, reason, status }, effectParameters: Record<string, unknown> = {}): Operation {
  const state = getMockState();
  const fingerprint = JSON.stringify(canonicalize(requestPayload));
  const fingerprints = mockOperationFingerprints.get(state) ?? new Map<string, string>();
  mockOperationFingerprints.set(state, fingerprints);
  const existing = state.operations.find((candidate) => candidate.operation_id === operationId);
  if (existing) {
    if (fingerprints.get(operationId) !== fingerprint || existing.action !== action || existing.target.kind !== target.kind || existing.target.id !== target.id || existing.reason !== reason) throw new ManagementRequestError("operation_conflict", "queued", operationId);
    return existing;
  }
  fingerprints.set(operationId, fingerprint);
  const outcome = isDemoRuntime() ? demoForcedOutcome() : "succeeded";
  const finalStatus = status === "running" || status === "awaiting_upload" ? status : status === "queued" && !isDemoRuntime() ? status : outcome;
  const operation: Operation = { operation_id: operationId, action, status: finalStatus, phase: finalStatus === "awaiting_upload" ? "awaiting_upload" : finalStatus === "running" ? "suitability_check" : finalStatus === "succeeded" ? "completed" : finalStatus === "failed" ? "reference_check" : "native_action", target, actor: { issuer: state.session.issuer, subject: state.session.subject, role: state.session.role }, reason, created_at: new Date().toISOString(), updated_at: new Date().toISOString(), result: finalStatus === "succeeded" ? { effect: "simulated_effect", affected_session_count: target.kind === "vm" ? 1 : 0 } : null, error: finalStatus === "failed" ? { code: "stale_target", phase: "precondition", retryable: false } : finalStatus === "outcome_unknown" ? { code: "authority_unavailable", phase: "native_action", retryable: true } : null };
  if (finalStatus === "succeeded") {
    if (target.kind === "vm") {
      const vm = state.vms.find((candidate) => candidate.task_id === target.id);
      if (vm && action === "destroy") {
        const previousState = vm.state;
        adjustTaskCount(state, previousState, "absent");
        adjustImageReferenceForVm(state, vm, previousState, "absent", operationId);
        adjustCapacityForVmTransition(state, vm, previousState, "absent");
        vm.state = "absent";
        vm.native_state = "absent";
        vm.guest_availability = "unavailable";
        vm.lease = { state: "absent", expires_at: null };
        vm.pinned = null;
        vm.allowed_actions = [];
      }
      if (vm && action === "release") {
        const previousState = vm.state;
        adjustTaskCount(state, previousState, "cached");
        adjustImageReferenceForVm(state, vm, previousState, "cached", operationId);
        adjustCapacityForVmTransition(state, vm, previousState, "cached");
        vm.state = "cached";
        vm.native_state = "stopped";
        vm.guest_availability = "unavailable";
        vm.lease = { state: "absent", expires_at: null };
        vm.allowed_actions = ["release", "destroy"];
      }
      if (vm && action === "pin") {
		vm.pinned = { pinned_at: new Date().toISOString(), reason };
        vm.lease = { state: "pinned", expires_at: vm.lease.expires_at };
        vm.allowed_actions = ["restart", "resize", "destroy", "port_add", "port_remove", "unpin"];
      }
      if (vm && action === "unpin") {
        vm.pinned = null;
        vm.lease = { state: "effective", expires_at: new Date(Date.now() + 30 * 60_000).toISOString() };
        vm.allowed_actions = ["restart", "resize", "release", "destroy", "port_add", "port_remove", "pin"];
      }
      if (vm && action === "restart") { vm.native_state = "running"; vm.guest_availability = "ready"; }
      if (vm && action === "resize") {
        const nextResources = { ...vm.resources, cpu_vcpu: typeof effectParameters.cpu_vcpu === "number" ? effectParameters.cpu_vcpu : vm.resources.cpu_vcpu, memory_bytes: typeof effectParameters.memory_bytes === "string" ? effectParameters.memory_bytes : vm.resources.memory_bytes, disk_bytes: typeof effectParameters.disk_bytes === "string" ? effectParameters.disk_bytes : vm.resources.disk_bytes };
        adjustCapacityForResize(state, vm.resources, nextResources);
        vm.resources = nextResources;
      }
      if (vm && action === "port_add" && typeof effectParameters.port_name === "string" && typeof effectParameters.protocol === "string" && typeof effectParameters.host_port === "number" && typeof effectParameters.guest_port === "number") vm.port_mappings = [...vm.port_mappings.filter((port) => port.name !== effectParameters.port_name), { name: effectParameters.port_name, protocol: effectParameters.protocol as "tcp" | "udp", host_port: effectParameters.host_port, guest_port: effectParameters.guest_port }];
      if (vm && action === "port_remove" && typeof effectParameters.port_name === "string") vm.port_mappings = vm.port_mappings.filter((port) => port.name !== effectParameters.port_name);
      if (vm) vm.resource_version = `${vm.resource_version}:demo-${operationId.slice(0, 8)}`;
      if (vm && ["destroy", "release", "resize", "port_add", "port_remove", "pin", "unpin"].includes(action)) state.overview.resource_version = `${state.overview.resource_version}:demo-${operationId.slice(0, 8)}`;
    }
    if (target.kind === "image" && action === "default_image_select") {
      state.images.forEach((image) => {
        const isDefault = image.fingerprint === target.id;
        image.is_default = isDefault;
        image.references = { ...image.references, default: isDefault ? 1 : 0 };
        image.resource_version = advanceMockVersion(image.resource_version, operationId);
      });
      state.image_selection_version = advanceMockVersion(state.image_selection_version, operationId);
      operation.result = { ...operation.result, default_fingerprint: target.id };
    }
    if (target.kind === "image" && action === "image_retire") {
      const image = state.images.find((candidate) => candidate.fingerprint === target.id);
      if (image) {
        image.state = "retired";
        image.resource_version = advanceMockVersion(image.resource_version, operationId);
        state.image_catalog_version = advanceMockVersion(state.image_catalog_version, operationId);
        operation.result = { ...operation.result, image_fingerprint: image.fingerprint };
      }
    }
    if (target.kind === "image" && action === "image_delete") {
      const imageIndex = state.images.findIndex((candidate) => candidate.fingerprint === target.id);
      if (imageIndex >= 0) {
        const [deleted] = state.images.splice(imageIndex, 1);
        state.image_catalog_version = advanceMockVersion(state.image_catalog_version, operationId);
        operation.result = { ...operation.result, image_fingerprint: deleted.fingerprint };
      }
    }
    if (target.kind === "image_catalog" && action === "image_import" && isImageImportRequest(effectParameters)) {
      const imported = applyImageImportEffect(state, effectParameters as unknown as ImageImportRequest, operationId);
      operation.result = { ...operation.result, image_fingerprint: imported?.fingerprint ?? null };
    }
    if (target.kind === "system" && action === "drain_enter") state.system.maintenance.draining = true;
    if (target.kind === "system" && action === "reconcile") state.system.maintenance.reconciliation_pending = 0;
    if (target.kind === "system" && action === "gc") state.system.maintenance.garbage_collection_pending = 0;
    if (target.kind === "system") state.system.resource_version = advanceMockVersion(state.system.resource_version, operationId);
  }
  state.operations.unshift(operation);
  state.audits.unshift({ event_id: createOperationId(), operation_id: operation.operation_id, action, actor: operation.actor, reason, target, outcome: finalStatus === "queued" || finalStatus === "running" || finalStatus === "awaiting_upload" ? "accepted" : finalStatus, phase: operation.phase, occurred_at: operation.updated_at, safe_code: operation.error?.code ?? null });
  emitDemoChange();
  return operation;
}

function adjustTaskCount(state: ReturnType<typeof getMockState>, from: ManagedVM["state"], to: ManagedVM["state"]): void {
  if (from === to) return;
  const counts = state.overview.task_counts as Record<string, number>;
  counts[from] = Math.max(0, (counts[from] ?? 0) - 1);
  counts[to] = (counts[to] ?? 0) + 1;
}

type VMResources = ManagedVM["resources"];

function advanceMockVersion(value: string, operationId: string): string {
  return `${value}:demo-${operationId.slice(0, 8)}`;
}

type ImageReferenceKey = keyof ManagedImage["references"];

function imageReferenceKeyForVmState(state: ManagedVM["state"]): ImageReferenceKey | null {
  if (state === "active") return "active";
  if (state === "cached") return "cached";
  if (state === "preparing") return "pending_creation";
  if (state === "closing" || state === "deleting" || state === "failed") return "releasing";
  return null;
}

function adjustImageReferenceForVm(state: ReturnType<typeof getMockState>, vm: ManagedVM, from: ManagedVM["state"], to: ManagedVM["state"], operationId: string): void {
  const image = state.images.find((candidate) => candidate.fingerprint === vm.image.fingerprint);
  const fromKey = imageReferenceKeyForVmState(from);
  const toKey = imageReferenceKeyForVmState(to);
  if (!image || fromKey === toKey) return;
  const references = { ...image.references };
  if (fromKey) references[fromKey] = Math.max(0, references[fromKey] - 1);
  if (toKey) references[toKey] += 1;
  image.references = references;
  image.resource_version = advanceMockVersion(image.resource_version, operationId);
  state.image_catalog_version = advanceMockVersion(state.image_catalog_version, operationId);
}

type CapacityContribution = { cpu: number; memory: bigint; disk: bigint };

function capacityContribution(vm: ManagedVM, state: ManagedVM["state"]): CapacityContribution {
  const cpu = typeof vm.resources.cpu_vcpu === "number" ? vm.resources.cpu_vcpu : 0;
  const memory = parseBytes(vm.resources.memory_bytes);
  const disk = parseBytes(vm.resources.disk_bytes);
  if (state === "absent") return { cpu: 0, memory: 0n, disk: 0n };
  if (state === "cached") return { cpu: 0, memory: 0n, disk };
  return { cpu, memory, disk };
}

function parseBytes(value: string | null): bigint {
  if (value === null) return 0n;
  try {
    return BigInt(value);
  } catch {
    return 0n;
  }
}

function adjustCapacityForVmTransition(state: ReturnType<typeof getMockState>, vm: ManagedVM, from: ManagedVM["state"], to: ManagedVM["state"]): void {
  const previous = capacityContribution(vm, from);
  const next = capacityContribution(vm, to);
  const cpuDelta = previous.cpu - next.cpu;
  if (state.overview.capacity.logical_cpu_remaining_vcpu.state === "available" && state.overview.capacity.logical_cpu_remaining_vcpu.value !== null) {
    state.overview.capacity.logical_cpu_remaining_vcpu = { ...state.overview.capacity.logical_cpu_remaining_vcpu, value: Math.max(0, state.overview.capacity.logical_cpu_remaining_vcpu.value + cpuDelta), observed_at: state.overview.observed_at };
  }
  const memoryDelta = previous.memory - next.memory;
  const diskDelta = previous.disk - next.disk;
  state.overview.capacity.logical_memory_remaining = adjustObservedBytes(state.overview.capacity.logical_memory_remaining, -memoryDelta, state.overview.observed_at);
  state.overview.capacity.ct_memory_available = adjustObservedBytes(state.overview.capacity.ct_memory_available, -memoryDelta, state.overview.observed_at);
  state.overview.capacity.physical_disk_available = adjustObservedBytes(state.overview.capacity.physical_disk_available, -diskDelta, state.overview.observed_at);
}

function adjustCapacityForResize(state: ReturnType<typeof getMockState>, previous: VMResources, next: VMResources): void {
  const cpuDelta = typeof previous.cpu_vcpu === "number" && typeof next.cpu_vcpu === "number" ? next.cpu_vcpu - previous.cpu_vcpu : null;
  if (cpuDelta !== null && state.overview.capacity.logical_cpu_remaining_vcpu.state === "available" && state.overview.capacity.logical_cpu_remaining_vcpu.value !== null) {
    state.overview.capacity.logical_cpu_remaining_vcpu = { ...state.overview.capacity.logical_cpu_remaining_vcpu, value: Math.max(0, state.overview.capacity.logical_cpu_remaining_vcpu.value - cpuDelta), observed_at: state.overview.observed_at };
  }
  const memoryDelta = byteDelta(previous.memory_bytes, next.memory_bytes);
  if (memoryDelta !== null) {
    state.overview.capacity.logical_memory_remaining = adjustObservedBytes(state.overview.capacity.logical_memory_remaining, memoryDelta, state.overview.observed_at);
    state.overview.capacity.ct_memory_available = adjustObservedBytes(state.overview.capacity.ct_memory_available, memoryDelta, state.overview.observed_at);
  }
  const diskDelta = byteDelta(previous.disk_bytes, next.disk_bytes);
  if (diskDelta !== null) state.overview.capacity.physical_disk_available = adjustObservedBytes(state.overview.capacity.physical_disk_available, diskDelta, state.overview.observed_at);
}

function byteDelta(previous: string | null, next: string | null): bigint | null {
  if (previous === null || next === null) return null;
  try {
    return BigInt(next) - BigInt(previous);
  } catch {
    return null;
  }
}

function adjustObservedBytes(observed: Overview["capacity"]["logical_memory_remaining"], delta: bigint, observedAt: string | null): Overview["capacity"]["logical_memory_remaining"] {
  if (observed.state !== "available" || observed.value_bytes === null) return observed;
  try {
    const next = BigInt(observed.value_bytes) - delta;
    return { ...observed, value_bytes: (next < 0n ? 0n : next).toString(), observed_at: observedAt };
  } catch {
    return observed;
  }
}

function isImageImportRequest(value: Record<string, unknown>): boolean {
  return typeof value === "object" && value !== null && "operation_id" in value && "source" in value;
}

function applyImageImportEffect(state: ReturnType<typeof getMockState>, request: ImageImportRequest, operationId: string): ManagedImage | null {
  const fingerprint = request.source.kind === "trusted_remote"
    ? request.source.expected_fingerprint
    : request.source.format === "unified"
      ? request.source.expected_sha256
      : request.source.metadata.expected_sha256;
  if (!fingerprint) return null;
  const existing = state.images.find((image) => image.fingerprint === fingerprint);
  if (existing) return existing;
  const sourceKind = request.source.kind === "trusted_remote" ? "trusted_remote" : "local_upload";
  const image: ManagedImage = {
    fingerprint,
    resource_version: `image:${fingerprint.slice(0, 4)}:${operationId.slice(0, 8)}`,
    version_label: request.version_label ?? `import-${fingerprint.slice(0, 8)}`,
    architecture: "x86_64",
    instance_type: "container",
    source: { kind: sourceKind, source_id: request.source.kind === "trusted_remote" ? request.source.source_id : null },
    state: "available",
    verification: { integrity: "passed", suitability: "passed", findings: [] },
    is_default: false,
    default_compatibility: "none",
    references: { ...emptyReferences },
    created_at: new Date().toISOString(),
  };
  state.images.unshift(image);
  state.image_catalog_version = advanceMockVersion(state.image_catalog_version, operationId);
  return image;
}

function continueMockUploadOperation(operationId: string): Operation {
  const state = getMockState();
  const operation = state.operations.find((candidate) => candidate.operation_id === operationId);
  if (!operation) throw new ManagementRequestError("not_found", "awaiting_upload", operationId);
  if (operation.action !== "image_import" || operation.target.kind !== "image_catalog" || operation.status !== "awaiting_upload") throw new ManagementRequestError("operation_conflict", "awaiting_upload", operationId);
  const outcome = isDemoRuntime() ? demoForcedOutcome() : "succeeded";
  const updatedAt = new Date().toISOString();
  operation.status = outcome;
  operation.phase = outcome === "succeeded" ? "completed" : outcome === "failed" ? "reference_check" : "native_action";
  operation.updated_at = updatedAt;
  operation.result = outcome === "succeeded" ? { effect: "simulated_effect", affected_session_count: 0 } : null;
  operation.error = outcome === "failed" ? { code: "stale_target", phase: "precondition", retryable: false } : outcome === "outcome_unknown" ? { code: "authority_unavailable", phase: "native_action", retryable: true } : null;
  if (outcome === "succeeded") {
    const request = mockImageImportRequests.get(state)?.get(operationId);
    const imported = request ? applyImageImportEffect(state, request, operationId) : null;
    operation.result = { ...operation.result, image_fingerprint: imported?.fingerprint ?? null };
  }
  state.audits.unshift({ event_id: createOperationId(), operation_id: operation.operation_id, action: operation.action, actor: operation.actor, reason: operation.reason, target: operation.target, outcome, phase: operation.phase, occurred_at: updatedAt, safe_code: operation.error?.code ?? null });
  emitDemoChange();
  return operation;
}

function createMockAudit(operation: Operation): void {
  mockState.audits.unshift({ event_id: createOperationId(), operation_id: operation.operation_id, action: operation.action, actor: operation.actor, reason: operation.reason, target: operation.target, outcome: operation.status === "succeeded" ? "succeeded" : operation.status === "failed" ? "failed" : operation.status === "outcome_unknown" ? "outcome_unknown" : "accepted", phase: operation.phase, occurred_at: operation.updated_at, safe_code: operation.error?.code ?? null });
}

export async function previewImageName(fingerprint: string, name: string | null, targetVersion: string): Promise<ActionPreview> {
 if (useRealApi) return realRequest(`/images/${encodeURIComponent(fingerprint)}/name/preview`, {method:"POST",body:JSON.stringify({name,target_version:targetVersion})});
 const state=mockStateForRequest(); const image=state.images.find(image=>image.fingerprint===fingerprint);
 if (!image) throw new ManagementRequestError("image_not_found","precondition");
 if (targetVersion!==state.image_catalog_version) throw new ManagementRequestError("stale_target","precondition");
 if (image.name && name!==null && image.name!==name) throw new ManagementRequestError("image_name_conflict","precondition");
 const previous=name===null?image:state.images.find(image=>image.name===name);
 return delay({target_version:targetVersion,confirmation_token:createOperationId(),expires_at:new Date(Date.now()+60_000).toISOString(),impact:{summary_code:"image_name",affected_session_count:0,affected_image_references:{default:0,active:0,cached:0,releasing:0,pending_creation:0,verification:0},changes:[{code:"previous_fingerprint",count:null,value:previous?.fingerprint??null},{code:"new_fingerprint",count:null,value:name===null?null:fingerprint}]}});
}

export async function submitImageName(fingerprint: string, name: string | null, reason: string, preview: ActionPreview, operationId: string): Promise<Operation> {
 const body={name,reason,target_version:preview.target_version,operation_id:operationId,confirmation_token:preview.confirmation_token};
 if(useRealApi) return realRequest(`/images/${encodeURIComponent(fingerprint)}/name`,{method:"POST",body:JSON.stringify(body)});
 assertMockMutationAllowed();const state=getMockState();
 const prior=state.operations.find(operation=>operation.operation_id===operationId);if(prior)return delay(cloneOperation(prior));
 if(state.image_catalog_version!==preview.target_version)throw new ManagementRequestError("stale_target","precondition");
 const image=state.images.find(image=>image.fingerprint===fingerprint);if(!image)throw new ManagementRequestError("image_not_found","precondition");
 if(image.name && name!==null && image.name!==name)throw new ManagementRequestError("image_name_conflict","precondition");
 if(name!==null){const previous=state.images.find(image=>image.name===name);if(previous)previous.name=null;}
 image.name=name;state.image_catalog_version=advanceMockVersion(state.image_catalog_version,operationId);
 const operation=createMockOperation("image_name",{kind:"image",id:fingerprint},reason,"succeeded",operationId);createMockAudit(operation);return delay(cloneOperation(operation));
}
