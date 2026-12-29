import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import {
  changeLanguage,
  currentLanguage,
  fallbackLanguage,
  formatDate,
  formatDateTime,
  formatNumber,
  formatTime,
  i18n,
  LANGUAGE_STORAGE_KEY,
  locales,
  matchSupportedLanguage,
  resolveInitialLanguage,
} from "../../../web/src/i18n";
import { expect, test } from "../fixtures";

const here = dirname(fileURLToPath(import.meta.url));
const webSrcDir = resolve(here, "../../../web/src");

function collectLeafEntries(obj: unknown, prefix = ""): Array<[string, string]> {
  if (!obj || typeof obj !== "object") return [];
  const entries: Array<[string, string]> = [];
  for (const [key, value] of Object.entries(obj as Record<string, unknown>)) {
    const fullKey = prefix ? `${prefix}.${key}` : key;
    if (typeof value === "string") {
      entries.push([fullKey, value]);
    } else if (value && typeof value === "object") {
      entries.push(...collectLeafEntries(value, fullKey));
    }
  }
  return entries;
}

function extractPlaceholders(template: string): string[] {
  return Array.from(new Set(Array.from(template.matchAll(/\{\{\s*([a-zA-Z0-9_]+)\s*\}\}/g), (m) => m[1]!))).sort();
}

function walkTsFiles(dir: string): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const fullPath = join(dir, entry.name);
    if (entry.isDirectory()) {
      files.push(...walkTsFiles(fullPath));
    } else if (/\.(ts|tsx)$/.test(entry.name)) {
      files.push(fullPath);
    }
  }
  return files;
}

function withMockBrowserGlobals(
  overrides: {
    localStorage?: Partial<Storage> | undefined;
    navigator?: { language?: string; languages?: readonly string[] } | undefined;
    document?: { documentElement: { lang: string } } | undefined;
  },
  run: () => void | Promise<void>,
): Promise<void> {
  const keys = ["localStorage", "navigator", "document"] as const;
  const originals = new Map<(typeof keys)[number], PropertyDescriptor | undefined>();
  for (const key of keys) {
    if (key in overrides) {
      originals.set(key, Object.getOwnPropertyDescriptor(globalThis, key));
      Object.defineProperty(globalThis, key, {
        value: overrides[key],
        configurable: true,
        writable: true,
      });
    }
  }

  return Promise.resolve()
    .then(run)
    .finally(() => {
      for (const [key, desc] of originals.entries()) {
        if (desc) {
          Object.defineProperty(globalThis, key, desc);
        } else {
          delete (globalThis as Record<string, unknown>)[key];
        }
      }
    });
}

