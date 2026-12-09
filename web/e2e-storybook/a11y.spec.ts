import { expect, test } from "@playwright/test";
import axe from "axe-core";

const axeSource = axe.source;

test("Demo inspector Storybook story has no accessibility violations", async ({ page }) => {
  await page.goto("/iframe.html?id=agent-vm-console--demo-inspector-panel&viewMode=story");
  await page.locator(".demo-inspector").waitFor();
  await page.addScriptTag({ content: axeSource });
  const results = await page.evaluate(async () => window.axe.run(document.querySelector(".demo-inspector") ?? document));
  expect(results.violations, JSON.stringify(results.violations, null, 2)).toEqual([]);
});

test("open position menu has no accessibility violations", async ({ page }) => {
  await page.goto("/iframe.html?id=agent-vm-console--demo-inspector-position-menu&viewMode=story");
  await page.getByRole("button", { name: "Inspector position" }).click({ button: "right" });
  await expect(page.getByRole("menu", { name: "Choose inspector position" })).toBeVisible();
  await page.addScriptTag({ content: axeSource });
  const results = await page.evaluate(async () => window.axe.run(document.querySelector('[role="menu"]')!));
  expect(results.violations, JSON.stringify(results.violations, null, 2)).toEqual([]);
});

test("theme toggle story has no accessibility violations", async ({ page }) => {
  await page.goto("/iframe.html?id=agent-vm-theme-toggle--switching&viewMode=story");
  await page.locator(".theme-toggle").waitFor();
  await page.addScriptTag({ content: axeSource });
  const results = await page.evaluate(async () => window.axe.run(document.querySelector(".theme-toggle") ?? document));
  expect(results.violations, JSON.stringify(results.violations, null, 2)).toEqual([]);
});

test("VM table story has no accessibility violations", async ({ page }) => {
  await page.goto("/iframe.html?id=agent-vm-vms-table--default&viewMode=story");
  await page.locator(".vm-table").waitFor();
  await page.addScriptTag({ content: axeSource });
  const results = await page.evaluate(async () => window.axe.run(document.querySelector(".vm-table") ?? document));
  expect(results.violations, JSON.stringify(results.violations, null, 2)).toEqual([]);
});

test("VM table stories run their interactions", async ({ page }) => {
  await page.goto("/iframe.html?id=agent-vm-vms-table--sorted-by-memory&viewMode=story");
  const table = page.locator(".vm-table");
  await expect(table).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("columnheader", { name: /内存|Memory/i })).toHaveAttribute("aria-sort", "descending");
  await expect(page.locator(".vm-table tbody tr").last()).toContainText(/task cedar 03/i);

  await page.setViewportSize({ width: 1024, height: 1000 });
  await page.goto("/iframe.html?id=agent-vm-vms-table--medium-drawer&viewMode=story");
  await expect(page.getByRole("dialog", { name: /VM 详情|VM details/i })).toBeVisible();

  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/iframe.html?id=agent-vm-vms-table--mobile-detail-page&viewMode=story");
  await expect(page.getByRole("button", { name: /返回列表|Back to list/i })).toBeVisible();
});
