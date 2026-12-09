import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, ChevronLeft, ChevronRight, CircleHelp, Copy, ExternalLink, RefreshCw, RotateCcw, Trash2, X } from "lucide-react";
import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { actionLabel, formatBytes, formatDateTime, formatNumber, observationIsStale, shortFingerprint, stateLabel } from "../app/format";
import { ManagementRequestError, createOperationId, getVM, getVMObservation, listVMs, previewVMAction, submitVMAction } from "../app/api";
import { useManagementAuth } from "../app/auth";
import { useOperationRecovery } from "../app/operationRecovery";
import type { ActionPreview, Locale, ManagedVM, VMObservation, VMSortKey, VMSortOrder, VMUsage } from "../app/types";
import { ActionDialog } from "../components/ActionDialog";
import { OperationRecoveryNotice } from "../components/OperationRecoveryNotice";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "../components/ui/select";
import { CopyButton, EmptyState, Input, Panel, PanelHeader, ProgressBar, StatusBadge, Button } from "../components/ui";
import { DefinitionList, PageIntro, QueryError } from "../components/PagePrimitives";

type VMTab = "detail" | "metrics" | "actions";
type ViewportMode = "wide" | "medium" | "mobile";

const VM_SORT_KEYS: VMSortKey[] = ["task_id", "updated_at", "session_id", "state", "cpu", "memory", "disk", "lease_expires_at"];
const VM_STATE_FILTERS = ["all", "active", "cached", "failed", "preparing"] as const;
const VM_LEASE_FILTERS = ["all", "effective", "expired", "absent", "unknown"] as const;
const VM_HOLD_FILTERS = ["all", "held", "unheld"] as const;
const MAX_QUERY_LENGTH = 200;

function parseFilter(value: string | null, allowed: readonly string[]): string {
  return value && allowed.includes(value) ? value : "all";
}

function parseQuery(value: string | null): string {
  return (value ?? "").slice(0, MAX_QUERY_LENGTH);
}

function vmDisplayName(vm: ManagedVM): string {
  return vm.task_id.replaceAll("_", " ");
}

function defaultVMSortOrder(sort: VMSortKey): VMSortOrder {
  switch (sort) {
    case "updated_at":
    case "cpu":
    case "memory":
    case "disk":
      return "desc";
    default:
      return "asc";
  }
}

function parseVMSort(value: string | null): VMSortKey {
  return VM_SORT_KEYS.includes(value as VMSortKey) ? (value as VMSortKey) : "updated_at";
}

function parseVMOrder(value: string | null): VMSortOrder | null {
  return value === "asc" || value === "desc" ? value : null;
}

function taskIdFromPath(pathname: string): string | null {
  const match = pathname.match(/^\/vms\/([^/]+)$/);
  if (!match) return null;
  try {
    return decodeURIComponent(match[1]);
  } catch {
    return null;
  }
}

function subscribeToLocation(listener: () => void): () => void {
  window.addEventListener("popstate", listener);
  return () => window.removeEventListener("popstate", listener);
}

function useLocationKey(): string {
  return useSyncExternalStore(subscribeToLocation, () => `${window.location.pathname}${window.location.search}`, () => "/vms");
}

function subscribeToViewport(listener: () => void): () => void {
  window.addEventListener("resize", listener);
  return () => window.removeEventListener("resize", listener);
}

function viewportSnapshot(): ViewportMode {
  if (typeof window === "undefined" || !window.matchMedia) return "wide";
  if (window.matchMedia("(max-width: 860px)").matches) return "mobile";
  if (window.matchMedia("(max-width: 1439px)").matches) return "medium";
  return "wide";
}

function useViewportMode(): ViewportMode {
  return useSyncExternalStore(subscribeToViewport, viewportSnapshot, () => "wide");
}

function initialVMQueryState() {
  const params = new URLSearchParams(typeof window === "undefined" ? "" : window.location.search);
  const sort = parseVMSort(params.get("sort"));
  return {
    q: parseQuery(params.get("q")),
    state: parseFilter(params.get("state"), VM_STATE_FILTERS),
    leaseState: parseFilter(params.get("lease_state"), VM_LEASE_FILTERS),
    hold: parseFilter(params.get("hold"), VM_HOLD_FILTERS),
    sort,
    order: parseVMOrder(params.get("order")) ?? defaultVMSortOrder(sort),
  };
}

