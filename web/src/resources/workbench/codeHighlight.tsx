/**
 * Whitelisted syntax highlighting for assistant code blocks.
 *
 * highlight.js core plus a fixed language set keeps bundle size bounded; any
 * other language degrades to plain text. The generated token HTML is never
 * injected with dangerouslySetInnerHTML: it is parsed into allowlisted React
 * spans here, so model output cannot smuggle arbitrary markup.
 */
import { createElement, type ReactNode } from "react";
import hljs from "highlight.js/lib/core";
import bash from "highlight.js/lib/languages/bash";
import css from "highlight.js/lib/languages/css";
import go from "highlight.js/lib/languages/go";
import java from "highlight.js/lib/languages/java";
import javascript from "highlight.js/lib/languages/javascript";
import json from "highlight.js/lib/languages/json";
import markdown from "highlight.js/lib/languages/markdown";
import python from "highlight.js/lib/languages/python";
import sql from "highlight.js/lib/languages/sql";
import typescript from "highlight.js/lib/languages/typescript";
import xml from "highlight.js/lib/languages/xml";
import yaml from "highlight.js/lib/languages/yaml";

const LANGUAGES = {
  bash,
  css,
  go,
  java,
  javascript,
  json,
  markdown,
  python,
  sql,
  typescript,
  xml,
  yaml,
} as const;

export type HighlightLanguage = keyof typeof LANGUAGES;

let registered = false;
function ensureRegistered() {
  if (registered) return;
  for (const [name, definition] of Object.entries(LANGUAGES)) {
    hljs.registerLanguage(name, definition);
  }
  registered = true;
}

const ALIASES: Record<string, HighlightLanguage> = {
  bash: "bash",
  sh: "bash",
  shell: "bash",
  zsh: "bash",
  css: "css",
  go: "go",
  golang: "go",
  java: "java",
  js: "javascript",
  javascript: "javascript",
  jsx: "javascript",
  json: "json",
  md: "markdown",
  markdown: "markdown",
  py: "python",
  python: "python",
  sql: "sql",
  ts: "typescript",
  tsx: "typescript",
  typescript: "typescript",
  html: "xml",
  svg: "xml",
  xml: "xml",
  yml: "yaml",
  yaml: "yaml",
};

export function normalizeHighlightLanguage(language: string): HighlightLanguage | null {
  const key = language.trim().toLowerCase();
  return ALIASES[key] ?? null;
}

function decodeEntities(text: string): string {
  return text
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&quot;/g, '"')
    .replace(/&#x27;/g, "'")
    .replace(/&#39;/g, "'")
    .replace(/&amp;/g, "&");
}

function parseHighlightHTML(html: string): ReactNode[] {
  const out: ReactNode[] = [];
  let depth = 0;
  let key = 0;
  const pattern = /<span class="([^"]+)">|<\/span>|([^<]+)/g;
  let match: RegExpExecArray | null;
  while ((match = pattern.exec(html)) !== null) {
    if (match[2] !== undefined) {
      out.push(decodeEntities(match[2]));
    } else if (match[1] !== undefined) {
      const className = match[1]
        .split(/\s+/)
        .filter((name) => /^hljs-[a-z0-9_-]+$/i.test(name))
        .join(" ");
      if (className) {
        out.push(createElement("span", { key: key++, className }));
        depth += 1;
      } else {
        // Unknown token wrapper: keep the wrapper depth balanced but do not
        // render arbitrary class names.
        out.push(createElement("span", { key: key++ }));
        depth += 1;
      }
    } else if (match[0] === "</span>" && depth > 0) {
      depth -= 1;
    }
  }
  return out;
}

/** Returns highlighted nodes, or null when the language is not whitelisted. */
export function highlightCode(code: string, language: string): ReactNode[] | null {
  const normalized = normalizeHighlightLanguage(language);
  if (!normalized) return null;
  ensureRegistered();
  try {
    const html = hljs.highlight(code, { language: normalized, ignoreIllegals: true }).value;
    return parseHighlightHTML(html);
  } catch {
    return null;
  }
}
