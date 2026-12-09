import { fileURLToPath } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

const webRoot = fileURLToPath(new URL(".", import.meta.url));

export default defineConfig({
  root: webRoot,
  plugins: [tailwindcss(), react()],
  resolve: { alias: { "@": `${webRoot}/src` } },
  test: {
    environment: "jsdom",
    // Pages are lazy-loaded; parallel workers can race the first dynamic import.
    // Keep file execution serial and reuse the vmThreads context.
    pool: "vmThreads",
    fileParallelism: false,
    testTimeout: 15_000,
    setupFiles: ["./src/test/setup.ts"],
    include: ["src/**/*.test.{ts,tsx}", "src/**/*.contract.ts"],
  },
});
