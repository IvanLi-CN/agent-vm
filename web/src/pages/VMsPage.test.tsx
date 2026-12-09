import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import * as api from "../app/api";
import { ManagementAuthProvider } from "../app/auth";
import { writeOperationRecovery } from "../app/operationRecovery";
import type { Operation } from "../app/types";
import { VMsPage } from "./VMsPage";

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><ManagementAuthProvider enabled={false}><VMsPage /></ManagementAuthProvider></QueryClientProvider>);
}

function stubViewport(mode: "medium" | "mobile") {
  vi.stubGlobal("matchMedia", vi.fn((query: string) => ({
    matches: mode === "mobile" ? query.includes("860") : query.includes("1439"),
    media: query,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  })));
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.sessionStorage.clear();
});

const recoveryOperation: Operation = {
  operation_id: "50e8400e-ccf8-4c7b-8d1d-14f66c7fb126",
  action: "restart",
  status: "succeeded",
  phase: "completed",
  target: { kind: "vm", id: "task_aurora_02" },
  actor: { issuer: "https://issuer.example", subject: "admin", role: "administrator" },
  reason: null,
  created_at: "2026-11-04T08:00:00Z",
  updated_at: "2026-11-04T08:00:00Z",
  result: { effect: "completed" },
  error: null,
};

describe("VM table", () => {
  it("sorts by allocation and shows usage / allocation without inventing zeroes", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    const table = await screen.findByRole("table", { name: /VM 列表|VM table/i });
    const memoryHeader = within(table).getByRole("columnheader", { name: /内存|Memory/i });
    await user.click(within(memoryHeader).getByRole("button"));
    expect(window.location.search).toContain("sort=memory");
    expect(window.location.search).toContain("order=desc");
    await waitFor(() => {
      const sortedTable = screen.getByRole("table", { name: /VM 列表|VM table/i });
      const rows = within(sortedTable).getAllByRole("row");
      expect(rows[rows.length - 1]).toHaveTextContent(/task cedar 03/i);
    });
    expect(screen.getByRole("columnheader", { name: /内存|Memory/i })).toHaveAttribute("aria-sort", "descending");
    expect(await screen.findByText(/37\.5%/)).toBeInTheDocument();
    expect((await screen.findAllByText("—")).length).toBeGreaterThan(0);
    expect(await screen.findByRole("status")).toHaveTextContent(/部分 VM 使用量|Some VM usage/i);
  });

  it("opens the detail drawer at the medium viewport and closes it with Escape", async () => {
    stubViewport("medium");
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    await user.click(await screen.findByRole("row", { name: /task aurora 02/i }));
    expect(await screen.findByRole("dialog", { name: /VM 详情|VM details/i })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("navigates to a detail page at the mobile viewport and returns to the list", async () => {
    stubViewport("mobile");
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.queryByText(/部分 VM 使用量|Some VM usage/i)).not.toBeInTheDocument();
    const list = await screen.findByRole("list", { name: /已有会话 VM|Existing session VMs/i });
    expect(within(list).getAllByRole("listitem")).toHaveLength(5);
    await user.click(await screen.findByRole("button", { name: /task aurora 02/i }));
    const back = await screen.findByRole("button", { name: /返回列表|Back to list/i });
    expect(back).toHaveFocus();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    await user.click(back);
    expect(await screen.findByRole("button", { name: /task aurora 02/i })).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("normalizes invalid URL filters and caps the query length", async () => {
    window.history.replaceState({}, "", `/vms?hold=maybe&state=unknown&lease_state=bogus&q=${"x".repeat(250)}`);
    renderPage();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /状态|State/i })).toHaveTextContent(/全部状态|All states/i);
    expect(screen.getByRole("combobox", { name: /租约|Lease/i })).toHaveTextContent(/全部租约|All leases/i);
    expect(screen.getByRole("combobox", { name: /保留|Hold/i })).toHaveTextContent(/全部保留|All holds/i);
    expect((screen.getByRole("textbox", { name: /按 task ID|Search task ID/i }) as HTMLInputElement).value).toHaveLength(200);
  });

  it("keeps a literal all search term", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    const input = await screen.findByRole("textbox", { name: /按 task ID|Search task ID/i });
    await user.type(input, "all");
    await waitFor(() => expect(input).toHaveValue("all"));
    expect(window.location.search).toContain("q=all");
  });

  it("keeps the medium drawer open while an action dialog handles Escape", async () => {
    stubViewport("medium");
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    await user.click(await screen.findByRole("row", { name: /task aurora 02/i }));
    const drawer = await screen.findByRole("dialog", { name: /VM 详情|VM details/i });
    await user.click(within(drawer).getByRole("tab", { name: /动作|Actions/i }));
    await user.click(await within(drawer).findByRole("button", { name: /重启|Restart/i }));
    expect(await screen.findByRole("dialog", { name: /确认|Confirm/i })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: /确认|Confirm/i })).not.toBeInTheDocument());
    expect(screen.getByRole("dialog", { name: /VM 详情|VM details/i })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: /VM 详情|VM details/i })).not.toBeInTheDocument());
  });

  it("closes a pending action when the selected VM changes", async () => {
    stubViewport("medium");
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    await user.click(await screen.findByRole("row", { name: /task aurora 02/i }));
    const drawer = await screen.findByRole("dialog", { name: /VM 详情|VM details/i });
    await user.click(within(drawer).getByRole("tab", { name: /动作|Actions/i }));
    await user.click(await within(drawer).findByRole("button", { name: /重启|Restart/i }));
    expect(await screen.findByRole("dialog", { name: /确认|Confirm/i })).toBeInTheDocument();
    window.history.pushState({}, "", "/vms/task_example_01");
    window.dispatchEvent(new PopStateEvent("popstate"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: /确认|Confirm/i })).not.toBeInTheDocument());
  });

  it("opens the medium drawer from the keyboard", async () => {
    stubViewport("medium");
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    const row = await screen.findByRole("row", { name: /task aurora 02/i });
    row.focus();
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("dialog", { name: /VM 详情|VM details/i })).toBeInTheDocument();
  });

  it("closes the medium drawer from the backdrop", async () => {
    stubViewport("medium");
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    await user.click(await screen.findByRole("row", { name: /task aurora 02/i }));
    expect(await screen.findByRole("dialog", { name: /VM 详情|VM details/i })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /关闭详情|Close details/i }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("opens the medium drawer from a deep link", async () => {
    stubViewport("medium");
    vi.spyOn(api, "listVMs").mockRejectedValueOnce(new Error("list failed"));
    window.history.replaceState({}, "", "/vms/task_aurora_02");
    renderPage();
    const drawer = await screen.findByRole("dialog", { name: /VM 详情|VM details/i });
    expect(await within(drawer).findByText("session_aurora_02")).toBeInTheDocument();
  });

  it("shows the operation recovery notice on the mobile detail page", async () => {
    stubViewport("mobile");
    vi.spyOn(api, "getOperation").mockResolvedValue(recoveryOperation);
    writeOperationRecovery("/vms", recoveryOperation.operation_id);
    window.history.replaceState({}, "", "/vms/task_aurora_02");
    renderPage();
    expect(await screen.findByTestId("operation-recovery-notice")).toBeInTheDocument();
  });
});
