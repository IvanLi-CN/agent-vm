import type { Meta, StoryObj } from "@storybook/react";
import { expect, userEvent, within } from "@storybook/test";
import { useLayoutEffect, type ReactNode } from "react";
import i18n from "../app/i18n";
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
    await i18n.changeLanguage("en");
    const canvas = within(canvasElement);
    await userEvent.click(await canvas.findByRole("button", { name: "Dark" }));
    expect(canvas.getByRole("button", { name: "Dark" })).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.dataset.theme).toBe("dark");
    await userEvent.click(canvas.getByRole("button", { name: "System" }));
    expect(canvas.getByRole("button", { name: "System" })).toHaveAttribute("aria-pressed", "true");
    expect(document.documentElement.dataset.themePreference).toBe("system");
  },
};
