import { useSyncExternalStore } from "react";

export type ThemePreference = "light" | "dark" | "system";
export type ResolvedTheme = "light" | "dark";

export const THEME_STORAGE_KEY = "agent-vm-theme";

const FRAME_COLOUR: Record<ResolvedTheme, string> = {
  light: "#f9fbfc",
  dark: "#0e1112",
};

const listeners = new Set<() => void>();
let preference: ThemePreference | null = null;
let initialized = false;

function isThemePreference(value: string | null): value is ThemePreference {
  return value === "light" || value === "dark" || value === "system";
}

function readStoredPreference(): ThemePreference {
  if (typeof window === "undefined") return "system";
  try {
    const stored = window.localStorage.getItem(THEME_STORAGE_KEY);
    return isThemePreference(stored) ? stored : "system";
  } catch {
    return "system";
  }
}

function systemTheme(): ResolvedTheme {
  if (typeof window === "undefined" || !window.matchMedia) return "light";
  return window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

export function resolveTheme(value: ThemePreference = getThemePreference()): ResolvedTheme {
  return value === "system" ? systemTheme() : value;
}

function applyTheme(): void {
  if (typeof document === "undefined") return;
  const value = getThemePreference();
  const resolved = resolveTheme(value);
  const root = document.documentElement;
  root.dataset.theme = resolved;
  root.dataset.themePreference = value;
  root.classList.toggle("dark", resolved === "dark");
  root.style.colorScheme = resolved;
  root.style.backgroundColor = FRAME_COLOUR[resolved];
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", FRAME_COLOUR[resolved]);
}

function notifyThemeListeners(): void {
  for (const listener of listeners) listener();
}

export function getThemePreference(): ThemePreference {
  preference ??= readStoredPreference();
  return preference;
}

export function setThemePreference(next: ThemePreference): void {
  preference = next;
  if (typeof window !== "undefined") {
    try {
      window.localStorage.setItem(THEME_STORAGE_KEY, next);
    } catch {
      // A blocked storage API must not prevent the current tab from switching.
    }
  }
  applyTheme();
  notifyThemeListeners();
}

export function subscribeTheme(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useThemePreference(): ThemePreference {
  return useSyncExternalStore(subscribeTheme, getThemePreference, getThemePreference);
}

export function initializeTheme(): void {
  if (initialized || typeof window === "undefined") return;
  initialized = true;
  preference = readStoredPreference();
  applyTheme();
  if (window.matchMedia) {
    window.matchMedia("(prefers-color-scheme: dark)").addEventListener?.("change", applyTheme);
  }
  window.addEventListener("storage", (event) => {
    if (event.key !== THEME_STORAGE_KEY && event.key !== null) return;
    try {
      if (event.storageArea && event.storageArea !== window.localStorage) return;
    } catch {
      return;
    }
    preference = isThemePreference(event.newValue) ? event.newValue : "system";
    applyTheme();
    notifyThemeListeners();
  });
}
