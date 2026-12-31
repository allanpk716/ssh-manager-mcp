import { expect, openStandaloneUI, test } from "../helpers";

test("审计页按来源过滤后可以继续翻页", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "更多" }).click();
  await page.getByRole("heading", { name: "更多", exact: true }).waitFor();
  await page.getByRole("link", { name: "操作记录" }).click();
  await page.getByRole("heading", { name: "操作记录" }).waitFor();
  await page.getByText("更多筛选").click();
  await page.getByLabel("来源", { exact: true }).selectOption("cli");
  await page.getByRole("button", { name: "查询" }).click();

  await expect(page.locator("li.record-card")).toHaveCount(100);
  await page.getByRole("link", { name: "更早的记录" }).click();

  const secondPageRows = await page.locator("li.record-card").count();
  expect(secondPageRows).toBeGreaterThanOrEqual(1);
  expect(secondPageRows).toBeLessThanOrEqual(100);
  // 种子在 120 条记录之后还会产生少量命令行审计。第 120 条不一定仍在
  // 第一页边界；固定断言第 20 条能避免把测试绑在启动动作数量上。
  await expect(page).toHaveURL(/before=\d+/);
  const twentiethRecord = page.locator(".record-card", { hasText: "浏览器测试审计记录 20" });
  await expect(twentiethRecord).toBeVisible();
  await twentiethRecord.locator(".record-details > summary").click();
  await expect(twentiethRecord.locator(".record-raw")).toBeVisible();
  await expect(page.getByLabel("来源", { exact: true })).toHaveValue("cli");
});
