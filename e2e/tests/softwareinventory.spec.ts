import { expect, gotoUIPath, openClientUI, test } from "../helpers";

async function openSoftwareInventory(
  page: import("@playwright/test").Page,
  ui: { startupURL: string },
): Promise<void> {
  await page.goto(ui.startupURL);
  await page.getByRole("heading", { name: "主页", exact: true }).waitFor();
  await gotoUIPath(page, "/ui/software-inventory/");
  await page.getByRole("heading", { name: "软件清单", exact: true }).waitFor();
}

test("软件清单首页按服务器展示摘要与检查状态", async ({ page, softwareInventoryUI }) => {
  await openSoftwareInventory(page, softwareInventoryUI);

  const deviceCard = (name: string) =>
    page.locator(".inventory-server-card").filter({
      has: page.getByRole("heading", { name, exact: true }),
    });
  const workstation = deviceCard("工作站");
  await expect(workstation).toContainText("Ubuntu 24.04.1 LTS");
  await expect(workstation).toContainText("Linux 内核 6.8.0-49-generic");
  await expect(workstation).toContainText("软件数量");
  await expect(workstation).toContainText("10");
  await expect(workstation).toContainText("待装安全更新");
  await expect(workstation).toContainText("上次检查");
  await expect(workstation.getByRole("button", { name: "再查一遍" })).toBeVisible();

  for (const name of ["工作站", "虚拟网设备", "分部过期设备", "分部失败设备"]) {
    await expect(deviceCard(name)).toContainText("Ubuntu 24.04.1 LTS");
    await expect(deviceCard(name)).toContainText("Linux 内核 6.8.0-49-generic");
  }
  await expect(deviceCard("分部过期设备")).toContainText("天前查的，可能已经变了");
  await expect(deviceCard("分部失败设备")).toContainText("没查成：连接超时，端口不通");
  await expect(deviceCard("不受管存储")).toContainText("没有登记可登录的服务器");
  await expect(deviceCard("不受管存储").getByRole("button", { name: "再查一遍" })).toHaveCount(0);
  await page.locator("#software-inventory-schedule > summary").click();
  await expect(page.getByText("单机版现在不会自动查，管理页面开着也不会。")).toBeVisible();
});

test("客户端 Web UI 没有软件清单入口", async ({ page, clientUI }) => {
  await openClientUI(page, clientUI);
  await expect(page.getByRole("link", { name: "软件清单" })).toHaveCount(0);

  await page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "更多" }).click();
  await page.getByRole("heading", { name: "更多" }).waitFor();
  await expect(page.getByRole("link", { name: "软件清单" })).toHaveCount(0);

  await gotoUIPath(page, "/ui/software-inventory/");
  await expect(page.getByRole("heading", { name: "页面不存在" })).toBeVisible();
});

test("设备详情按概况、常用软件、端口、全部软件与变化记录展示", async ({ page, softwareInventoryUI }) => {
  await openSoftwareInventory(page, softwareInventoryUI);
  await gotoUIPath(page, "/ui/software-inventory/devices?device=工作站");
  await page.getByRole("heading", { name: "工作站 · 软件清单" }).waitFor();
  const area = page.locator("section.inventory-panel");

  for (const name of ["概况", "常用软件", "对外开放的端口", "全部软件", "变化记录"]) {
    await expect(area.getByRole("heading", { name, exact: true })).toBeVisible();
  }
  await expect(area).toContainText("Ubuntu 24.04.1 LTS；Linux 内核 6.8.0-49-generic");
  await expect(area).toContainText("常用软件");
  await expect(area).toContainText("全部软件");
  await expect(area).toContainText("gateway");
  await expect(area).toContainText("/opt/gateway/gateway");
  await expect(area).toContainText("8443/tcp");
  await expect(area).toContainText("谁都能连");

  const all = area.locator("#software-inventory-all");
  await expect(all).not.toHaveAttribute("open");
  await all.locator("summary").click();
  await expect(all.getByRole("heading", { name: "系统包" })).toBeVisible();
  await expect(all.getByRole("heading", { name: "openssl-library", exact: true })).toBeVisible();
  await expect(area).not.toContainText("未识别进程");

  for (const forbidden of ["声明", "认领", "草稿", "待办", "对不上", "待确认暴露", "局域网", "公网"]) {
    await expect(area).not.toContainText(forbidden);
  }
});

test("设备详情高级采集设置默认折叠并支持采集", async ({ page, softwareInventoryUI }) => {
  await openSoftwareInventory(page, softwareInventoryUI);
  await gotoUIPath(page, "/ui/software-inventory/devices?device=工作站");
  await page.getByRole("heading", { name: "工作站 · 软件清单" }).waitFor();
  const advanced = page.locator("#software-inventory-advanced");
  await expect(advanced.getByLabel("自动查由哪台机器执行")).toBeHidden();
  await advanced.locator("summary").click();
  await expect(advanced.getByLabel("自动查由哪台机器执行")).toBeVisible();
  await expect(advanced.getByLabel("自动查由哪台机器执行")).toContainText("本机");
  await expect(advanced.getByLabel("自动查由哪台机器执行")).toContainText("laptop-client");

  await advanced.getByLabel("自动查由哪台机器执行").selectOption("laptop-client");
  await advanced.getByLabel("用哪条服务器登录信息").selectOption("build-1");
  await advanced.getByRole("button", { name: "保存采集设置" }).click();
  await expect(page.getByText("不能让这台电脑负责这台设备的自动查")).toBeVisible();

  await advanced.getByLabel("自动查由哪台机器执行").selectOption("laptop-client");
  await advanced.getByLabel("用哪条服务器登录信息").selectOption("web-1");
  await advanced.getByRole("button", { name: "保存采集设置" }).click();
  await expect(page.getByText("采集设置已保存。")).toBeVisible();

  await advanced.locator("summary").click();
  await advanced.getByLabel("服务器登录信息", { exact: true }).selectOption("web-1");
  await advanced.getByLabel("用 sudo 密码查看更多软件").check();
  await advanced.getByRole("button", { name: "保存 sudo 设置" }).click();
  await expect(page.getByText("sudo 设置已保存，现在能查到更多软件。")).toBeVisible();
  await advanced.locator("summary").click();
  await expect(advanced.locator("li.record-card").filter({ hasText: "web-1" })).toContainText("已设置");

  await page.getByRole("button", { name: "再查一遍" }).click();
  await expect(page).toHaveURL(/\/ui\/software-inventory\/round$/);
  const round = page.locator("section.software-inventory-round");
  await expect(round.getByRole("heading", { name: "工作站", exact: true })).toBeVisible();
  await expect(round).toContainText("本轮只采集设备 工作站");
  await expect(round).toContainText(/已登记，等待电脑 laptop-client 执行/);
  await expect(round).toContainText("等待电脑 1 台");
});
