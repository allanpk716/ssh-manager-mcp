import { mkdtempSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import type { Page } from "@playwright/test";
import {
  expect,
  openAuthorityUI,
  startAuthorityUI,
  startEmptyMachineUI,
  startTestSSHServer,
  test,
} from "../helpers";

async function assertNoHorizontalScroll(page: Page): Promise<void> {
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
  );
  expect(overflow).toBeLessThanOrEqual(1);
}

test("中心机添加服务器后让真实电脑加入并修改授权", async ({ page, isMobile }) => {
  const runDirectory = mkdtempSync(path.join(os.tmpdir(), "sshmgr-server-newcomer-"));
  const sshServer = await startTestSSHServer(path.join(runDirectory, "server-key.pem"));
  const authority = await startAuthorityUI("browser-test-password");
  const client = await startEmptyMachineUI();
  const clientPage = await page.context().newPage();
  const serverName = "browser-new-server";
  const computerName = "browser-real-computer";

  try {
    await openAuthorityUI(page, authority, authority.password);
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "服务器" }).click();
    await page.getByRole("heading", { name: /^服务器/ }).first().waitFor();
    await page.getByRole("link", { name: "添加服务器" }).click();
    await expect(page.getByRole("heading", { name: "添加服务器" })).toBeVisible();
    await expect(page.getByText("服务器要能从使用它的电脑直接连到。")).toBeVisible();

    const [host, port] = sshServer.address.split(":");
    await page.getByLabel("地址", { exact: true }).fill(host);
    await page.getByLabel("端口", { exact: true }).fill(port);
    await page.getByLabel("用户名", { exact: true }).fill("deploy");
    await page.getByRole("radio", { name: "私钥" }).check();
    await page.getByLabel("选择私钥文件").setInputFiles(sshServer.privateKeyPath);
    await page.getByText("更多选项").click();
    await page.getByLabel("名称（可不填）").fill(serverName);
    await assertNoHorizontalScroll(page);

    await page.getByRole("button", { name: "保存并测试连接" }).click();
    await expect(page.getByRole("heading", { name: "连接测试通过" })).toBeVisible({
      timeout: 20_000,
    });
    await expect(page.getByRole("checkbox", { name: /laptop-client/ })).not.toBeChecked();
    await page.getByRole("button", { name: "完成" }).click();
    await expect(page.getByRole("heading", { name: "已保存，连接测试完成" })).toBeVisible({
      timeout: 10_000,
    });
    await page.getByRole("link", { name: "返回服务器列表" }).click();
    await page.getByRole("heading", { name: /^服务器/ }).first().waitFor();
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "电脑" }).click();
    await page.getByRole("link", { name: "让一台电脑加入" }).click();
    await expect(page.getByRole("heading", { name: "让一台电脑加入" })).toBeVisible();
    await assertNoHorizontalScroll(page);

    await clientPage.goto(client.startupURL);
    await expect(clientPage.getByRole("heading", { name: "欢迎使用 sshmgr" })).toBeVisible();
    await clientPage.getByRole("button", { name: "加入已有的中心机" }).click();
    await expect(clientPage.getByRole("heading", { name: "加入中心机" })).toBeVisible();
    await clientPage.getByLabel("这台电脑叫什么").fill(computerName);
    await clientPage.locator(".join-manual-address > summary").click();
    await clientPage.getByLabel("加入地址").fill(authority.joinAddress);
    await clientPage.getByRole("button", { name: "申请加入" }).click();
    await expect(clientPage.getByRole("heading", { name: "等待中心机批准" })).toBeVisible({
      timeout: 15_000,
    });
    await assertNoHorizontalScroll(clientPage);

    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "主页" }).click();
    const pendingCard = page.locator(".server-pending-pairing", { hasText: computerName });
    await expect(pendingCard).toBeVisible({ timeout: 10_000 });
    await expect(pendingCard.getByText(/6 位数字/)).toBeVisible();
    await assertNoHorizontalScroll(page);
    await pendingCard.click();

    await expect(page.getByRole("heading", { name: "批准电脑" })).toBeVisible();
    const request = page.locator(".pairing-request", { hasText: computerName });
    await expect(request.getByText(computerName, { exact: true })).toBeVisible();
    await expect(request.getByText(new URL(authority.joinAddress).origin)).toBeVisible();
    const shortCode = (await clientPage.locator(".join-sas-value").innerText()).trim();
    await expect(request.getByText(shortCode)).toBeVisible();

    const serverChoice = request.getByRole("checkbox", { name: serverName });
    await serverChoice.check();
    await page.waitForTimeout(5_000);
    await expect(serverChoice).toBeChecked();
    await assertNoHorizontalScroll(page);

    await request.getByRole("checkbox", { name: "我已核对，三项都一样" }).check();
    await request.getByRole("button", { name: "批准" }).click();
    await expect(page.getByRole("heading", { name: `正在等 ${computerName} 完成…` })).toBeVisible();

    await expect(clientPage.getByRole("heading", { name: "核对数字" })).toBeVisible({
      timeout: 15_000,
    });
    await expect(clientPage.getByText(shortCode, { exact: true })).toBeVisible();
    await clientPage.getByRole("button", { name: "数字一样，完成加入" }).click();
    await expect(clientPage.getByRole("heading", { name: "还差一步：连接 AI 助手" })).toBeVisible({
      timeout: 15_000,
    });
    await assertNoHorizontalScroll(clientPage);

    await expect(page.getByText(`${computerName} 已加入`)).toBeVisible({ timeout: 15_000 });
    await page.getByRole("link", { name: "查看这台电脑" }).click();
    await expect(page.getByRole("heading", { name: computerName })).toBeVisible();
    await page.getByRole("link", { name: "输入管理密码" }).click();
    await page.getByLabel("管理密码").fill(authority.password);
    await page.getByRole("button", { name: "验证并继续" }).click();
    await expect(page.getByRole("heading", { name: computerName })).toBeVisible();
    await assertNoHorizontalScroll(page);

    const serverList = page.locator(".client-servers-card");
    await expect(serverList.getByRole("checkbox", { name: serverName })).toBeChecked();
    await serverList.getByRole("checkbox", { name: serverName }).uncheck();
    await serverList.getByRole("checkbox", { name: "web-1" }).check();
    await page.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("已保存。")).toBeVisible();
    await expect(serverList.getByRole("checkbox", { name: "web-1" })).toBeChecked();
    await expect(serverList.getByRole("checkbox", { name: serverName })).not.toBeChecked();
    await assertNoHorizontalScroll(page);

    expect(page.viewportSize()?.width).toBe(isMobile ? 390 : 1280);
  } finally {
    await clientPage.close();
    await client.close();
    await authority.close();
    await sshServer.close();
  }
});
