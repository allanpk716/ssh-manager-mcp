import { expect, gotoUIPath, test } from "../helpers";
import * as net from "node:net";
import {
  openClientUI,
  startClientUIWithTopology,
  startStandaloneUIWithTopology,
} from "../helpers";

async function openTopologyPage(
  page: import("@playwright/test").Page,
  ui: { startupURL: string },
): Promise<void> {
  await page.goto(ui.startupURL);
  await page.getByRole("heading", { name: "主页", exact: true }).waitFor();
  await gotoUIPath(page, "/ui/topology/");
  await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
}

async function startLocalProbeTarget(): Promise<net.Server> {
  const server = net.createServer((socket) => socket.end());
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  return server;
}

// startStandaloneUIWithEmptyTopologyGroups 只给空分组用例的种子库开启额
// 外夹具；进程环境在种子命令结束后立即还原，避免影响后续用例。
async function startStandaloneUIWithEmptyTopologyGroups() {
  const environmentName = "SSHMGR_E2E_TOPOLOGY_EMPTY_GROUPS";
  const previous = process.env[environmentName];
  process.env[environmentName] = "1";
  try {
    return await startStandaloneUIWithTopology();
  } finally {
    if (previous === undefined) {
      delete process.env[environmentName];
    } else {
      process.env[environmentName] = previous;
    }
  }
}

async function selectTopologyEntity(
  page: import("@playwright/test").Page,
  event: string,
  name: string,
): Promise<void> {
  await page.evaluate(
    ({ eventName, entityName }) => {
      document
        .querySelector("[data-topology-page]")
        ?.dispatchEvent(new CustomEvent(eventName, { detail: { name: entityName }, bubbles: true }));
    },
    { eventName: event, entityName: name },
  );
}

type canvasPoint = { x: number; y: number };
type canvasBox = canvasPoint & { x1: number; y1: number; x2: number; y2: number };

// canvasNodeBox 把画布节点的渲染包围盒换算成页面坐标；拓扑脚本把
// Cytoscape.js 实例挂在页面元素上供浏览器测试使用。
async function canvasNodeBox(
  page: import("@playwright/test").Page,
  kind: "device" | "network" | "site",
  name: string,
): Promise<canvasBox> {
  return page.evaluate(
    ({ kind, entityName }) => {
      const pageEl = document.querySelector("[data-topology-page]") as any;
      const cy = pageEl.sshmgrTopology;
      if (!cy) {
        throw new Error("画布实例尚未就绪");
      }
      let found: any = null;
      cy.nodes().forEach((node: any) => {
        const label = String(node.data("label") || "");
        if (kind === "device") {
          if (node.data("device") !== undefined && !node.hasClass("clone") && label.split("\n")[0].includes(entityName)) {
            found = node;
          }
        } else if (kind === "network") {
          if (node.data("network") !== undefined && label === entityName) {
            found = node;
          }
        } else if (node.data("site") !== undefined && label === entityName) {
          found = node;
        }
      });
      if (found === null) {
        throw new Error(`画布上找不到${kind === "device" ? "设备" : kind === "network" ? "网络" : "站点"}：${entityName}`);
      }
      const box = found.renderedBoundingBox({ includeLabels: true, includeOverlays: false });
      const rect = document.getElementById("topology-canvas")!.getBoundingClientRect();
      return {
        x: rect.left + (box.x1 + box.x2) / 2,
        y: rect.top + (box.y1 + box.y2) / 2,
        x1: rect.left + box.x1,
        y1: rect.top + box.y1,
        x2: rect.left + box.x2,
        y2: rect.top + box.y2,
      };
    },
    { kind, entityName: name },
  );
}

function canvasBoxesOverlap(left: canvasBox, right: canvasBox): boolean {
  return left.x1 < right.x2 && left.x2 > right.x1 && left.y1 < right.y2 && left.y2 > right.y1;
}

function expectCanvasBoxesDisjoint(boxes: canvasBox[]): void {
  for (let leftIndex = 0; leftIndex < boxes.length; leftIndex += 1) {
    for (let rightIndex = leftIndex + 1; rightIndex < boxes.length; rightIndex += 1) {
      const left = boxes[leftIndex];
      const right = boxes[rightIndex];
      expect(
        canvasBoxesOverlap(left, right),
        `分组框 ${leftIndex}（${JSON.stringify(left)}）与 ${rightIndex}（${JSON.stringify(right)}）相交`,
      ).toBe(false);
    }
  }
}

async function canvasLabels(
  page: import("@playwright/test").Page,
  kind: "site" | "network",
): Promise<Array<{ text: string; visible: boolean }>> {
  return page.evaluate((entityKind) => {
    const pageEl = document.querySelector("[data-topology-page]") as any;
    const cy = pageEl.sshmgrTopology;
    const labels: Array<{ text: string; visible: boolean }> = [];
    cy.nodes().forEach((node: any) => {
      if (node.data(entityKind) !== undefined) {
        labels.push({ text: String(node.data("label") || ""), visible: node.visible() === true });
      }
    });
    return labels;
  }, kind);
}

function expectVisibleCanvasLabel(
  labels: Array<{ text: string; visible: boolean }>,
  expected: string,
): void {
  expect(
    labels.some((item) => item.text === expected && item.visible),
    `画布分组标题不可见：${expected}`,
  ).toBe(true);
}

// pointInSiteOutsideNetworks 在站点区域内找一个不在任何物理局域网框里的
// 投放点，覆盖「拖到站点但不在网络框」的流程。
async function pointInSiteOutsideNetworks(
  page: import("@playwright/test").Page,
  siteName: string,
): Promise<canvasPoint> {
  return page.evaluate((name) => {
    const pageEl = document.querySelector("[data-topology-page]") as any;
    const cy = pageEl.sshmgrTopology;
    const rect = document.getElementById("topology-canvas")!.getBoundingClientRect();
    let siteBox: { x1: number; y1: number; x2: number; y2: number } | null = null;
    const networkBoxes: Array<{ x1: number; y1: number; x2: number; y2: number }> = [];
    cy.nodes().forEach((node: any) => {
      const box = node.renderedBoundingBox({ includeLabels: true, includeOverlays: false });
      if (node.data("site") !== undefined && node.data("label") === name) {
        siteBox = box;
      }
      if (node.data("network") !== undefined) {
        networkBoxes.push(box);
      }
    });
    if (siteBox === null) {
      throw new Error(`画布上找不到站点：${name}`);
    }
    const inside = (x: number, y: number, box: { x1: number; y1: number; x2: number; y2: number }) =>
      x >= box.x1 && x <= box.x2 && y >= box.y1 && y <= box.y2;
    const fractions = [0.05, 0.3, 0.5, 0.7, 0.95];
    for (const fx of fractions) {
      for (const fy of fractions) {
        const x = siteBox!.x1 + (siteBox!.x2 - siteBox!.x1) * fx;
        const y = siteBox!.y1 + (siteBox!.y2 - siteBox!.y1) * fy;
        if (!networkBoxes.some((box) => inside(x, y, box))) {
          return { x: rect.left + x, y: rect.top + y };
        }
      }
    }
    throw new Error("站点区域内找不到物理局域网框之外的投放点");
  }, siteName);
}

