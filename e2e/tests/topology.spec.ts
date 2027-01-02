import { expect, gotoUIPath, test } from "../helpers";
import * as net from "node:net";
import { mkdtempSync } from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import {
  openClientUI,
  startStandaloneUIWithEnvironment,
  startStandaloneUIWithTopology,
  startFreshOrganizeUI,
  startClientUIWithTopology,
  startTestSSHServer,
} from "../helpers";

async function openMachineMap(
  page: import("@playwright/test").Page,
  ui: { startupURL: string },
): Promise<void> {
  await page.goto(ui.startupURL);
  await page.getByRole("heading", { name: "主页", exact: true }).waitFor();
  await gotoUIPath(page, "/ui/topology/");
  await page.getByRole("heading", { name: "机器地图", exact: true }).waitFor();
}

async function startLocalProbeTarget(): Promise<net.Server> {
  const server = net.createServer((socket) => socket.end());
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  return server;
}

test("机器地图按地点与局域网分组渲染，页面不出现「拓扑」", async ({ page }) => {
  const ui = await startStandaloneUIWithTopology();
  try {
    await openMachineMap(page, ui);
    await expect(page.getByRole("heading", { name: "两台机器怎么连" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "按地点看" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "虚拟局域网", exact: true })).toBeVisible();

    const homeSite = page.locator(".map-site", { hasText: "家A" }).first();
    await expect(homeSite.getByRole("heading", { name: "家A局域网" })).toBeVisible();
    await expect(homeSite.getByText("工作站").first()).toBeVisible();
    await expect(homeSite.locator(".map-machine", { hasText: "工作站" }).locator(".map-tag-self")).toHaveText("本机");
    await expect(homeSite.locator(".map-machine", { hasText: "NAS" }).locator(".map-tag-share")).toHaveText("提供共享");
    await expect(homeSite.getByRole("heading", { name: "机房局域网" })).toHaveCount(0);

    const machineRoom = page.locator(".map-site", { hasText: "机房" }).first();
    await expect(machineRoom.getByRole("heading", { name: "机房局域网" })).toBeVisible();
    await expect(machineRoom.getByText("机房机器")).toBeVisible();

    await expect(page.locator(".map-virtual .map-chips", { hasText: "笔记本" })).toBeVisible();
    await expect(page.getByText("还没发现能直接连到别的局域网").first()).toBeVisible();
    await expect(page.locator(".map-manage").getByRole("link", { name: "手动管理地点和网络" })).toBeVisible();
    expect(await page.locator("main").textContent()).not.toContain("拓扑");
  } finally {
    await ui.close();
  }
});

test("机器地图空状态引导先自动整理", async ({ page }) => {
  const ui = await startStandaloneUIWithEnvironment({});
  try {
    await openMachineMap(page, ui);
    await expect(page.getByText("还没有登记网络。点自动整理，程序会登录每台服务器读出地址并帮你分好。")).toBeVisible();
    await expect(page.getByRole("button", { name: "自动整理" }).first()).toBeVisible();
  } finally {
    await ui.close();
  }
});

