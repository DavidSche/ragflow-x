import type { Page } from "@playwright/test";

// doc/398 — the conversation centre's target panel is a column on a desktop and a
// drawer on a phone. A spec that wants the target list has to say so: on a phone the
// list is behind a tap, exactly like it is for a user.
//
// The breakpoint is the CSS one (`md` = 768px). The shell picks the container in JS
// through `useIsMobile()`, so on a desktop the trigger does not exist at all and
// these helpers are no-ops.

/** Same number as Tailwind's `md`; the panel switches container there. */
const MD_BREAKPOINT = 768;

function isPhone(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) < MD_BREAKPOINT;
}

export async function openTargetPanel(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  // `click` waits for the trigger to exist and be actionable. It does not exist on
  // the first paint of every screen: the panel is only rendered once the centre
  // knows which apps this user may reach, so an `isVisible()` at that moment would
  // read "no panel" and quietly skip the whole helper.
  const drawer = page.getByTestId("conversation-sidebar-drawer");
  if ((await drawer.count()) > 0) {
    // A closing drawer keeps its node (and its animation) for ~300ms, and a tap
    // during that window is swallowed by the modal. `isVisible()` cannot tell "open"
    // from "closing"; `data-state` can.
    if ((await drawer.getAttribute("data-state")) === "open") return;
    await drawer.waitFor({ state: "detached" });
  }
  await page.getByTestId("conversation-sidebar-trigger").click();
  await drawer.waitFor({ state: "visible" });
}

// The other half of the same fact: an open drawer covers the conversation (Radix
// marks the page `aria-hidden` behind it), so a spec that wants to type has to put
// the panel away, exactly like a user does.
export async function closeTargetPanel(page: Page): Promise<void> {
  if (!isPhone(page)) return;
  const drawer = page.getByTestId("conversation-sidebar-drawer");
  if ((await drawer.count()) === 0) return;
  await page.keyboard.press("Escape");
  try {
    await drawer.waitFor({ state: "hidden", timeout: 2_000 });
    return;
  } catch {
    // Escape only reaches the dialog when focus is inside it; after a tap on a
    // freshly rendered list it sometimes is not, so fall back to the ✕ the user sees.
    await drawer.getByRole("button", { name: "关闭" }).first().click();
    await drawer.waitFor({ state: "hidden" });
  }
}
