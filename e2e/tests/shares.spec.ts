import { mkdtempSync } from "node:fs";
import * as net from "node:net";
import os from "node:os";
import path from "node:path";
import {
  expect,
  gotoUIPath,
  openStandaloneUI,
  startStandaloneUIWithTopology,
  startTestSSHServer,
  test,
} from "../helpers";

async function startShareReachTarget(): Promise<net.Server> {
  const server = net.createServer((connection) => connection.end());
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  return server;
}

function shareReachTargetPort(server: net.Server): number {
  const address = server.address();
  if (address === null || typeof address === "string") {
    throw new Error("共享存储连通检查目标还没有监听端口");
  }
  return address.port;
}

async function useConnectionTargetKey(
  page: import("@playwright/test").Page,
  port: string,
  privateKeyPath: string,
): Promise<void> {
  const card = page.locator("[data-server-card]", {
    has: page.getByRole("link", { name: "connection-target", exact: true }),
  });
  await card.getByRole("link", { name: "详情" }).click();
  await page.getByRole("heading", { name: "connection-target", exact: true }).waitFor();
  await page.getByRole("region", { name: "连接" }).getByRole("link", { name: "编辑" }).click();
  await page.locator("#edit-port").fill(port);
  await page.locator("#edit-credential").selectOption("key");
  await page.locator("#edit-key-file").setInputFiles(privateKeyPath);
  await page.getByRole("button", { name: "保存连接信息" }).click();
  await page.getByRole("heading", { name: "connection-target", exact: true }).waitFor();
}

async function fillShareReachForm(
  page: import("@playwright/test").Page,
  name: string,
): Promise<void> {
  await gotoUIPath(page, "/ui/shares/new");
  await page.getByLabel("网络硬盘的地址").fill("127.0.0.5");
  await page.getByLabel("共享文件夹的名字（共享名）").fill(name);
  await page.getByLabel("用户名（登录用户名）").fill("mount-user");
  await page.locator("#share-password").fill("share-reach-password-value");
  await page.getByLabel("里面放的是什么（备注）").fill("浏览器共享存储连通检查");
  await page.getByLabel("connection-target").check();
}

test("共享存储可挂载范围勾选后预览并确认", async ({ page, sharesStandaloneUI }) => {
  await openStandaloneUI(page, sharesStandaloneUI);

  await gotoUIPath(page, "/ui/authorization/shares");
  await page.getByRole("link", { name: "datasets" }).click();
  await page.getByRole("link", { name: "一次调整多个" }).click();

  const webRow = page.locator(".selection-row", { hasText: "web-1" });
  const shareDBRow = page.locator(".selection-row", { hasText: "share-db" });
  await expect(shareDBRow.getByText("同一台机器上的其他条目可能也能读到挂载内容。")).toBeVisible();
  await webRow.getByRole("checkbox").uncheck();
  await shareDBRow.getByRole("checkbox").check();
  await expect(page.getByText("新增 1 台、移除 1 台")).toBeVisible();
  await page.getByRole("button", { name: "看看改了什么" }).click();

  await expect(page.getByRole("heading", { name: "看看改了什么" })).toBeVisible();
  await expect(page.getByText("新增 1 个授权，移除 1 个授权。")).toBeVisible();
  await page.getByRole("button", { name: "确认保存授权" }).click();

  await expect(page.getByText("已保存授权变更。")).toBeVisible();
  expect(await page.content()).not.toContain("share-mount-password-value");
});

test("共享存储桌面手动添加引导展示步骤且没有密码入口", async ({ page }) => {
  const ui = await startStandaloneUIWithTopology();
  try {
    await openStandaloneUI(page, ui);

    await gotoUIPath(page, "/ui/shares/");
    await page.getByRole("link", { name: "家NAS共享" }).click();
    await page.locator(".resource-maintenance > summary").click();
  await page.getByRole("link", { name: "打开手动连接引导" }).click();
    await page.getByLabel("这台电脑是机器地图里哪台设备").selectOption({ label: "工作站" });
    await page.getByRole("button", { name: "显示引导" }).click();

    await expect(page.getByRole("heading", { name: "桌面手动添加 家NAS共享" })).toBeVisible();
    await expect(page.getByText("192.168.1.30").first()).toBeVisible();
    await expect(page.getByText("家A局域网").first()).toBeVisible();
    await expect(page.getByText("N:").first()).toBeVisible();
    await expect(page.getByText("\\\\192.168.1.30\\家NAS共享\\photos").first()).toBeVisible();
    await expect(
      page.getByText("net use N: \\\\192.168.1.30\\家NAS共享 /user:backup * /persistent:yes"),
    ).toBeVisible();
    await expect(page.getByText("smb://192.168.1.30/家NAS共享").first()).toBeVisible();
    await expect(page.getByText("/Volumes/家NAS共享").first()).toBeVisible();
    await expect(page.getByText("笔记本更换网络后，映射可能失效")).toBeVisible();
    await expect(page.getByText(/Windows 会报错 1219/)).toBeVisible();
    await expect(page.getByText(/net use \\\\<地址> \/delete/)).toBeVisible();
    await expect(page.getByText("请输入你自己保存在密码管理器里的共享密码")).toBeVisible();
    expect(await page.content()).not.toContain("nas-login-secret");
    await expect(
      page.locator(
        'input[type="password"], input[name*="password" i], a:has-text("密码"), button:has-text("密码")',
      ),
    ).toHaveCount(0);
  } finally {
    await ui.close();
  }
});