// emptyCanvasPoint 返回画布里不被任何分组框占据的点，用于「拖出网络」。
async function emptyCanvasPoint(page: import("@playwright/test").Page): Promise<canvasPoint> {
  return page.evaluate(() => {
    const pageEl = document.querySelector("[data-topology-page]") as any;
    const cy = pageEl.sshmgrTopology;
    const rect = document.getElementById("topology-canvas")!.getBoundingClientRect();
    const boxes: Array<{ x1: number; y1: number; x2: number; y2: number }> = [];
    cy.nodes().forEach((node: any) => {
      if (node.data("network") !== undefined || node.data("site") !== undefined) {
        boxes.push(node.renderedBoundingBox({ includeLabels: true, includeOverlays: false }));
      }
    });
    const inside = (x: number, y: number, box: { x1: number; y1: number; x2: number; y2: number }) =>
      x >= box.x1 && x <= box.x2 && y >= box.y1 && y <= box.y2;
    for (let fx = 0.03; fx <= 0.97; fx += 0.02) {
      for (let fy = 0.03; fy <= 0.97; fy += 0.02) {
        const x = rect.width * fx;
        const y = rect.height * fy;
        if (!boxes.some((box) => inside(x, y, box))) {
          return { x: rect.left + x, y: rect.top + y };
        }
      }
    }
    throw new Error("画布里找不到空白投放点");
  });
}

async function dragByMouse(
  page: import("@playwright/test").Page,
  from: canvasPoint,
  to: canvasPoint,
): Promise<void> {
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(to.x, to.y, { steps: 16 });
  await page.mouse.up();
}

// expectMembershipRow 断言设备详情里的网络成员行；可编辑角色的地址在输
// 入框的值里，不在文本里。
async function expectMembershipRow(
  detail: import("@playwright/test").Locator,
  networkName: string,
  address?: string,
): Promise<void> {
  const row = detail.locator(".detail-member-form", { hasText: networkName + "（" });
  await expect(row).toHaveCount(1);
  if (address !== undefined) {
    await expect(row.locator('input[name="address"]')).toHaveValue(address);
  }
}

async function expectNoMembershipRow(
  detail: import("@playwright/test").Locator,
  networkName: string,
): Promise<void> {
  await expect(detail.locator(".detail-member-form", { hasText: networkName + "（" })).toHaveCount(0);
}

