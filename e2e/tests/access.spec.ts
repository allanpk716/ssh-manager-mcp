import { expect, gotoUIPath, openStandaloneUI, test } from "../helpers";

test("调整 profile 授权后显示结果摘要", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await gotoUIPath(page, "/ui/authorization/profiles");
  await page.getByRole("heading", { name: "Profile" }).waitFor();
  await page.getByRole("link", { name: "运维" }).click();
  await page.getByRole("link", { name: "调整服务器" }).click();
  await page.getByRole("checkbox", { name: "db-1" }).check();
  await page.getByRole("checkbox", { name: "web-1" }).uncheck();
  await expect(page.getByText("新增 1 台、移除 1 台")).toBeVisible();
  await page.getByRole("button", { name: "看看改了什么" }).click();
  await expect(page.getByRole("heading", { name: "确认授权" })).toBeVisible();
  await page.getByRole("button", { name: "确认保存授权" }).click();

  await expect(
    page.getByText("已保存 运维 的授权：新增 1 台，移除 1 台"),
  ).toBeVisible();
});

test("签发 MCP 访问令牌只在提交响应里显示一次", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await gotoUIPath(page, "/ui/ops/access-tokens");
  await page.getByLabel("令牌名字").fill("e2e-agent");
  await page.getByLabel("绑定权限分组").selectOption({ label: "运维" });
  await page.getByRole("button", { name: "签发", exact: true }).click();

  const token = (await page.locator("#project-token-value").innerText()).trim();
  expect(token).toMatch(/^[A-Za-z0-9_-]{40,}$/);
  const snippet = (await page.locator("#project-snippet-value").innerText()).trim();
  expect(snippet).toBe(
    `{"mcpServers":{"ssh":{"command":"sshmgr","args":["mcp"],"env":{"SSHMGR_TOKEN":"${token}"}}}}`,
  );
  await expect(page.getByText("不要把含令牌的文件提交进 git")).toBeVisible();
  await expect(page.getByText("离开本页后不能再查看")).toBeVisible();

  await page.getByRole("link", { name: "回到访问令牌列表" }).click();
  await expect(page.getByRole("heading", { name: "访问令牌（MCP）" })).toBeVisible();
  await expect(page.locator("#project-token-value")).toHaveCount(0);
  expect(await page.content()).not.toContain(token);
});
