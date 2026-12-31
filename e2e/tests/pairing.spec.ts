import { mkdir } from "node:fs/promises";
import path from "node:path";
import { expect, openAuthorityUI, startAuthorityUI, test } from "../helpers";

const screenshotDirectory =
  "/Users/allan716/.cache/implement-spec-split/runs/ssh-manager-mcp-294-20261119-0809/impl-300/screenshots";

async function prepareMobileDarkPage(page: import("@playwright/test").Page): Promise<void> {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.emulateMedia({ colorScheme: "dark" });
}

test("手机视口在配对列表一次完成批准", async ({ page }) => {
  const ui = await startAuthorityUI("browser-test-password", "normal");
  await prepareMobileDarkPage(page);
  try {
    await openAuthorityUI(page, ui, ui.password);
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "电脑" }).click();
    await expect(page.getByRole("heading", { name: "电脑" })).toBeVisible();
    await page.getByRole("link", { name: "去批准" }).click();
    await expect(page).toHaveURL(/\/ui\/clients\/pairing$/);
    const request = page.locator(".pairing-request", { hasText: "端口映射客户端" });
    await expect(request.getByText("端口映射客户端", { exact: true })).toBeVisible();
    await expect(request.getByText("https://172.18.200.47:18178")).toBeVisible();
    await expect(request.getByText("246 810")).toBeVisible();
    const profileSelect = request.locator("select[name='profile']");
    expect(await profileSelect.evaluate((element) => element.value !== "")).toBe(true);
    await expect(request.getByRole("checkbox", { name: "我已核对，三项都一样" })).toBeVisible();
    await request.getByRole("checkbox", { name: "web-1" }).check();
    await mkdir(screenshotDirectory, { recursive: true });
    await page.screenshot({
      path: path.join(screenshotDirectory, "pairing-normal-390x844.png"),
      fullPage: true,
    });
    await request.getByRole("checkbox", { name: "我已核对，三项都一样" }).check();
    await request.getByRole("button", { name: "批准" }).click();
    await expect(page.getByRole("heading", { name: "正在等 端口映射客户端 完成…" })).toBeVisible();
    await expect(page.getByRole("button", { name: "批准" })).toHaveCount(0);
  } finally {
    await ui.close();
  }
});

test("手机视口对异常地址只显示拒绝", async ({ page }) => {
  const ui = await startAuthorityUI("browser-test-password", "foreign");
  await prepareMobileDarkPage(page);
  try {
    await openAuthorityUI(page, ui, ui.password);
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "电脑" }).click();
    await page.getByRole("link", { name: "去批准" }).click();
    const request = page.locator(".pairing-request", { hasText: "陌生地址客户端" });
    await expect(request.getByText("https://203.0.113.9:7878")).toBeVisible();
    await expect(
      request.getByText(
        "它连接的地址不是这台中心机已知的地址，可能有人在中间冒充，这里只能拒绝。如果这确实是你自己的地址，先到「更多 → 设置」把它登记为对外地址，再让那台电脑重新申请。",
      ),
    ).toBeVisible();
    await expect(request.getByRole("button", { name: "批准" })).toHaveCount(0);
    await expect(request.getByRole("button", { name: "拒绝" })).toBeVisible();
    await mkdir(screenshotDirectory, { recursive: true });
    await page.screenshot({
      path: path.join(screenshotDirectory, "pairing-foreign-390x844.png"),
      fullPage: true,
    });
  } finally {
    await ui.close();
  }
});