test("桌面端切换三视图并查看托盘、角标与详情", async ({ page, isMobile }) => {
  test.skip(isMobile, "桌面交互用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  const consoleErrors: string[] = [];
  page.on("console", (message) => {
    if (message.type() === "error") {
      consoleErrors.push(message.text());
    }
  });
  try {
    await openTopologyPage(page, ui);
    await page.locator(".topology-probe > summary").click();
    const canvas = page.locator("#topology-canvas");

    await expect(canvas).toHaveAttribute("data-view", "physical");
    await expect(canvas).toHaveAttribute("data-grabbable", "true");
    const physicalSummary = await canvas.getAttribute("data-node-summary");
    expect(physicalSummary).toContain("工作站");
    expect(physicalSummary).toContain("×2");

    const tray = page.getByRole("complementary", { name: "未归类设备" });
    await expect(tray).toHaveAttribute("data-count", "2");
    await expect(tray.getByRole("button", { name: /笔记本/ })).toBeVisible();
    await expect(tray.getByRole("button", { name: /old-1/ })).toBeVisible();

    await page.getByRole("button", { name: "虚拟网" }).click();
    await expect(canvas).toHaveAttribute("data-view", "virtual");
    await expect(canvas).not.toHaveAttribute("data-clone-count", "0");
    await expect(canvas).toHaveAttribute("data-grabbable", "true");

    await page.getByRole("button", { name: "全部" }).click();
    await expect(canvas).toHaveAttribute("data-view", "overlay");
    await expect(canvas).not.toHaveAttribute("data-node-count", "0");

    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    await expect(detail).toBeVisible();
    await expect(detail).toContainText("本机");
    await expect(detail).toContainText("关联服务器条目");
    await expect(detail.getByRole("link", { name: "web-1" })).toBeVisible();
    await expect(detail.getByRole("link", { name: "db-1" })).toBeVisible();
    await expectMembershipRow(detail, "家A局域网", "192.168.1.20");
    await expect(detail).toContainText("共同物理局域网");
    await expect(detail.getByRole("button", { name: "关闭" })).toBeVisible();

    await selectTopologyEntity(page, "topology:select-network", "家A局域网");
    await expect(detail).toContainText("192.168.1.0/24");
    await expect(detail).toContainText("1000 Mbit/s");
    await expect(detail).toContainText("按流量计费是");
    const addLink = detail.getByRole("link", { name: "在此新增" });
    await expect(addLink).toBeVisible();
    expect(await addLink.evaluate((element) => element.parentElement?.tagName)).not.toBe("UL");

    await selectTopologyEntity(page, "topology:select-site", "家A");
    // 探测叠加用例给家A局域网补了一台「探测机」，成员数随之增加。
    await expect(detail).toContainText("家A局域网 · 3 台设备");
    expect(consoleErrors).toEqual([]);
  } finally {
    await ui.close();
  }
});

test("全部视图虚拟网在上方且不遮挡，名字等于地址只显示一行", async ({ page, isMobile }, testInfo) => {
  testInfo.skip(isMobile, "桌面布局用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await selectTopologyEntity(page, "topology:select-network", "家A局域网");
    await detail.getByRole("link", { name: "在此新增" }).click();
    await expect(page.getByRole("heading", { name: "新增服务器" })).toBeVisible();
    await page.getByLabel("名称", { exact: true }).fill("192.168.1.99");
    await page.getByLabel("用户", { exact: true }).fill("deploy");
    await page.locator(".address-row input[name='address']").fill("192.168.1.99");
    await page.getByRole("radio", { name: "暂不填写" }).check();
    await page.getByRole("button", { name: "测试连接并下一步" }).click();
    await expect(page.getByRole("heading", { name: /连接测试/ })).toBeVisible();
    await page.getByRole("link", { name: "返回网络拓扑" }).click();
    await page.getByRole("heading", { name: "网络拓扑" }).waitFor();

    const canvas = page.locator("#topology-canvas");
    await page.getByRole("button", { name: "全部" }).click();
    await expect(canvas).toHaveAttribute("data-view", "overlay");
    await waitForCanvasSettled(page);

    const geometry = await page.evaluate(() => {
      const pageEl = document.querySelector("[data-topology-page]") as any;
      const cy = pageEl.sshmgrTopology;
      const rect = document.getElementById("topology-canvas")!.getBoundingClientRect();
      const toBox = (node: any) => {
        const box = node.renderedBoundingBox({ includeLabels: true, includeOverlays: false });
        return {
          x1: rect.left + box.x1,
          y1: rect.top + box.y1,
          x2: rect.left + box.x2,
          y2: rect.top + box.y2,
        };
      };
      const virtuals: Array<{ label: string; box: canvasBox; members: canvasBox[] }> = [];
      const sites: Array<{ label: string; box: canvasBox }> = [];
      const devices: Array<{ label: string; box: canvasBox }> = [];
      cy.nodes().forEach((node: any) => {
        if (String(node.id()).startsWith("vnet:")) {
          const members: canvasBox[] = [];
          node.connectedEdges().forEach((edge: any) => {
            if (!edge.hasClass("virtual-edge")) {
              return;
            }
            const target = edge.source().id() === node.id() ? edge.target() : edge.source();
            if (target.data("device") !== undefined && !target.hasClass("clone")) {
              members.push(toBox(target));
            }
          });
          virtuals.push({ label: String(node.data("label") || ""), box: toBox(node), members });
        } else if (node.data("site") !== undefined) {
          sites.push({ label: String(node.data("label") || ""), box: toBox(node) });
        } else if (node.data("device") !== undefined && !node.hasClass("clone")) {
          devices.push({ label: String(node.data("label") || ""), box: toBox(node) });
        }
      });
      return { virtuals, sites, devices };
    });

    expect(geometry.virtuals).toHaveLength(2);
    expectCanvasBoxesDisjoint(geometry.virtuals.map((item) => item.box));
    for (const virtual of geometry.virtuals) {
      expect(virtual.members.length, `虚拟网 ${virtual.label} 应有成员机器`).toBeGreaterThan(0);
      for (const member of virtual.members) {
        expect(
          canvasBoxesOverlap(virtual.box, member),
          `虚拟网 ${virtual.label} 不应与成员机器重叠`,
        ).toBe(false);
      }
      for (const site of geometry.sites) {
        expect(
          canvasBoxesOverlap(virtual.box, site.box),
          `虚拟网 ${virtual.label} 不应与地点 ${site.label} 重叠`,
        ).toBe(false);
        expect(
          virtual.box.y2,
          `虚拟网 ${virtual.label} 应在地点 ${site.label} 上方`,
        ).toBeLessThanOrEqual(site.box.y1);
      }
    }

    const addressNode = geometry.devices.find((item) => item.label.includes("192.168.1.99"));
    expect(addressNode, "画布上应出现名字等于地址的节点").toBeDefined();
    const baseLines = addressNode!.label
      .split("\n")
      .filter((line) => !/^(能连|连不上|还没查|不在同一个网络)/.test(line));
    expect(baseLines, "名字等于地址时节点标签只应有一行").toHaveLength(1);
    expect(baseLines[0]).toContain("192.168.1.99");
    expect(addressNode!.label.match(/192\.168\.1\.99/g)).toHaveLength(1);
  } finally {
    await ui.close();
  }
});

test("同一站点的空局域网与空站点在桌面和手机视口互不重叠", async ({ page, isMobile }) => {
  if (isMobile) {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.emulateMedia({ colorScheme: "dark" });
  }
  const ui = await startStandaloneUIWithEmptyTopologyGroups();
  try {
    await openTopologyPage(page, ui);
    await page.locator(".topology-probe > summary").click();
    const canvas = page.locator("#topology-canvas");
    await waitForCanvasSettled(page);

    const physicalNetworkNames = ["家A备用局域网", "家A局域网", "家A隔离局域网"];
    const physicalNetworkBoxes: canvasBox[] = [];
    for (const name of physicalNetworkNames) {
      physicalNetworkBoxes.push(await canvasNodeBox(page, "network", name));
    }
    expectCanvasBoxesDisjoint(physicalNetworkBoxes);

    const homeDeviceBox = await canvasNodeBox(page, "device", "NAS");
    for (const emptyName of ["家A备用局域网", "家A隔离局域网"]) {
      const emptyBox = await canvasNodeBox(page, "network", emptyName);
      expect(canvasBoxesOverlap(emptyBox, homeDeviceBox)).toBe(false);
    }

    const emptySiteNames = ["空办公室", "空仓库"];
    const emptySiteBoxes: canvasBox[] = [];
    for (const name of emptySiteNames) {
      emptySiteBoxes.push(await canvasNodeBox(page, "site", name));
    }
    expectCanvasBoxesDisjoint(emptySiteBoxes);

    const physicalLabels = await canvasLabels(page, "network");
    expectVisibleCanvasLabel(physicalLabels, "家A备用局域网");
    expectVisibleCanvasLabel(physicalLabels, "家A隔离局域网");
    const siteLabels = await canvasLabels(page, "site");
    expectVisibleCanvasLabel(siteLabels, "空办公室");
    expectVisibleCanvasLabel(siteLabels, "空仓库");

    const placeholders = await page.evaluate(() => {
      const pageEl = document.querySelector("[data-topology-page]") as any;
      return pageEl.sshmgrTopology.nodes(".placeholder").map((node: any) => ({
        id: String(node.id()),
        grabbable: node.grabbable(),
      }));
    });
    expect(placeholders).toHaveLength(4);
    expect(placeholders.every((item: { grabbable: boolean }) => item.grabbable === false)).toBe(true);
    let layout = await currentCanvasLayout(page);
    expect(layout.devices.some((item) => item.device_id.startsWith("empty:"))).toBe(false);

    // 手机视口不能编辑布局；保存与刷新恢复只在桌面视口验证。
    if (!isMobile) {
      const ids = await topologyIdentifiers(page);
      const emptyNetworkID = ids.networks["家A备用局域网"];
      await moveTopologyEntity(page, "network", emptyNetworkID, 4200, 900);
      await expect(page.locator("[data-topology-status]")).toHaveText("布局已保存。");
      layout = await currentCanvasLayout(page);
      const movedEmptyNetwork = layout.containers.find(
        (item) => item.entity_type === "network" && item.entity_id === emptyNetworkID,
      );
      expect(movedEmptyNetwork).toMatchObject({ x: 4200, y: 900 });

      await page.reload();
      await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
      await waitForCanvasSettled(page);
      layout = await currentCanvasLayout(page);
      const restoredEmptyNetwork = layout.containers.find(
        (item) => item.entity_type === "network" && item.entity_id === emptyNetworkID,
      );
      expect(restoredEmptyNetwork).toMatchObject({ x: 4200, y: 900 });
    }

    await page.getByRole("button", { name: "虚拟网" }).click();
    await expect(canvas).toHaveAttribute("data-view", "virtual");
    await waitForCanvasSettled(page);
    const virtualNetworkNames = ["空虚拟网A", "虚拟网", "虚拟网B", "空虚拟网B"];
    const virtualNetworkBoxes: canvasBox[] = [];
    for (const name of virtualNetworkNames) {
      virtualNetworkBoxes.push(await canvasNodeBox(page, "network", name));
    }
    expectCanvasBoxesDisjoint(virtualNetworkBoxes);
    const virtualLabels = await canvasLabels(page, "network");
    expectVisibleCanvasLabel(virtualLabels, "空虚拟网A");
    expectVisibleCanvasLabel(virtualLabels, "空虚拟网B");
  } finally {
    await ui.close();
  }
});

test("视图切换有平滑过渡并尊重减少动态效果设置", async ({ page, isMobile }) => {
  test.skip(isMobile, "过渡效果用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    await page.locator(".topology-probe > summary").click();
    const canvas = page.locator("#topology-canvas");
    await waitForCanvasSettled(page);

    await page.getByRole("button", { name: "虚拟网" }).click();
    await expect(canvas).toHaveAttribute("data-view", "virtual");
    await expect(canvas).toHaveAttribute("data-transition", "running");
    await expect(canvas).toHaveAttribute("data-transition", "idle");

    await page.emulateMedia({ reducedMotion: "reduce" });
    await page.getByRole("button", { name: "全部" }).click();
    await expect(canvas).toHaveAttribute("data-view", "overlay");
    await expect(canvas).toHaveAttribute("data-transition", "idle");
  } finally {
    await ui.close();
  }
});

test("桌面托盘在此新增服务器后返回画布并刷新托盘", async ({ page, isMobile }, testInfo) => {
  testInfo.skip(isMobile, "桌面入口用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const tray = page.getByRole("complementary", { name: "未归类设备" });
    await expect(tray).toHaveAttribute("data-count", "2");

    await tray.getByRole("link", { name: "在此新增", exact: true }).click();
    await expect(page.getByRole("heading", { name: "新增服务器" })).toBeVisible();
    await page.getByLabel("名称", { exact: true }).fill("托盘新增服务器");
    await page.getByLabel("用户", { exact: true }).fill("deploy");
    await page.locator(".address-row select").selectOption("other");
    await page.locator(".address-row input[name='address']").fill("127.0.0.1");
    await page.getByRole("radio", { name: "暂不填写" }).check();
    await page.getByRole("button", { name: "测试连接并下一步" }).click();
    await expect(page.getByRole("heading", { name: /连接测试/ })).toBeVisible();
    await page.getByRole("link", { name: "返回网络拓扑" }).click();

    await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
    await expect(tray).toHaveAttribute("data-count", "3");
    await expect(tray.getByRole("button", { name: /托盘新增服务器/ })).toBeVisible();
  } finally {
    await ui.close();
  }
});

test("网络框在此新增保留物理与虚拟网络预选并刷新成员", async ({ page, isMobile }, testInfo) => {
  testInfo.skip(isMobile, "网络入口用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const detail = page.getByRole("complementary", { name: "拓扑详情" });

    await selectTopologyEntity(page, "topology:select-network", "家A局域网");
    await detail.getByRole("link", { name: "在此新增" }).click();
    await expect(page.getByRole("heading", { name: "新增服务器" })).toBeVisible();
    await expect(page.locator(".address-row select")).toHaveValue("家A局域网");
    await page.getByLabel("名称", { exact: true }).fill("物理入口服务器");
    await page.getByLabel("用户", { exact: true }).fill("deploy");
    await page.locator(".address-row input[name='address']").fill("192.168.1.81");
    await page.getByRole("radio", { name: "暂不填写" }).check();
    await page.getByRole("button", { name: "测试连接并下一步" }).click();
    await expect(page.getByRole("heading", { name: /连接测试/ })).toBeVisible();
    await page.getByRole("link", { name: "返回网络拓扑" }).click();
    await selectTopologyEntity(page, "topology:select-network", "家A局域网");
    await expect(detail).toContainText("物理入口服务器 · 192.168.1.81");

    await page.getByRole("button", { name: "虚拟网" }).click();
    await waitForCanvasSettled(page);
    await selectTopologyEntity(page, "topology:select-network", "虚拟网B");
    await detail.getByRole("link", { name: "在此新增" }).click();
    await expect(page.locator(".address-row select")).toHaveValue("虚拟网B");
    await page.getByLabel("名称", { exact: true }).fill("虚拟入口服务器");
    await page.getByLabel("用户", { exact: true }).fill("deploy");
    await page.locator(".address-row input[name='address']").fill("100.65.0.81");
    await page.getByRole("radio", { name: "暂不填写" }).check();
    await page.getByRole("button", { name: "测试连接并下一步" }).click();
    await expect(page.getByRole("heading", { name: /连接测试/ })).toBeVisible();
    await page.getByRole("link", { name: "返回网络拓扑" }).click();
    await page.getByRole("button", { name: "虚拟网" }).click();
    await waitForCanvasSettled(page);
    await selectTopologyEntity(page, "topology:select-network", "虚拟网B");
    await expect(detail).toContainText("虚拟入口服务器 · 100.65.0.81");
  } finally {
    await ui.close();
  }
});

test("设备详情在此新增服务器条目沿用设备并刷新角标与锚状态", async ({ page, isMobile }, testInfo) => {
  testInfo.skip(isMobile, "设备入口用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const canvas = page.locator("#topology-canvas");
    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    await detail.getByRole("link", { name: "在此设备上新增服务器条目" }).click();

    await expect(page.getByText("将新增到机器 工作站 上的另一个账号")).toBeVisible();
    await page.getByLabel("名称", { exact: true }).fill("device-detail-web");
    await page.getByLabel("用户", { exact: true }).fill("deploy");
    await page.locator(".address-row select").selectOption("other");
    await page.locator(".address-row input[name='address']").fill("127.0.0.1");
    await page.getByRole("radio", { name: "暂不填写" }).check();
    await page.getByRole("button", { name: "测试连接并下一步" }).click();
    await expect(page.getByRole("heading", { name: /连接测试/ })).toBeVisible();
    await expect(page).toHaveURL(/same_machine=true/);
    await page.getByRole("link", { name: "返回网络拓扑" }).click();

    await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
    await expect(canvas).toHaveAttribute("data-node-summary", /×3/);
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    const row = detail.locator("li").filter({ hasText: "device-detail-web" }).first();
    await expect(row).toBeVisible();
    await expect(row).toContainText(/已锚定|未锚定/);
  } finally {
    await ui.close();
  }
});

test("全部拖动设备到网络框时提示切换视图归类", async ({ page, isMobile }) => {
  test.skip(isMobile, "拖动归类用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    await page.getByRole("button", { name: "全部" }).click();
    await waitForCanvasSettled(page);

    const nas = await canvasNodeBox(page, "device", "NAS");
    const virtualNetwork = await canvasNodeBox(page, "network", "虚拟网B");
    await dragByMouse(page, nas, virtualNetwork);
    await expect(page.locator(".topology-notice")).toHaveText(
      "归类请切到局域网或虚拟网。",
    );
    await expect(page.locator("dialog.topology-dialog")).toBeHidden();
  } finally {
    await ui.close();
  }
});

test.describe("桌面触屏视口", () => {
  test.use({ hasTouch: true, isMobile: true, viewport: { width: 1280, height: 800 } });
  test("仍可编辑拓扑布局", async ({ page }) => {
    const ui = await startStandaloneUIWithTopology();
    try {
      await openTopologyPage(page, ui);
      await expect(page.locator("#topology-canvas")).toHaveAttribute("data-grabbable", "true");
      await expect(page.getByRole("button", { name: "重置布局" })).toBeVisible();
    } finally {
      await ui.close();
    }
  });
});

test("手机视口整幅查看并可从底部打开详情", async ({ page, isMobile }) => {
  test.skip(!isMobile, "手机视口用例只在手机视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const canvas = page.locator("#topology-canvas");
    await expect(canvas).toHaveAttribute("data-view", "physical");
    await expect(canvas).toHaveAttribute("data-grabbable", "false");
    await expect(canvas).not.toHaveAttribute("data-node-count", "0");
    const tray = page.getByRole("complementary", { name: "未归类设备" });
    await expect(tray).toHaveAttribute("data-draggable", "false");

    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);

    await selectTopologyEntity(page, "topology:select-device", "NAS");
    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await expect(detail).toBeVisible();
    await expect(detail).toContainText("照片与备份");
    await expect(detail).toContainText("家NAS共享");
    const viewportHeight = page.viewportSize()?.height ?? 0;
    const box = await detail.boundingBox();
    expect(box).not.toBeNull();
    expect(box!.y + box!.height).toBeGreaterThan(viewportHeight - 80);
  } finally {
    await ui.close();
  }
});

