import { createInstance, type Resource } from "i18next";
import { initReactI18next } from "react-i18next";
import en from "./locales/en.json" with { type: "json" };
import zhCN from "./locales/zh-CN.json" with { type: "json" };

export const locales = [
  { code: "en", label: "English", translation: en },
  { code: "zh-CN", label: "简体中文", translation: zhCN },
] as const satisfies readonly { code: string; label: string; translation: typeof en }[];

export type Language = (typeof locales)[number]["code"];

export const fallbackLanguage: Language = "en";
export const LANGUAGE_STORAGE_KEY = "pg-one.language";

function normalizeTag(tag: string): string {
  return tag.trim().replaceAll("_", "-").toLowerCase();
}

function primaryLanguage(tag: string): string {
  return normalizeTag(tag).split("-")[0] ?? "";
}

export function matchSupportedLanguage(candidate: string | null | undefined): Language | null {
  if (!candidate) return null;
  const normalized = normalizeTag(candidate);
  if (!normalized) return null;

  for (const locale of locales) {
    if (normalizeTag(locale.code) === normalized) {
      return locale.code;
    }
  }

  const prefix = primaryLanguage(normalized);
  if (!prefix) return null;
  for (const locale of locales) {
    if (primaryLanguage(locale.code) === prefix) {
      return locale.code;
    }
  }

  return null;
}

function readStoredLanguage(): string | null {
  try {
    return typeof localStorage !== "undefined" ? localStorage.getItem(LANGUAGE_STORAGE_KEY) : null;
  } catch {
    return null;
  }
}

function writeStoredLanguage(language: Language): void {
  try {
    if (typeof localStorage !== "undefined") {
      localStorage.setItem(LANGUAGE_STORAGE_KEY, language);
    }
  } catch {
    // Ignore storage failures in private browsing or restricted environments
  }
}

export function resolveInitialLanguage(): Language {
  const stored = matchSupportedLanguage(readStoredLanguage());
  if (stored) return stored;

  if (typeof navigator !== "undefined") {
    const candidates: string[] = [];
    if (Array.isArray(navigator.languages)) {
      candidates.push(...navigator.languages);
    }
    if (navigator.language) {
      candidates.push(navigator.language);
    }
    for (const candidate of candidates) {
      const matched = matchSupportedLanguage(candidate);
      if (matched) return matched;
    }
  }

  return fallbackLanguage;
}

function syncDocumentLang(language: string): void {
  if (typeof document !== "undefined") {
    document.documentElement.lang = language;
  }
}

const resources: Resource = Object.fromEntries(
  locales.map((locale) => [locale.code, { translation: locale.translation }]),
);

const initialLanguage = resolveInitialLanguage();

export const i18n = createInstance();

i18n.on("languageChanged", (language) => {
  syncDocumentLang(language);
});

void i18n.use(initReactI18next).init({
  resources,
  lng: initialLanguage,
  fallbackLng: fallbackLanguage,
  initAsync: false,
  interpolation: {
    escapeValue: false,
  },
});

syncDocumentLang(i18n.language || initialLanguage);

export async function changeLanguage(language: Language): Promise<void> {
  await i18n.changeLanguage(language);
  writeStoredLanguage(language);
}

export function currentLanguage(): Language {
  return matchSupportedLanguage(i18n.language) ?? fallbackLanguage;
}

export function formatDateTime(value: string | number | Date, language = i18n.language): string {
  const date = value instanceof Date ? value : new Date(value);
  return new Intl.DateTimeFormat(language, {
    dateStyle: "medium",
    timeStyle: "short",
  }).format(date);
}

export function formatDate(value: string | number | Date, language = i18n.language): string {
  const date = value instanceof Date ? value : new Date(value);
  return new Intl.DateTimeFormat(language, {
    dateStyle: "medium",
  }).format(date);
}

export function formatTime(value: string | number | Date, language = i18n.language): string {
  const date = value instanceof Date ? value : new Date(value);
  return new Intl.DateTimeFormat(language, {
    timeStyle: "medium",
  }).format(date);
}

export function formatNumber(value: number, language = i18n.language): string {
  return new Intl.NumberFormat(language).format(value);
}

export default i18n;
