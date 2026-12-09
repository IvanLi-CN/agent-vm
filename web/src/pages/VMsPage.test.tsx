import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ManagementAuthProvider } from "../app/auth";
import { VMsPage } from "./VMsPage";

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><ManagementAuthProvider enabled={false}><VMsPage /></ManagementAuthProvider></QueryClientProvider>);
}

function stubViewport(mode: "medium" | "mobile") {
  vi.stubGlobal("matchMedia", vi.fn((query: string) => ({
    matches: mode === "mobile" ? query.includes("859") : query.includes("1279"),
    media: query,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  })));
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("VM table", () => {
  it("sorts by allocation and shows usage / allocation without inventing zeroes", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderPage();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    const table = await screen.findByRole("table", { name: /VM 列表|VM table/i });
    await user.click(within(table).getByRole("button", { name: /内存|Memory/i }));
    await waitFor(() => {
      const rows = within(table).getAllByRole("row");
      expect(rows[1]).toHaveTextContent(/task example 01/i);
    });
    expect(await screen.findByText(/37\.5%/)).toBeInTheDocument();
    expect((await screen.findAllByText("—")).length).toBeGreaterThan(0);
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
    await user.click(await screen.findByRole("button", { name: /task aurora 02/i }));
    const back = await screen.findByRole("button", { name: /返回列表|Back to list/i });
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    await user.click(back);
    expect(await screen.findByRole("button", { name: /task aurora 02/i })).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });
});