// contrastRatio 在浏览器里按 WCAG 的相对亮度公式计算文字与有效背景的
// 对比度；半透明背景先与页面背景混合。
async function contrastRatio(
  page: import("@playwright/test").Page,
  selector: string,
): Promise<number> {
  return page.evaluate((target) => {
    type rgba = [number, number, number, number];
    const parse = (value: string): rgba => {
      const match = value.match(/rgba?\(([^)]+)\)/);
      if (match === null) {
        throw new Error(`无法解析颜色：${value}`);
      }
      const parts = match[1].split(",").map((item) => Number(item.trim()));
      return [parts[0], parts[1], parts[2], parts[3] === undefined ? 1 : parts[3]];
    };
    const luminance = (color: rgba) => {
      const channel = (raw: number) => {
        const scaled = raw / 255;
        return scaled <= 0.03928 ? scaled / 12.92 : Math.pow((scaled + 0.055) / 1.055, 2.4);
      };
      return 0.2126 * channel(color[0]) + 0.7152 * channel(color[1]) + 0.0722 * channel(color[2]);
    };
    const element = document.querySelector(target)! as HTMLElement;
    let walker: HTMLElement | null = element;
    let background = "rgba(0, 0, 0, 0)";
    while (walker !== null) {
      const value = getComputedStyle(walker).backgroundColor;
      if (parse(value)[3] > 0) {
        background = value;
        break;
      }
      walker = walker.parentElement;
    }
    let backgroundColor = parse(background);
    if (backgroundColor[3] < 1) {
      const base = parse(getComputedStyle(document.body).backgroundColor);
      backgroundColor = backgroundColor.map((channelValue, index) =>
        index < 3
          ? channelValue * backgroundColor[3] + base[index] * (1 - backgroundColor[3])
          : 1,
      ) as rgba;
    }
    const foreground = luminance(parse(getComputedStyle(element).color));
    const backgroundLuminance = luminance(backgroundColor);
    const lighter = Math.max(foreground, backgroundLuminance);
    const darker = Math.min(foreground, backgroundLuminance);
    return (lighter + 0.05) / (darker + 0.05);
  }, selector);
}

