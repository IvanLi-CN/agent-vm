import { Monitor, Moon, Sun } from "lucide-react";
import { useTranslation } from "react-i18next";
import { setThemePreference, useThemePreference, type ThemePreference } from "../app/theme";
import { IconButton } from "./ui";

const OPTIONS: Array<{ id: ThemePreference; icon: typeof Sun }> = [
  { id: "light", icon: Sun },
  { id: "dark", icon: Moon },
  { id: "system", icon: Monitor },
];

export function ThemeToggle() {
  const { t } = useTranslation();
  const preference = useThemePreference();
  const labels: Record<ThemePreference, string> = {
    light: t("shell.themeLight"),
    dark: t("shell.themeDark"),
    system: t("shell.themeSystem"),
  };
  const currentIndex = OPTIONS.findIndex((option) => option.id === preference);
  const CurrentIcon = OPTIONS[currentIndex]?.icon ?? Monitor;
  const cycle = () => setThemePreference(OPTIONS[(currentIndex + 1) % OPTIONS.length].id);

  return <>
    <div className="theme-toggle" role="group" aria-label={t("shell.theme")}>
      {OPTIONS.map(({ id, icon: Icon }) => <button key={id} type="button" className={preference === id ? "selected" : ""} aria-pressed={preference === id} aria-label={labels[id]} title={labels[id]} onClick={() => setThemePreference(id)}><Icon aria-hidden="true" /></button>)}
    </div>
    <IconButton className="theme-cycle" label={t("shell.themeCurrent", { theme: labels[preference] })} onClick={cycle}><CurrentIcon /></IconButton>
  </>;
}
