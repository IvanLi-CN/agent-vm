import "@fontsource/ibm-plex-sans/400.css";
import "@fontsource/ibm-plex-sans/500.css";
import "@fontsource/ibm-plex-sans/600.css";
import "@fontsource/ibm-plex-mono/400.css";
import { lazy, StrictMode, Suspense } from "react";
import { createRoot } from "react-dom/client";
import "./app/i18n";
import "./app/styles.css";
import { App } from "./app/App";
import { readLabParams } from "./prototype/theme-lab-params";

const labParams = import.meta.env.DEV ? readLabParams() : null;
const ThemeLab = import.meta.env.DEV ? lazy(() => import("./prototype/ThemeLab").then(({ ThemeLab: component }) => ({ default: component }))) : null;

createRoot(document.getElementById("root")!).render(<StrictMode><App />{ThemeLab && labParams ? <Suspense fallback={null}><ThemeLab initial={labParams} /></Suspense> : null}</StrictMode>);
