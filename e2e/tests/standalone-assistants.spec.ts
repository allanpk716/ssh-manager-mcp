import { spawn, spawnSync } from "node:child_process";
import { chmodSync, mkdtempSync, writeFileSync } from "node:fs";
import { mkdir, readFile, rm } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import {
  expect,
  gotoUIPath,
  openStandaloneUI,
  startStandaloneUI,
  startStandaloneUIWithEnvironment,
  startEmptyMachineUI,
  test,
} from "../helpers";

const repoRoot = path.resolve(__dirname, "..");
const binaryPath = path.join(__dirname, "..", ".artifacts", `sshmgr${process.platform === "win32" ? ".exe" : ""}`);
const screenshotDirectory = path.join(__dirname, "..", ".artifacts", "shots");

async function saveScreenshot(page: import("@playwright/test").Page, name: string): Promise<void> {
  await mkdir(screenshotDirectory, { recursive: true });
  await page.screenshot({
    path: path.join(screenshotDirectory, `${name}.png`),
    fullPage: true,
  });
}

async function expectLayout(page: import("@playwright/test").Page): Promise<void> {
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
  );
  expect(overflow).toBeLessThanOrEqual(2);

  const layoutSelector = [
    "main .standalone-step",
    "main .assistant-card",
    "main .assistant-empty",
    "main .assistant-success",
    "main .assistant-manual",
    "main .token-block",
    "main .menu-card",
    "main .more-advanced-details",
    "main .primary-button",
    "main .secondary-button",
    "main .danger-button",
    "main .copy-button",
    "main .initialization-start-button",
    "main .initialization-next-button",
    "main .initialization-secondary-next-button",
  ].join(",");
  const overlaps = await page.evaluate((selector) => {
    const visible = (element: Element) => {
      const rect = element.getBoundingClientRect();
      const style = window.getComputedStyle(element);
      return rect.width > 0 && rect.height > 0 && style.visibility !== "hidden" && style.display !== "none";
    };
    const elements = Array.from(document.querySelectorAll(selector)).filter(visible);
    const problems: string[] = [];
    for (let i = 0; i < elements.length; i += 1) {
      for (let j = i + 1; j < elements.length; j += 1) {
        const first = elements[i];
        const second = elements[j];
        if (first.contains(second) || second.contains(first)) {
          continue;
        }
        const a = first.getBoundingClientRect();
        const b = second.getBoundingClientRect();
        const width = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        const height = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
        if (width > 1 && height > 1) {
          problems.push(`${first.textContent ?? first.className} overlaps ${second.textContent ?? second.className}`);
        }
      }
    }
    return problems;
  }, layoutSelector);
  expect(overlaps).toEqual([]);

  const fixedNavOverlap = await page.evaluate(async () => {
    const nav = document.querySelector(".primary-nav");
    const main = document.querySelector("main");
    if (nav === null || main === null || getComputedStyle(nav).position !== "fixed") {
      return 0;
    }
    window.scrollTo(0, document.documentElement.scrollHeight);
    const navTop = nav.getBoundingClientRect().top;
    const contentBottom = Math.max(
      ...Array.from(main.children)
        .filter((element) => element.getBoundingClientRect().height > 0)
        .map((element) => element.getBoundingClientRect().bottom),
    );
    window.scrollTo(0, 0);
    return contentBottom - navTop;
  });
  expect(fixedNavOverlap).toBeLessThanOrEqual(2);

  const touchSelector = [
    ".primary-nav a",
    "main .primary-button",
    "main .secondary-button",
    "main .danger-button",
    "main .copy-button",
    "main .initialization-start-button",
    "main .initialization-advanced-button",
    "main .initialization-next-button",
    "main .initialization-secondary-next-button",
    "main .assistant-tool-row > label",
    "main .assistant-server-choice",
    "main .assistant-auto-choice",
    "main .assistant-confirm-choice",
    "main .assistant-more-options summary",
    "main .more-advanced-details summary",
  ].join(",");
  const smallTargets = await page.evaluate((selector) => {
    const visible = (element: Element) => {
      const rect = element.getBoundingClientRect();
      const style = window.getComputedStyle(element);
      return rect.width > 0 && rect.height > 0 && style.visibility !== "hidden" && style.display !== "none";
    };
    return Array.from(document.querySelectorAll(selector))
      .filter(visible)
      .filter((element) => element.getBoundingClientRect().height < 44)
      .map((element) => element.textContent ?? element.className);
  }, touchSelector);
  expect(smallTargets).toEqual([]);
}

