import { mkdir } from "node:fs/promises";
import path from "node:path";
import type { Page } from "@playwright/test";
import { expect, gotoUIPath, openAuthorityUI, startAuthorityUI, test } from "../helpers";

const screenshotDirectory =
  "/Users/allan716/.cache/implement-spec-split/runs/ssh-manager-mcp-294-20261119-0809/impl-300/screenshots";

async function prepareMobilePage(page: Page): Promise<void> {
  await page.setViewportSize({ width: 390, height: 844 });
}

async function submitAfterReverify(
  page: Page,
  buttonName: string,
  password: string,
  prepare?: () => Promise<void>,
): Promise<void> {
  await page.waitForTimeout(1100);
  await page.getByRole("button", { name: buttonName }).click();
  await expect(page).toHaveURL(/\/ui\/reverify/);
  await page.getByLabel("管理密码").fill(password);
  await page.getByRole("button", { name: "验证并继续" }).click();
  await expect(page).not.toHaveURL(/\/ui\/reverify/);
  await prepare?.();
  await page.getByRole("button", { name: buttonName }).click();
}

test("390 视口完成更换 profile、选择机器与状态展示", async ({ page }) => {
  const ui = await startAuthorityUI("browser-test-password", "", true);
  await prepareMobilePage(page);
  try {
    await openAuthorityUI(page, ui, ui.password);
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "电脑" }).click();
    await expect(page).toHaveURL(/\/ui\/clients\/$/);
    await expect(page.getByRole("heading", { name: "电脑" })).toBeVisible();
    const clientCard = page.locator(".client-card", { hasText: "laptop-client" });
    await expect(clientCard.getByText("能用 2 台服务器")).toBeVisible();
    await clientCard.click();

    await page.getByRole("heading", { name: "laptop-client" }).waitFor();
    await page.locator(".client-more-info > summary").click();
    await page.getByRole("link", { name: "更换权限分组" }).click();
    await page.getByRole("link", { name: /数据库 · 1 台服务器/ }).click();
    await expect(page.getByText("运维 → 数据库")).toBeVisible();
    await expect(page.getByText("将新增可见：1 台 · db-1")).toBeVisible();
    await expect(page.getByText("将失去可见：2 台 · old-1、web-1")).toBeVisible();
    await expect(page.getByText("将新增可用机密项：1 项 · MATRIX_TOKEN")).toBeVisible();
    await expect(page.getByText("将失去可用机密项：1 项 · WEB_TOKEN")).toBeVisible();
    await mkdir(screenshotDirectory, { recursive: true });
    await page.screenshot({ path: path.join(screenshotDirectory, "client-profile-preview-390x844.png"), fullPage: true });
    await submitAfterReverify(page, "确认更换", ui.password);
    await page.locator(".client-more-info > summary").click();
    await expect(page.getByText("数据库 · 它现在能用 1 台服务器")).toBeVisible();
    await expect(
      page.locator(".client-server-fieldset").getByRole("checkbox", { name: "db-1" }),
    ).toBeChecked();
    await page.getByRole("link", { name: "选择机器" }).click();
    await expect(page.getByRole("heading", { name: "选择机器" })).toBeVisible();
    await page.getByRole("radio", { name: /工作站/ }).check();
    await mkdir(screenshotDirectory, { recursive: true });
    await page.screenshot({ path: path.join(screenshotDirectory, "client-machine-390x844.png"), fullPage: true });
    await submitAfterReverify(page, "确认选择", ui.password, async () => {
      await page.getByRole("radio", { name: /工作站/ }).check();
    });
    await page.locator(".client-more-info > summary").click();
    await expect(page.locator(".client-machine-card").getByText("工作站")).toBeVisible();
  } finally {
    await ui.close();
  }
});

test("390 视口确认移除电脑", async ({ page }) => {
  const ui = await startAuthorityUI("browser-test-password", "", true);
  await prepareMobilePage(page);
  try {
    await openAuthorityUI(page, ui, ui.password);
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "电脑" }).click();
    await page.locator(".client-card", { hasText: "laptop-client" }).click();
    await page.getByRole("link", { name: "移除这台电脑" }).click();
    await expect(page.getByRole("heading", { name: "移除电脑 laptop-client" })).toBeVisible();
    await page.getByRole("checkbox", { name: "我知道它将不能再用" }).check();
    await mkdir(screenshotDirectory, { recursive: true });
    await page.screenshot({ path: path.join(screenshotDirectory, "client-remove-390x844.png"), fullPage: true });
    await submitAfterReverify(page, "确认移除", ui.password, async () => {
      await page.getByRole("checkbox", { name: "我知道它将不能再用" }).check();
    });
    await expect(page).toHaveURL(/\/ui\/clients\/\?notice=removed$/);
    await expect(page.locator(".client-card", { hasText: "laptop-client" })).toHaveCount(0);
  } finally {
    await ui.close();
  }
});

test("高级页面使用新名称并保留旧入口重定向", async ({ page }) => {
  const ui = await startAuthorityUI("browser-test-password");
  await prepareMobilePage(page);
  try {
    await openAuthorityUI(page, ui, ui.password);
    await gotoUIPath(page, "/ui/access/projects");
    await expect(page).toHaveURL(/\/ui\/ops\/access-tokens$/);
    await expect(page.getByRole("heading", { name: "MCP 访问令牌" })).toBeVisible();
    await gotoUIPath(page, "/ui/access/device-codes");
    await expect(page).toHaveURL(/\/ui\/ops\/clients\/new$/);
    await expect(page.getByRole("heading", { name: "手动添加电脑" })).toBeVisible();
  } finally {
    await ui.close();
  }
});
