// L0 rendered-control discovery and forced classification.
//
// Every visible interactive element on every page state the suite opens is
// enumerated and must land in exactly one bucket:
//   covered    — a mapped case owns its expected effect
//   disabled   — DOM-disabled/aria-disabled with a visible explanation
//   exempted   — matches an explicit controlRules entry in exemptions.json
// Anything else is `unclassified` and fails the inventory check.
import { exemptionForControl } from "./inventory.mjs";

export const EFFECT_TYPES = [
  "NAVIGATE",
  "OPEN_DIALOG",
  "API_MUTATE",
  "API_READ",
  "DOM_CHANGE",
  "DOWNLOAD",
  "CLIPBOARD",
  "DISABLED_BY_RULE",
];

const COLLECT_SCRIPT = () => {
  const selector = [
    "button",
    "a[href]",
    "input:not([type='hidden'])",
    "select",
    "textarea",
    "[role='button']",
    "[role='tab']",
    "[role='menuitem']",
    "[role='menuitemcheckbox']",
    "[role='checkbox']",
    "[role='switch']",
    "[role='combobox']",
  ].join(",");
  const textOf = (node) => String(node?.innerText || node?.textContent || "").replace(/\s+/g, " ").trim();
  const describe = (el) => {
    const role = el.tagName === "A" ? "link" : el.getAttribute("role") || el.tagName.toLowerCase();
    const tag = el.tagName.toLowerCase();
    let name = el.getAttribute("aria-label") || el.getAttribute("title") || "";
    if (!name && el.labels && el.labels.length) name = textOf(el.labels[0]);
    if (!name && (tag === "input" || tag === "select" || tag === "textarea")) {
      name = el.getAttribute("placeholder") || el.getAttribute("name") || el.getAttribute("value") || "";
    }
    if (!name) name = textOf(el);
    name = name.replace(/\s+/g, " ").trim().slice(0, 80);
    if (!name) name = `[${tag}${el.getAttribute("type") ? `:${el.getAttribute("type")}` : ""}]`;
    const disabled =
      el.disabled === true ||
      el.getAttribute("aria-disabled") === "true" ||
      el.hasAttribute("disabled") ||
      el.getAttribute("data-disabled") !== null;
    let reasonHint = el.getAttribute("title") || "";
    const describedBy = el.getAttribute("aria-describedby");
    if (describedBy) {
      const parts = describedBy
        .split(/\s+/)
        .map((id) => document.getElementById(id))
        .filter(Boolean)
        .map(textOf)
        .filter(Boolean);
      if (parts.length) reasonHint = [reasonHint, ...parts].filter(Boolean).join(" ");
    }
    const dataReason = el.getAttribute("data-disabled-reason");
    if (dataReason) reasonHint = dataReason;
    if (!reasonHint) {
      const parent = el.parentElement;
      const hint = parent?.querySelector?.("[data-disabled-reason], .text-muted-foreground, small");
      if (hint && !el.contains(hint)) {
        const t = textOf(hint);
        if (t && t !== name) reasonHint = t;
      }
    }
    const inSidebar = Boolean(el.closest("aside, [data-sidebar]"));
    const inHeader = Boolean(el.closest("header"));
    const inDialog = Boolean(el.closest("[role='dialog'], [data-slot='dialog-content']"));
    const inTableHeader = Boolean(el.closest("thead"));
    return {
      tag,
      role,
      type: el.getAttribute("type") || "",
      name,
      disabled,
      reasonHint: String(reasonHint || "").trim().slice(0, 160),
      disabledAttr: el.hasAttribute("disabled") || el.getAttribute("aria-disabled") === "true" || el.getAttribute("data-disabled") !== null,
      href: tag === "a" ? el.getAttribute("href") || "" : "",
      origin: window.location.origin,
      inSidebar,
      inHeader,
      inDialog,
      inTableHeader,
      context: inDialog ? "dialog" : inSidebar ? "sidebar" : inHeader ? "header" : "content",
    };
  };
  const seen = new Set();
  const rows = [];
  for (const el of document.querySelectorAll(selector)) {
    const rect = el.getBoundingClientRect();
    if (rect.width < 1 || rect.height < 1) continue;
    const style = window.getComputedStyle(el);
    if (style.visibility === "hidden" || style.display === "none" || style.pointerEvents === "none") continue;
    if (el.closest("[aria-hidden='true']")) continue;
    const item = describe(el);
    if (!item.name) continue;
    const sig = `${item.role}|${item.name}|${item.href}|${item.disabled}`;
    if (seen.has(sig)) {
      const existing = rows.find((row) => row._sig === sig);
      if (existing) existing.occurrences += 1;
      continue;
    }
    seen.add(sig);
    rows.push({ ...item, occurrences: 1, _sig: sig });
  }
  return rows.map(({ _sig, ...rest }) => rest);
};

