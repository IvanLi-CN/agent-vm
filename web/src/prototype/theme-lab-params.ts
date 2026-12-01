export type ThemeMode = "light" | "dark" | "system";
export type DarkVariant = "a" | "b" | "c";
export type LabParams = { mode: ThemeMode; variant: DarkVariant };

export function readLabParams(): LabParams {
  if (typeof window === "undefined") return { mode: "dark", variant: "a" };
  const params = new URL(window.location.href).searchParams;
  const mode = params.get("mode");
  const variant = params.get("variant");
  return {
    mode: mode === "light" || mode === "system" || mode === "dark" ? mode : "dark",
    variant: variant === "b" || variant === "c" || variant === "a" ? variant : "a",
  };
}
