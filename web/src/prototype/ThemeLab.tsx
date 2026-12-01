// Prototype question: which dark palette should the console adopt?
// Three variants switch via ?mode=light|dark|system and ?variant=a|b|c.
import { ChevronDown, Monitor, Moon, Palette, Sun } from "lucide-react";
import { useEffect, useLayoutEffect, useState } from "react";
import type { DarkVariant, LabParams, ThemeMode } from "./theme-lab-params";
import "./theme-lab.css";

const MODES: Array<{ id: ThemeMode; label: string; icon: typeof Sun }> = [
  { id: "light", label: "明", icon: Sun },
  { id: "dark", label: "暗", icon: Moon },
  { id: "system", label: "系统", icon: Monitor },
];

const VARIANTS: Array<{ id: DarkVariant; label: string; note: string; frame: string; surface: string; accent: string }> = [
  { id: "a", label: "石墨", note: "中性冷灰", frame: "#0e1112", surface: "#15191a", accent: "#5cb9ce" },
  { id: "b", label: "深青", note: "冷青浸染", frame: "#081014", surface: "#0f1a1f", accent: "#72cfe2" },
  { id: "c", label: "暖灰", note: "低蓝暖灰", frame: "#17120d", surface: "#211a13", accent: "#7cc9b6" },
];

const LIGHT = { frame: "#f9fbfc", surface: "#ffffff", accent: "#1b6c80", text: "#131416" };
const DARK = {
  a: { frame: "#0e1112", surface: "#15191a", accent: "#5cb9ce", text: "#e6ebeb" },
  b: { frame: "#081014", surface: "#0f1a1f", accent: "#72cfe2", text: "#e1eef0" },
  c: { frame: "#17120d", surface: "#211a13", accent: "#7cc9b6", text: "#f0e7da" },
};

function writeParams(entries: Array<[string, string]>): void {
  if (typeof window === "undefined") return;
  const url = new URL(window.location.href);
  for (const [key, value] of entries) url.searchParams.set(key, value);
  const query = url.searchParams.toString();
  window.history.replaceState({}, "", `${url.pathname}${query ? `?${query}` : ""}${url.hash}`);
}

function channelLuminance(channel: number): number {
  const value = channel / 255;
  return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
}

