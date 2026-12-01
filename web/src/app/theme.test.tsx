import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getThemePreference, resolveTheme, setThemePreference, THEME_STORAGE_KEY } from "./theme";

function mockSystemTheme(dark: boolean): void {
  vi.stubGlobal("matchMedia", vi.fn(() => ({
    matches: dark,
    media: "(prefers-color-scheme: dark)",
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  })));
}

function themeMeta(): string | null {
  return document.querySelector('meta[name="theme-color"]')?.getAttribute("content") ?? null;
}

beforeEach(() => {
  localStorage.clear();
  document.head.innerHTML = '<meta name="theme-color" content="#f9fbfc" />';
  document.documentElement.removeAttribute("data-theme");
  document.documentElement.removeAttribute("data-theme-preference");
  document.documentElement.classList.remove("dark");
  document.documentElement.style.colorScheme = "";
  document.documentElement.style.backgroundColor = "";
  mockSystemTheme(false);
  setThemePreference("system");
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("theme preference", () => {
  it("persists and applies explicit light and dark preferences", () => {
    setThemePreference("dark");

    expect(getThemePreference()).toBe("dark");
    expect(localStorage.getItem(THEME_STORAGE_KEY)).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(document.documentElement.dataset.themePreference).toBe("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(document.documentElement.style.colorScheme).toBe("dark");
    expect(themeMeta()).toBe("#0e1112");

    setThemePreference("light");

    expect(document.documentElement.dataset.theme).toBe("light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(document.documentElement.style.colorScheme).toBe("light");
    expect(themeMeta()).toBe("#f9fbfc");
  });

  it("resolves system mode from the current OS preference", () => {
    mockSystemTheme(true);
    setThemePreference("system");

    expect(document.documentElement.dataset.themePreference).toBe("system");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(resolveTheme("system")).toBe("dark");

    mockSystemTheme(false);
    expect(resolveTheme("system")).toBe("light");
  });

  it("defaults to system and ignores an invalid stored value", async () => {
    vi.resetModules();
    localStorage.setItem(THEME_STORAGE_KEY, "violet");
    // Re-evaluate module-level preference state against the invalid stored value.
    const fresh = await import("./theme");
    expect(fresh.getThemePreference()).toBe("system");
  });

  it("reapplies the system theme when the OS preference changes", async () => {
    vi.resetModules();
    const listeners: Array<() => void> = [];
    const query = {
      matches: false,
      media: "(prefers-color-scheme: dark)",
      addEventListener: (_event: string, listener: () => void) => listeners.push(listener),
      removeEventListener: vi.fn(),
    };
    vi.stubGlobal("matchMedia", vi.fn(() => query));
    // Re-evaluate module-level initialization and its media-query listener.
    const fresh = await import("./theme");
    fresh.initializeTheme();
    fresh.setThemePreference("system");
    expect(document.documentElement.dataset.theme).toBe("light");

    query.matches = true;
    for (const listener of listeners) listener();

    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(document.documentElement.dataset.themePreference).toBe("system");
  });
});