test("手机深色视口下信息块可读且节点与分组标签能认出机器", async ({ page, isMobile }) => {
  test.skip(!isMobile, "手机视口用例只在手机视口运行");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.emulateMedia({ colorScheme: "dark" });
  const ui = await startClientUIWithTopology();
  try {
    await openClientUI(page, ui);
    await gotoUIPath(page, "/ui/topology/");
    await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
    const canvas = page.locator("#topology-canvas");
    await expect(canvas).not.toHaveAttribute("data-node-count", "0");

    expect(await contrastRatio(page, ".topology-probe")).toBeGreaterThanOrEqual(4.5);
    expect(await contrastRatio(page, ".topology-hint")).toBeGreaterThanOrEqual(4.5);

    const labels = await page.evaluate(() => {
      const pageEl = document.querySelector("[data-topology-page]") as any;
      const cy = pageEl.sshmgrTopology;
      const result = {
        deviceLabels: [] as string[],
        siteLabels: [] as string[],
        networkLabels: [] as string[],
        overflow: [] as string[],
      };
      cy.nodes().forEach((node: any) => {
        const label = String(node.data("label") || "");
        if (node.data("device") !== undefined) {
          result.deviceLabels.push(label);
          if (!node.hasClass("clone")) {
            const withLabels = node.renderedBoundingBox({ includeLabels: true, includeOverlays: false });
            const body = node.renderedBoundingBox({ includeLabels: false, includeOverlays: false });
            if (
              withLabels.x1 < body.x1 - 1 ||
              withLabels.x2 > body.x2 + 1 ||
              withLabels.y1 < body.y1 - 1 ||
              withLabels.y2 > body.y2 + 1
            ) {
              result.overflow.push(label.split("\n")[0]);
            }
          }
        } else if (node.data("site") !== undefined) {
          result.siteLabels.push(label);
        } else if (node.data("network") !== undefined) {
          result.networkLabels.push(label);
        }
      });
      return result;
    });

    // 节点第一行优先显示服务器条目的显示名称，第二行是主机地址；夹具的内
    // 部标识不得出现在画布上。
    expect(labels.deviceLabels.some((label) => label.split("\n")[0].includes("客户端服务器"))).toBe(true);
    expect(labels.deviceLabels.some((label) => label.includes("192.0.2.30"))).toBe(true);
    expect(labels.deviceLabels.join("\n")).not.toContain("device-server");
    expect(labels.deviceLabels.join("\n")).not.toContain("client-server");
    // 局域网的站点与网络分组框显示夹具里的地域名称。
    expect(labels.siteLabels).toContain("家A");
    expect(labels.networkLabels).toContain("家A局域网");
    // 节点文字（含换行后的多行标签）不得画出节点外框。
    expect(labels.overflow).toEqual([]);
  } finally {
    await ui.close();
  }
});

test("客户端只读查看本地快照拓扑", async ({ page }) => {
  const ui = await startClientUIWithTopology();
  try {
    await openClientUI(page, ui);
    await gotoUIPath(page, "/ui/topology/");
    await page.getByRole("heading", { name: "网络拓扑" }).waitFor();

    await expect(page.getByText("这台电脑只能查看网络；修改请到中心机的管理页面。")).toBeVisible();
    const canvas = page.locator("#topology-canvas");
    await expect(canvas).not.toHaveAttribute("data-node-count", "0");
    await expect(canvas).toHaveAttribute("data-grabbable", "false");
    await expect(page.getByRole("complementary", { name: "未归类设备" })).toHaveAttribute("data-draggable", "false");
    const summary = await canvas.getAttribute("data-node-summary");
    expect(summary).toContain("客户端服务器");
    expect(summary).not.toContain("客户端服务器设备");
    expect(summary).not.toContain("×2");

    const tray = page.getByRole("complementary", { name: "未归类设备" });
    await expect(tray).toHaveAttribute("data-count", "1");

    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await selectTopologyEntity(page, "topology:select-device", "客户端服务器设备");
    await expect(detail).toBeVisible();
    await expect(detail.getByRole("link", { name: "客户端服务器" })).toBeVisible();
    await expect(detail).toContainText("服务器条目地址");
    await expect(detail).toContainText("192.0.2.30");
    await expect(detail.getByRole("button", { name: "编辑" })).toHaveCount(0);

    const origin = page.getByLabel("从哪台机器检查能不能连通");
    await expect(origin).toBeDisabled();
    await expect(origin.locator("option")).toHaveCount(1);
  } finally {
    await ui.close();
  }
});

