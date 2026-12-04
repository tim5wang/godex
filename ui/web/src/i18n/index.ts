import { useCallback } from "react";
import { messages } from "./messages";
import { useLocaleStore, type Locale } from "../store/locale";

type MessageTree = Record<string, unknown>;

/** TranslateFn is the shape every component takes for its `t` prop. */
export type TranslateFn = (key: string, vars?: Record<string, string | number>, fallback?: string) => string;

function resolveMessage(locale: Locale, key: string): string | null {
  const parts = key.split(".");
  let current: unknown = messages[locale] as MessageTree;
  for (const part of parts) {
    if (!current || typeof current !== "object" || !(part in current)) {
      return null;
    }
    current = (current as MessageTree)[part];
  }
  return typeof current === "string" ? current : null;
}

function interpolate(template: string, vars?: Record<string, string | number>) {
  if (!vars) {
    return template;
  }
  return template.replace(/\{(\w+)\}/g, (_, key: string) => String(vars[key] ?? ""));
}

/** translate resolves a key for an EXPLICIT locale, falling back to English.
 *
 *  It exists for code that runs outside React: a plain error helper has no hook to call,
 *  so without this it would either hard-code one language or import the message tree and
 *  duplicate the fallback rule. Errors are exactly the text that must not come out in the
 *  wrong language.
 *
 *  A MISSING key resolves to `fallback` (or "") — never to the key itself. Returning the
 *  key made `t("files.newFolderPrompt") || "Folder name:"` useless: the left side was a
 *  truthy string, so the `||` fallback could never run and the UI shipped the raw key
 *  "files.newFolderPrompt" as visible text. Callers that want a specific default must
 *  pass it (third argument) or keep using `||`, both of which now work. */
export function translate(locale: Locale, key: string, vars?: Record<string, string | number>, fallback?: string): string {
  const value = resolveMessage(locale, key) ?? resolveMessage("en", key) ?? fallback ?? "";
  return interpolate(value, vars);
}

export function useI18n() {
  const locale = useLocaleStore((state) => state.locale);
  const setLocale = useLocaleStore((state) => state.setLocale);
  const t = useCallback(
    (key: string, vars?: Record<string, string | number>, fallback?: string) =>
      translate(locale, key, vars, fallback),
    [locale],
  );
  return { locale, setLocale, t };
}
