/**
 * The kit's `layout` slot: one shell, re-exported.
 *
 * This module used to hold a second application shell of its own, whose sidebar
 * (`./app-sidebar.tsx`) read a second menu table — 组织与权限 / 内容治理 / 对话运营 /
 * 网关与模型 / 观测与运维. Nothing rendered it: `App` passes
 * `layout={layouts/Layout}`, which is spread over this default, so the shell and
 * its table were unreachable. The table was the real hazard — it looked like the
 * place to move a menu entry, while `@/lib/navigationRoles` is the single source
 * of truth (doc/223 §3 T8). Both are gone; `<Admin>` without a `layout` prop now
 * renders exactly what `App` renders instead of a shell that never shipped.
 */
export { Layout } from "@/layouts/Layout";
