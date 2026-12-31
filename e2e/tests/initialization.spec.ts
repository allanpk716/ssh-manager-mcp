import { expect, startEmptyMachineUI, test } from "../helpers";

test("空机器一键完成单机初始化并延续会话进入正式首页", async ({ page }) => {
  const ui = await startEmptyMachineUI();
  try {
    await page.goto(ui.startupURL);

    await expect(page.getByRole("heading", { name: "欢迎使用 sshmgr" })).toBeVisible();
    await expect(page.getByRole("navigation", { name: "一级导航" })).toHaveCount(0);
    await expect(page.getByText("让 AI 助手帮你操作服务器，而它看不到你的密码和私钥。")).toBeVisible();
    await expect(page.getByRole("heading", { name: "只在这台电脑上用" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "几台电脑一起用" })).toBeVisible();

    await page.getByRole("button", { name: "开始使用" }).click();
    await expect(page.getByRole("heading", { name: "准备好了" })).toBeVisible();
    await expect(page.getByText(/master\.key\.plain/)).toBeVisible();
    await expect(page.getByText("换电脑或重装系统前要备份它。")).toBeVisible();

    await page.getByRole("button", { name: "先看看主页" }).click();
    await expect(page.getByRole("heading", { name: "主页" })).toBeVisible();
    await expect(page).toHaveURL(/\/ui\/$/);

    await expect(page.getByRole("heading", { name: "三步开始用" })).toBeVisible();
    await expect(page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "AI 助手" })).toBeVisible();
    await expect(page.getByRole("navigation", { name: "一级导航" }).getByRole("link", { name: "授权" })).toHaveCount(0);
  } finally {
    await ui.close();
  }
});
