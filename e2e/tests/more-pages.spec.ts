import { expect, gotoUIPath, openStandaloneUI, test } from "../helpers";

test("新建权限分组并勾选服务器一次完成", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await gotoUIPath(page, "/ui/authorization/profiles");
  await page.getByRole("link", { name: "新建分组" }).click();
  await page.getByLabel("名称").fill("浏览器测试分组");
  await page.getByRole("checkbox", { name: "web-1" }).check();
  await page.getByRole("button", { name: "新建" }).click();

  const card = page.locator(".resource-card", { hasText: "浏览器测试分组" });
  await expect(card).toBeVisible();
  await expect(card).toContainText("1 台服务器 · web-1");
  await expect(card).toContainText("0 台电脑");
});

test("操作记录选「被拦下的命令」能列出等待同意的记录", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await gotoUIPath(page, "/ui/ops/audit");
  await page.getByLabel("看什么").selectOption("blocked");
  await page.getByRole("button", { name: "查询" }).click();

  const record = page.locator(".record-card", { hasText: "systemctl restart nginx" });
  await expect(record).toBeVisible();
  await expect(record.locator(".record-status")).toContainText("等你同意");
  await expect(page.locator(".record-card", { hasText: "浏览器测试审计记录 1" })).toHaveCount(0);
});

test("从「更多」进入的每个页面在 390 像素宽下没有横向滚动且导航高亮", async ({
  page,
  standaloneUI,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await openStandaloneUI(page, standaloneUI);

  await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "更多" }).click();
  await page.getByRole("heading", { name: "更多", exact: true }).waitFor();
  const paths = await page.locator(".more-menu .menu-row[href]").evaluateAll((rows) =>
    rows.map((row) => (row as HTMLAnchorElement).getAttribute("href")).filter((value): value is string => value !== null),
  );
  expect(paths.length).toBeGreaterThanOrEqual(8);

  for (const path of paths) {
    await gotoUIPath(page, path);
    const moreLink = page
      .getByRole("navigation", { name: "一级导航" })
      .getByRole("link", { name: "更多" });
    await expect(moreLink).toHaveAttribute("aria-current", "page");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(overflow, `页面 ${path} 不应横向溢出`).toBeLessThanOrEqual(2);
  }
});