test("桌面端叠加探测结果、切换起点并按需触发", async ({ page, isMobile }) => {
  test.skip(isMobile, "桌面交互用例只在桌面视口运行");
  const probeServer = await startLocalProbeTarget();
  const probePort = (probeServer.address() as net.AddressInfo).port;
  const ui = await startStandaloneUIWithTopology(probePort);
  const consoleErrors: string[] = [];
  page.on("console", (message) => {
    if (message.type() === "error") {
      consoleErrors.push(message.text());
    }
  });
  try {
    await openTopologyPage(page, ui);
    await page.locator(".topology-probe > summary").click();
    const canvas = page.locator("#topology-canvas");
    await expect(canvas).toHaveAttribute("data-probe-summary", /NAS：能连 · 3 毫秒/);
    const initialSummary = await canvas.getAttribute("data-probe-summary");
    expect(initialSummary).toContain("还没查");
    expect(initialSummary).toContain("不在同一个网络");

    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await selectTopologyEntity(page, "topology:select-device", "NAS");
    await expect(detail).toContainText("连通检查（检查起点：本机 工作站）");
    await expect(detail).toContainText("家A局域网 · 192.168.1.30:22 · 能连（3 毫秒，刚刚）");
    await expect(detail).toContainText("虚拟网 · 100.64.0.30:22 · 连不上（连接超时，刚刚）");

    const origin = page.getByLabel("从哪台机器检查能不能连通");
    await origin.selectOption({ label: "gpu-1（机房机器）" });
    await expect(canvas).toHaveAttribute("data-probe-summary", /NAS：不在同一个网络/);
    await expect(detail).toContainText("候选 SSH 地址（当前起点：gpu-1（机房机器））");
    await expect(detail).toContainText("不在同一个网络，还没检查");

    await origin.selectOption({ label: "本机（工作站）" });
    await expect(canvas).toHaveAttribute("data-probe-summary", /NAS：能连 · 3 毫秒/);

    await selectTopologyEntity(page, "topology:select-device", "探测机");
    await detail.getByLabel("要检查哪台服务器").selectOption({ label: `服务器 probe-target（端口 ${probePort}）` });
    await detail.getByRole("button", { name: "检查连通" }).click();
    const status = page.getByRole("status");
    await expect(status).toContainText("检查完成", { timeout: 15_000 });
    await expect(canvas).toHaveAttribute("data-probe-summary", /探测机：能连( · \d+ 毫秒| · 不到 1 毫秒)/);
    await expect(detail).toContainText(`127.0.0.1:${probePort} · 能连（`);
    await expect(detail).toContainText(`127.0.0.2:${probePort} · 连不上（`);
    expect(consoleErrors).toEqual([]);
  } finally {
    probeServer.close();
    await ui.close();
  }
});

