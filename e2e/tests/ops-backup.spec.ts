import { expect, gotoUIPath, openStandaloneUI, test } from "../helpers";

test("备份页可先配置再立即备份并一键校验最新备份", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "更多" }).click();
  await gotoUIPath(page, "/ui/ops/backup");
  await expect(page.getByRole("heading", { name: "备份", exact: true })).toBeVisible();
  await expect(page.getByRole("heading", { name: "第一次备份" })).toBeVisible();

  await page.getByLabel("备份放在哪个文件夹").fill(standaloneUI.backupDir);
  await page.getByLabel("最多保留几份").fill("5");
  await page.locator(".backup-advanced > summary").click();
  await page.getByLabel("密码文件").fill(standaloneUI.passphraseFile);
  // 移动浏览器聚焦输入框后会放大视觉视口；在最后一个输入框按回车提交，
  // 与真人操作一致，也避免点击坐标被放大视口偏移。
  await page.getByLabel("密码文件").press("Enter");

  const createdFlash = page.locator(".backup-flash", { hasText: "已备份" });
  await expect(createdFlash).toBeVisible();
  const createdFile = (await createdFlash.textContent())?.split("已备份：")[1]?.trim() ?? "";
  expect(createdFile).toMatch(/^vault-\d{8}-\d{6}\.sme$/);
  await page.getByRole("button", { name: "检查最新备份能不能用" }).click();
  await expect(page.locator(".backup-flash", { hasText: "已检查" })).toBeVisible();
  await expect(page.getByText("已检查，能用")).toBeVisible();
  await expect(page.getByText(createdFile).first()).toBeVisible();
});