test("两台机器怎么连：实测本机到本地端口并给出结论", async ({ page }) => {
  const server = await startLocalProbeTarget();
  const address = server.address() as net.AddressInfo;
  const ui = await startStandaloneUIWithTopology(address.port);
  try {
    await openMachineMap(page, ui);
    await page.getByLabel("从").selectOption("self");
    await page.getByLabel("到").selectOption("探测机");
    await page.waitForURL(/to=/);
    await page.getByRole("heading", { name: "机器地图", exact: true }).waitFor();
    await page.getByRole("button", { name: "测一下" }).click();

    await expect(page.locator(".map-verdict")).toContainText("能直接连。走局域网「家A局域网」最快");
    const recommended = page.locator(".map-result li.best");
    await expect(recommended.locator(".map-line-name")).toContainText("局域网 · 家A局域网");
    await expect(recommended).toContainText("毫秒");
    await expect(recommended.getByText("推荐")).toBeVisible();
    const virtual = page.locator(".map-result li", { hasText: "虚拟局域网 · 虚拟网" });
    await expect(virtual).toContainText("连不上");
    await expect(page.locator(".map-foot")).toContainText("比较的是建立连接要多久，不是下载速度。刚刚测的。");

    // 有历史时重新打开页面直接显示上次结果与时间。
    await gotoUIPath(page, "/ui/topology/?from=self&to=探测机");
    await expect(page.locator(".map-verdict")).toContainText("能直接连。");
    await expect(page.locator(".map-foot")).toContainText("测的。");
  } finally {
    await ui.close();
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});

test("自动整理：识别、勾选建议并写回机器地图", async ({ page }) => {
  const keyPath = path.join(mkdtempSync(path.join(os.tmpdir(), "sshmgr-organize-")), "organize-key.pem");
  const sshd = await startTestSSHServer(keyPath, {
    extraEnvironment: {
      SSHMGR_E2E_TEST_SSHD_NET_OUTPUT: [
        "SSHMGR-NET ip-addr begin",
        "2: eth0    inet 192.168.77.5/24 brd 192.168.77.255 scope global dynamic eth0\\       valid_lft forever preferred_lft forever",
        "SSHMGR-NET ip-addr end",
        "SSHMGR-NET ip-route begin",
        "default via 192.168.77.1 dev eth0",
        "SSHMGR-NET ip-route end",
        "SSHMGR-NET ip-neigh begin",
        "192.168.77.1 dev eth0 lladdr 02:11:22:33:44:55 REACHABLE",
        "SSHMGR-NET ip-neigh end",
      ].join("\n"),
    },
  });
  const address = sshd.address.split(":");
  const port = Number(address[1]);
  const ui = await startStandaloneUIWithTopology(undefined, undefined, undefined, {
    SSHMGR_E2E_ORGANIZE_PORT: String(port),
    SSHMGR_E2E_ORGANIZE_KEY_PATH: keyPath,
  });
  try {
    await openMachineMap(page, ui);
    await page.getByRole("button", { name: "自动整理" }).click();
    await expect(page.getByRole("heading", { name: "自动整理进度" })).toBeVisible();
    await expect(page.locator(".map-progress")).toContainText(/已完成 \d+\/\d+ 台/);

    const resultLink = page.getByRole("link", { name: "查看整理结果" });
    await expect(resultLink).toBeVisible({ timeout: 45_000 });
    await resultLink.click();
    await expect(page.getByRole("heading", { name: "自动整理结果" })).toBeVisible();
    await expect(page.locator(".map-summary")).toContainText(/看了 \d+ 台机器，连上 \d+ 台。/);

    const uncertain = page.locator(".map-uncertain");
    await expect(uncertain.locator("summary").first()).toContainText(/还有 \d+ 条拿不准，默认不登记/);
    await uncertain.locator("summary").first().click();
    const createRow = page
      .locator(".map-suggestion-item")
      .filter({ hasText: "新建物理局域网" })
      .filter({ hasText: "192.168.77.0/24" });
    await expect(createRow).toHaveCount(1);
    const memberRow = page
      .locator(".map-suggestion-item", { hasText: "192.168.77.5" });
    await expect(memberRow).toHaveCount(1);

    const applyButton = page.locator(".map-apply-button").first();
    const buttonBefore = await applyButton.textContent();
    // 只勾选新局域网与它的成员，避免把本机环境里的其他默认建议一并写入。
    await page.evaluate(() => {
      document
        .querySelectorAll<HTMLInputElement>('input[name="suggestion"]')
        .forEach((input) => {
          input.checked = false;
        });
    });
    await createRow.locator('input[name="suggestion"]').check();
    // 勾选新建网络后成员建议跟随勾选；按钮数字随勾选变化。
    const memberInput = memberRow.locator('input[name="suggestion"]');
    await expect(memberInput).toBeChecked();
    await expect(applyButton).toHaveText("登记勾选的 2 条");
    expect(await applyButton.textContent()).not.toEqual(buttonBefore);
    await applyButton.click();

    await page.getByRole("heading", { name: "机器地图", exact: true }).waitFor();
    await expect(page.locator(".form-success")).toContainText(/已登记 \d+ 条。/);
    const organized = page.locator(".map-machine", { hasText: "整理机" });
    await expect(organized).toContainText("192.168.77.5");
    await expect(page.locator(".map-lan", { hasText: "整理机" }).first()).toBeVisible();
  } finally {
    await ui.close();
    await sshd.close();
  }
});

test("自动整理登记失败留在结果页并保留勾选", async ({ page }) => {
  const keyPath = path.join(mkdtempSync(path.join(os.tmpdir(), "sshmgr-organize-conflict-")), "organize-key.pem");
  const sshd = await startTestSSHServer(keyPath, {
    extraEnvironment: {
      SSHMGR_E2E_TEST_SSHD_NET_OUTPUT: [
        "SSHMGR-NET ip-addr begin",
        "2: eth0    inet 192.168.77.5/24 brd 192.168.77.255 scope global dynamic eth0\\       valid_lft forever preferred_lft forever",
        "SSHMGR-NET ip-addr end",
        "SSHMGR-NET ip-route begin",
        "default via 192.168.77.1 dev eth0",
        "SSHMGR-NET ip-route end",
        "SSHMGR-NET ip-neigh begin",
        "192.168.77.1 dev eth0 lladdr 02:11:22:33:44:55 REACHABLE",
        "SSHMGR-NET ip-neigh end",
      ].join("\n"),
    },
  });
  const address = sshd.address.split(":");
  const port = Number(address[1]);
  const ui = await startStandaloneUIWithTopology(undefined, undefined, undefined, {
    SSHMGR_E2E_ORGANIZE_PORT: String(port),
    SSHMGR_E2E_ORGANIZE_KEY_PATH: keyPath,
    SSHMGR_E2E_ORGANIZE_CONFLICT: "1",
  });
  try {
    await openMachineMap(page, ui);
    await page.getByRole("button", { name: "自动整理" }).click();
    const resultLink = page.getByRole("link", { name: "查看整理结果" });
    await expect(resultLink).toBeVisible({ timeout: 45_000 });
    await resultLink.click();
    await expect(page.getByRole("heading", { name: "自动整理结果" })).toBeVisible();

    const conflictItem = page.locator(".map-suggestion-item", {
      hasText: "局域网：整理测试局域网，192.168.77.5",
    });
    await expect(conflictItem).toHaveCount(1);
    await expect(conflictItem.locator('input[name="suggestion"]')).toBeChecked();
    await page.locator(".map-apply-button").first().click();

    const errorBox = page.locator(".map-apply-error");
    await expect(errorBox).toContainText("一条都没有登记");
    await expect(errorBox).toContainText("已经登记给设备「占位机」了");
    await expect(errorBox).toContainText("取消这一条");
    await expect(page.getByRole("heading", { name: "自动整理结果" })).toBeVisible();
    await expect(conflictItem.locator('input[name="suggestion"]')).toBeChecked();
  } finally {
    await ui.close();
    await sshd.close();
  }
});

test("自动整理结果页显示互通实测理由", async ({ page }) => {
  const keyPath = path.join(mkdtempSync(path.join(os.tmpdir(), "sshmgr-organize-link-")), "organize-key.pem");
  const sshd = await startTestSSHServer(keyPath, {
    extraEnvironment: {
      SSHMGR_E2E_TEST_SSHD_PROBE_OK: "1",
      SSHMGR_E2E_TEST_SSHD_NET_OUTPUT: [
        "SSHMGR-NET ip-addr begin",
        "2: eth0    inet 192.168.77.5/24 brd 192.168.77.255 scope global dynamic eth0\\       valid_lft forever preferred_lft forever",
        "SSHMGR-NET ip-addr end",
        "SSHMGR-NET ip-route begin",
        "default via 192.168.77.1 dev eth0",
        "SSHMGR-NET ip-route end",
        "SSHMGR-NET ip-neigh begin",
        "192.168.77.1 dev eth0 lladdr 02:11:22:33:44:55 REACHABLE",
        "SSHMGR-NET ip-neigh end",
      ].join("\n"),
    },
  });
  const address = sshd.address.split(":");
  const port = Number(address[1]);
  const ui = await startStandaloneUIWithTopology(undefined, undefined, undefined, {
    SSHMGR_E2E_ORGANIZE_PORT: String(port),
    SSHMGR_E2E_ORGANIZE_KEY_PATH: keyPath,
    SSHMGR_E2E_ORGANIZE_LINK: "1",
  });
  try {
    await openMachineMap(page, ui);
    await page.getByRole("button", { name: "自动整理" }).click();
    const resultLink = page.getByRole("link", { name: "查看整理结果" });
    await expect(resultLink).toBeVisible({ timeout: 45_000 });
    await resultLink.click();
    await expect(page.getByRole("heading", { name: "自动整理结果" })).toBeVisible();

    const linkGroup = page.locator(".map-checked-section .map-link-group", {
      hasText: "局域网之间能直接连",
    });
    await expect(linkGroup).toBeVisible();
    const linkTarget = linkGroup.locator(".map-link-target", {
      hasText: "机房局域网",
    });
    await expect(linkTarget).toContainText("实测从「整理机」连到「机房机器」");
    await expect(linkTarget).toContainText("毫秒");
  } finally {
    await ui.close();
    await sshd.close();
  }
});

test("自动整理进度页可以取消", async ({ page }) => {
  const ui = await startStandaloneUIWithTopology();
  try {
    await openMachineMap(page, ui);
    await page.getByRole("button", { name: "自动整理" }).click();
    await expect(page.getByRole("heading", { name: "自动整理进度" })).toBeVisible();
    await page.getByRole("button", { name: "取消整理" }).click();
    await expect(page.getByText("整理已取消。", { exact: true })).toBeVisible({ timeout: 30_000 });
    await expect(page.getByRole("button", { name: "取消整理" })).toHaveCount(0);
  } finally {
    await ui.close();
  }
});

test("全新数据点一次自动整理后，地图出现本机、可以以本机为起点测一下", async ({ page }) => {
  const { addresses, prefix, gateway } = freshOrganizeServerAddresses();
  const keyDirectory = mkdtempSync(path.join(os.tmpdir(), "sshmgr-fresh-organize-"));
  const sshds: Awaited<ReturnType<typeof startTestSSHServer>>[] = [];
  try {
    for (let index = 0; index < 4; index++) {
      const keyPath = path.join(keyDirectory, `fresh-${index}.pem`);
      const address = addresses[index];
      sshds.push(await startTestSSHServer(keyPath, {
        extraEnvironment: {
          SSHMGR_E2E_TEST_SSHD_NET_OUTPUT: [
            "SSHMGR-NET ip-addr begin",
            `2: eth0    inet ${address}/${prefix} scope global eth0`,
            "SSHMGR-NET ip-addr end",
            "SSHMGR-NET ip-route begin",
            `default via ${gateway} dev eth0`,
            "SSHMGR-NET ip-route end",
          ].join("\n"),
        },
      }));
    }
    const ports = sshds.map((server) => Number(server.address.split(":")[1]));
    const ui = await startFreshOrganizeUI(ports, sshds.map((server) => server.privateKeyPath));
    try {
      await openMachineMap(page, ui);
      await page.getByRole("button", { name: "自动整理" }).first().click();
      const resultLink = page.getByRole("link", { name: "查看整理结果" });
      await expect(resultLink).toBeVisible({ timeout: 45_000 });
      await resultLink.click();
      await expect(page.getByRole("heading", { name: "自动整理结果" })).toBeVisible();
      const placeInput = page.getByLabel("这是哪里？").first();
      await expect(placeInput).toBeVisible();
      await expect(placeInput).toHaveValue("默认地点");
      await placeInput.fill("办公室");
      const overflow = await page.evaluate(
        () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
      );
      expect(overflow).toBeLessThanOrEqual(2);
      await page.locator(".map-apply-button").first().click();
      await page.getByRole("heading", { name: "机器地图", exact: true }).waitFor();

      await expect(page.getByRole("heading", { name: "办公室", exact: true })).toBeVisible();
      await expect(page.getByRole("heading", { name: "办公室的局域网", exact: true })).toBeVisible();
      await expect(page.locator(".map-tag-self")).toHaveText("本机");
      await page.getByLabel("从").selectOption("self");
      await page.getByLabel("到").selectOption("机器 1");
      await page.waitForURL(/to=/);
      await page.getByRole("heading", { name: "机器地图", exact: true }).waitFor();
      await page.getByRole("button", { name: "测一下" }).click();
      await expect(page.locator(".map-result")).toBeVisible({ timeout: 30_000 });
    } finally {
      await ui.close();
    }
  } finally {
    for (const server of sshds) {
      await server.close();
    }
  }
});

test("登记里没有线路时测一下显示结论", async ({ page }) => {
  const ui = await startStandaloneUIWithTopology();
  try {
    await openMachineMap(page, ui);
    await page.getByLabel("从").selectOption("self");
    await page.getByLabel("到").selectOption("机房机器");
    await page.waitForURL(/to=/);
    await page.getByRole("heading", { name: "机器地图", exact: true }).waitFor();
    await page.getByRole("button", { name: "测一下" }).click();

    await expect(page.locator(".map-verdict")).toContainText(
      "登记里没有能从「工作站」直接连到「机房机器」的线路。",
    );
    await expect(page.locator(".map-verdict-reason")).toContainText(
      "如果它们其实能连，点「自动整理」重新检查；如果不在一个地方，给两边装上同一个虚拟局域网软件（例如 Tailscale 或 NetBird）。",
    );
    await expect(page.locator(".map-foot")).toContainText("刚刚测的。");
  } finally {
    await ui.close();
  }
});

// freshOrganizeServerAddresses 取本机一个非环回 IPv4 局域网，算出同网段
// 的 4 个服务器地址，让「全新数据」自动整理后本机与服务器落在同一个
// 局域网里，可以从本机起点测线路。
function freshOrganizeServerAddresses(): { addresses: string[]; prefix: number; gateway: string } {
  for (const entries of Object.values(os.networkInterfaces())) {
    for (const entry of entries ?? []) {
      if (entry.family !== "IPv4" || entry.internal) {
        continue;
      }
      const ipParts = entry.address.split(".").map(Number);
      const maskParts = entry.netmask.split(".").map(Number);
      if (ipParts.length !== 4 || maskParts.length !== 4) {
        continue;
      }
      const ipNumber = (((ipParts[0] << 24) | (ipParts[1] << 16) | (ipParts[2] << 8) | ipParts[3]) >>> 0);
      const maskNumber = (((maskParts[0] << 24) | (maskParts[1] << 16) | (maskParts[2] << 8) | maskParts[3]) >>> 0);
      const prefix = maskParts.reduce(
        (sum, part) => sum + ((part >>> 0).toString(2).match(/1/g)?.length ?? 0),
        0,
      );
      const size = 2 ** (32 - prefix);
      if (size < 128) {
        continue;
      }
      const network = (ipNumber & maskNumber) >>> 0;
      const localHost = ipNumber - network;
      const addresses: string[] = [];
      for (let offset = 20; addresses.length < 4 && offset < size - 1; offset++) {
        if (offset === localHost) {
          continue;
        }
        const value = (network + offset) >>> 0;
        addresses.push(
          [value >>> 24, (value >>> 16) & 255, (value >>> 8) & 255, value & 255].join("."),
        );
      }
      if (addresses.length === 4) {
        const gatewayValue = (network + 1) >>> 0;
        const gateway = [
          gatewayValue >>> 24, (gatewayValue >>> 16) & 255,
          (gatewayValue >>> 8) & 255, gatewayValue & 255,
        ].join(".");
        return { addresses, prefix, gateway };
      }
    }
  }
  throw new Error("找不到可用的本机局域网来准备全新自动整理数据");
}

test("390 像素宽机器地图没有横向滚动", async ({ page, isMobile }) => {
  test.skip(!isMobile, "手机视口用例只在手机项目运行");
  const ui = await startStandaloneUIWithTopology();
  try {
    await openMachineMap(page, ui);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
    expect(overflow).toBeLessThanOrEqual(2);
    await expect(page.locator(".map-machine a").first()).toBeVisible();
  } finally {
    await ui.close();
  }
});

test("电脑实例的机器地图只读且固定本机起点", async ({ page }) => {
  const ui = await startClientUIWithTopology();
  try {
    await openClientUI(page, ui);
    await gotoUIPath(page, "/ui/topology/");
    await page.getByRole("heading", { name: "机器地图", exact: true }).waitFor();
    await expect(page.getByText("这台电脑只能查看机器地图；修改请到中心机的管理页面。")).toBeVisible();
    await expect(page.getByRole("button", { name: "自动整理" })).toHaveCount(0);
    await expect(page.getByText("从 笔记本（本机） 测")).toBeVisible();
    await expect(page.locator(".map-sites .map-site", { hasText: "家A" }).first()).toBeVisible();
    await expect(page.getByRole("button", { name: "测一下" })).toBeVisible();
  } finally {
    await ui.close();
  }
});
