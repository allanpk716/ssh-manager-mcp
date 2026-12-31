import { mkdtempSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import {
  expect,
  gotoUIPath,
  openStandaloneUI,
  reserveFreePort,
  startEmptyMachineUI,
  startStandaloneUIWithTopology,
  startTestSSHServer,
  test,
} from "../helpers";

const screenshotDir = path.join(__dirname, "..", ".artifacts", "shots");

// assertLayoutFitsViewport 检查页面没有横向溢出，也没有互相压住的交互元
// 素；嵌套元素之间的覆盖（开关里的输入框）不算重叠。
async function assertLayoutFitsViewport(page: import("@playwright/test").Page): Promise<void> {
  const problems = await page.evaluate(() => {
    const width = document.documentElement.clientWidth;
    const found: string[] = [];
    if (document.documentElement.scrollWidth - width > 1) {
      found.push("页面横向溢出");
    }
    const interactive = Array.from(
      document.querySelectorAll("main a, main button, main input, main select, main textarea"),
    ).filter((element) => {
      const rect = element.getBoundingClientRect();
      if (rect.width === 0 || rect.height === 0) {
        return false;
      }
      if (rect.right > width + 1 || rect.left < -1) {
        found.push(`${element.tagName} 超出视口`);
      }
      const style = window.getComputedStyle(element);
      if (style.visibility === "hidden" || style.display === "none") {
        return false;
      }
      if (typeof element.checkVisibility === "function" && !element.checkVisibility()) {
        return false;
      }
      return true;
    });
    for (let i = 0; i < interactive.length; i += 1) {
      for (let j = i + 1; j < interactive.length; j += 1) {
        const left = interactive[i];
        const right = interactive[j];
        if (left.contains(right) || right.contains(left)) {
          continue;
        }
        const a = left.getBoundingClientRect();
        const b = right.getBoundingClientRect();
        const overlapX = Math.min(a.right, b.right) - Math.max(a.left, b.left);
        const overlapY = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
        if (overlapX > 4 && overlapY > 4) {
          const describe = (element: Element) =>
            `${element.tagName}${element.id ? "#" + element.id : ""}${
              element.getAttribute("name") ? `[name=${element.getAttribute("name")}]` : ""
            }`;
          found.push(`交互元素重叠：${describe(left)} 与 ${describe(right)}`);
          return found;
        }
      }
    }
    return found;
  });
  expect(problems).toEqual([]);
}

// viewportName 与 viewportSize 让同一个用例在桌面与手机两个视口各跑一遍；
// 手机按任务要求用 375 像素宽。
async function applyViewport(
  page: import("@playwright/test").Page,
  isMobile: boolean,
): Promise<string> {
  if (isMobile) {
    await page.setViewportSize({ width: 375, height: 812 });
    return "mobile";
  }
  return "desktop";
}

// initializeStandaloneMachine 走完空机器的单机初始化向导，回到正式页面。
async function initializeStandaloneMachine(page: import("@playwright/test").Page, ui: {
  startupURL: string;
}) {
  await page.goto(ui.startupURL);
  await page.getByRole("heading", { name: "欢迎使用 sshmgr" }).waitFor();
  await page.getByRole("button", { name: "开始使用" }).click();
  await page.getByRole("heading", { name: "准备好了" }).waitFor();
  await page.getByRole("button", { name: "先看看主页" }).click();
  await page.getByRole("heading", { name: "主页", exact: true }).waitFor();
}

test("单机从空列表新增：密钥填错返回修改后成功", async ({ page, isMobile }) => {
  const viewName = await applyViewport(page, isMobile);
  const runDir = mkdtempSync(path.join(os.tmpdir(), "sshmgr-server-add-fix-"));
  // wrongKey 服务与 realKey 服务各持一把钥匙；用 wrongKey 的私钥连 realKey
  // 一定认证失败，返回修改换对钥匙即可成功。
  const wrongKeyServer = await startTestSSHServer(path.join(runDir, "wrong-key.pem"));
  const realKeyServer = await startTestSSHServer(path.join(runDir, "real-key.pem"), {
    handshakeDelayMilliseconds: 400,
  });
  const ui = await startEmptyMachineUI();
  try {
    await initializeStandaloneMachine(page, ui);
    await gotoUIPath(page, "/ui/servers/");

    // 零服务器空状态：一句说明加两个入口，不显示「没有符合条件的服务器」。
    await expect(page.getByText("还没有服务器。添加一台，AI 助手就能用它执行命令。")).toBeVisible();
    await expect(page.locator(".server-empty-state").getByRole("link", { name: "添加服务器" })).toBeVisible();
    await expect(page.locator(".server-empty-state").getByRole("link", { name: "从 SSH 配置导入" })).toBeVisible();
    await expect(page.getByRole("link", { name: "添加服务器" })).toHaveCount(1);
    await expect(page.getByRole("link", { name: "从 SSH 配置导入" })).toHaveCount(1);
    await expect(page.getByText("下一步引导")).toHaveCount(0);
    await expect(page.getByText("没有符合条件的服务器")).toHaveCount(0);
    await assertLayoutFitsViewport(page);
    await page.screenshot({ path: `${screenshotDir}/servers-${viewName}-list-empty.png`, fullPage: true });

    await page.locator(".server-empty-state").getByRole("link", { name: "添加服务器" }).click();
    await expect(page.getByRole("heading", { name: "添加服务器" })).toBeVisible();
    await expect(page.getByText("已有 ~/.ssh/config？一次导入多台")).toBeVisible();
    await expect(page.locator(".more-options #wizard-name")).toBeHidden();

    // 「以后再填」时密码框必须真正隐藏：auth-fields 的 display 不能覆盖
    // hidden 属性。
    await expect(page.locator("#wizard-password")).toBeVisible();
    await page.getByRole("radio", { name: "以后再填" }).check();
    await expect(page.locator("#wizard-password")).toBeHidden();
    await page.getByRole("radio", { name: "私钥文件" }).check();
    await expect(page.locator("#wizard-password")).toBeHidden();
    await expect(page.locator("fieldset", { has: page.getByText("登录方式") }).locator("legend")).toHaveCSS(
      "margin-bottom",
      "10px",
    );
    await expect(page.locator(".auth-segments")).toHaveCSS("margin-bottom", "10px");

    const [, realPort] = realKeyServer.address.split(":");
    await page.getByLabel("地址", { exact: true }).fill("127.0.0.1");
    await page.getByLabel("端口", { exact: true }).fill(realPort);
    await page.getByLabel("用户名", { exact: true }).fill("deploy");
    await page.getByRole("radio", { name: "私钥文件" }).check();
    await page.getByLabel("选择私钥文件").setInputFiles(wrongKeyServer.privateKeyPath);
    const actions = page.locator(".wizard-actions");
    await expect(actions.locator("> .primary-button")).toHaveText(/保存并测试连接/);
    await expect(actions.locator("> .secondary-button")).toHaveText("取消");
    await expect(actions.locator("> .primary-button")).toBeVisible();
    const primaryBox = await actions.locator("> .primary-button").boundingBox();
    const secondaryBox = await actions.locator("> .secondary-button").boundingBox();
    expect(primaryBox?.height).toBeGreaterThan(43);
    expect(Math.abs((primaryBox?.height ?? 0) - (secondaryBox?.height ?? 0))).toBeLessThanOrEqual(1);
    expect(primaryBox?.x ?? 0).toBeLessThan(secondaryBox?.x ?? 0);
    await assertLayoutFitsViewport(page);
    await page.screenshot({ path: `${screenshotDir}/servers-${viewName}-add.png`, fullPage: true });

    await page.getByRole("button", { name: "保存并测试连接" }).click();
    await expect(page.getByRole("heading", { name: "连接测试没通过" })).toBeVisible({ timeout: 20_000 });
    await expect(page.getByRole("heading", { name: "用户名或登录方式不对" })).toBeVisible();
    await expect(page.getByText("这台服务器已保存，改好后再测一次即可。")).toBeVisible();
    await expect(page.getByRole("link", { name: "返回修改" })).toBeVisible();
    await expect(page.locator(".tech-details")).not.toHaveAttribute("open", "");
    await expect(page.locator(".wizard-failure-headline")).toHaveCSS("color", "rgb(180, 35, 24)");
    await expect(page.locator(".wizard-saved-note")).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
    await page.locator(".tech-details > summary").click();
    await expect(page.locator(".connection-test-result.is-failed")).toContainText("认证失败");
    await assertLayoutFitsViewport(page);
    await page.screenshot({ path: `${screenshotDir}/servers-${viewName}-test-failed.png`, fullPage: true });

    // 返回修改：同一台已保存的服务器，换正确私钥后再测，不新增条目。
    await page.getByRole("link", { name: "返回修改" }).first().click();
    await expect(page.getByRole("heading", { name: "修改连接信息" })).toBeVisible();
    await expect(page.locator('input[name="server_id"]')).toHaveValue(/.+/);
    await expect(page.getByLabel("地址", { exact: true })).toHaveValue("127.0.0.1");
    await page.getByLabel("选择私钥文件").setInputFiles(realKeyServer.privateKeyPath);
    await page.getByRole("button", { name: "保存修改并再测一次" }).click();

    // 没有任何 AI 助手：直接到完成页，主按钮引导连接第一个 AI 助手。
    await expect(page.getByRole("heading", { name: "127.0.0.1 已添加" })).toBeVisible({ timeout: 20_000 });
    await expect(page.locator(".connection-test-result.is-succeeded")).toContainText(
      "已连上 · 耗时",
    );
    await expect(page.locator(".connection-test-result.is-succeeded")).not.toContainText(
      "其他（公网或未登记网络）",
    );
    await expect(
      page.getByRole("link", { name: "下一步：连接 AI 助手" }),
    ).toHaveAttribute("href", "/ui/assistants/new");
    await expect(page.locator(".tech-details")).not.toHaveAttribute("open", "");
    await page.locator(".tech-details > summary").click();
    await expect(page.getByText(/主机密钥指纹/)).toBeVisible();
    await assertLayoutFitsViewport(page);
    await page.screenshot({ path: `${screenshotDir}/servers-${viewName}-complete.png`, fullPage: true });

    // 列表 1 台：卡片显示 AI 助手提示，不显示零值计数与「地点未登记」。
    await page.getByRole("link", { name: "返回服务器列表" }).click();
    await expect(page.getByRole("heading", { name: /^服务器/ }).first()).toBeVisible();
    await expect(page.getByText("还没有 AI 助手能用它")).toBeVisible();
    await expect(page.getByRole("link", { name: "去连接" })).toHaveAttribute("href", "/ui/assistants/");
    await expect(page.getByText("地点未登记")).toHaveCount(0);
    await expect(page.getByLabel("只看需要注意")).toHaveCount(0);
    await expect(page.getByText("需要注意的排在最前")).toHaveCount(0);
    await expect(page.getByRole("button", { name: "多选" })).toHaveCount(0);
    await expect(page.getByText("个机密项")).toHaveCount(0);
    await expect(page.getByText("个共享存储")).toHaveCount(0);
    const rowActions = page.locator(".server-row-actions");
    await expect(rowActions).toHaveCSS("align-items", "center");
    await expect(rowActions.getByRole("link", { name: "详情" })).toHaveCSS("min-height", "44px");
    await expect(rowActions.getByRole("button", { name: "测试连接" })).toHaveCSS("min-height", "44px");
    await expect(rowActions.getByRole("link", { name: "删除" })).toHaveCSS("font-size", "14px");
    await assertLayoutFitsViewport(page);
    await page.screenshot({ path: `${screenshotDir}/servers-${viewName}-list-one.png`, fullPage: true });

    // 详情：顶部连接与谁能用；高级信息默认折叠。
    await page.getByRole("link", { name: "详情" }).click();
    await expect(page.getByRole("heading", { name: "127.0.0.1", exact: true })).toBeVisible();
    await expect(page.getByRole("region", { name: "连接" })).toContainText("登录方式");
    await expect(page.getByRole("region", { name: "谁能用" })).toContainText(
      "还没有 AI 助手能用这台服务器。",
    );
    await expect(page.getByRole("region", { name: "谁能用" }).getByRole("link", { name: "连接 AI 助手" })).toHaveAttribute(
      "href",
      "/ui/assistants/new",
    );
    await expect(page.getByRole("region", { name: "谁能用" })).not.toContainText("核对改动");
    await expect(page.locator("#server-last-test")).toContainText(/上次测试：今天 \d{2}:\d{2}/);
    await expect(page.locator("#server-last-test")).not.toContainText(/:\d{2}:\d{2}/);
    await expect(page.getByText("已连上")).toHaveCount(1);
    const connection = page.locator("#server-card-connection");
    for (const label of ["名称", "登录用户", "端口", "登录方式", "管理员密码", "AI 能不能看到地址"]) {
      await expect(connection).toContainText(label);
    }
    await expect(connection).toContainText("看不到");
    await expect(connection).not.toContainText("锚");
    const identity = page.locator("#server-identity-info");
    await expect(identity).not.toHaveAttribute("open", "");
    await identity.locator("> summary").click();
    await expect(identity).toContainText("服务器身份指纹");
    await expect(identity).toContainText("指纹算法");
    await expect(identity).toContainText("第一次确认身份时用的地址");
    await expect(identity).toContainText("确认时间");
    await expect(page.getByText("服务器重装过？重新确认它的身份")).toBeVisible();
    await expect(page.locator("[data-server-advanced-info]")).not.toHaveAttribute("open", "");
    await page.locator("[data-server-advanced-info] > summary").click();
    await expect(page.getByRole("region", { name: "高级操作" })).toBeVisible();
    await assertLayoutFitsViewport(page);
    await page.screenshot({ path: `${screenshotDir}/servers-${viewName}-detail.png`, fullPage: true });
  } finally {
    await ui.close();
    await realKeyServer.close();
    await wrongKeyServer.close();
  }
});

test("手机新增服务器并上传私钥后直接完成", async ({ page, isMobile }, testInfo) => {
  testInfo.skip(!isMobile, "这个用例按手机视口验证新增流程");
  const runDir = mkdtempSync(path.join(os.tmpdir(), "sshmgr-server-add-"));
  const sshd = await startTestSSHServer(path.join(runDir, "test-key.pem"), {
    handshakeDelayMilliseconds: 400,
  });
  const ui = await startStandaloneUIWithTopology();
  try {
    await openStandaloneUI(page, ui);
    await page.getByRole("link", { name: "添加服务器" }).click();
    await expect(page.getByRole("heading", { name: "添加服务器" })).toBeVisible();

    const [host, port] = sshd.address.split(":");
    await page.getByLabel("用户名", { exact: true }).fill("deploy");
    await page.getByRole("radio", { name: "私钥文件" }).check();
    await page.getByLabel("选择私钥文件").setInputFiles(sshd.privateKeyPath);
    await page.locator(".address-row input[name='address']").fill(host);
    await page.getByLabel("端口", { exact: true }).fill(port);

    await page.getByRole("button", { name: "保存并测试连接" }).click();
    await expect(page.locator(".connection-test-result.is-running")).toContainText("正在连接…");
    await expect(page.getByRole("heading", { name: `${host} 已添加` })).toBeVisible({ timeout: 20_000 });
    await expect(page.getByText("连接测试已通过，这台服务器可以用了。")).toBeVisible();
    await expect(page.locator(".connection-test-result.is-succeeded")).toContainText(
      `已连上 · 用的地址 ${host}`,
    );
    await expect(page.getByRole("link", { name: "下一步：连接 AI 助手" })).toBeVisible();
    await page.screenshot({ path: `${screenshotDir}/servers-mobile-add-key-complete.png`, fullPage: true });

    // 完成后详情页直接读出最近一次持久化结果。
    await gotoUIPath(page, `/ui/servers/${host}?tab=connection`);
    await page.getByRole("heading", { name: host, exact: true }).waitFor();
    await expect(page.locator("#server-last-test")).toContainText(/上次测试：今天 \d{2}:\d{2}/);
    await expect(page.locator(".connection-test-result.is-succeeded")).toContainText(
      `已连上 · 用的地址 ${host}`,
    );
  } finally {
    await ui.close();
    await sshd.close();
  }
});

test("新增向导端口不通显示大白话失败结果", async ({ page }) => {
  const port = await reserveFreePort();
  const ui = await startStandaloneUIWithTopology();
  try {
    await openStandaloneUI(page, ui);
    await page.getByRole("link", { name: "添加服务器" }).click();
    await page.getByLabel("用户名", { exact: true }).fill("deploy");
    await page.getByLabel("端口", { exact: true }).fill(String(port));
    await page.locator("#wizard-password").fill("browser-test-password");
    await page.locator(".address-row input[name='address']").fill("127.0.0.1");
    await page.getByRole("button", { name: "保存并测试连接" }).click();

    await expect(page.getByRole("heading", { name: "连接测试没通过" })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByRole("heading", { name: "连不上这台服务器" })).toBeVisible();
    await expect(page.getByText(/请核对地址和端口是否写对/)).toBeVisible();
    await expect(page.getByText("这台服务器已保存，改好后再测一次即可。")).toBeVisible();
    const fixLink = page.getByRole("link", { name: "返回修改" });
    await expect(fixLink).toHaveAttribute("href", /\/ui\/servers\/new\?server=/);
    await page.locator(".tech-details > summary").click();
    await expect(page.locator(".connection-test-result.is-failed")).toContainText("连不上 · 端口不通");
    const toggle = page.locator("[data-connection-test-candidates]");
    await toggle.click();
    const candidates = page.locator("#server-connection-test-candidates");
    await expect(candidates).toBeVisible();
    await expect(candidates.locator(".connection-test-candidate").first()).toContainText("127.0.0.1");
    await expect(page.getByRole("link", { name: "继续选择地点" })).toHaveCount(0);
  } finally {
    await ui.close();
  }
});

test("手机输入已登记地址时识别同一台机器", async ({ page, isMobile }, testInfo) => {
  testInfo.skip(!isMobile, "这个用例按手机视口验证同机识别");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openStandaloneUI(page, ui);
    await page.getByRole("link", { name: "添加服务器" }).click();
    await page.locator(".address-row select").selectOption("家A局域网");
    await page.locator(".address-row input[name='address']").fill("192.168.1.20");
    await expect(page.getByText("这是 工作站 上的另一个账号吗？")).toBeVisible();
    await page.getByRole("radio", { name: /是，同一台机器上的另一个账号/ }).check();
    await page.screenshot({ path: `${screenshotDir}/servers-mobile-same-machine.png`, fullPage: true });
  } finally {
    await ui.close();
  }
});

