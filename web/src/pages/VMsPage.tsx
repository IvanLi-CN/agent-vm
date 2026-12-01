import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ChevronLeft, ChevronRight, Copy, ExternalLink, RefreshCw, RotateCcw, Trash2 } from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { actionLabel, formatBytes, formatDateTime, formatNumber, shortFingerprint, stateLabel } from "../app/format";
import { ManagementRequestError, createOperationId, getVMObservation, listVMs, previewVMAction, submitVMAction } from "../app/api";
import { useManagementAuth } from "../app/auth";
import { useOperationRecovery } from "../app/operationRecovery";
import type { ActionPreview, Locale, ManagedVM, VMObservation } from "../app/types";
import { ActionDialog } from "../components/ActionDialog";
import { OperationRecoveryNotice } from "../components/OperationRecoveryNotice";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "../components/ui/select";
import { CopyButton, EmptyState, Input, Panel, PanelHeader, ProgressBar, StatusBadge, Button } from "../components/ui";
import { DefinitionList, PageIntro, QueryError } from "../components/PagePrimitives";

type VMTab = "detail" | "metrics" | "actions";

function vmDisplayName(vm: ManagedVM): string {
  return vm.task_id.replaceAll("_", " ");
}

export function VMsPage() {
  const { t, i18n } = useTranslation();
  const auth = useManagementAuth();
  const locale: Locale = i18n.language === "zh-CN" ? "zh-CN" : "en";
  const queryClient = useQueryClient();
  const [q, setQ] = useState("");
  const [state, setState] = useState("all");
  const [leaseState, setLeaseState] = useState("all");
  const [hold, setHold] = useState("all");
  const [cursor, setCursor] = useState<string | undefined>();
  const [cursorStack, setCursorStack] = useState<string[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [action, setAction] = useState<string | null>(null);
  const [preview, setPreview] = useState<ActionPreview | null>(null);
  const [parameters, setParameters] = useState<Record<string, unknown>>({});
  const [operationId, setOperationId, operationRecovery] = useOperationRecovery("/vms", auth.isAuthenticated);
  const [actionError, setActionError] = useState<string | null>(null);
  const vmQuery = useQuery({ queryKey: ["vms", q, state, leaseState, hold, cursor], queryFn: () => listVMs({ q, state, leaseState, hold, cursor }), enabled: auth.isAuthenticated, refetchInterval: 10_000, refetchIntervalInBackground: false });
  const selected = vmQuery.data?.items.find((vm) => vm.task_id === selectedId) ?? vmQuery.data?.items[0] ?? null;

  useEffect(() => {
    if (selected && selected.task_id !== selectedId) setSelectedId(selected.task_id);
  }, [selected, selectedId]);

  const showError = (error: unknown) => setActionError(error instanceof ManagementRequestError ? t(`errors.${error.code}`, { defaultValue: t("errors.generic") }) : t("errors.generic"));
  const submitMutation = useMutation({
    mutationFn: ({ reason }: { reason: string }) => submitVMAction(selected?.task_id ?? "", action ?? "restart", reason, preview!, selected?.generation ?? "", parameters, operationId ?? undefined),
    onSuccess: (operation) => { setAction(null); setPreview(null); if (operation.status === "succeeded" || operation.status === "failed") setOperationId(null); else { operationRecovery.persist(); operationRecovery.block(operation); } setActionError(null); void queryClient.invalidateQueries({ queryKey: ["operations"] }); },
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
    const initial = nextAction === "resize"
      ? { cpu_vcpu: selected.resources.cpu_vcpu ?? 2, memory_bytes: selected.resources.memory_bytes ?? "4294967296", disk_bytes: selected.resources.disk_bytes ?? "21474836480", live: false, allow_restart: false }
      : nextAction === "port_add"
        ? { port_name: "http", protocol: "tcp", host_port: null, guest_port: 8080 }
        : nextAction === "port_remove"
          ? { port_name: selected.port_mappings.find((port) => port.name !== "ssh")?.name ?? "http", protocol: selected.port_mappings.find((port) => port.name !== "ssh")?.protocol ?? "tcp" }
          : {};
    setParameters(initial);
    try {
      setPreview(await previewVMAction(selected.task_id, nextAction, selected, initial));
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

  return <div className="page-stack" data-testid="vms-page">
    <PageIntro title={t("vms.title")} description={t("vms.subtitle")} onRefresh={() => void vmQuery.refetch()} refreshing={vmQuery.isFetching} />
    <OperationRecoveryNotice recovery={operationRecovery} />
    <Panel className="filter-bar">
      <label className="filter-search"><span className="sr-only">{t("vms.filterSearch")}</span><Input value={q} onChange={(event) => { setQ(event.target.value); resetPage(); }} placeholder={t("vms.filterSearch")} /></label>
      <label className="filter-field"><span>{t("vms.filterState")}</span><Select value={state} onValueChange={(value) => { setState(value); resetPage(); }}><SelectTrigger aria-label={t("vms.filterState")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="all">{t("vms.allStates")}</SelectItem><SelectItem value="active">{t("status.active")}</SelectItem><SelectItem value="cached">{t("status.cached")}</SelectItem><SelectItem value="failed">{t("status.failed")}</SelectItem><SelectItem value="preparing">{t("status.preparing")}</SelectItem></SelectGroup></SelectContent></Select></label>
      <label className="filter-field"><span>{t("vms.filterLease")}</span><Select value={leaseState} onValueChange={(value) => { setLeaseState(value); resetPage(); }}><SelectTrigger aria-label={t("vms.filterLease")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="all">{t("vms.allLeases")}</SelectItem><SelectItem value="effective">{t("status.effective")}</SelectItem><SelectItem value="expired">{t("status.expired")}</SelectItem><SelectItem value="absent">{t("status.absent")}</SelectItem><SelectItem value="unknown">{t("status.unknown")}</SelectItem></SelectGroup></SelectContent></Select></label>
      <label className="filter-field"><span>{t("vms.filterHold")}</span><Select value={hold} onValueChange={(value) => { setHold(value); resetPage(); }}><SelectTrigger aria-label={t("vms.filterHold")}><SelectValue /></SelectTrigger><SelectContent><SelectGroup><SelectItem value="all">{t("vms.allHolds")}</SelectItem><SelectItem value="held">{t("status.pinned")}</SelectItem><SelectItem value="unheld">{t("vms.notHeld")}</SelectItem></SelectGroup></SelectContent></Select></label>
    </Panel>
    {vmQuery.isPending ? <Panel><div className="loading-rows"><span /><span /><span /></div></Panel> : vmQuery.isError ? <QueryError onRetry={() => void vmQuery.refetch()} /> : <div className="split-layout">
      <Panel className="list-panel">
        <PanelHeader title={t("vms.listTitle")} description={t("vms.count", { count: vmQuery.data.items.length })} action={<Button variant="ghost" icon={<RefreshCw />} onClick={() => void vmQuery.refetch()}>{t("shell.refresh")}</Button>} />
        <div className="resource-list" role="listbox" aria-label={t("vms.listTitle")}>
          {vmQuery.data.items.length ? vmQuery.data.items.map((vm) => <button className={`resource-row ${selected?.task_id === vm.task_id ? "is-selected" : ""}`} key={vm.task_id} role="option" aria-selected={selected?.task_id === vm.task_id} onClick={() => setSelectedId(vm.task_id)}><div className="resource-main"><strong>{vmDisplayName(vm)}</strong><span className="mono">{vm.session_id}</span></div><div className="resource-summary"><div className="badge-row"><StatusBadge state={vm.state} />{vm.pinned ? <StatusBadge state="pinned" /> : null}</div><span>{vm.image.version_label ?? "—"}</span></div><div className="resource-meta"><span>{vm.resources.cpu_vcpu ?? "—"} vCPU</span></div></button>) : <EmptyState title={t("vms.noResults")} description={t("vms.detailEmpty")} />}
        </div>
        <div className="pagination"><span>{vmQuery.data.items.length}</span><div><Button variant="ghost" aria-label={t("common.previous")} disabled={!cursorStack.length} onClick={previousPage} icon={<ChevronLeft />} /><Button variant="ghost" aria-label={t("common.next")} disabled={!vmQuery.data.page.next_cursor} onClick={nextPage} icon={<ChevronRight />} /></div></div>
      </Panel>
      <VMDetail key={selected?.task_id ?? "empty"} vm={selected} locale={locale} onAction={openAction} actionError={actionError} />
    </div>}
    {action && preview && selected ? <ActionDialog preview={preview} actionLabel={actionLabel(action, locale)} target={`${selected.task_id} · ${selected.session_id}`} dangerous={action === "destroy" || action === "release"} busy={submitMutation.isPending} reasonRequired={action === "pin"} confirmationText={action === "destroy" && selected.pinned ? t("vms.pinnedDestroyWarning", { reason: selected.pinned.reason, at: formatDateTime(selected.lease.expires_at, locale) }) : undefined} onCancel={() => { setAction(null); setPreview(null); setOperationId(null, false); }} onConfirm={(reason) => { operationRecovery.persist(); submitMutation.mutate({ reason }); }}><VMActionParameters action={action} parameters={parameters} onChange={(next) => void updateParameters(next)} /></ActionDialog> : null}
  </div>;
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
  const observedAt = observation?.observed_at ? Date.parse(observation.observed_at) : null;
  const stale = observedAt !== null && Number.isFinite(observedAt) && now - observedAt > (observation?.stale_after_seconds ?? 30) * 1000;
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
  if (!observation) return <EmptyState title={t("vms.observationUnavailable")} description={t("vms.observation.refreshFailed")} />;
  const metrics = observation.metrics;
  const memoryLimit = vm.resources.memory_bytes;
  const diskLimit = vm.resources.disk_bytes;
  const memoryUsage = usagePercent(metrics.memory_used_bytes.value_bytes, memoryLimit);
  const diskUsage = usagePercent(metrics.disk_used_bytes.value_bytes, diskLimit);
  const cpuValue = metrics.cpu_usage_percent.value;
  const cpuDisplay = cpuValue !== null ? `${formatNumber(cpuValue, locale, 1)}%` : observation.observation_state === "available" && observation.native_state === "running" ? t("vms.sampling") : "—";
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
  return <div className="metric-cell"><div className="metric-label"><span>{label}</span></div><strong className={unknown ? "metric-unknown" : undefined}>{value}</strong>{detail ? <span className="metric-subline">{detail}</span> : null}{progress !== undefined ? <ProgressBar value={progress} /> : null}</div>;
}

function usagePercent(value: string | null, limit: string | null): number | undefined {
  if (value === null || limit === null) return undefined;
  const used = Number(value);
  const total = Number(limit);
  if (!Number.isFinite(used) || !Number.isFinite(total) || total <= 0) return undefined;
  return Math.max(0, Math.min(100, used / total * 100));
}
