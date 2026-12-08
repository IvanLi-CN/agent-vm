import { expect, test } from "bun:test";

import { parseArgs, parseOperationIds } from "../scripts/agent_vm.ts";

test("admin reconcile-history accepts only its documented options", () => {
  const preview = parseArgs(["admin", "reconcile-history", "--operation-ids", "unknown-1,unknown-2", "--reason", "verified quiescence", "--explain"]);
  expect(preview.command).toBe("admin reconcile-history");
  expect(preview.positional).toEqual([]);
  expect(preview.options["operation-ids"]).toBe("unknown-1,unknown-2");
  expect(preview.options.reason).toBe("verified quiescence");
  expect(preview.options.explain).toBe(true);
  expect(preview.options.apply).toBeUndefined();

  const apply = parseArgs(["admin", "reconcile-history", "--operation-ids", "unknown-1", "--reason", "verified", "--apply", "--operation-id", "seal-unknown"]);
  expect(apply.options.apply).toBe(true);
  expect(apply.options["operation-id"]).toBe("seal-unknown");

  for (const unsupported of ["--task-id", "--generation", "--pending-operation-id", "--live", "--json"]) {
    expect(() => parseArgs(["admin", "reconcile-history", "--operation-ids", "unknown-1", "--reason", "verified", unsupported, "value"])).toThrow();
  }
});

test("operation id lists stay inside the server contract", () => {
  expect(parseOperationIds("unknown-1")).toEqual(["unknown-1"]);
  expect(parseOperationIds("unknown-1,unknown-2")).toEqual(["unknown-1", "unknown-2"]);
  expect(parseOperationIds(Array.from({ length: 32 }, (_, index) => `unknown-${index}`).join(","))).toHaveLength(32);
  for (const value of [
    undefined,
    "",
    ",",
    "unknown-1,",
    ",unknown-1",
    "unknown-1,,unknown-2",
    "unknown-1,unknown-1",
    "unknown 1",
    "x".repeat(161),
    Array.from({ length: 33 }, (_, index) => `unknown-${index}`).join(","),
  ]) expect(() => parseOperationIds(value)).toThrow();
});