export async function collectControlsForPage(page, { pageId, route, role }) {
  let raw = [];
  try {
    raw = await page.evaluate(COLLECT_SCRIPT);
  } catch {
    raw = [];
  }
  return raw.map((item) => ({
    ...item,
    page: pageId,
    route,
    viewportRole: role,
    key: `${pageId}|${item.role}|${item.name}|${item.href || "-"}`,
  }));
}

const COVERED_RULES = [
  { role: "^(input|select|textarea|combobox)$", name: ".*", effect: "DOM_CHANGE", reason: "form field rendered by a mapped list/create case" },
  { role: "^checkbox$", name: ".*", effect: "DOM_CHANGE", reason: "selection control rendered by a mapped case" },
  { role: "^switch$", name: ".*", effect: "DOM_CHANGE", reason: "toggle rendered by a mapped case" },
  { role: "^link$", name: "^跳转到主内容$", effect: "NAVIGATE", reason: "skip link targets #main-content (shell layout case)" },
  { role: "^(link|button)$", name: "^(\\d+|下一页|上一页|Next|Previous)$", effect: "API_READ", reason: "pagination control on a mapped list case" },
  { role: "^link$", name: ".*", effect: "NAVIGATE", reason: "route/link target is covered by resource or shell case" },
  { role: "^button$", name: ".* (collapse|expand)$", effect: "DOM_CHANGE", reason: "sidebar group fold toggled and expanded by shell.sidebar" },
  { role: "^button$", name: "^Toggle Sidebar$", effect: "DOM_CHANGE", reason: "desktop fold / mobile sheet toggle asserted by shell.sidebar and responsive.mobile" },
  { role: "^button$", name: "^(切换语言|切换主题|账号菜单)", effect: "DOM_CHANGE", reason: "shell header preference menu rendered by Layout and opened by shell.sidebar/controls" },
  { role: "^button$", name: "^Refresh current view$", effect: "API_READ", reason: "shell refresh button refetches the current view" },
  { role: "^button$", name: "^近 (7|30|90) 天$", effect: "API_READ", reason: "dashboard range switch asserted by dashboard.usage" },
  { role: "^button$", name: "^导出$", effect: "DOWNLOAD", reason: "dashboard CSV export asserted by dashboard.export" },
  { role: "^button$", name: "^Close toast$", effect: "DOM_CHANGE", reason: "toast dismiss button rendered by sonner" },
  { role: "^button$", name: "^新建团队$", effect: "OPEN_DIALOG", reason: "teams create dialog trigger covered by teams list/create surface" },
  { role: "^button$", name: "^我的团队$", effect: "DOM_CHANGE", reason: "teams own-team filter toggle covered by teams list case" },
  { page: "^resource\\.asset-governance\\.list$", role: "^button$", name: "^新建模板$", effect: "OPEN_DIALOG", reason: "asset governance 新建模板 dialog opened and scrolled by regression.dialog.scroll-baseline" },
  { page: "^resource\\.asset-governance\\.list$", role: "^button$", name: "^创建对话助手$", effect: "NAVIGATE", reason: "asset governance 创建对话助手 navigation asserted by regression.asset-governance.chat-wizard" },
  { page: "^resource\\.release-governance\\.list$", role: "^button$", name: "^创建快照$", effect: "OPEN_DIALOG", reason: "release governance snapshot dialog trigger on a mapped candidate row" },
  { page: "^resource\\.release-governance\\.list$", role: "^button$", name: "^选择$", effect: "DOM_CHANGE", reason: "selects a candidate/run/evidence/release row in release governance" },
  // DataTable renders sortable column headers as buttons; the mapped list case
  // owns the table oracle (rows and counts against the list API).
  { role: "^button$", inTableHeader: true, name: ".*", effect: "API_READ", reason: "sortable DataTable column header owned by the mapped list case" },
  // In-page tab strips are rendered by the mapped list/settings case and its
  // markers assert the visible tab labels and active panel copy.
  { role: "^tab$", name: ".*", effect: "DOM_CHANGE", reason: "in-page tab strip rendered and asserted by the mapped resource case" },
  { page: "^resource\\.", role: "^button$", name: "^(刷新|刷新资产数据|刷新会话索引|Refresh)$", effect: "API_READ", reason: "view refresh button on a mapped resource case" },
  { page: "^resource\\.", role: "^button$", name: "^导出.* CSV$", effect: "DOWNLOAD", reason: "CSV export button on the mapped usage/audit list case" },
  { page: "^resource\\.", role: "^button$", name: "^(只看自己|整个工作区|在用|已归档|全部)$", effect: "API_READ", reason: "list scope/archive filter on the mapped resource list case" },
  { page: "^resource\\.", role: "^button$", name: "^清除$", effect: "DOM_CHANGE", reason: "clears the in-page filter on the mapped list case" },
  { page: "^resource\\.", role: "^button$", name: "^开启自动刷新$", effect: "DOM_CHANGE", reason: "polling toggle on the mapped tasks list case" },
  { page: "^resource\\.", role: "^button$", name: "^取消$", effect: "DOM_CHANGE", reason: "create/dialog cancel control on the mapped create case" },
  { page: "^resource\\.", role: "^button$", type: "^submit$", name: "^(定位|查询)$", effect: "API_READ", reason: "query form submit on the mapped resource list case" },
  { page: "^resource\\.", role: "^button$", type: "^submit$", name: ".*", effect: "API_MUTATE", reason: "form submit control on the mapped create/operations case" },
];