test.describe("i18n unit", () => {
  test("matchSupportedLanguage enforces whitelist with case-insensitive exact and primary-prefix matching", () => {
    expect(matchSupportedLanguage("en")).toBe("en");
    expect(matchSupportedLanguage("EN")).toBe("en");
    expect(matchSupportedLanguage("  en-US  ")).toBe("en");
    expect(matchSupportedLanguage("en_GB")).toBe("en");

    expect(matchSupportedLanguage("zh-CN")).toBe("zh-CN");
    expect(matchSupportedLanguage("zh-cn")).toBe("zh-CN");
    expect(matchSupportedLanguage("ZH_cn")).toBe("zh-CN");
    expect(matchSupportedLanguage("zh-TW")).toBe("zh-CN");
    expect(matchSupportedLanguage("zh-HK")).toBe("zh-CN");
    expect(matchSupportedLanguage("zh-Hans-SG")).toBe("zh-CN");
    expect(matchSupportedLanguage("zh")).toBe("zh-CN");

    expect(matchSupportedLanguage("")).toBeNull();
    expect(matchSupportedLanguage("   ")).toBeNull();
    expect(matchSupportedLanguage(null)).toBeNull();
    expect(matchSupportedLanguage(undefined)).toBeNull();
    expect(matchSupportedLanguage("fr-FR")).toBeNull();
    expect(matchSupportedLanguage("ja-JP")).toBeNull();
    expect(matchSupportedLanguage("__proto__")).toBeNull();
    expect(matchSupportedLanguage("constructor")).toBeNull();
    expect(matchSupportedLanguage("invalid-xx;drop-table")).toBeNull();
  });

  test("resolveInitialLanguage follows localStorage -> navigator.languages -> navigator.language -> fallback priority", async () => {
    // 1. Valid localStorage wins over browser locales
    await withMockBrowserGlobals(
      {
        localStorage: { getItem: (k) => (k === LANGUAGE_STORAGE_KEY ? "zh-cn" : null) },
        navigator: { languages: ["en-US"], language: "en-US" },
      },
      () => {
        expect(resolveInitialLanguage()).toBe("zh-CN");
      },
    );

    // 2. Polluted localStorage falls through to navigator.languages in preference order
    await withMockBrowserGlobals(
      {
        localStorage: { getItem: () => "xx-INVALID" },
        navigator: { languages: ["fr-FR", "zh-TW", "en-US"], language: "en-US" },
      },
      () => {
        expect(resolveInitialLanguage()).toBe("zh-CN");
      },
    );

    // 3. Falls through to navigator.language when navigator.languages has no supported entry
    await withMockBrowserGlobals(
      {
        localStorage: { getItem: () => null },
        navigator: { languages: ["de-DE"], language: "zh-HK" },
      },
      () => {
        expect(resolveInitialLanguage()).toBe("zh-CN");
      },
    );

    // 4. Falls back to fallbackLanguage when all sources are unsupported
    await withMockBrowserGlobals(
      {
        localStorage: { getItem: () => "__proto__" },
        navigator: { languages: ["ja-JP", "ko-KR"], language: "fr-FR" },
      },
      () => {
        expect(resolveInitialLanguage()).toBe(fallbackLanguage);
      },
    );

    // 5. Survives restricted storage where localStorage.getItem throws SecurityError
    await withMockBrowserGlobals(
      {
        localStorage: {
          getItem: () => {
            throw new Error("SecurityError: storage blocked");
          },
        },
        navigator: { languages: ["zh-CN"], language: "zh-CN" },
      },
      () => {
        expect(resolveInitialLanguage()).toBe("zh-CN");
      },
    );
  });

  test("changeLanguage syncs document lang, persists to localStorage, and tolerates storage write failures", async () => {
    const store = new Map<string, string>();
    const fakeDocument = { documentElement: { lang: "en" } };

    try {
      await withMockBrowserGlobals(
        {
          localStorage: {
            getItem: (k) => store.get(k) ?? null,
            setItem: (k, v) => {
              store.set(k, v);
            },
          },
          document: fakeDocument,
        },
        async () => {
          await changeLanguage("zh-CN");
          expect(currentLanguage()).toBe("zh-CN");
          expect(i18n.language).toBe("zh-CN");
          expect(fakeDocument.documentElement.lang).toBe("zh-CN");
          expect(store.get(LANGUAGE_STORAGE_KEY)).toBe("zh-CN");
          expect(i18n.t("common.errors.unreachable")).toBe("无法连接到 PGOne，请重试。");

          await changeLanguage("en");
          expect(currentLanguage()).toBe("en");
          expect(fakeDocument.documentElement.lang).toBe("en");
          expect(store.get(LANGUAGE_STORAGE_KEY)).toBe("en");
          expect(i18n.t("common.errors.unreachable")).toBe("Could not reach PGOne. Try again.");
        },
      );

      // Private / storage-restricted mode: setItem throws, but in-session switch still succeeds
      await withMockBrowserGlobals(
        {
          localStorage: {
            setItem: () => {
              throw new Error("QuotaExceededError");
            },
          },
          document: fakeDocument,
        },
        async () => {
          await changeLanguage("zh-CN");
          expect(currentLanguage()).toBe("zh-CN");
          expect(fakeDocument.documentElement.lang).toBe("zh-CN");
        },
      );
    } finally {
      await changeLanguage(fallbackLanguage);
    }
  });

  test("Intl date, time, and number formatters respect active locale", () => {
    const sampleDate = new Date("2026-06-15T14:30:45Z");
    expect(formatNumber(1234567, "en")).toBe("1,234,567");
    expect(formatNumber(1234567, "zh-CN")).toBe("1,234,567");
    expect(formatDate(sampleDate, "en")).not.toBe(formatDate(sampleDate, "zh-CN"));
    expect(formatDateTime(sampleDate, "zh-CN")).toContain("2026");
    expect(formatTime(sampleDate, "en")).toMatch(/\d{1,2}:\d{2}:\d{2}/);
  });

  test("locale dictionaries have strict key parity, matching placeholders, and cover every t() key in web/src", () => {
    const baseLocale = locales[0];
    const baseEntries = collectLeafEntries(baseLocale.translation);
    const baseMap = new Map(baseEntries);
    expect(baseEntries.length).toBeGreaterThan(200);

    for (const locale of locales.slice(1)) {
      const entries = collectLeafEntries(locale.translation);
      const map = new Map(entries);

      const missingKeys = [...baseMap.keys()].filter((k) => !map.has(k));
      const extraKeys = [...map.keys()].filter((k) => !baseMap.has(k));
      expect(missingKeys, `Missing keys in ${locale.code}`).toEqual([]);
      expect(extraKeys, `Extra keys in ${locale.code}`).toEqual([]);

      for (const [key, baseValue] of baseEntries) {
        const targetValue = map.get(key) ?? "";
        expect(
          extractPlaceholders(targetValue),
          `Interpolation placeholder mismatch for "${key}" in ${locale.code}`,
        ).toEqual(extractPlaceholders(baseValue));
      }
    }

    const missingRefs: Array<{ file: string; key: string }> = [];
    for (const file of walkTsFiles(webSrcDir)) {
      const src = readFileSync(file, "utf8");
      for (const match of src.matchAll(/\bt\(\s*"([a-zA-Z0-9_.-]+)"/g)) {
        const key = match[1]!;
        const exists = baseMap.has(key) || (baseMap.has(`${key}_one`) && baseMap.has(`${key}_other`));
        if (!exists) {
          missingRefs.push({ file, key });
        }
      }
    }
    expect(missingRefs).toEqual([]);
  });
});

test.describe("i18n integration", () => {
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
    expect(await page.evaluate((key) => localStorage.getItem(key), LANGUAGE_STORAGE_KEY)).toBe("zh-CN");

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
    expect(await page.evaluate((key) => localStorage.getItem(key), LANGUAGE_STORAGE_KEY)).toBe("en");
  });

  test("safely falls back from invalid localStorage values to browser language or default en", async ({
    browser,
    appURL,
  }) => {
    // 1. Polluted localStorage + zh-TW browser locale -> prefix-matches zh-CN
    const zhContext = await browser.newContext({ locale: "zh-TW" });
    const zhPage = await zhContext.newPage();
    await zhPage.addInitScript((key) => {
      localStorage.setItem(key, "invalid-xx;drop-table");
    }, LANGUAGE_STORAGE_KEY);
    await zhPage.goto(appURL);
    await expect(zhPage).toHaveURL(/\/setup$/);
    await expect(zhPage.locator("html")).toHaveAttribute("lang", "zh-CN");
    await expect(zhPage.getByRole("heading", { name: "初始化 PGOne" })).toBeVisible();
    await expect(zhPage.getByRole("button", { name: "创建账户" })).toBeVisible();
    await zhContext.close();

    // 2. Case-insensitive exact match from localStorage (zh-cn -> zh-CN) overrides en-US browser locale
    const caseContext = await browser.newContext({ locale: "en-US" });
    const casePage = await caseContext.newPage();
    await casePage.addInitScript((key) => {
      localStorage.setItem(key, "zh-cn");
    }, LANGUAGE_STORAGE_KEY);
    await casePage.goto(appURL);
    await expect(casePage.locator("html")).toHaveAttribute("lang", "zh-CN");
    await expect(casePage.getByRole("heading", { name: "初始化 PGOne" })).toBeVisible();
    await caseContext.close();

    // 3. Invalid localStorage + unsupported browser locale (ja-JP) -> falls back to default "en"
    const fallbackContext = await browser.newContext({ locale: "ja-JP" });
    const fallbackPage = await fallbackContext.newPage();
    await fallbackPage.addInitScript((key) => {
      localStorage.setItem(key, "__proto__");
    }, LANGUAGE_STORAGE_KEY);
    await fallbackPage.goto(appURL);
    await expect(fallbackPage.locator("html")).toHaveAttribute("lang", "en");
    await expect(fallbackPage.getByRole("heading", { name: "Set up PGOne" })).toBeVisible();
    await expect(fallbackPage.getByRole("button", { name: "Create account" })).toBeVisible();
    await fallbackContext.close();

    // 4. Multi-entry navigator.languages picks first supported language when localStorage is empty
    const multiContext = await browser.newContext({ locale: "en-US" });
    const multiPage = await multiContext.newPage();
    await multiPage.addInitScript(() => {
      Object.defineProperty(navigator, "languages", {
        value: ["fr-FR", "zh-HK", "en-US"],
        configurable: true,
      });
    });
    await multiPage.goto(appURL);
    await expect(multiPage.locator("html")).toHaveAttribute("lang", "zh-CN");
    await expect(multiPage.getByRole("heading", { name: "初始化 PGOne" })).toBeVisible();
    await multiContext.close();
  });

  test("continues switching language in-session when localStorage writes are blocked", async ({
    page,
    appURL,
  }) => {
    const pageErrors: Error[] = [];
    page.on("pageerror", (err) => pageErrors.push(err));

    await page.addInitScript(() => {
      Storage.prototype.setItem = () => {
        throw new DOMException("Storage disabled", "SecurityError");
      };
    });

    await page.goto(appURL);
    await expect(page.locator("html")).toHaveAttribute("lang", "en");
    await expect(page.getByRole("heading", { name: "Set up PGOne" })).toBeVisible();

    await page.getByRole("button", { name: "Language" }).click();
    await page.getByRole("menuitem", { name: "简体中文" }).click();

    await expect(page.locator("html")).toHaveAttribute("lang", "zh-CN");
    await expect(page.getByRole("heading", { name: "初始化 PGOne" })).toBeVisible();
    await expect(page.getByRole("button", { name: "创建账户" })).toBeVisible();
    expect(pageErrors).toEqual([]);
  });

  test("renders localized copy across workspace modules and non-React API error fallback in zh-CN", async ({
    authedPage: page,
  }) => {
    await page.getByRole("button", { name: "Language" }).click();
    await page.getByRole("menuitem", { name: "简体中文" }).click();
    await expect(page.locator("html")).toHaveAttribute("lang", "zh-CN");

    // 1. Databases / Catalog Explorer
    await page.getByRole("link", { name: "数据库", exact: true }).click();
    await expect(page.getByRole("button", { name: "+ 新建数据库" })).toBeVisible();
    await expect(page.getByText("对象浏览器", { exact: true })).toBeVisible();

    // 2. Roles & Grants
    await page.getByRole("link", { name: "角色与权限", exact: true }).click();
    await expect(page.getByRole("heading", { name: "角色与权限" })).toBeVisible();
    await expect(page.getByRole("button", { name: "创建角色", exact: true })).toBeVisible();

    // 3. SQL Workbench (including CodeMirror aria-label & Saved Queries)
    await page.getByRole("link", { name: "SQL 工作台", exact: true }).click();
    await expect(page.getByRole("heading", { name: "SQL 工作台" })).toBeVisible();
    await expect(page.getByRole("textbox", { name: "SQL 查询编辑器" })).toBeVisible();
    await expect(page.getByRole("button", { name: "执行只读查询" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "已保存查询" })).toBeVisible();

    // 4. Tickets
    await page.getByRole("link", { name: "变更工单", exact: true }).click();
    await expect(page.getByRole("heading", { name: "变更工单" })).toBeVisible();
    await expect(page.getByRole("button", { name: "创建工单" })).toBeVisible();

    // 5. Backups
    await page.getByRole("link", { name: "备份与恢复", exact: true }).click();
    await expect(page.getByRole("heading", { name: "pgBackRest 物理备份" })).toBeVisible();
    await expect(page.getByRole("button", { name: "连接备份 Agent" })).toBeVisible();

    // 6. Server Settings + localized non-React client.ts network error fallback
    await page.getByRole("link", { name: "设置", exact: true }).click();
    await expect(page.getByRole("heading", { name: "服务器设置" })).toBeVisible();
    await expect(page.getByRole("button", { name: "测试连接" })).toBeVisible();

    await page.route("**/api/v1/server-connection-tests", (route) => route.abort("failed"));
    await page.getByRole("button", { name: "测试连接" }).click();
    await expect(page.getByRole("alert")).toContainText("无法连接到 PGOne，请重试。");
    await page.unroute("**/api/v1/server-connection-tests");

    // 7. Account Settings via topbar account menu
    await page.getByRole("button", { name: "admin 的账户菜单" }).click();
    await page.getByRole("menuitem", { name: "账户设置" }).click();
    await expect(page.getByRole("heading", { name: "账户设置" })).toBeVisible();
    await expect(page.getByRole("button", { name: "更新密码" })).toBeVisible();
  });
});