test("手机服务器列表多选、全选与更多菜单批量加入权限分组", async ({ page, isMobile }, testInfo) => {
  testInfo.skip(!isMobile, "这个用例按手机视口验证多选流程");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openStandaloneUI(page, ui);
    const multiButton = page.getByRole("button", { name: "多选" });
    const bar = page.locator("[data-server-selection-bar]");
    const count = page.locator("[data-server-selected-count]");
    await multiButton.click();
    await expect(multiButton).toHaveAttribute("aria-pressed", "true");
    await expect(multiButton).toContainText("退出多选");
    await expect(bar).toBeVisible();
    await expect(count).toHaveText("已选 0 台");
    await expect(page.getByRole("button", { name: "设置地点" })).toBeDisabled();
    await expect(page.locator("[data-server-test-connection-action]")).toBeDisabled();

    // 选择模式下点卡片或名称链接都只切换勾选，不进入详情。
    const dbCard = page.locator("[data-server-card]", { hasText: "db-1" });
    const oldCard = page.locator("[data-server-card]", { hasText: "old-1" });
    const webCard = page.locator("[data-server-card]", { hasText: "web-1" });
    await dbCard.locator(".server-card-context").click();
    await expect(dbCard.locator("input[type='checkbox']")).toBeChecked();
    await expect(count).toHaveText("已选 1 台");
    await oldCard.getByRole("checkbox", { name: "选择 old-1" }).check();
    await webCard.locator("h2 a").click();
    await expect(webCard.locator("input[type='checkbox']")).toBeChecked();
    await expect(count).toHaveText("已选 3 台");
    await expect(page).toHaveURL(/\/ui\/servers\/?$/);

    await page.getByRole("button", { name: "全选当前筛选结果" }).click();
    await expect(count).toHaveText("已选 4 台");

    // 筛选变化后选择裁剪为仍显示的卡片；再次全选按新的筛选结果重建集合。
    // 种子库只有 4 台服务器，单机隐藏搜索框；带搜索词的地址照常显示搜索。
    await gotoUIPath(page, "/ui/servers/?query=db");
    await expect(page.getByLabel("搜索服务器")).toBeVisible();
    await expect(dbCard).toBeVisible();
    await expect(oldCard).toHaveCount(0);
    await expect(webCard).toHaveCount(0);
    await expect(count).toHaveText("已选 1 台");
    await page.getByRole("button", { name: "全选当前筛选结果" }).click();
    await expect(count).toHaveText("已选 1 台");

    await page.getByRole("button", { name: "更多 ⋯" }).click();
    await expect(page.getByRole("heading", { name: "更多批量操作" })).toBeVisible();
    await expect(page.getByRole("button", { name: /加入权限分组/ })).toBeVisible();
    await expect(page.getByRole("button", { name: /授权共享存储/ })).toBeVisible();
    await page.getByRole("button", { name: /加入权限分组/ }).click();
    await page.getByRole("link", { name: /运维/ }).click();

    await expect(page.getByRole("heading", { name: "一次调整多个" })).toBeVisible();
    await expect(page).toHaveURL(/mode=add/);
    await expect(page).toHaveURL(/return_to=/);
    await expect(page.locator(".selection-row", { hasText: "db-1" }).locator("input")).toBeChecked();
    await expect(page).toHaveURL(/return_to=%2Fui%2Fservers%2F%3Fquery%3Ddb/);
    await expect(page.getByText("新增 1 台、移除 0 台")).toBeVisible();
    await page.getByRole("button", { name: "看看改了什么" }).click();
    await page.getByRole("button", { name: "确认保存授权" }).click();
    // 批量授权完成后回到列表：筛选与选择都保留。
    await expect(page).toHaveURL(/\/ui\/servers\/\?query=db/);
    await expect(page.getByRole("heading", { name: "服务器" })).toBeVisible({ timeout: 10_000 });
    await expect(count).toHaveText("已选 1 台");
    await expect(dbCard.locator("input[type='checkbox']")).toBeChecked();

    await page.getByRole("link", { name: "清除搜索：db" }).click();
    await expect(oldCard).toBeVisible();
    await expect(count).toHaveText("已选 1 台");
    await expect(oldCard.locator("input[type='checkbox']")).not.toBeChecked();

    await page.getByRole("button", { name: "取消" }).click();
    await expect(bar).toBeHidden();
    await expect(multiButton).toHaveAttribute("aria-pressed", "false");
    await expect(multiButton).toContainText("多选");
    await expect(dbCard.locator("input[type='checkbox']")).not.toBeChecked();
  } finally {
    await ui.close();
  }
});
