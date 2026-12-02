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

  it("reads a saved explicit preference during initialization", async () => {
    vi.resetModules();
    localStorage.setItem(THEME_STORAGE_KEY, "dark");
    // Re-evaluate initialization against the saved preference.
    const fresh = await import("./theme");
    fresh.initializeTheme();

    expect(fresh.getThemePreference()).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(document.documentElement.dataset.themePreference).toBe("dark");
    expect(themeMeta()).toBe("#0e1112");
  });

  it("syncs a theme change from another tab and ignores other storage areas", async () => {
    vi.resetModules();
    // Re-evaluate initialization so the storage listener belongs to the fresh module.
    const fresh = await import("./theme");
    fresh.initializeTheme();
    const changes: string[] = [];
    const unsubscribe = fresh.subscribeTheme(() => changes.push(fresh.getThemePreference()));
    const dispatch = (key: string | null, newValue: string | null, storageArea: Storage) => {
      window.dispatchEvent(new StorageEvent("storage", { key, newValue, storageArea }));
    };

    dispatch(THEME_STORAGE_KEY, "dark", window.localStorage);
    expect(fresh.getThemePreference()).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(themeMeta()).toBe("#0e1112");
    expect(changes).toContain("dark");

    dispatch(THEME_STORAGE_KEY, "light", window.sessionStorage);
    expect(fresh.getThemePreference()).toBe("dark");

    dispatch(THEME_STORAGE_KEY, "violet", window.localStorage);
    expect(fresh.getThemePreference()).toBe("system");

    dispatch(THEME_STORAGE_KEY, "dark", window.localStorage);
    dispatch(null, null, window.localStorage);
    expect(fresh.getThemePreference()).toBe("system");

    dispatch("other", "dark", window.localStorage);
    expect(fresh.getThemePreference()).toBe("system");
    unsubscribe();
  });

  it("falls back to system when storage reads throw and still switches when writes throw", async () => {
    vi.resetModules();
    const getItem = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("blocked"); });
    // Re-evaluate with a blocked storage read.
    const fresh = await import("./theme");
    expect(fresh.getThemePreference()).toBe("system");
    getItem.mockRestore();

    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked"); });
    fresh.setThemePreference("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(document.documentElement.dataset.themePreference).toBe("dark");
    setItem.mockRestore();
  });
});
