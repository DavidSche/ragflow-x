import { useEffect, useState } from "react";
import { Check, Languages, Sun } from "lucide-react";
import { useLocales, useLocaleState, useTranslate } from "ra-core";

import {
  DropdownMenuItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
} from "@/components/ui/dropdown-menu";
import { useTheme } from "@/components/admin/use-theme";
import { THEME_OPTIONS } from "@/lib/themeOptions";
import { cn } from "@/lib/utils";

/** 头部那两个按钮的消失点：Tailwind 的 `sm` 是 640px。 */
const HEADER_BUTTONS_HIDDEN = "(max-width: 639px)";

/**
 * 窄屏判断跟着头部按钮的断点走，而不是复用 `useIsMobile()`（768px）：640–767
 * 这一段里头部按钮**还在**，再用 768 判断就会在同一个屏幕上摆出两个入口。
 *
 * 为什么要判断而不是只挂 `sm:hidden`：这个组件挂在头像菜单里，菜单会在首尾各
 * 加一条分隔线（`Children.count(children) > 0`）。宽屏上只靠 CSS 隐藏，分隔线
 * 仍会多出一条，桌面的菜单就和原来不一样了；返回 `null` 时 DOM 里根本没有它。
 */
function useNarrowHeader(): boolean {
  const [narrow, setNarrow] = useState(
    () => typeof window !== "undefined" && window.matchMedia(HEADER_BUTTONS_HIDDEN).matches,
  );

  useEffect(() => {
    const query = window.matchMedia(HEADER_BUTTONS_HIDDEN);
    const onChange = () => setNarrow(query.matches);
    query.addEventListener("change", onChange);
    setNarrow(query.matches);
    return () => query.removeEventListener("change", onChange);
  }, []);

  return narrow;
}

/**
 * doc/412 G1：头部的主题按钮与语言按钮在窄屏都是 `hidden sm:inline-flex`，
 * 于是 ≤639px 的屏幕上这两件事没有入口——手机用户被固定在一个主题和一种语言上。
 *
 * 收进头像菜单而不是新开一个设置抽屉：头像菜单已经存在、手机上本来就要点开，
 * 加两组子菜单不动布局；设置抽屉要先有一个入口按钮，而窄屏的头部本来就挤。
 *
 * 宽屏仍用头部那两个按钮：同一样东西两个入口同时摆在眼前，比缺一个更难解释。
 * 桌面端的行为因此一位都没变。
 *
 * 没有鉴权时 `UserMenu` 整个不渲染，这个组件也就跟着不出现——登录页本来也没有
 * 切换主题与语言的语义。
 */
export function MobilePreferences() {
  const narrow = useNarrowHeader();
  const { theme, setTheme } = useTheme();
  const translate = useTranslate();
  const languages = useLocales();
  const [locale, setLocale] = useLocaleState();

  if (!narrow) return null;

  return (
    <>
      <DropdownMenuSub>
        <DropdownMenuSubTrigger className="sm:hidden" data-testid="mobile-preferences-theme">
          <Sun className="mr-2 size-4" />
          {translate("common.theme")}
        </DropdownMenuSubTrigger>
        <DropdownMenuSubContent>
          {THEME_OPTIONS.map((option) => (
            <DropdownMenuItem key={option.id} onClick={() => setTheme(option.id)}>
              <option.icon className="mr-2 size-4" />
              {translate(option.labelKey)}
              <Check className={cn("ml-auto", theme !== option.id && "hidden")} />
            </DropdownMenuItem>
          ))}
        </DropdownMenuSubContent>
      </DropdownMenuSub>

      {languages.length > 1 && (
        <DropdownMenuSub>
          <DropdownMenuSubTrigger className="sm:hidden" data-testid="mobile-preferences-language">
            <Languages className="mr-2 size-4" />
            {translate("common.language")}
          </DropdownMenuSubTrigger>
          <DropdownMenuSubContent>
            {languages.map((language) => (
              <DropdownMenuItem key={language.locale} onClick={() => setLocale(language.locale)}>
                {language.name}
                <Check className={cn("ml-auto", locale !== language.locale && "hidden")} />
              </DropdownMenuItem>
            ))}
          </DropdownMenuSubContent>
        </DropdownMenuSub>
      )}
    </>
  );
}
