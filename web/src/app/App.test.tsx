import { QueryClient } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import i18n from "./i18n";
import { App } from "./App";
import { mockState } from "./mockData";
import { THEME_STORAGE_KEY } from "./theme";

function renderApp() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return { client, ...render(<App client={client} />) };
}

describe("management console workflow", () => {
	it("only shows observation warnings when the overview contains those states", async () => {
		const original = structuredClone(mockState.overview);
		try {
			mockState.overview.capacity.physical_disk_available.value_bytes = "53687091200";
			mockState.overview.pressure.cpu_full_avg10.value = 0;
			mockState.overview.pressure.cpu_startup_blocked.value = false;
			for (const field of [...Object.values(mockState.overview.capacity), ...Object.values(mockState.overview.pressure)]) {
				field.state = "available";
				field.observed_at = mockState.overview.observed_at;
			}
			for (const source of mockState.overview.sources) source.state = "available";
			window.history.replaceState({}, "", "/");
			await i18n.changeLanguage("zh-CN");
			renderApp();
			expect(await screen.findByTestId("overview-page")).toBeInTheDocument();
			expect(screen.queryByText("数据源已超过允许新鲜度，数值不以零替代。")).not.toBeInTheDocument();
			expect(screen.queryByText("观测尚未验证，不能据此判定健康。")).not.toBeInTheDocument();
		} finally {
			mockState.overview = original;
		}
	});
  it("keeps the selected VM identity visible while the detail changes", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderApp();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    expect(await screen.findByRole("heading", { name: "task example 01" })).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: /task aurora 02/i }));
    expect(screen.getByText("task_aurora_02")).toBeInTheDocument();
    expect(screen.getAllByText("session_aurora_02")).toHaveLength(2);
  });

  it("shows pinned hold state and warns before destroying a pinned VM", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderApp();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: /task aurora 02/i }));
    expect(screen.getAllByText(/保留中|Held/i).length).toBeGreaterThan(0);
    expect(screen.getByText("Awaiting owner review of the migration result")).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: /动作|Actions/i }));
    expect(screen.getByRole("button", { name: /取消保留|clear hold/i })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /释放租约|release lease/i })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /销毁|destroy/i }));
    const warning = await screen.findByText(/处于保留状态|is held/i);
    expect(warning).toHaveTextContent(/Awaiting owner review of the migration result/);
  });

  it("switches language without removing the current page", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/");
    await i18n.changeLanguage("zh-CN");
    renderApp();
    expect(await screen.findByTestId("overview-page")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "EN" }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "EN" })).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.lang).toBe("en");
    expect(document.title).toBe("Agent VM · Management desk");
  });

  it("switches theme without removing the current page", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/");
    await i18n.changeLanguage("en");
    renderApp();
    expect(await screen.findByTestId("overview-page")).toBeInTheDocument();
    const themeGroup = within(screen.getByRole("group", { name: "Theme" }));

    await user.click(themeGroup.getByRole("button", { name: "Dark" }));
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(document.documentElement.dataset.themePreference).toBe("dark");
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe("dark");
    expect(screen.getByRole("heading", { name: "Overview" })).toBeInTheDocument();

    await user.click(themeGroup.getByRole("button", { name: "Light" }));
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(screen.getByRole("heading", { name: "Overview" })).toBeInTheDocument();

    await user.click(themeGroup.getByRole("button", { name: "Follow system" }));
    expect(document.documentElement.dataset.themePreference).toBe("system");
    localStorage.removeItem(THEME_STORAGE_KEY);
  });

  it("moves focus into a controlled action and returns it to the trigger", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderApp();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    await user.click(await screen.findByRole("tab", { name: /动作|Actions/i }));
    const trigger = await screen.findByRole("button", { name: /释放租约|release lease/i });
    await user.click(trigger);
    const reason = await screen.findByRole("textbox", { name: /原因|reason/i });
    expect(reason).toHaveFocus();
    await user.click(screen.getByRole("button", { name: /取消|cancel/i }));
    expect(trigger).toHaveFocus();
  });

  it("defaults to basics and resets the detail tab when the VM changes", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderApp();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    expect(await screen.findByRole("tab", { name: /基础信息|Basics/i })).toHaveAttribute("aria-selected", "true");
    await user.click(screen.getByRole("tab", { name: /性能指标|Metrics/i }));
    expect(await screen.findByText("37.5%")).toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: /task aurora 02/i }));
    expect(await screen.findByRole("tab", { name: /基础信息|Basics/i })).toHaveAttribute("aria-selected", "true");
    await user.click(screen.getByRole("tab", { name: /性能指标|Metrics/i }));
    expect(await screen.findByText(/采样中|Sampling/i)).toBeInTheDocument();
  });

  it("keeps failed observations explicit without zero-filling metrics", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderApp();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: /task delta 04/i }));
    await user.click(screen.getByRole("tab", { name: /性能指标|Metrics/i }));
    expect(await screen.findByText(/无法读取原生状态|Native status could not be read/i)).toBeInTheDocument();
  });

  it("filters the list by hold without conflating the lease filter", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderApp();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    const hold = await screen.findByRole("combobox", { name: /保留|Hold/i });
    hold.focus();
    await user.keyboard("{Enter}");
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(screen.getAllByRole("option")).toHaveLength(1));
    expect(screen.getByRole("option", { name: /task aurora 02/i })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: /task example 01/i })).not.toBeInTheDocument();
  });

  it("serializes maintenance and Token confirmation dialogs", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/system");
    renderApp();
    expect(await screen.findByTestId("token-management")).toBeInTheDocument();

    const revokeTrigger = (await screen.findAllByRole("button", { name: /撤销|revoke/i }))[0];
    await user.click(revokeTrigger);
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /进入排空|enter drain/i, hidden: true })).toBeDisabled();
    expect(screen.getByRole("button", { name: /恢复核对|reconcile/i, hidden: true })).toBeDisabled();
    await user.click(screen.getByRole("button", { name: /取消|cancel/i }));

    const drainButton = screen.getByRole("button", { name: /进入排空|enter drain/i });
    await user.click(drainButton);
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: /撤销|revoke/i, hidden: true }).every((button) => button.hasAttribute("disabled"))).toBe(true);
    await user.click(screen.getByRole("button", { name: /取消|cancel/i }));
  });

  it("creates a machine token and only exposes its plaintext until dismissed", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/system");
    const { client } = renderApp();
    expect(await screen.findByTestId("token-management")).toBeInTheDocument();
    expect(await screen.findByText("tok_read_01_7d9e22b1")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /创建 Token|create token/i }));
    expect(await screen.findByTestId("token-plaintext")).toBeInTheDocument();
    const plaintext = screen.getByTestId("token-plaintext").textContent;
    expect(plaintext).toBeTruthy();
    expect(client.getMutationCache().getAll().every((mutation) => !mutation.state.data || !("token" in (mutation.state.data as object)))).toBe(true);

    await user.click(screen.getByRole("button", { name: /隐藏明文|hide plaintext/i }));
    expect(screen.queryByTestId("token-plaintext")).not.toBeInTheDocument();
    expect(screen.getByTestId("token-disclosure")).toHaveTextContent(/明文披露状态已消费|disclosure latch is consumed/i);

    await waitFor(() => expect(screen.getAllByRole("button", { name: /撤销|revoke/i })).toHaveLength(3));
    const revokeTrigger = screen.getAllByRole("button", { name: /撤销|revoke/i })[0];
    const outside = document.createElement("button");
    outside.type = "button";
    outside.textContent = "outside dialog";
    document.body.append(outside);
    try {
      await user.click(revokeTrigger);
      expect(await screen.findByRole("dialog")).toHaveTextContent(/撤销后新的 Agent API 授权会被拒绝|new Agent API authorization/i);
      expect(screen.getAllByRole("button", { name: /撤销|revoke/i, hidden: true }).every((button) => button.hasAttribute("disabled"))).toBe(true);
      expect(outside).toHaveAttribute("inert");
      outside.focus();
      expect(document.getElementById("action-reason")).toHaveFocus();
      await user.click(screen.getByRole("button", { name: /取消|cancel/i }));
      expect(revokeTrigger).toHaveFocus();
      expect(outside).not.toHaveAttribute("inert");
      await user.click(revokeTrigger);
      expect(await screen.findByRole("dialog")).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: /确认提交|confirm and submit/i }));
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      expect(outside).not.toHaveAttribute("inert");
    } finally {
      outside.remove();
    }
  });

});
