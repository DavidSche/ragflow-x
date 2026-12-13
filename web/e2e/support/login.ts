import { expect, type Page } from "@playwright/test";

/**
 * Sign in, and do not return until the authenticated shell is up.
 *
 * The click is not the end of the flow. The app posts `/auth/login`; when that
 * promise resolves it *replaces whatever hash is current* with its landing route.
 * A spec that deep-links in the same tick — `click()` then
 * `page.goto("/#/approvals/create")` — races that redirect: the target page paints
 * for a frame (Playwright may even resolve a locator on it), then the redirect wins
 * and the assertion runs against the dashboard. `v0.7.4`'s `fe-e2e` was red for a
 * day on exactly that: the two `approval-closure` tests that signed in by hand, one
 * of them failing as `locator.selectOption` on a `<select>` that had just been torn
 * out of the DOM.
 *
 * `main[aria-label="主内容区域"]` is the authenticated layout's own landmark — the
 * login screen does not have it — so this wait ends on the session, not on a timer.
 */
export async function signIn(page: Page, username: string, password: string): Promise<void> {
  await page.goto("/");
  await page.getByRole("textbox", { name: "用户名" }).fill(username);
  await page.getByRole("textbox", { name: "密码" }).fill(password);
  await page.getByRole("button", { name: "登录" }).click();
  await expect(page.locator('main[aria-label="主内容区域"]')).toBeVisible();
}