function fakeClaudeDirectory(): { directory: string; callsPath: string } {
  const directory = mkdtempSync(path.join(os.tmpdir(), "sshmgr-fake-claude-"));
  const callsPath = path.join(directory, "calls");
  const scriptPath = path.join(directory, "claude");
  writeFileSync(
    scriptPath,
    [
      "#!/bin/sh",
      `printf '%s\\n' "$*" >> ${JSON.stringify(callsPath).replaceAll("\\\"", "\"")}`,
      'if [ "$1" = mcp ] && [ "$2" = get ]; then exit 1; fi',
      "exit 0",
      "",
    ].join("\n"),
  );
  chmodSync(scriptPath, 0o755);
  return { directory, callsPath };
}

async function triggerProjectTokenAudit(ui: Awaited<ReturnType<typeof startStandaloneUI>>, token: string): Promise<string> {
  const runDir = path.dirname(ui.backupDir);
  const child = spawn(binaryPath, ["mcp"], {
    cwd: repoRoot,
    stdio: ["pipe", "pipe", "pipe"],
    env: {
      ...process.env,
      HOME: runDir,
      APPDATA: runDir,
      XDG_CONFIG_HOME: runDir,
      SSHMGR_CONFIG_ROOT: runDir,
      SSHMGR_VAULT_ROOT: runDir,
      SSHMGR_STORE: path.join(runDir, "store.db"),
      SSHMGR_FILEKEY_PATH: path.join(runDir, "master.key.plain"),
      SSHMGR_TOKEN: token,
    },
  });
  const send = (value: unknown) => child.stdin.write(JSON.stringify(value) + "\n");
  send({
    jsonrpc: "2.0", id: 1, method: "initialize",
    params: {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "sshmgr-browser-test", version: "0" },
    },
  });
  send({ jsonrpc: "2.0", method: "notifications/initialized" });
  send({
    jsonrpc: "2.0", id: 2, method: "tools/call",
    params: { name: "probe_connectivity", arguments: { from: "self", targets: [] } },
  });

  const output = await new Promise<string>((resolve, reject) => {
    let text = "";
    const timer = setTimeout(() => finish(new Error(`等待 MCP 响应超时：\n${text}`)), 10_000);
    const finish = (error?: Error) => {
      clearTimeout(timer);
      child.kill("SIGTERM");
      if (error) {
        reject(error);
        return;
      }
      resolve(text);
    };
    child.stdout.on("data", (chunk) => {
      text += chunk;
      for (const line of text.split("\n")) {
        if (line.includes(`"id":2`) || line.includes(`"id": 2`)) {
          finish();
          return;
        }
      }
    });
    child.stderr.on("data", (chunk) => (text += chunk));
    child.once("exit", (code) => {
      if (!text.includes(`"id":2`) && !text.includes(`"id": 2`)) {
        finish(new Error(`MCP 进程提前退出（${code}）：\n${text}`));
      }
    });
  });
  await new Promise<void>((resolve) => {
    if (child.exitCode !== null) {
      resolve();
      return;
    }
    child.once("exit", () => resolve());
  });
  return output;
}

