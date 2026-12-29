import { expect, test } from "../fixtures";

test("switches language live, syncs html lang, and restores selection from localStorage on reload", async ({
  authedPage: page,
}) => {
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await expect(page.getByRole("link", { name: "Overview", exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "SQL Workbench", exact: true })).toBeVisible();

  // Switch from English to Simplified Chinese via the topbar language switcher
  await page.getByRole("button", { name: "Language" }).click();
  await page.getByRole("menuitem", { name: "简体中文" }).click();

  await expect(page.locator("html")).toHaveAttribute("lang", "zh-CN");
  await expect(page.getByRole("link", { name: "概览", exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: "SQL 工作台", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "重新测试连接" })).toBeVisible();
  expect(await page.evaluate(() => localStorage.getItem("pg-one.language"))).toBe("zh-CN");

  // Full page reload restores persisted language cleanly without flashing back to English
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("lang", "zh-CN");
  await expect(page.getByRole("link", { name: "概览", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "语言" })).toContainText("简体中文");

  // Switch back to English and verify persistence
  await page.getByRole("button", { name: "语言" }).click();
  await page.getByRole("menuitem", { name: "English" }).click();
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await expect(page.getByRole("link", { name: "Overview", exact: true })).toBeVisible();
  expect(await page.evaluate(() => localStorage.getItem("pg-one.language"))).toBe("en");
});

test("safely falls back from invalid localStorage values to browser language or default en", async ({
  browser,
  appURL,
}) => {
  // 1. Polluted localStorage + zh-TW browser locale -> prefix-matches zh-CN
  const zhContext = await browser.newContext({ locale: "zh-TW" });
  const zhPage = await zhContext.newPage();
  await zhPage.addInitScript(() => {
    localStorage.setItem("pg-one.language", "invalid-xx;drop-table");
  });
  await zhPage.goto(appURL);
  await expect(zhPage).toHaveURL(/\/setup$/);
  await expect(zhPage.locator("html")).toHaveAttribute("lang", "zh-CN");
  await expect(zhPage.getByRole("heading", { name: "初始化 PGOne" })).toBeVisible();
  await expect(zhPage.getByRole("button", { name: "创建账户" })).toBeVisible();
  await zhContext.close();

  // 2. Case-insensitive exact match from localStorage (zh-cn -> zh-CN) overrides en-US browser locale
  const caseContext = await browser.newContext({ locale: "en-US" });
  const casePage = await caseContext.newPage();
  await casePage.addInitScript(() => {
    localStorage.setItem("pg-one.language", "zh-cn");
  });
  await casePage.goto(appURL);
  await expect(casePage.locator("html")).toHaveAttribute("lang", "zh-CN");
  await expect(casePage.getByRole("heading", { name: "初始化 PGOne" })).toBeVisible();
  await caseContext.close();

  // 3. Invalid localStorage + unsupported browser locale (ja-JP) -> falls back to default "en"
  const fallbackContext = await browser.newContext({ locale: "ja-JP" });
  const fallbackPage = await fallbackContext.newPage();
  await fallbackPage.addInitScript(() => {
    localStorage.setItem("pg-one.language", "__proto__");
  });
  await fallbackPage.goto(appURL);
  await expect(fallbackPage.locator("html")).toHaveAttribute("lang", "en");
  await expect(fallbackPage.getByRole("heading", { name: "Set up PGOne" })).toBeVisible();
  await expect(fallbackPage.getByRole("button", { name: "Create account" })).toBeVisible();
  await fallbackContext.close();
});
