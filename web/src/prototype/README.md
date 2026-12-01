# Dark theme prototype

**Status:** throwaway design study for the management console. Not production theme support.

## Question

Which dark palette should the console ship, and does the "framed sheet" identity survive the
inversion? Light, dark and system modes are exercised so the design can be judged in context.

## Run

```bash
bun run dev:demo
```

Open `/?mode=dark&variant=a`. Query parameters:

- `mode=light|dark|system` — system follows the OS preference live.
- `variant=a|b|c` — dark palette; choosing a variant switches back to dark.
- `←` / `→` — cycle dark variants when focus is outside an input.

The floating bar is a prototype control, gated to Vite dev builds. It writes the current state to
the URL and is not persisted.

## Variants

| Variant | Surfaces | Accent | Intent |
| --- | --- | --- | --- |
| A · 石墨 | `#0e1112` frame / `#15191a` sheet | `#5cb9ce` | Neutral graphite; closest continuation of the light system. |
| B · 深青 | `#081014` / `#0f1a1f` | `#72cfe2` | Cooler, deeper night shift; stronger cyan air. |
| C · 暖灰 | `#17120d` / `#211a13` | `#7cc9b6` | Low-blue warm graphite; calmer at night, less "technical". |

Recommended: **A**. It keeps the neutral work surface, preserves the cyan-for-data budget and
lets the inverted paper submit button remain the single strongest action.

## Production gaps

The winning variant must then be folded into `web/src/app/styles.css` with:

- `localStorage` preference (`light | dark | system`) and an inline pre-paint initializer.
- A topbar/mobile-menu theme control with bilingual labels and `aria-pressed`.
- `meta[name="theme-color"]`, `color-scheme`, and `matchMedia` change handling.
- Tests for preference precedence, OS changes, persistence, and no light flash.
- `DESIGN.md` updated from "dark out of scope" to the chosen tokens and evidence.

Delete this folder, the `main.tsx` dev mount, and the dev-only CSS/JS chunk once the winner lands.