test("桌面端托盘拖入网络框与站点内选网新建", async ({ page, isMobile }) => {
  test.skip(isMobile, "拖动归类用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  const consoleErrors: string[] = [];
  page.on("console", (message) => {
    if (message.type() === "error") {
      consoleErrors.push(message.text());
    }
  });
  try {
    await openTopologyPage(page, ui);
    const tray = page.getByRole("complementary", { name: "未归类设备" });
    await expect(tray).toHaveAttribute("data-draggable", "true");
    const dialog = page.locator("dialog.topology-dialog");

    // 托盘设备直接拖进物理局域网框：填地址后归类。
    const oldDevice = tray.getByRole("button", { name: /old-1/ });
    const oldBox = await oldDevice.boundingBox();
    expect(oldBox).not.toBeNull();
    const networkBox = await canvasNodeBox(page, "network", "机房局域网");
    await dragByMouse(page, { x: oldBox!.x + oldBox!.width / 2, y: oldBox!.y + 10 }, networkBox);
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("old-1");
    await expect(dialog).toContainText("机房局域网");
    await dialog.locator('input[name="address"]').fill("10.0.0.21");
    await dialog.getByRole("button", { name: "加入网络" }).click();
    await expect(dialog).not.toBeVisible();
    await expect(tray).toHaveAttribute("data-count", "1");
    await selectTopologyEntity(page, "topology:select-network", "机房局域网");
    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await expect(detail).toContainText("old-1 · 10.0.0.21");
    await page.waitForTimeout(400);

    // 托盘设备拖到站点区域但不在网络框：选新建物理局域网。
    const laptop = tray.getByRole("button", { name: /笔记本/ });
    const laptopBox = await laptop.boundingBox();
    expect(laptopBox).not.toBeNull();
    const dropPoint = await pointInSiteOutsideNetworks(page, "机房");
    await dragByMouse(page, { x: laptopBox!.x + laptopBox!.width / 2, y: laptopBox!.y + 10 }, dropPoint);
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("笔记本");
    await expect(dialog).toContainText("机房");
    await dialog.getByRole("radio", { name: /新建物理局域网/ }).check();
    await dialog.locator(".new-network-name input").fill("新机房局域网");
    await dialog.locator('input[name="address"]').fill("10.1.0.9");
    await dialog.getByRole("button", { name: "保存归类" }).click();
    await expect(dialog).not.toBeVisible();
    await expect(tray).toHaveAttribute("data-count", "0");
    await expect(tray.getByText("全部设备都已归入局域网。")).toBeVisible();
    await selectTopologyEntity(page, "topology:select-site", "机房");
    await expect(detail).toContainText("新机房局域网");
    expect(consoleErrors).toEqual([]);
  } finally {
    await ui.close();
  }
});

test("物理局域网之间拖动可选择移动或同时加入", async ({ page, isMobile }) => {
  test.skip(isMobile, "拖动归类用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const dialog = page.locator("dialog.topology-dialog");
    const detail = page.getByRole("complementary", { name: "拓扑详情" });

    // 先选「移动」：原网络成员删除，目标网络登记新地址。
    let deviceBox = await canvasNodeBox(page, "device", "工作站");
    let target = await canvasNodeBox(page, "network", "机房局域网");
    await dragByMouse(page, deviceBox, target);
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("归类方式");
    await dialog.getByRole("radio", { name: /移动/ }).check();
    await dialog.locator('input[name="address"]').fill("10.0.0.20");
    await dialog.getByRole("button", { name: "保存归类" }).click();
    await expect(dialog).not.toBeVisible();
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    await expectMembershipRow(detail, "机房局域网", "10.0.0.20");
    await expectNoMembershipRow(detail, "家A局域网");
    await page.waitForTimeout(400);

    // 再选「同时加入」：保留原成员并新增目标网络地址。
    deviceBox = await canvasNodeBox(page, "device", "工作站");
    target = await canvasNodeBox(page, "network", "家A局域网");
    await dragByMouse(page, deviceBox, target);
    await expect(dialog).toBeVisible();
    await dialog.getByRole("radio", { name: /同时加入/ }).check();
    await dialog.locator('input[name="address"]').fill("192.168.1.29");
    await dialog.getByRole("button", { name: "保存归类" }).click();
    await expect(dialog).not.toBeVisible();
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    await expectMembershipRow(detail, "家A局域网", "192.168.1.29");
    await expectMembershipRow(detail, "机房局域网", "10.0.0.20");
  } finally {
    await ui.close();
  }
});

test("拖回托盘先确认且取消保留原状态", async ({ page, isMobile }) => {
  test.skip(isMobile, "拖动归类用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const tray = page.getByRole("complementary", { name: "未归类设备" });
    const dialog = page.locator("dialog.topology-dialog");
    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    const trayDropPoint = async () => {
      // 详情面板开合会改变托盘位置，每次拖动前重新读取。
      const box = await tray.boundingBox();
      expect(box).not.toBeNull();
      return { x: box!.x + box!.width / 2, y: box!.y + 40 };
    };

    const deviceBox = await canvasNodeBox(page, "device", "工作站");
    await dragByMouse(page, deviceBox, await trayDropPoint());
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("工作站");
    await expect(dialog).toContainText("家A局域网 · 192.168.1.20");
    await dialog.getByRole("button", { name: "取消" }).click();
    await expect(dialog).not.toBeVisible();
    await expect(tray).toHaveAttribute("data-count", "2");
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    await expectMembershipRow(detail, "家A局域网", "192.168.1.20");
    await page.waitForTimeout(400);

    const deviceAgain = await canvasNodeBox(page, "device", "工作站");
    await dragByMouse(page, deviceAgain, await trayDropPoint());
    await expect(dialog).toBeVisible();
    await dialog.getByRole("button", { name: "确认移回" }).click();
    await expect(dialog).not.toBeVisible();
    await expect(tray).toHaveAttribute("data-count", "3");
    await expect(tray.getByRole("button", { name: /工作站/ })).toBeVisible();
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    await expectNoMembershipRow(detail, "家A局域网");
    await expectMembershipRow(detail, "虚拟网", "100.64.0.20");
  } finally {
    await ui.close();
  }
});

test("虚拟网拖动加入与退出虚拟局域网", async ({ page, isMobile }) => {
  test.skip(isMobile, "拖动归类用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    await page.getByRole("button", { name: "虚拟网" }).click();
    const dialog = page.locator("dialog.topology-dialog");
    const detail = page.getByRole("complementary", { name: "拓扑详情" });

    // 等待视图切换动画结束，再读取设备与目标分组框的坐标。
    await waitForCanvasSettled(page);

    // 拖出虚拟局域网框等于退出，需先确认。
    const nasBox = await canvasNodeBox(page, "device", "NAS");
    const empty = await emptyCanvasPoint(page);
    await dragByMouse(page, nasBox, empty);
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("NAS");
    await expect(dialog).toContainText("虚拟网");
    await dialog.getByRole("button", { name: "确认退出" }).click();
    await expect(dialog).not.toBeVisible();
    await selectTopologyEntity(page, "topology:select-device", "NAS");
    await expectNoMembershipRow(detail, "虚拟网");
    await expectMembershipRow(detail, "家A局域网", "192.168.1.30");
    await page.waitForTimeout(400);

    // 拖入另一个虚拟局域网框等于加入，填地址后生效。
    const nasAgain = await canvasNodeBox(page, "device", "NAS");
    const target = await canvasNodeBox(page, "network", "虚拟网B");
    await dragByMouse(page, nasAgain, target);
    await expect(dialog).toBeVisible();
    await dialog.locator('input[name="address"]').fill("100.65.0.30");
    await dialog.getByRole("button", { name: "加入网络" }).click();
    await expect(dialog).not.toBeVisible();
    await selectTopologyEntity(page, "topology:select-device", "NAS");
    await expectMembershipRow(detail, "虚拟网B", "100.65.0.30");
  } finally {
    await ui.close();
  }
});

test("设备详情面板编辑网络成员地址、加入与退出", async ({ page, isMobile }) => {
  test.skip(isMobile, "拖动归类用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await selectTopologyEntity(page, "topology:select-device", "工作站");
    await expectMembershipRow(detail, "家A局域网", "192.168.1.20");

    // 改地址。
    const homeRow = detail.locator(".detail-member-form", { hasText: "家A局域网" });
    await homeRow.locator('input[name="address"]').fill("192.168.1.25");
    await homeRow.getByRole("button", { name: "保存地址" }).click();
    await expectMembershipRow(detail, "家A局域网", "192.168.1.25");
    await page.waitForTimeout(400);

    // 增加网络成员。
    const addForm = detail.locator(".detail-member-add");
    await addForm.locator("select[name=\"network\"]").selectOption({ label: "机房局域网（物理局域网）" });
    await addForm.locator('input[name="address"]').fill("10.0.0.28");
    await addForm.getByRole("button", { name: "加入网络" }).click();
    await expectMembershipRow(detail, "机房局域网", "10.0.0.28");
    await page.waitForTimeout(400);

    // 退出网络成员。
    const virtualB = detail.locator(".detail-member-form", { hasText: "虚拟网B" });
    await virtualB.getByRole("button", { name: "退出" }).click();
    const dialog = page.locator("dialog.topology-dialog");
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("虚拟网B");
    await dialog.getByRole("button", { name: "确认退出" }).click();
    await expect(dialog).not.toBeVisible();
    await expectNoMembershipRow(detail, "虚拟网B");
    await expectMembershipRow(detail, "虚拟网", "100.64.0.20");
  } finally {
    await ui.close();
  }
});

type TopologyIdentifiers = {
  devices: Record<string, string>;
  sites: Record<string, string>;
  networks: Record<string, string>;
};

async function topologyIdentifiers(
  page: import("@playwright/test").Page,
): Promise<TopologyIdentifiers> {
  return page.evaluate(async () => {
    const response = await fetch("/ui/api/topology", {
      headers: { Accept: "application/json" },
      credentials: "same-origin",
    });
    if (!response.ok) {
      throw new Error(`读取拓扑数据失败（${response.status}）。`);
    }
    const data = await response.json();
    const devices: Record<string, string> = {};
    const sites: Record<string, string> = {};
    const networks: Record<string, string> = {};
    data.devices.forEach((device: { name: string; id: string }) => {
      devices[device.name] = device.id;
    });
    data.sites.forEach((site: { name: string; id: string }) => {
      sites[site.name] = site.id;
    });
    data.networks.forEach((network: { name: string; id: string }) => {
      networks[network.name] = network.id;
    });
    return { devices, sites, networks };
  });
}

async function moveTopologyEntity(
  page: import("@playwright/test").Page,
  entityType: string,
  entityID: string,
  x: number,
  y: number,
): Promise<void> {
  await page.evaluate(
    ({ type, id, targetX, targetY }) => {
      document
        .querySelector("[data-topology-page]")
        ?.dispatchEvent(
          new CustomEvent("topology:move", {
            detail: { entity_type: type, entity_id: id, x: targetX, y: targetY },
            bubbles: true,
          }),
        );
    },
    { type: entityType, id: entityID, targetX: x, targetY: y },
  );
}

async function waitForCanvasSettled(
  page: import("@playwright/test").Page,
): Promise<void> {
  await expect(page.locator("#topology-canvas")).toHaveAttribute("data-transition", "idle");
}

async function currentCanvasLayout(
  page: import("@playwright/test").Page,
): Promise<{
  view: string;
  devices: { device_id: string; x: number; y: number }[];
  containers: { entity_type: string; entity_id: string; x: number; y: number }[];
}> {
  const raw = await page.locator("#topology-canvas").getAttribute("data-layout-json");
  expect(raw).not.toBeNull();
  return JSON.parse(raw!);
}

test("桌面端布局按视图保存、刷新后保持并可重置", async ({ page, isMobile }) => {
  test.skip(isMobile, "桌面交互用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const canvas = page.locator("#topology-canvas");
    const status = page.locator("[data-topology-status]");
    const ids = await topologyIdentifiers(page);
    await waitForCanvasSettled(page);

    await moveTopologyEntity(page, "device", ids.devices["工作站"], 333, 444);
    await expect(status).toHaveText("布局已保存。");
    let layout = await currentCanvasLayout(page);
    let moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved).toMatchObject({ x: 333, y: 444 });

    // 站点区域整体移动后同样保存；坐标记录的是区域框的中心，区域内设备
    // 的坐标也随这次整体移动更新。
    await moveTopologyEntity(page, "site", ids.sites["家A"], 2600, 1800);
    await expect(status).toHaveText("布局已保存。");
    layout = await currentCanvasLayout(page);
    const siteCoordinate = layout.containers.find(
      (item) => item.entity_type === "site" && item.entity_id === ids.sites["家A"],
    );
    expect(siteCoordinate).toBeDefined();
    expect(Math.abs(siteCoordinate!.x - 2600)).toBeLessThanOrEqual(2);
    expect(Math.abs(siteCoordinate!.y - 1800)).toBeLessThanOrEqual(2);
    moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved).toBeDefined();
    expect(moved!.x).toBeGreaterThan(2500);
    const physicalAfterSiteMove = { x: moved!.x, y: moved!.y };

    // 另一个视图独立保存；切回局域网后仍是局域网保存的坐标。
    await page.getByRole("button", { name: "虚拟网" }).click();
    await expect(canvas).toHaveAttribute("data-view", "virtual");
    await waitForCanvasSettled(page);
    await moveTopologyEntity(page, "device", ids.devices["工作站"], 555, 666);
    await expect(status).toHaveText("布局已保存。");
    layout = await currentCanvasLayout(page);
    expect(layout.view).toBe("virtual");
    moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved).toMatchObject({ x: 555, y: 666 });

    await page.getByRole("button", { name: "局域网" }).click();
    await expect(canvas).toHaveAttribute("data-view", "physical");
    await waitForCanvasSettled(page);
    layout = await currentCanvasLayout(page);
    moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved).toMatchObject(physicalAfterSiteMove);

    // 刷新页面后保存的布局仍然生效。
    await page.reload();
    await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
    await expect(canvas).toHaveAttribute("data-layout-json", /.+/);
    await waitForCanvasSettled(page);
    layout = await currentCanvasLayout(page);
    moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved).toMatchObject(physicalAfterSiteMove);

    // 重置需要确认；确认后局域网回到自动排布，虚拟网坐标不受影响。
    page.once("dialog", (dialog) => {
      void dialog.accept();
    });
    await page.getByRole("button", { name: "重置布局" }).click();
    await expect(status).toHaveText("布局已重置。");
    await waitForCanvasSettled(page);
    layout = await currentCanvasLayout(page);
    moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved).toBeDefined();
    expect(moved!).not.toMatchObject(physicalAfterSiteMove);

    await page.reload();
    await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
    await expect(canvas).toHaveAttribute("data-layout-json", /.+/);
    await waitForCanvasSettled(page);
    layout = await currentCanvasLayout(page);
    moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved!).not.toMatchObject(physicalAfterSiteMove);

    await page.getByRole("button", { name: "虚拟网" }).click();
    await expect(canvas).toHaveAttribute("data-view", "virtual");
    await waitForCanvasSettled(page);
    layout = await currentCanvasLayout(page);
    moved = layout.devices.find((item) => item.device_id === ids.devices["工作站"]);
    expect(moved).toMatchObject({ x: 555, y: 666 });
  } finally {
    await ui.close();
  }
});

