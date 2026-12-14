import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";
import { CoreAdminContext } from "ra-core";

import { ThemeProvider } from "@/components/admin/theme-provider";
import { i18nProvider } from "@/i18nProvider";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { MobilePreferences } from "./MobilePreferences";

// doc/412 G1 — 头部那两个按钮在 ≤639px 是 `hidden sm:inline-flex`，窄屏上
// 主题与语言就没了入口。jsdom 不做布局，`sm:hidden` 这类类的断言没有任何
// 意义，所以这里断言的是它要产生的结果：窄屏接头像菜单能看到这两组选项，
// 宽屏则一并不渲染（否则头像菜单里会多出一条没有内容的分隔线）。

const NARROW_MAX = 640;
let width = 390;

function setWidth(px: number) {
  width = px;
  Object.defineProperty(window, "innerWidth", { writable: true, configurable: true, value: px });
}

beforeEach(() => {
  setWidth(390);

  // jsdom 没有 matchMedia；这里只回答组件与本文件真正会问的两个问题。
  Object.defineProperty(window, "matchMedia", {
    writable: true,
    configurable: true,
    value: (query: string) => {
      const matches = query.includes(`max-width: ${NARROW_MAX - 1}px`)
        ? width < NARROW_MAX
        : false;
      return {
        matches,
        media: query,
        onchange: null,
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
        dispatchEvent: () => false,
      } as unknown as MediaQueryList;
    },
  });
});

function renderMenu() {
  return render(
    <CoreAdminContext i18nProvider={i18nProvider}>
      <ThemeProvider defaultTheme="system">
        <DropdownMenu open>
          <DropdownMenuTrigger>账号</DropdownMenuTrigger>
          <DropdownMenuContent>
            <MobilePreferences />
          </DropdownMenuContent>
        </DropdownMenu>
      </ThemeProvider>
    </CoreAdminContext>,
  );
}

describe("MobilePreferences", () => {
  it("offers the theme and the language on a narrow screen", async () => {
    renderMenu();

    expect(await screen.findByTestId("mobile-preferences-theme")).toHaveTextContent("主题");
    expect(await screen.findByTestId("mobile-preferences-language")).toHaveTextContent("语言");
  });

  it("keeps every theme the header button offers", async () => {
    renderMenu();

    fireEvent.click(await screen.findByTestId("mobile-preferences-theme"));

    for (const label of ["浅色", "深色", "跟随系统"]) {
      expect(await screen.findByText(label)).toBeInTheDocument();
    }
  });

  it("switches the interface language from the same menu", async () => {
    renderMenu();

    fireEvent.click(await screen.findByTestId("mobile-preferences-language"));
    fireEvent.click(await screen.findByText("English"));

    // 界面换语言是同一份 locale 状态的另一面（doc/412 G2 的 `documentElement.lang`
    // 也挂在这份状态上），所以标题跟着变成英文就是切换真的生效了。
    await waitFor(() => {
      expect(screen.getByTestId("mobile-preferences-theme")).toHaveTextContent("Theme");
    });
  });

  it("renders nothing on a wide screen, where the header buttons are present", async () => {
    setWidth(1280);
    renderMenu();

    await waitFor(() => {
      expect(screen.queryByTestId("mobile-preferences-theme")).toBeNull();
    });
    expect(screen.queryByTestId("mobile-preferences-language")).toBeNull();
  });
});
