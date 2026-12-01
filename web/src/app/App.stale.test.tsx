import { QueryClient } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type * as ManagementAPI from "./api";
import { App } from "./App";

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof ManagementAPI>();
  return {
    ...actual,
    getVMObservation: async (taskId: string) => {
      const observation = await actual.getVMObservation(taskId);
      return { ...observation, observed_at: "2020-01-01T00:00:00Z" };
    },
  };
});

function renderApp() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<App client={client} />);
}

describe("stale VM observation", () => {
  it("marks the observation stale and stops claiming a CPU sample", async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, "", "/vms");
    renderApp();
    expect(await screen.findByTestId("vms-page")).toBeInTheDocument();
    await user.click(await screen.findByRole("tab", { name: /性能指标|Metrics/i }));
    expect((await screen.findAllByText(/已过期|Stale/i)).length).toBeGreaterThan(0);
    expect(screen.queryAllByText(/采样中|Sampling/i)).toHaveLength(0);
  });
});