test("站点区域或网络分组框区域明显重叠时提示并还原本次移动", async ({ page, isMobile }) => {
  test.skip(isMobile, "桌面交互用例只在桌面视口运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openTopologyPage(page, ui);
    const status = page.locator("[data-topology-status]");
    const ids = await topologyIdentifiers(page);

    await page.getByRole("button", { name: "虚拟网" }).click();
    await expect(page.locator("#topology-canvas")).toHaveAttribute("data-view", "virtual");
    await waitForCanvasSettled(page);
    const layoutBefore = await currentCanvasLayout(page);
    const target = layoutBefore.containers.find(
      (item) => item.entity_type === "site" && item.entity_id === ids.sites["机房"],
    );
    expect(target).toBeDefined();

    await moveTopologyEntity(page, "site", ids.sites["家A"], target!.x, target!.y);
    await expect(status).toHaveText("区域与其他区域明显重叠，已还原本次移动。");
    await waitForCanvasSettled(page);
    const layoutAfter = await currentCanvasLayout(page);
    const restored = layoutAfter.containers.find(
      (item) => item.entity_type === "site" && item.entity_id === ids.sites["家A"],
    );
    const before = layoutBefore.containers.find(
      (item) => item.entity_type === "site" && item.entity_id === ids.sites["家A"],
    );
    expect(restored).toMatchObject({ x: before!.x, y: before!.y });
  } finally {
    await ui.close();
  }
});

test("客户端与手机没有布局保存入口", async ({ page, isMobile }) => {
  const ui = isMobile ? await startStandaloneUIWithTopology() : await startClientUIWithTopology();
  try {
    if (isMobile) {
      await openTopologyPage(page, ui);
    } else {
      await openClientUI(page, ui);
      await gotoUIPath(page, "/ui/topology/");
      await page.getByRole("heading", { name: "网络拓扑" }).waitFor();
    }
    const canvas = page.locator("#topology-canvas");
    await expect(canvas).toHaveAttribute("data-grabbable", "false");
    await expect(page.getByRole("button", { name: "重置布局" })).toBeHidden();
    const tray = page.getByRole("complementary", { name: "未归类设备" });
    await expect(tray.getByRole("link", { name: "新增", exact: true })).toBeHidden();
    const detail = page.getByRole("complementary", { name: "拓扑详情" });
    await selectTopologyEntity(page, "topology:select-device", isMobile ? "NAS" : "客户端服务器设备");
    await expect(detail.getByRole("link", { name: "在此设备上新增服务器条目" })).toBeHidden();
    await selectTopologyEntity(page, "topology:select-network", "家A局域网");
    await expect(detail.getByRole("link", { name: "在此新增" })).toBeHidden();

    const saveStatus = await page.evaluate(async () => {
      const meta = document.querySelector('meta[name="csrf-token"]');
      const token = meta === null ? "" : meta.getAttribute("content") ?? "";
      const response = await fetch("/ui/api/topology/layout", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": token },
        credentials: "same-origin",
        body: JSON.stringify({ view: "physical", devices: [], containers: [] }),
      });
      return response.status;
    });
    if (!isMobile) {
      // 客户端角色不注册布局写路由；手机用例只验证界面入口不可用。
      expect(saveStatus).toBe(404);
    }
    if (isMobile) {
      await gotoUIPath(page, "/ui/servers/");
      await page.getByRole("heading", { name: "服务器" }).waitFor();
      await expect(page.getByRole("link", { name: "添加服务器" })).toBeVisible();
    }
  } finally {
    await ui.close();
  }
});