export function VMsPage() {
  const { t, i18n } = useTranslation();
  const auth = useManagementAuth();
  const locale: Locale = i18n.language === "zh-CN" ? "zh-CN" : "en";
  const queryClient = useQueryClient();
  const viewport = useViewportMode();
  const locationKey = useLocationKey();
  const pathname = locationKey.split("?")[0];
  const search = locationKey.includes("?") ? locationKey.slice(locationKey.indexOf("?")) : "";
  const taskId = taskIdFromPath(pathname);
  const [initial] = useState(initialVMQueryState);
  const [q, setQ] = useState(initial.q);
  const [state, setState] = useState(initial.state);
  const [leaseState, setLeaseState] = useState(initial.leaseState);
  const [hold, setHold] = useState(initial.hold);
  const [sort, setSort] = useState<VMSortKey>(initial.sort);
  const [order, setOrder] = useState<VMSortOrder>(initial.order);
  const [cursor, setCursor] = useState<string | undefined>();
  const [cursorStack, setCursorStack] = useState<string[]>([]);
  const [action, setAction] = useState<string | null>(null);
  const [preview, setPreview] = useState<ActionPreview | null>(null);
  const [parameters, setParameters] = useState<Record<string, unknown>>({});
  const [operationId, setOperationId, operationRecovery] = useOperationRecovery("/vms", auth.isAuthenticated);
  const [actionError, setActionError] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());

  useEffect(() => {
    const handle = window.setInterval(() => setNow(Date.now()), 5_000);
    return () => window.clearInterval(handle);
  }, []);

  useEffect(() => {
    const params = new URLSearchParams(search);
    const nextSort = parseVMSort(params.get("sort"));
    setQ(parseQuery(params.get("q")));
    setState(parseFilter(params.get("state"), VM_STATE_FILTERS));
    setLeaseState(parseFilter(params.get("lease_state"), VM_LEASE_FILTERS));
    setHold(parseFilter(params.get("hold"), VM_HOLD_FILTERS));
    setSort(nextSort);
    setOrder(parseVMOrder(params.get("order")) ?? defaultVMSortOrder(nextSort));
    setCursor(undefined);
    setCursorStack([]);
  }, [search]);

  const vmQuery = useQuery({
    queryKey: ["vms", q, state, leaseState, hold, cursor, sort, order],
    queryFn: () => listVMs({ q, state, leaseState, hold, cursor, sort, order, includeUsage: true }),
    enabled: auth.isAuthenticated,
    refetchInterval: 10_000,
    refetchIntervalInBackground: false,
  });
  const selectedInPage = vmQuery.data?.items.find((vm) => vm.task_id === taskId) ?? null;
  const selectedQuery = useQuery({
    queryKey: ["vm", taskId],
    queryFn: () => getVM(taskId!),
    enabled: auth.isAuthenticated && Boolean(taskId) && !selectedInPage,
  });
  const selected = selectedInPage ?? selectedQuery.data ?? (!taskId && viewport === "wide" ? vmQuery.data?.items[0] ?? null : null);
  const detailLoading = Boolean(taskId) && !selected && (vmQuery.isPending || selectedQuery.isPending);
  const detailError = Boolean(taskId) && !selected && (selectedQuery.isError || (vmQuery.isError && !vmQuery.data));

  const previousSelectedTaskId = useRef(selected?.task_id);
  useEffect(() => {
    const nextTaskId = selected?.task_id;
    if (previousSelectedTaskId.current === nextTaskId) return;
    previousSelectedTaskId.current = nextTaskId;
    if (!action) return;
    setAction(null);
    setPreview(null);
    setOperationId(null, false);
  }, [selected?.task_id]);

  const showError = (error: unknown) => setActionError(error instanceof ManagementRequestError ? t(`errors.${error.code}`, { defaultValue: t("errors.generic") }) : t("errors.generic"));
  const submitMutation = useMutation({
    mutationFn: ({ reason }: { reason: string }) => submitVMAction(selected?.task_id ?? "", action ?? "restart", reason, preview!, selected?.generation ?? "", parameters, operationId ?? undefined),
    onSuccess: (operation) => { setAction(null); setPreview(null); if (operation.status === "succeeded" || operation.status === "failed") setOperationId(null); else { operationRecovery.persist(); operationRecovery.block(operation); } setActionError(null); void queryClient.invalidateQueries({ queryKey: ["operations"] }); void queryClient.invalidateQueries({ queryKey: ["vms"] }); void queryClient.invalidateQueries({ queryKey: ["vm"] }); },
    onError: (error) => {
      if (error instanceof ManagementRequestError && !error.retryable) setOperationId(null);
      else { operationRecovery.persist(); operationRecovery.block(); }
      showError(error);
    },
  });

  const openAction = async (nextAction: string) => {
    if (operationRecovery.isBlocked) {
      setActionError(t("errors.operationRecoveryRequired"));
      return;
    }
    if (!selected) return;
    setActionError(null);
    setAction(nextAction);
    setOperationId(createOperationId(), false);
    const initialParameters = nextAction === "resize"
      ? { cpu_vcpu: selected.resources.cpu_vcpu ?? 2, memory_bytes: selected.resources.memory_bytes ?? "4294967296", disk_bytes: selected.resources.disk_bytes ?? "21474836480", live: false, allow_restart: false }
      : nextAction === "port_add"
        ? { port_name: "http", protocol: "tcp", host_port: null, guest_port: 8080 }
        : nextAction === "port_remove"
          ? { port_name: selected.port_mappings.find((port) => port.name !== "ssh")?.name ?? "http", protocol: selected.port_mappings.find((port) => port.name !== "ssh")?.protocol ?? "tcp" }
          : {};
    setParameters(initialParameters);
    try {
      setPreview(await previewVMAction(selected.task_id, nextAction, selected, initialParameters));
    } catch (error) {
      setOperationId(null, false);
      showError(error);
    }
  };

  const updateParameters = async (next: Record<string, unknown>) => {
    setParameters(next);
    if (!selected || !action) return;
    try {
      setPreview(await previewVMAction(selected.task_id, action, selected, next));
    } catch (error) {
      showError(error);
    }
  };

  const resetPage = () => { setCursor(undefined); setCursorStack([]); };
  const nextPage = () => { const next = vmQuery.data?.page.next_cursor; if (!next) return; setCursorStack((stack) => [...stack, cursor ?? ""]); setCursor(next); };
  const previousPage = () => {
    const previous = cursorStack[cursorStack.length - 1];
    setCursorStack((stack) => stack.slice(0, -1));
    setCursor(previous || undefined);
  };

  const writeListQuery = useCallback((updates: Record<string, string | null>) => {
    const url = new URL(window.location.href);
    for (const [key, value] of Object.entries(updates)) {
      if (!value || (key !== "q" && value === "all")) url.searchParams.delete(key);
      else url.searchParams.set(key, value);
    }
    window.history.replaceState({}, "", `${url.pathname}${url.search}${url.hash}`);
  }, []);

  const changeQuery = (value: string) => { const next = value.slice(0, MAX_QUERY_LENGTH); setQ(next); resetPage(); writeListQuery({ q: next }); };
  const changeState = (value: string) => { setState(value); resetPage(); writeListQuery({ state: value }); };
  const changeLeaseState = (value: string) => { setLeaseState(value); resetPage(); writeListQuery({ lease_state: value }); };
  const changeHold = (value: string) => { setHold(value); resetPage(); writeListQuery({ hold: value }); };
  const changeSort = (nextSort: VMSortKey) => {
    const nextOrder = sort === nextSort ? (order === "asc" ? "desc" : "asc") : defaultVMSortOrder(nextSort);
    setSort(nextSort);
    setOrder(nextOrder);
    resetPage();
    writeListQuery({ sort: nextSort, order: nextOrder });
  };

  const openDetail = useCallback((nextTaskId: string) => {
    const url = new URL(window.location.href);
    url.pathname = `/vms/${encodeURIComponent(nextTaskId)}`;
    window.history.pushState({ vmDetail: true }, "", `${url.pathname}${url.search}${url.hash}`);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, []);
  const closeDetail = useCallback(() => {
    const state = window.history.state as { vmDetail?: boolean } | null;
    if (state?.vmDetail) {
      window.history.back();
      return;
    }
    const url = new URL(window.location.href);
    url.pathname = "/vms";
    window.history.replaceState({}, "", `${url.pathname}${url.search}${url.hash}`);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, []);

  const detail = <VMDetail key={selected?.task_id ?? "empty"} vm={selected} locale={locale} onAction={openAction} actionError={actionError} />;
  const detailContent = detailLoading
    ? <Panel className="detail-rail"><div className="loading-rows"><span /><span /><span /></div></Panel>
    : detailError
      ? <Panel className="detail-rail"><EmptyState title={t("vms.detailEmpty")} /><Button variant="ghost" icon={<ChevronLeft />} onClick={closeDetail}>{t("vms.backToList")}</Button></Panel>
      : detail;

  const actionDialog = action && preview && selected ? <ActionDialog preview={preview} actionLabel={actionLabel(action, locale)} target={`${selected.task_id} · ${selected.session_id}`} dangerous={action === "destroy" || action === "release"} busy={submitMutation.isPending} reasonRequired={action === "pin"} confirmationText={action === "destroy" && selected.pinned ? t("vms.pinnedDestroyWarning", { reason: selected.pinned.reason, at: formatDateTime(selected.lease.expires_at, locale) }) : undefined} onCancel={() => { setAction(null); setPreview(null); setOperationId(null, false); }} onConfirm={(reason) => { operationRecovery.persist(); submitMutation.mutate({ reason }); }}><VMActionParameters action={action} parameters={parameters} onChange={(next) => void updateParameters(next)} /></ActionDialog> : null;

  if (viewport === "mobile" && taskId) {
    return <div className="page-stack" data-testid="vms-page">
      <VMDetailPage onBack={closeDetail}>{detailContent}</VMDetailPage>
      <OperationRecoveryNotice recovery={operationRecovery} />
      {actionDialog}
    </div>;
  }

  return <div className="page-stack" data-testid="vms-page">
    <PageIntro title={t("vms.title")} description={t("vms.subtitle")} onRefresh={() => void vmQuery.refetch()} refreshing={vmQuery.isFetching} />
    <OperationRecoveryNotice recovery={operationRecovery} />
    <Panel className="filter-bar">
      <label className="filter-search"><span className="sr-only">{t("vms.filterSearch")}</span><Input value={q} maxLength={MAX_QUERY_LENGTH} onChange={(event) => changeQuery(event.target.value)} placeholder={t("vms.filterSearch")} /></label>
      <label className="filter-field"><span>{t("vms.filterState")}</span><Select value={state} onValueChange={changeState}><SelectTrigger aria-label={t("vms.filterState")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="all">{t("vms.allStates")}</SelectItem><SelectItem value="active">{t("status.active")}</SelectItem><SelectItem value="cached">{t("status.cached")}</SelectItem><SelectItem value="failed">{t("status.failed")}</SelectItem><SelectItem value="preparing">{t("status.preparing")}</SelectItem></SelectGroup></SelectContent></Select></label>
      <label className="filter-field"><span>{t("vms.filterLease")}</span><Select value={leaseState} onValueChange={changeLeaseState}><SelectTrigger aria-label={t("vms.filterLease")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="all">{t("vms.allLeases")}</SelectItem><SelectItem value="effective">{t("status.effective")}</SelectItem><SelectItem value="expired">{t("status.expired")}</SelectItem><SelectItem value="absent">{t("status.absent")}</SelectItem><SelectItem value="unknown">{t("status.unknown")}</SelectItem></SelectGroup></SelectContent></Select></label>
      <label className="filter-field"><span>{t("vms.filterHold")}</span><Select value={hold} onValueChange={changeHold}><SelectTrigger aria-label={t("vms.filterHold")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="all">{t("vms.allHolds")}</SelectItem><SelectItem value="held">{t("status.pinned")}</SelectItem><SelectItem value="unheld">{t("vms.notHeld")}</SelectItem></SelectGroup></SelectContent></Select></label>
    </Panel>
    {vmQuery.isPending ? <Panel><div className="loading-rows"><span /><span /><span /></div></Panel> : vmQuery.isError ? <QueryError onRetry={() => void vmQuery.refetch()} /> : <>
      <div className={viewport === "wide" ? "split-layout vm-table-layout" : "vm-table-layout"}>
        <Panel className="list-panel vm-table-panel">
          <PanelHeader title={t("vms.listTitle")} description={t("vms.count", { count: vmQuery.data.items.length })} action={<Button variant="ghost" icon={<RefreshCw />} onClick={() => void vmQuery.refetch()}>{t("shell.refresh")}</Button>} />
          {viewport !== "mobile" ? <VMPartialBanner partial={vmQuery.data.usage_partial === true} unavailable={vmQuery.data.usage_unavailable === true} /> : null}
          {viewport === "mobile"
            ? <VMMobileList vms={vmQuery.data.items} onSelect={openDetail} />
            : <VMTable vms={vmQuery.data.items} selectedId={selected?.task_id ?? null} sort={sort} order={order} locale={locale} now={now} onSort={changeSort} onSelect={openDetail} />}
          <div className="pagination"><span>{vmQuery.data.items.length}</span><div><Button variant="ghost" aria-label={t("common.previous")} disabled={!cursorStack.length} onClick={previousPage} icon={<ChevronLeft />} /><Button variant="ghost" aria-label={t("common.next")} disabled={!vmQuery.data.page.next_cursor} onClick={nextPage} icon={<ChevronRight />} /></div></div>
        </Panel>
        {viewport === "wide" ? detailContent : null}
      </div>
    </>}
    {viewport === "medium" && taskId ? <VMDetailDrawer onClose={closeDetail}>{detailContent}</VMDetailDrawer> : null}
    {actionDialog}
  </div>;
}

function VMPartialBanner({ partial, unavailable }: { partial: boolean; unavailable: boolean }) {
  const { t } = useTranslation();
  if (!partial && !unavailable) return null;
  return <div className="vm-usage-banner" role="status"><CircleHelp aria-hidden="true" /><span>{unavailable ? t("vms.usageUnavailable") : t("vms.usagePartial")}</span></div>;
}

function VMTable({ vms, selectedId, sort, order, locale, now, onSort, onSelect }: { vms: ManagedVM[]; selectedId: string | null; sort: VMSortKey; order: VMSortOrder; locale: Locale; now: number; onSort: (sort: VMSortKey) => void; onSelect: (taskId: string) => void }) {
  const { t } = useTranslation();
  if (!vms.length) return <EmptyState title={t("vms.noResults")} description={t("vms.detailEmpty")} />;
  return <div className="vm-table-scroll"><table className="vm-table" aria-label={t("vms.tableLabel")}>
    <thead><tr>
      <VMSortHeader label={t("vms.columnVM")} sortKey="task_id" sort={sort} order={order} onSort={onSort} />
      <VMSortHeader label={t("vms.columnState")} sortKey="state" sort={sort} order={order} onSort={onSort} />
      <VMSortHeader label={t("vms.columnCPU")} sortKey="cpu" sort={sort} order={order} onSort={onSort} />
      <VMSortHeader label={t("vms.columnMemory")} sortKey="memory" sort={sort} order={order} onSort={onSort} />
      <VMSortHeader label={t("vms.columnDisk")} sortKey="disk" sort={sort} order={order} onSort={onSort} />
      <VMSortHeader label={t("vms.columnLeaseUpdated")} sortKey="updated_at" sort={sort} order={order} onSort={onSort} />
    </tr></thead>
    <tbody>{vms.map((vm) => <VMTableRow key={vm.task_id} vm={vm} selected={selectedId === vm.task_id} locale={locale} now={now} onSelect={onSelect} />)}</tbody>
  </table></div>;
}

function VMSortHeader({ label, sortKey, sort, order, onSort }: { label: string; sortKey: VMSortKey; sort: VMSortKey; order: VMSortOrder; onSort: (sort: VMSortKey) => void }) {
  const active = sort === sortKey;
  return <th scope="col" aria-sort={active ? (order === "asc" ? "ascending" : "descending") : "none"}><button type="button" className={`vm-sort-button ${active ? "is-active" : ""}`} onClick={() => onSort(sortKey)}><span>{label}</span>{active ? (order === "asc" ? <ArrowUp aria-hidden="true" /> : <ArrowDown aria-hidden="true" />) : null}</button></th>;
}

function VMTableRow({ vm, selected, locale, now, onSelect }: { vm: ManagedVM; selected: boolean; locale: Locale; now: number; onSelect: (taskId: string) => void }) {
  const open = () => onSelect(vm.task_id);
  return <tr className={selected ? "is-selected" : ""} aria-current={selected ? "true" : undefined} tabIndex={0} onClick={open} onKeyDown={(event) => { if (event.key === "Enter" || event.key === " ") { event.preventDefault(); open(); } }}>
    <td><strong>{vmDisplayName(vm)}</strong><small className="mono">{vm.session_id}</small></td>
    <td><div className="badge-row"><StatusBadge state={vm.state} />{vm.pinned ? <StatusBadge state="pinned" /> : null}</div></td>
    <td><VMUsageCell kind="cpu" usage={vm.usage} allocation={vm.resources.cpu_vcpu} locale={locale} now={now} /></td>
    <td><VMUsageCell kind="memory" usage={vm.usage} allocation={vm.resources.memory_bytes} locale={locale} now={now} /></td>
    <td><VMUsageCell kind="disk" usage={vm.usage} allocation={vm.resources.disk_bytes} locale={locale} now={now} /></td>
    <td><div className="vm-lease-cell"><StatusBadge state={vm.lease.state} /><small>{formatDateTime(vm.updated_at, locale)}</small></div></td>
  </tr>;
}

function VMUsageCell({ kind, usage, allocation, locale, now }: { kind: "cpu" | "memory" | "disk"; usage: VMUsage | null | undefined; allocation: number | string | null; locale: Locale; now: number }) {
  const { t } = useTranslation();
  const metric = kind === "cpu" ? usage?.cpu_usage_percent : kind === "memory" ? usage?.memory_used_bytes : usage?.disk_used_bytes;
  const stale = usage ? observationIsStale(usage.observed_at, usage.stale_after_seconds, now) : false;
  const valueMissing = !metric || (kind === "cpu" ? ("value" in metric && metric.value === null) : ("value_bytes" in metric && metric.value_bytes === null));
  const missing = !usage || usage.state !== "available" || !metric || metric.state !== "available" || stale || valueMissing;
  const allocationText = kind === "cpu"
    ? (typeof allocation === "number" ? `${formatNumber(allocation, locale, 0)} vCPU` : "—")
    : formatBytes(typeof allocation === "string" ? allocation : null, locale);
  let usedText = "—";
  let progress: number | undefined;
  if (!missing && metric) {
    if (kind === "cpu" && "value" in metric && typeof metric.value === "number") {
      usedText = `${formatNumber(metric.value, locale, 1)}%`;
      progress = Math.max(0, Math.min(100, metric.value));
    } else if (kind !== "cpu" && "value_bytes" in metric) {
      usedText = formatBytes(metric.value_bytes, locale);
      progress = usagePercent(metric.value_bytes, typeof allocation === "string" ? allocation : null);
    }
  }
  const title = stale ? t("vms.usageStale") : missing ? (usage?.safe_code ? t(`vms.observation.${usage.safe_code}`, { defaultValue: t("vms.usageUnknown") }) : t("vms.usageUnknown")) : undefined;
  const metricLabel = kind === "cpu" ? t("vms.columnCPU") : kind === "memory" ? t("vms.columnMemory") : t("vms.columnDisk");
  return <div className={`vm-usage-cell ${missing ? "is-unverified" : ""}`} title={title}><span className="vm-usage-values"><strong>{usedText}</strong><span className="vm-usage-divider">/</span><span>{allocationText}</span></span>{progress !== undefined ? <ProgressBar value={progress} label={`${metricLabel} ${usedText}`} /> : null}</div>;
}

function VMMobileList({ vms, onSelect }: { vms: ManagedVM[]; onSelect: (taskId: string) => void }) {
  const { t } = useTranslation();
  if (!vms.length) return <EmptyState title={t("vms.noResults")} description={t("vms.detailEmpty")} />;
  return <div className="resource-list" role="list" aria-label={t("vms.listTitle")}>{vms.map((vm) => <div role="listitem" key={vm.task_id}><button type="button" className="resource-row" onClick={() => onSelect(vm.task_id)}><div className="resource-main"><strong>{vmDisplayName(vm)}</strong><span className="mono">{vm.session_id}</span></div><div className="resource-summary"><div className="badge-row"><StatusBadge state={vm.state} />{vm.pinned ? <StatusBadge state="pinned" /> : null}</div><span>{vm.image.version_label ?? "—"}</span></div><div className="resource-meta"><span>{vm.resources.cpu_vcpu ?? "—"} vCPU</span></div></button></div>)}</div>;
}

function VMDetailDrawer({ onClose, children }: { onClose: () => void; children: ReactNode }) {
  const { t } = useTranslation();
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null;
    const node = ref.current;
    const focusable = () => node ? Array.from(node.querySelectorAll<HTMLElement>('button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])')).filter((element) => element.getAttribute("aria-hidden") !== "true" && !element.closest("[hidden]")) : [];
    focusable()[0]?.focus();
    const onKeyDown = (event: KeyboardEvent) => {
      if (document.querySelector("dialog[open]")) return;
      if (event.key === "Escape") { event.preventDefault(); onClose(); return; }
      if (event.key !== "Tab") return;
      const elements = focusable();
      if (elements.length === 0) return;
      const first = elements[0];
      const last = elements[elements.length - 1];
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
      else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
    };
    document.addEventListener("keydown", onKeyDown);
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => { document.removeEventListener("keydown", onKeyDown); document.body.style.overflow = previousOverflow; previous?.focus(); };
  }, [onClose]);
  return <div className="vm-drawer-layer"><button type="button" className="vm-drawer-backdrop" aria-label={t("vms.closeDetail")} onClick={onClose} /><div className="vm-drawer" ref={ref} role="dialog" aria-modal="true" aria-label={t("vms.detailTitle")}><div className="vm-drawer-toolbar"><Button variant="ghost" icon={<X />} onClick={onClose}>{t("common.close")}</Button></div>{children}</div></div>;
}

function VMDetailPage({ onBack, children }: { onBack: () => void; children: ReactNode }) {
  const { t } = useTranslation();
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => { ref.current?.querySelector<HTMLButtonElement>("button")?.focus(); }, []);
  return <div className="vm-detail-page" ref={ref}><div className="vm-detail-toolbar"><Button variant="ghost" icon={<ChevronLeft />} onClick={onBack}>{t("vms.backToList")}</Button></div>{children}</div>;
}

function VMActionParameters({ action, parameters, onChange }: { action: string; parameters: Record<string, unknown>; onChange: (parameters: Record<string, unknown>) => void }) {
  const { t } = useTranslation();
  if (action === "resize") return <div className="form-grid dialog-parameters"><label className="field-label">{t("vms.cpuVcpu")}<Input type="number" min="1" value={String(parameters.cpu_vcpu ?? "")} onChange={(event) => onChange({ ...parameters, cpu_vcpu: Number(event.target.value) })} /></label><label className="field-label">{t("vms.memoryBytes")}<Input value={String(parameters.memory_bytes ?? "")} onChange={(event) => onChange({ ...parameters, memory_bytes: event.target.value })} /></label><label className="field-label">{t("vms.diskBytes")}<Input value={String(parameters.disk_bytes ?? "")} onChange={(event) => onChange({ ...parameters, disk_bytes: event.target.value })} /></label></div>;
  if (action === "port_add") return <div className="form-grid dialog-parameters"><label className="field-label">{t("vms.portName")}<Input value={String(parameters.port_name ?? "")} onChange={(event) => onChange({ ...parameters, port_name: event.target.value })} /></label><label className="field-label">{t("vms.protocol")}<Select value={String(parameters.protocol ?? "tcp")} onValueChange={(value) => onChange({ ...parameters, protocol: value })}><SelectTrigger aria-label={t("vms.protocol")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="tcp">TCP</SelectItem><SelectItem value="udp">UDP</SelectItem></SelectGroup></SelectContent></Select></label><label className="field-label">{t("vms.guestPort")}<Input type="number" min="1" max="65535" value={String(parameters.guest_port ?? "")} onChange={(event) => onChange({ ...parameters, guest_port: Number(event.target.value) })} /></label><label className="field-label">{t("vms.hostPort")}<Input type="number" min="0" max="65535" value={String(parameters.host_port ?? "")} onChange={(event) => onChange({ ...parameters, host_port: Number(event.target.value) })} /></label></div>;
  if (action === "port_remove") return <div className="form-grid dialog-parameters"><label className="field-label">{t("vms.portName")}<Input value={String(parameters.port_name ?? "")} onChange={(event) => onChange({ ...parameters, port_name: event.target.value })} /></label><label className="field-label">{t("vms.protocol")}<Select value={String(parameters.protocol ?? "tcp")} onValueChange={(value) => onChange({ ...parameters, protocol: value })}><SelectTrigger aria-label={t("vms.protocol")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="tcp">TCP</SelectItem><SelectItem value="udp">UDP</SelectItem></SelectGroup></SelectContent></Select></label></div>;
  return null;
}

function VMDetail({ vm, locale, onAction, actionError }: { vm: ManagedVM | null; locale: Locale; onAction: (action: string) => void; actionError: string | null }) {
  const { t } = useTranslation();
  const [tab, setTab] = useState<VMTab>("detail");
  const [now, setNow] = useState(() => Date.now());
  const observationQuery = useQuery({
    queryKey: ["vm-observation", vm?.task_id, vm?.generation],
    queryFn: () => getVMObservation(vm!.task_id),
    enabled: Boolean(vm) && tab === "metrics",
    refetchInterval: tab === "metrics" ? 10_000 : false,
    refetchIntervalInBackground: false,
  });
  useEffect(() => {
    if (tab !== "metrics") return;
    setNow(Date.now());
    const handle = window.setInterval(() => setNow(Date.now()), 5_000);
    return () => window.clearInterval(handle);
  }, [tab]);
  if (!vm) return <Panel className="detail-rail"><EmptyState title={t("vms.detailEmpty")} /></Panel>;
  const observation = observationQuery.data && observationQuery.data.task_id === vm.task_id && observationQuery.data.generation === vm.generation ? observationQuery.data : null;
  const stale = observationIsStale(observation?.observed_at ?? null, observation?.stale_after_seconds ?? 30, now);
  const observationState = stale ? "stale" : observation?.observation_state ?? (observationQuery.isError ? "failed" : "unverified");
  const tabs: Array<{ id: VMTab; label: string }> = [
    { id: "detail", label: t("vms.tabDetail") },
    { id: "metrics", label: t("vms.tabMetrics") },
    { id: "actions", label: t("vms.tabActions") },
  ];
  return <Panel className="detail-rail">
    <div className="detail-identity"><div><span className="eyebrow-label">{t("vms.selectedTarget")}</span><h2>{vmDisplayName(vm)}</h2><span className="mono">{vm.task_id}</span></div><div className="badge-row"><StatusBadge state={vm.state} />{vm.pinned ? <StatusBadge state="pinned" /> : null}</div></div>
    <div className="identity-line"><span className="mono">{vm.session_id}</span><CopyButton value={vm.session_id} /></div>
    <div className="tabs-row" role="tablist" aria-label={t("vms.tabs")}>
      {tabs.map((item) => <button key={item.id} id={`vm-tab-${item.id}`} type="button" role="tab" aria-selected={tab === item.id} aria-controls="vm-detail-panel" className={tab === item.id ? "active" : ""} onClick={() => setTab(item.id)}>{item.label}</button>)}
    </div>
    <div id="vm-detail-panel" role="tabpanel" aria-labelledby={`vm-tab-${tab}`} className="detail-panel">
      {tab === "detail" ? <VMBasicTab vm={vm} locale={locale} /> : null}
      {tab === "metrics" ? <VMMetricsTab vm={vm} locale={locale} observation={observation} observationState={observationState} stale={stale} queryError={observationQuery.isError} fetching={observationQuery.isFetching} onRefresh={() => void observationQuery.refetch()} /> : null}
      {tab === "actions" ? <VMActionsTab vm={vm} locale={locale} onAction={onAction} actionError={actionError} /> : null}
    </div>
  </Panel>;
}

function VMBasicTab({ vm, locale }: { vm: ManagedVM; locale: Locale }) {
  const { t } = useTranslation();
  const items: Array<{ label: string; value: ReactNode }> = [
    { label: t("vms.identity"), value: <span className="mono">{vm.resource_version}</span> },
    { label: t("vms.generation"), value: <span className="mono">{vm.generation}</span> },
    { label: t("vms.image"), value: <span><strong>{vm.image.version_label ?? "—"}</strong><small className="mono">{shortFingerprint(vm.image.fingerprint)}</small></span> },
    { label: t("vms.resourceAllocation"), value: <span>{vm.resources.cpu_vcpu ?? "—"} vCPU · {formatBytes(vm.resources.memory_bytes, locale)} · {formatBytes(vm.resources.disk_bytes, locale)}</span> },
    { label: t("vms.lease"), value: vm.pinned ? <span className="muted">{t("vms.leaseFrozen")}</span> : <StatusBadge state={vm.lease.state} /> },
    ...(!vm.pinned ? [{ label: t("vms.expires"), value: formatDateTime(vm.lease.expires_at, locale) }] : []),
    { label: t("vms.updated"), value: formatDateTime(vm.updated_at, locale) },
  ];
  return <>
    <DefinitionList items={items} />
    {vm.pinned ? <div className="hold-block"><div className="hold-block-head"><StatusBadge state="pinned" /><h3>{t("vms.holdTitle")}</h3></div><DefinitionList items={[{ label: t("vms.pinReason"), value: vm.pinned.reason || t("vms.notRecorded") }, { label: t("vms.pinnedAt"), value: formatDateTime(vm.pinned.pinned_at, locale) }, { label: t("vms.frozenExpires"), value: formatDateTime(vm.lease.expires_at, locale) }]} /></div> : null}
    <div className="detail-section"><h3>{t("vms.ports")}</h3>{vm.port_mappings.length ? vm.port_mappings.map((port) => <div className="port-row" key={`${port.name}-${port.host_port}`}><span>{t("vms.port", { host: port.host_port, guest: port.guest_port, protocol: port.protocol })}</span><ExternalLink aria-hidden="true" /></div>) : <span className="muted">—</span>}</div>
    {vm.last_error ? <div className="detail-section"><h3>{t("vms.lastError")}</h3><div className="inline-error"><span className="mono">{vm.last_error.code}</span><span>{vm.last_error.retryable ? t("common.retry") : t("status.failed")}</span></div></div> : null}
  </>;
}

function VMMetricsTab({ vm, locale, observation, observationState, stale, queryError, fetching, onRefresh }: { vm: ManagedVM; locale: Locale; observation: VMObservation | null; observationState: string; stale: boolean; queryError: boolean; fetching: boolean; onRefresh: () => void }) {
  const { t } = useTranslation();
  if (!observation && !queryError) return <div className="loading-rows"><span /><span /><span /></div>;
  if (!observation) return <EmptyState title={t("vms.observationUnavailable")} description={t("vms.observation.firstLoadFailed")} />;
  const metrics = observation.metrics;
  const memoryLimit = vm.resources.memory_bytes;
  const diskLimit = vm.resources.disk_bytes;
  const memoryUsage = usagePercent(metrics.memory_used_bytes.value_bytes, memoryLimit);
  const diskUsage = usagePercent(metrics.disk_used_bytes.value_bytes, diskLimit);
  const cpuValue = metrics.cpu_usage_percent.value;
  const cpuDisplay = cpuValue !== null ? `${formatNumber(cpuValue, locale, 1)}%` : observationState === "available" && !queryError && observation.native_state === "running" ? t("vms.sampling") : "—";
  const guestValue = observation.guest_available === true ? t("vms.guestReady") : observation.guest_available === false ? t("vms.guestUnavailable") : t("vms.guestUnknown");
  const reason = observation.safe_code ? t(`vms.observation.${observation.safe_code}`, { defaultValue: t("vms.observation.unavailable") }) : null;
  return <div className="observation-panel">
    <div className="observation-summary">
      <div className="badge-row"><StatusBadge state={observationState} /><span className="muted">{t("vms.observedAt")}: {formatDateTime(observation.observed_at, locale)}</span></div>
      <div className="observation-facts"><span>{t("vms.nativeState")}: {stateLabel(observation.native_state, locale)}</span><span>{t("vms.guestAvailability")}: {guestValue}</span></div>
      {stale ? <p className="field-error">{t("vms.observation.stale")}</p> : null}
      {queryError ? <p className="field-error">{t("vms.observation.refreshFailed")}</p> : null}
      {reason ? <p className="field-error">{reason}</p> : null}
      <Button variant="ghost" icon={<RefreshCw />} disabled={fetching} onClick={onRefresh}>{t("shell.refresh")}</Button>
    </div>
    {observation.native_state === "stopped" || observation.native_state === "absent" ? <p className="detail-hint">{t("vms.observation.notRunning")}</p> : null}
    <div className="metric-grid metric-grid-compact">
      <MetricCell label={t("vms.cpuUsage")} value={cpuDisplay} detail={vm.resources.cpu_vcpu === null ? "—" : t("vms.cpuQuota", { count: vm.resources.cpu_vcpu })} progress={cpuValue ?? undefined} unknown={cpuValue === null} />
      <MetricCell label={t("vms.memoryUsed")} value={formatBytes(metrics.memory_used_bytes.value_bytes, locale)} detail={formatBytes(memoryLimit, locale)} progress={memoryUsage} unknown={metrics.memory_used_bytes.value_bytes === null} />
      <MetricCell label={t("vms.memoryPeak")} value={formatBytes(metrics.memory_peak_bytes.value_bytes, locale)} unknown={metrics.memory_peak_bytes.value_bytes === null} />
      <MetricCell label={t("vms.diskUsed")} value={formatBytes(metrics.disk_used_bytes.value_bytes, locale)} detail={formatBytes(diskLimit, locale)} progress={diskUsage} unknown={metrics.disk_used_bytes.value_bytes === null} />
      <MetricCell label={t("vms.networkReceived")} value={formatBytes(metrics.network_received_bytes.value_bytes, locale)} unknown={metrics.network_received_bytes.value_bytes === null} />
      <MetricCell label={t("vms.networkSent")} value={formatBytes(metrics.network_sent_bytes.value_bytes, locale)} unknown={metrics.network_sent_bytes.value_bytes === null} />
      <MetricCell label={t("vms.processCount")} value={formatNumber(metrics.process_count.value, locale, 0)} unknown={metrics.process_count.value === null} />
    </div>
  </div>;
}

function VMActionsTab({ vm, locale, onAction, actionError }: { vm: ManagedVM; locale: Locale; onAction: (action: string) => void; actionError: string | null }) {
  const { t } = useTranslation();
  return <div className="detail-section"><h3>{t("vms.actions")}</h3><p className="detail-hint">{t("vms.actionHint")}</p><div className="action-grid">{vm.allowed_actions.map((action) => <Button key={action} variant={action === "destroy" ? "danger" : action === "restart" ? "primary" : "secondary"} icon={action === "restart" ? <RotateCcw /> : action === "destroy" ? <Trash2 /> : <Copy />} onClick={() => onAction(action)}>{actionLabel(action, locale)}</Button>)}</div>{actionError ? <p className="field-error">{actionError}</p> : null}</div>;
}

function MetricCell({ label, value, detail, progress, unknown }: { label: string; value: string; detail?: string; progress?: number; unknown?: boolean }) {
  return <div className="metric-cell"><div className="metric-label"><span>{label}</span></div><strong className={unknown ? "metric-unknown" : undefined}>{value}</strong>{detail ? <span className="metric-subline">{detail}</span> : null}{progress !== undefined ? <ProgressBar value={progress} label={label} /> : null}</div>;
}

function usagePercent(value: string | null, limit: string | null): number | undefined {
  if (value === null || limit === null) return undefined;
  const used = Number(value);
  const total = Number(limit);
  if (!Number.isFinite(used) || !Number.isFinite(total) || total <= 0) return undefined;
  return Math.max(0, Math.min(100, used / total * 100));
}
