import type { Meta, StoryObj } from "@storybook/react";
import { expect, userEvent, within } from "@storybook/test";
import { useLayoutEffect, type ReactNode } from "react";
import "../app/i18n";
import { initializeTheme, setThemePreference, type ThemePreference } from "../app/theme";
import { ThemeToggle } from "../components/ThemeToggle";

function ThemeFrame({ initial, children }: { initial: ThemePreference; children: ReactNode }) {
  useLayoutEffect(() => {
    initializeTheme();
    setThemePreference(initial);
  }, [initial]);
  return <div style={{ minHeight: 180, padding: 32, background: "var(--frame)", color: "var(--text)" }}><div style={{ display: "flex", minHeight: 48, alignItems: "center", justifyContent: "flex-end" }}>{children}</div></div>;
}

const meta = { title: "Agent VM/Theme toggle", parameters: { layout: "fullscreen" } } satisfies Meta;
export default meta;
type Story = StoryObj<typeof meta>;

export const Light: Story = { render: () => <ThemeFrame initial="light"><ThemeToggle /></ThemeFrame> };
export const Dark: Story = { render: () => <ThemeFrame initial="dark"><ThemeToggle /></ThemeFrame> };
export const System: Story = { render: () => <ThemeFrame initial="system"><ThemeToggle /></ThemeFrame> };
export const Switching: Story = {
  render: () => <ThemeFrame initial="system"><ThemeToggle /></ThemeFrame>,
  play: async ({ canvasElement }) => {
    const group = within(within(canvasElement).getByRole("group", { name: /主题|Theme/ }));
    await userEvent.click(await group.findByRole("button", { name: /深色|Dark/ }));
    expect(group.getByRole("button", { name: /深色|Dark/ })).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.dataset.theme).toBe("dark");
    await userEvent.click(await group.findByRole("button", { name: /跟随系统|Follow system/ }));
    expect(group.getByRole("button", { name: /跟随系统|Follow system/ })).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.dataset.themePreference).toBe("system");
  },
};