function luminance(hex: string): number {
  const value = hex.replace("#", "");
  const [r, g, b] = [0, 2, 4].map((offset) => channelLuminance(Number.parseInt(value.slice(offset, offset + 2), 16)));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(foreground: string, background: string): string {
  const [light, dark] = [luminance(foreground), luminance(background)].sort((left, right) => right - left);
  return ((light + 0.05) / (dark + 0.05)).toFixed(1);
}

export function ThemeLab({ initial }: { initial: LabParams }) {
  const [mode, setMode] = useState<ThemeMode>(initial.mode);
  const [variant, setVariant] = useState<DarkVariant>(initial.variant);
  const [systemDark, setSystemDark] = useState(() => (typeof window === "undefined" ? true : Boolean(window.matchMedia?.("(prefers-color-scheme: dark)")?.matches)));
  const [open, setOpen] = useState(true);
  const resolved = mode === "system" ? (systemDark ? "dark" : "light") : mode;

  useEffect(() => {
    writeParams([["mode", initial.mode], ["variant", initial.variant]]);
  }, []);

  useEffect(() => {
    if (typeof window === "undefined" || !window.matchMedia) return;
    const query = window.matchMedia("(prefers-color-scheme: dark)");
    const update = () => setSystemDark(query.matches);
    update();
    query.addEventListener?.("change", update);
    return () => query.removeEventListener?.("change", update);
  }, []);

  useLayoutEffect(() => {
    const root = document.documentElement;
    root.dataset.theme = resolved;
    root.dataset.themeVariant = variant;
    root.classList.toggle("dark", resolved === "dark");
    root.style.colorScheme = resolved;
    const meta = document.querySelector('meta[name="theme-color"]');
    meta?.setAttribute("content", resolved === "dark" ? DARK[variant].frame : LIGHT.frame);
    return () => {
      delete root.dataset.theme;
      delete root.dataset.themeVariant;
      root.classList.remove("dark");
      root.style.colorScheme = "";
    };
  }, [resolved, variant]);

  const chooseMode = (next: ThemeMode) => {
    setMode(next);
    writeParams([["mode", next]]);
  };

  const chooseVariant = (next: DarkVariant) => {
    setVariant(next);
    const entries: Array<[string, string]> = [["variant", next]];
    if (resolved !== "dark") {
      setMode("dark");
      entries.push(["mode", "dark"]);
    }
    writeParams(entries);
  };

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey) return;
      const target = event.target as HTMLElement | null;
      if (target?.closest("input, textarea, select, [contenteditable='true']")) return;
      if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
      event.preventDefault();
      const current = VARIANTS.findIndex((item) => item.id === variant);
      const step = event.key === "ArrowRight" ? 1 : -1;
      chooseVariant(VARIANTS[(current + step + VARIANTS.length) % VARIANTS.length].id);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [variant, resolved]);

  const palette = resolved === "dark" ? DARK[variant] : LIGHT;
  const activeVariant = VARIANTS.find((item) => item.id === variant) ?? VARIANTS[0];
  const textContrast = contrast(palette.text, palette.surface);
  const modeLabel = MODES.find((item) => item.id === mode)?.label ?? "暗";

  if (!open) {
    return <button className="theme-lab-fab" type="button" onClick={() => setOpen(true)} aria-label="打开主题实验"><Palette aria-hidden="true" /><span>{modeLabel} · {activeVariant.label}</span></button>;
  }

  return <aside className="theme-lab" aria-label="主题设计原型">
    <div className="theme-lab-header">
      <div className="theme-lab-title"><Palette aria-hidden="true" /><span>THEME LAB</span><em>临时原型</em></div>
      <div className="theme-lab-state" aria-live="polite">当前 {resolved === "dark" ? "深色" : "浅色"} · 系统{systemDark ? "深色" : "浅色"}</div>
      <button className="theme-lab-collapse" type="button" onClick={() => setOpen(false)} aria-label="收起主题实验"><ChevronDown aria-hidden="true" /></button>
    </div>
    <div className="theme-lab-controls">
      <div className="theme-lab-group" role="group" aria-label="主题模式">
        <span className="theme-lab-label">模式</span>
        {MODES.map(({ id, label, icon: Icon }) => <button key={id} type="button" className={mode === id ? "is-selected" : ""} aria-pressed={mode === id} onClick={() => chooseMode(id)}><Icon aria-hidden="true" /><span>{label}</span></button>)}
      </div>
      <div className="theme-lab-group" role="group" aria-label="深色方案">
        <span className="theme-lab-label">深色方案</span>
        {VARIANTS.map((item) => <button key={item.id} type="button" className={variant === item.id ? "is-selected" : ""} aria-pressed={variant === item.id} onClick={() => chooseVariant(item.id)} title={`${item.note}；← → 切换`}><span className="theme-lab-dots" aria-hidden="true"><i style={{ background: item.frame }} /><i style={{ background: item.surface }} /><i style={{ background: item.accent }} /></span><span>{item.id.toUpperCase()} {item.label}</span></button>)}
      </div>
    </div>
    <div className="theme-lab-tokenline">
      <span><i style={{ background: palette.frame }} />框架 <code>{palette.frame}</code></span>
      <span><i style={{ background: palette.surface }} />工作面 <code>{palette.surface}</code></span>
      <span><i style={{ background: palette.accent }} />强调 <code>{palette.accent}</code></span>
      <span>正文对比度 <code>{textContrast}:1</code></span>
      <span className="theme-lab-hint">← → 切换方案 · 选择写入 URL</span>
    </div>
  </aside>;
}