test("共享存储检查按钮显示能直接连且检查请求不带密码", async ({ page }) => {
  const keyDirectory = mkdtempSync(path.join(os.tmpdir(), "sshmgr-shares-reach-key-"));
  const target = await startShareReachTarget();
  const sshd = await startTestSSHServer(path.join(keyDirectory, "success-key.pem"), {
    shareReachTargetPort: shareReachTargetPort(target),
    handshakeDelayMilliseconds: 800,
  });
  const [, sshPort] = sshd.address.split(":");
  const ui = await startStandaloneUIWithTopology(undefined, Number(sshPort));
  try {
    await page.goto(ui.startupURL);
    await page.getByRole("heading", { name: "主页" }).waitFor();
    await gotoUIPath(page, "/ui/servers/");
    await useConnectionTargetKey(page, sshPort, sshd.privateKeyPath);
    await fillShareReachForm(page, "datasets-reachable");

    const reachRequests: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "POST" && url.pathname === "/ui/shares/new/reach") {
        reachRequests.push(request.postData() ?? "");
      }
    });
    await page.getByRole("button", { name: "检查能不能连上" }).click();
    await expect(page.getByRole("button", { name: "正在检查…" })).toBeVisible();
    await expect(page.locator("#share-reach-results")).toContainText(
      "能连，走局域网",
      { timeout: 20_000 },
    );
    await expect(page.locator("#share-reach-results")).toContainText(/毫秒/);
    expect(reachRequests.at(-1) ?? "").not.toContain("share-reach-password-value");
    await expect(page.locator("#share-password")).toHaveValue("share-reach-password-value");

    await page.getByRole("button", { name: "保存" }).click();
    await expect(page.getByRole("heading", { name: "datasets-reachable" })).toBeVisible({
      timeout: 20_000,
    });
  } finally {
    await ui.close();
    await sshd.close();
    target.close();
  }
});

test("共享存储检查按钮显示没法检查", async ({ page }) => {
  const keyDirectory = mkdtempSync(path.join(os.tmpdir(), "sshmgr-shares-unchecked-key-"));
  const target = await startShareReachTarget();
  const sshd = await startTestSSHServer(path.join(keyDirectory, "unchecked-key.pem"), {
    shareReachTargetPort: shareReachTargetPort(target),
  });
  const [, sshPort] = sshd.address.split(":");
  const ui = await startStandaloneUIWithTopology(undefined, Number(sshPort));
  try {
    await page.goto(ui.startupURL);
    await page.getByRole("heading", { name: "主页" }).waitFor();
    await fillShareReachForm(page, "datasets-unchecked");
    await page.getByRole("button", { name: "检查能不能连上" }).click();
    await expect(page.locator("#share-reach-results")).toContainText("没法检查", {
      timeout: 20_000,
    });
    await expect(page.locator("#share-reach-results")).toContainText("登录不上");
  } finally {
    await ui.close();
    await sshd.close();
    target.close();
  }
});

test("共享存储连不上时先拦截并允许仍然保存", async ({ page }) => {
  const keyDirectory = mkdtempSync(path.join(os.tmpdir(), "sshmgr-shares-force-key-"));
  const target = await startShareReachTarget();
  const sshd = await startTestSSHServer(path.join(keyDirectory, "force-key.pem"), {
    shareReachTargetPort: shareReachTargetPort(target),
  });
  const [, sshPort] = sshd.address.split(":");
  const ui = await startStandaloneUIWithTopology(undefined, Number(sshPort));
  try {
    await page.goto(ui.startupURL);
    await page.getByRole("heading", { name: "主页" }).waitFor();
    await gotoUIPath(page, "/ui/servers/");
    await useConnectionTargetKey(page, sshPort, sshd.privateKeyPath);
    await fillShareReachForm(page, "datasets-force");
    await target.close();

    await page.getByRole("button", { name: "保存" }).click();
    await expect(page.getByText("有服务器连不上网络硬盘，确认后再保存。")).toBeVisible({
      timeout: 20_000,
    });
    await expect(page.locator("#share-reach-results")).toContainText("连不上的服务器：connection-target");
    await expect(page.getByRole("button", { name: "仍然保存" })).toBeEnabled();
    await expect(page.getByRole("button", { name: "只给能连上的服务器用" })).toBeEnabled();
    await page.locator("#share-password").fill("share-reach-password-value");

    await page.getByRole("button", { name: "仍然保存" }).click();
    await expect(page.getByRole("heading", { name: "datasets-force" })).toBeVisible({
      timeout: 20_000,
    });
  } finally {
    await ui.close();
    await sshd.close();
    if (target.listening) {
      target.close();
    }
  }
});