test("AI 助手创建后可自动写入本机工具配置", async ({ page }, testInfo) => {
  const suffix = testInfo.project.name === "mobile-chromium" ? "mobile" : "desktop";
  await page.setViewportSize({
    width: suffix === "mobile" ? 375 : 1280,
    height: suffix === "mobile" ? 700 : 800,
  });
  const fakeTool = fakeClaudeDirectory();
  const ui = await startStandaloneUIWithEnvironment({ PATH: fakeTool.directory });
  try {
    await openStandaloneUI(page, ui);
    const navigation = page.getByRole("navigation", { name: "一级导航" });
    await navigation.getByRole("link", { name: "AI 助手" }).click();
    await expect(page.getByRole("heading", { name: "AI 助手", exact: true })).toBeVisible();
    await expect(page.getByRole("heading", { name: "还没有 AI 助手" })).toBeVisible();

    await page.getByRole("link", { name: "连接第一个 AI 助手" }).click();
    await expect(page.getByRole("heading", { name: "连接 AI 助手" })).toBeVisible();
    await expect(page.getByText("Claude Code")).toBeVisible();
    await expect(page.getByText("已检测到")).toBeVisible();
    await expect(page.getByLabel("帮我自动写好配置")).toBeVisible();
    await expect(page.getByLabel("web-1")).toBeChecked();
    await expectLayout(page);
    await saveScreenshot(page, `assistant-new-detected-${suffix}`);

    await page.getByRole("button", { name: "创建并取得配置" }).click();
    await expect(page.getByRole("heading", { name: "已连接" })).toBeVisible();
    const token = (await page.locator("#assistant-token-value").innerText()).trim();
    expect(token).toMatch(/^[A-Za-z0-9_-]{40,}$/);
    const command = await page.locator("#assistant-manual-command").innerText();
    expect(command).toContain("'claude' 'mcp' 'add' 'sshmgr' '-s' 'user'");
    expect(command).toContain(`'-e' 'SSHMGR_TOKEN=${token}'`);
    expect(command).toContain(`'--' '${binaryPath}' 'mcp'`);
    const json = await page.locator("#assistant-manual-json").innerText();
    expect(json).toContain(`"sshmgr"`);
    expect(json).toContain(`"SSHMGR_TOKEN": "${token}"`);
    await expect(page.getByText("令牌只显示这一次，离开本页后不能再查看。")).toBeVisible();
    await expectLayout(page);
    await saveScreenshot(page, `assistant-result-auto-${suffix}`);

    const calls = await readFile(fakeTool.callsPath, "utf8");
    expect(calls).toContain("mcp add sshmgr -s user -e SSHMGR_TOKEN=");
    expect(calls).toContain(`-- ${binaryPath} mcp`);
    expect(page.url()).not.toContain(token);
  } finally {
    await ui.close();
    await rm(fakeTool.callsPath, { force: true });
  }
});