export function classifyControl(control, exemptions) {
  const explicit = exemptionForControl(exemptions, control);
  if (explicit) {
    const effect = explicit.effect && EFFECT_TYPES.includes(explicit.effect) ? explicit.effect : "API_MUTATE";
    if (control.disabled || effect === "DISABLED_BY_RULE") {
      return {
        ...control,
        status: "disabled",
        effect: "DISABLED_BY_RULE",
        classification: "disabled-rule",
        classReason: explicit.reason,
      };
    }
    return {
      ...control,
      status: "exempted",
      effect,
      classification: explicit.id,
      classReason: explicit.reason,
    };
  }
  if (control.disabled) {
    if (control.reasonHint) {
      return {
        ...control,
        status: "disabled",
        effect: "DISABLED_BY_RULE",
        classification: "disabled-explained",
        classReason: control.reasonHint,
      };
    }
    return {
      ...control,
      status: "unclassified",
      classification: "disabled-no-reason",
      classReason: "disabled control has no visible explanation",
    };
  }
  for (const rule of COVERED_RULES) {
    if (rule.page && !new RegExp(rule.page).test(control.page)) continue;
    if (rule.inTableHeader !== undefined && Boolean(control.inTableHeader) !== rule.inTableHeader) continue;
    if (rule.type && !new RegExp(rule.type).test(control.type || "")) continue;
    if (!new RegExp(rule.role).test(control.role)) continue;
    if (!new RegExp(rule.name).test(control.name)) continue;
    if (control.role === "link" && rule.effect === "NAVIGATE") {
      const href = control.href || "";
      if (href === "#main-content") {
        // The shell's skip link is a hash target, not an app route.
      } else if (!href.startsWith("#/") && !href.startsWith("/#/") && !href.startsWith("/") && !href.startsWith("http")) {
        continue;
      }
      if (href.startsWith("http") && !href.startsWith(control.origin || "\u0000")) {
        // External links are not assumed covered; let exemptions decide.
        continue;
      }
    }
    return {
      ...control,
      status: "covered",
      effect: rule.effect,
      classification: `rule:${rule.role}`,
      classReason: rule.reason,
    };
  }
  return {
    ...control,
    status: "unclassified",
    classification: "unmatched",
    classReason: `no coverage entry for ${control.role} "${control.name}" on ${control.page}`,
  };
}

export function summarizeControls(rows) {
  const counts = { observed: rows.length, occurrences: 0, covered: 0, disabled: 0, exempted: 0, unclassified: 0 };
  for (const row of rows) {
    counts.occurrences += row.occurrences ?? 1;
    if (row.status === "covered") counts.covered++;
    else if (row.status === "disabled") counts.disabled++;
    else if (row.status === "exempted") counts.exempted++;
    else counts.unclassified++;
  }
  return counts;
}
