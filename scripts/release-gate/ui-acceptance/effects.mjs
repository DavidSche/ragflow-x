// L2 observable-effect detector.
//
// A click that changes nothing is a defect, not a no-op: the acceptance suite
// calls a button "点得动" only when the page answers with a navigation, a
// request, a dialog/sheet, or a visible DOM change. The snapshot is deliberately
// coarse so the detector works on any page without per-page knowledge.
export async function effectSnapshot(page, session) {
  const pageState = await page.evaluate(() => {
    const visible = (el) => {
      const rect = el.getBoundingClientRect();
      const style = getComputedStyle(el);
      return rect.width > 0 && rect.height > 0 && style.visibility !== "hidden" && style.display !== "none";
    };
    const bodyText = document.body?.innerText ?? "";
    const dialogs = [...document.querySelectorAll('[role="dialog"], [data-slot="dialog-content"], [data-sidebar="sidebar"][data-mobile="true"]')].filter(visible).length;
    const sidebarState = document.querySelector('[data-slot="sidebar"][data-state]')?.getAttribute("data-state") ?? "";
    const scrollY = window.scrollY;
    return {
      url: location.href,
      hash: location.hash,
      bodyLength: bodyText.length,
      bodyHead: bodyText.slice(0, 600),
      dialogs,
      sidebarState,
      scrollY,
      activeElement: `${document.activeElement?.tagName ?? ""}:${document.activeElement?.getAttribute("name") ?? ""}`,
    };
  }).catch(() => null);
  return {
    ...(pageState ?? {}),
    requests: (session?.capture?.responses?.length ?? 0) + (session?.capture?.console?.length ?? 0) * 0,
  };
}

export function observableEffectVerdict(before, after) {
  if (!before || !after) {
    return { ok: false, code: "NO_OBSERVABLE_EFFECT", detail: "could not read page state before or after the click", effects: [] };
  }
  const effects = [];
  if (after.url !== before.url || after.hash !== before.hash) effects.push("NAVIGATE");
  if (after.requests !== before.requests) effects.push("API_READ");
  if (after.dialogs !== before.dialogs) effects.push("OPEN_DIALOG");
  if (
    after.bodyHead !== before.bodyHead ||
    after.bodyLength !== before.bodyLength ||
    after.sidebarState !== before.sidebarState ||
    after.scrollY !== before.scrollY ||
    after.activeElement !== before.activeElement
  ) {
    effects.push("DOM_CHANGE");
  }
  if (!effects.length) {
    return {
      ok: false,
      code: "NO_OBSERVABLE_EFFECT",
      detail: "click produced no navigation, request, dialog/sheet, or DOM change",
      effects,
    };
  }
  return { ok: true, code: "EFFECT_OBSERVED", detail: `observed ${effects.join(",")}`, effects };
}