test("AI 助手可手动配置并完成主页三步", async ({ page }, testInfo) => {
  const mobile = testInfo.project.name === "mobile-chromium";
  await page.setViewportSize({ width: mobile ? 375 : 1280, height: mobile ? 700 : 800 });
  const suffix = mobile ? "mobile" : "desktop";
  const ui = await startStandaloneUIWithEnvironment({}, (runDir) => {
    for (const serverName of ["db-1", "old-1"]) {
      const removal = spawnSync(binaryPath, ["servers", "rm", "--yes", serverName], {
        cwd: repoRoot,
        encoding: "utf8",
        env: {
          ...process.env,
          HOME: runDir,
          APPDATA: runDir,
          XDG_CONFIG_HOME: runDir,
          SSHMGR_CONFIG_ROOT: runDir,
          SSHMGR_VAULT_ROOT: runDir,
          SSHMGR_STORE: path.join(runDir, "store.db"),
          SSHMGR_FILEKEY_PATH: path.join(runDir, "master.key.plain"),
        },
      });
      if (removal.status !== 0) {
        throw new Error(`准备单服务器测试数据失败：${removal.stdout}\n${removal.stderr}`);
      }
    }
  });
  try {
    await openStandaloneUI(page, ui);
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "主页" }).click();
    await expect(page.getByRole("heading", { name: "三步开始用" })).toBeVisible();
    await expect(page.getByText("一切正常，没有等待处理的事项。")).toHaveCount(0);
    await expectLayout(page);
    await saveScreenshot(page, `home-one-${suffix}`);

    await gotoUIPath(page, "/ui/authorization/profiles");
    await expect(page.getByRole("heading", { name: "Profile" })).toBeVisible();
    await gotoUIPath(page, "/ui/ops/access-tokens");
    await expect(page.getByRole("heading", { name: "MCP 访问令牌" })).toBeVisible();

    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "AI 助手" }).click();
    await expect(page.getByRole("heading", { name: "还没有 AI 助手" })).toBeVisible();
    await page.getByRole("link", { name: "连接第一个 AI 助手" }).click();
    await page.getByLabel("Cursor").check();
    await expect(page.getByLabel("帮我自动写好配置")).toHaveCount(0);
    await page.getByText("更多选项").click();
    await page.getByLabel("名称").fill("浏览器测试助手");
    await expectLayout(page);
    await saveScreenshot(page, `assistant-new-${suffix}`);
    await page.getByRole("button", { name: "创建并取得配置" }).click();

    await expect(page.getByRole("heading", { name: "配置已生成" })).toBeVisible();
    const token = (await page.locator("#assistant-token-value").innerText()).trim();
    expect(token).toMatch(/^[A-Za-z0-9_-]{40,}$/);
    await expect(page.locator("#assistant-manual-command")).toHaveCount(0);
    await expect(page.locator("#assistant-manual-json")).toContainText('"sshmgr"');
    await expectLayout(page);
    await saveScreenshot(page, `assistant-result-${suffix}`);

    const output = await triggerProjectTokenAudit(ui, token);
    expect(output).toContain('"id":2');
    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "主页" }).click();
    await expect(page.getByRole("heading", { name: "三步开始用" })).toHaveCount(0);
    await expect(page.getByRole("heading", { name: "概况" })).toBeVisible();
    await expect(page.getByText("最近活动")).toBeVisible();
    await expectLayout(page);
    await saveScreenshot(page, `home-complete-${suffix}`);

    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "AI 助手" }).click();
    await expect(page.getByRole("heading", { name: "浏览器测试助手" })).toBeVisible();
    await expectLayout(page);
    await saveScreenshot(page, `assistant-list-${suffix}`);

    await page.getByRole("link", { name: "重新生成配置" }).click();
    await page.getByLabel("Cursor").check();
    await page.getByLabel("我明白旧配置立即失效").check();
    await page.getByRole("button", { name: "重新生成并取得配置" }).click();
    await expect(page.getByRole("heading", { name: "配置已生成" })).toBeVisible();
    await page.getByRole("link", { name: "回到 AI 助手列表" }).click();
    await expect(page.getByRole("heading", { name: "浏览器测试助手" })).toBeVisible();

    await page.getByRole("link", { name: "移除" }).click();
    await page.getByLabel("我确定要移除这个 AI 助手").check();
    await page.getByRole("button", { name: "移除 AI 助手" }).click();
    await expect(page.getByRole("heading", { name: "还没有 AI 助手" })).toBeVisible();

    await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "更多" }).click();
    await expect(page.getByRole("heading", { name: "更多" })).toBeVisible();
    await expectLayout(page);
    await saveScreenshot(page, `more-${suffix}`);
  } finally {
    await ui.close();
  }
});

test("初始化与零服务器主页截图覆盖手机和桌面", async ({ page }, testInfo) => {
  const mobile = testInfo.project.name === "mobile-chromium";
  await page.setViewportSize({ width: mobile ? 375 : 1280, height: mobile ? 700 : 800 });
  const suffix = mobile ? "mobile" : "desktop";
  const ui = await startEmptyMachineUI();
  try {
    await page.goto(ui.startupURL);
    await expect(page.getByRole("heading", { name: "欢迎使用 sshmgr" })).toBeVisible();
    await expectLayout(page);
    await saveScreenshot(page, `initialization-${suffix}`);
    await page.getByRole("button", { name: "开始使用" }).click();
    await expect(page.getByRole("heading", { name: "准备好了" })).toBeVisible();
    await expectLayout(page);
    await saveScreenshot(page, `initialization-complete-${suffix}`);
    await page.getByRole("button", { name: "先看看主页" }).click();
    await expect(page.getByRole("heading", { name: "三步开始用" })).toBeVisible();
    await expect(page.getByText("一切正常，没有等待处理的事项。")).toHaveCount(0);
    await expectLayout(page);
    await saveScreenshot(page, `home-zero-${suffix}`);
  } finally {
    await ui.close();
  }
});
