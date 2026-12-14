import { Cloud, Droplets, Leaf, Monitor, Moon, Sun, type LucideIcon } from "lucide-react";

import type { Theme } from "@/components/admin/theme-context";

/**
 * doc/412 G1：主题选择原先只在头部那个按钮里，而它在窄屏（<640px）是
 * `hidden sm:inline-flex`——手机上根本没有换主题的入口。窄屏的入口收进头像
 * 菜单，但主题清单不能抄一份：抄一份就有两张会分别过时的表。
 *
 * 清单一并带上图标与文案 key：两个入口渲染同一组项，颜色系三项（`-blue` /
 * `-green`）的图标在原实现里是 Cloud / Droplets / Leaf 混着用的，这里按
 * "浅色/深色 × 中性/蓝/绿"排好，`system` 补上原本没有的 Monitor 图标。
 */
export interface ThemeOption {
  id: Theme;
  icon: LucideIcon;
  labelKey: string;
}

export const THEME_OPTIONS: readonly ThemeOption[] = [
  { id: "light", icon: Sun, labelKey: "common.theme_light" },
  { id: "light-blue", icon: Cloud, labelKey: "common.theme_light_blue" },
  { id: "light-green", icon: Leaf, labelKey: "common.theme_light_green" },
  { id: "dark", icon: Moon, labelKey: "common.theme_dark" },
  { id: "dark-blue", icon: Droplets, labelKey: "common.theme_dark_blue" },
  { id: "dark-green", icon: Leaf, labelKey: "common.theme_dark_green" },
  { id: "system", icon: Monitor, labelKey: "common.theme_system" },
];
