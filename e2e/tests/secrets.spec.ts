import { expect, gotoUIPath, openStandaloneUI, test } from "../helpers";

test("新增机密项后列表不显示值", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await gotoUIPath(page, "/ui/secrets/");
  await page.getByRole("link", { name: "新建" }).click();
  await page.getByLabel("名字").fill("BROWSER_TOKEN");
  await page.getByLabel("这是做什么用的").fill("浏览器新增");
  await page.getByText("更多选项").click();
  await page.getByLabel("环境变量名").fill("BROWSER_TOKEN_FILE");
  await page.getByLabel("内容", { exact: true }).fill("browser-entered-secret-value");
  await page.getByRole("button", { name: "保存" }).click();

  await expect(page.getByRole("heading", { name: "BROWSER_TOKEN" })).toBeVisible();
  await page.getByRole("link", { name: "返回密码与密钥" }).click();
  await expect(page.getByRole("heading", { name: "密码与密钥（机密项）" })).toBeVisible();
  await expect(page.getByRole("link", { name: "BROWSER_TOKEN" })).toBeVisible();
  await expect(page.getByText("浏览器新增")).toBeVisible();
  await expect(page.getByText("BROWSER_TOKEN_FILE")).toBeVisible();
  expect(await page.content()).not.toContain("browser-entered-secret-value");
});

test("机密项矩阵整列勾选后预览确认并显示结果", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await gotoUIPath(page, "/ui/secrets/");
  await page.getByRole("link", { name: "一次调整多个" }).click();
  await page.locator(".matrix-batch-tools > summary").click();
  const webColumn = page.locator(".matrix-selector-row", { hasText: "选择列：web-1" });
  await webColumn.getByRole("button", { name: "整列勾选" }).click();
  await page.getByRole("button", { name: "看看改了什么" }).click();

  await expect(page.getByRole("heading", { name: "看看改了什么" })).toBeVisible();
  await expect(page.getByText("新增 1 个授权，移除 0 个授权。")).toBeVisible();
  await page.getByRole("button", { name: "确认保存授权" }).click();

  await expect(page.getByText("已保存授权变更。")).toBeVisible();
  expect(await page.content()).not.toContain("browser-test-secret-value");
});
