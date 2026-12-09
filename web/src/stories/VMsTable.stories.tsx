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
    await userEvent.click(within(table).getByRole("button", { name: /内存|Memory/i }));
    await waitFor(() => expect(within(table).getAllByRole("row")[1]).toHaveTextContent(/task example 01/i));
  },
};

export const MediumDrawer: Story = {
  parameters: { viewport: { defaultViewport: "tablet" } },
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
