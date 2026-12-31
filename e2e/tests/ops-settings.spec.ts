import { expect, gotoUIPath, openStandaloneUI, test } from "../helpers";

test("设置页切换配对开关后刷新仍保持", async ({ page, standaloneUI }) => {
  await openStandaloneUI(page, standaloneUI);

  await gotoUIPath(page, "/ui/ops/settings");
  const pairing = page.locator(".setting-item", {
    hasText: "serve.pairing",
  });
  await expect(pairing.getByLabel("要保存的值")).toHaveValue("true");
  await pairing.getByLabel("要保存的值").selectOption("false");
  await pairing.getByRole("button", { name: "保存" }).click();

  await expect(page).toHaveURL(/\/ui\/ops\/settings$/);
  await expect(pairing.getByText("当前值", { exact: true })).toBeVisible();
  await page.reload();

  await expect(pairing.getByLabel("要保存的值")).toHaveValue("false");
  await expect(pairing.locator(".setting-facts dd").first()).toHaveText("关");
});
