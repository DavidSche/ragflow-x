/**
 * doc/412 G2：`index.html` 写死了 `lang="zh"`，切到英文之后根元素仍然自称中文。
 *
 * 读屏软件按 `lang` 选发音、浏览器按它选翻译与断词、搜索引擎按它判页面语言，
 * 三件事都会跟着错。语言切换器只改了界面文案（ra-core 的 locale 状态），没有
 * 改 HTML 语义。
 *
 * 为什么单独一个模块而不是在 `Layout` 里写一行：这一行要能直接被断言。jsdom 的
 * `document.documentElement` 是全局单例，把它当参数传进去，测试就不必为了断言
 * 一个属性去挂载整个后台外壳。
 */

/** 只要求 `lang` 这一个能力，jsdom 的 `documentElement` 与 `document.documentElement` 都满足。 */
export interface LangHost {
  lang: string;
}

/**
 * 把 locale 翻译成根元素该写的 `lang`。
 *
 * 直接用 ra-core 的 locale id（`zh` / `en`）而不是再造一张映射表：id 本身就是
 * 合法的 BCP47 语言子标签，`index.html` 里的初始值也是 `zh`，这样切到默认语言
 * 时不会先闪一个不同的值。地区子标签（`zh-CN`）是更精确的说法，但页面里没有
 * 任何按地区分叉的行为，多一张表只多一处会写错的地方。
 */
export function documentLang(locale: string): string | null {
  const tag = locale.trim().toLowerCase();
  return tag === "" ? null : tag;
}

/**
 * 把当前语言写进根元素。空 locale 不动：`useLocaleState()` 在 provider 还没
 * 就绪时会给出空串，把它写进去等于把页面的语言声明清空，比写错更糟。
 */
export function applyDocumentLang(
  locale: string,
  host: LangHost = document.documentElement,
): void {
  const tag = documentLang(locale);
  if (tag === null) return;
  if (host.lang === tag) return;
  host.lang = tag;
}
