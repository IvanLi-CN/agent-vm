import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterEach } from "vitest";

if (!("hasPointerCapture" in HTMLElement.prototype)) {
  Object.assign(HTMLElement.prototype, {
    hasPointerCapture: () => false,
    setPointerCapture: () => undefined,
    releasePointerCapture: () => undefined,
  });
}

if (!("scrollIntoView" in HTMLElement.prototype)) {
  Object.assign(HTMLElement.prototype, { scrollIntoView: () => undefined });
}

afterEach(() => cleanup());
