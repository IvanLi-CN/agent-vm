import type { Meta, StoryObj } from "@storybook/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { expect, fn, userEvent, waitFor, within } from "@storybook/test";
import "../app/i18n";
import { VMsPage } from "../pages/VMsPage";
import { Shell } from "../components/Shell";

function StoryFrame({ children }: { children: React.ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={client}><Shell page="vms" onNavigate={fn()}>{children}</Shell></QueryClientProvider>;
}

const meta = { title: "Agent VM/VMs table", parameters: { layout: "fullscreen" } } satisfies Meta;
export default meta;
type Story = StoryObj<typeof meta>;

export const Default: Story = { render: () => <StoryFrame><VMsPage /></StoryFrame> };

export const SortedByMemory: Story = {
  render: () => <StoryFrame><VMsPage /></StoryFrame>,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    const table = await canvas.findByRole("table", { name: /VM 列表|VM table/i });
    const memoryHeader = within(table).getByRole("columnheader", { name: /内存|Memory/i });
    await userEvent.click(within(memoryHeader).getByRole("button"));
    await waitFor(() => {
      const sortedTable = canvas.getByRole("table", { name: /VM 列表|VM table/i });
      const rows = within(sortedTable).getAllByRole("row");
      expect(rows[rows.length - 1]).toHaveTextContent(/task cedar 03/i);
    });
    expect(canvas.getByRole("columnheader", { name: /内存|Memory/i })).toHaveAttribute("aria-sort", "descending");
  },
};

export const MediumDrawer: Story = {
  parameters: { viewport: { defaultViewport: "medium", viewports: { medium: { name: "Medium", styles: { width: "1024px", height: "1000px" }, type: "desktop" } } } },
  render: () => <StoryFrame><VMsPage /></StoryFrame>,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(await canvas.findByRole("row", { name: /task aurora 02/i }));
    expect(await canvas.findByRole("dialog", { name: /VM 详情|VM details/i })).toBeInTheDocument();
  },
};

export const MobileDetailPage: Story = {
  parameters: { viewport: { defaultViewport: "mobile1" } },
  render: () => <StoryFrame><VMsPage /></StoryFrame>,
  play: async ({ canvasElement }) => {
    const canvas = within(canvasElement);
    await userEvent.click(await canvas.findByRole("button", { name: /task aurora 02/i }));
    expect(await canvas.findByRole("button", { name: /返回列表|Back to list/i })).toBeInTheDocument();
  },
};
