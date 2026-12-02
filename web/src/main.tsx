import "@fontsource/ibm-plex-sans/400.css";
import "@fontsource/ibm-plex-sans/500.css";
import "@fontsource/ibm-plex-sans/600.css";
import "@fontsource/ibm-plex-mono/400.css";
import "@fontsource/ibm-plex-mono/500.css";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./app/i18n";
import "./app/styles.css";
import { App } from "./app/App";
import { initializeTheme } from "./app/theme";

initializeTheme();

createRoot(document.getElementById("root")!).render(<StrictMode><App /></StrictMode>);
