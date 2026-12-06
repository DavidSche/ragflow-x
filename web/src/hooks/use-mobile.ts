import * as React from "react";

const MOBILE_BREAKPOINT = 768;

export function useIsMobile() {
  // 首帧就按真实宽度取值：`undefined` 起步会让断点相关的东西先渲染成桌面形态，
  // 再在 effect 里翻一次——手机上的表现是"抽屉的入口晚一帧才出现"（doc/398）。
  const [isMobile, setIsMobile] = React.useState<boolean>(
    () => typeof window !== "undefined" && window.innerWidth < MOBILE_BREAKPOINT,
  );

  React.useEffect(() => {
    const mql = window.matchMedia(`(max-width: ${MOBILE_BREAKPOINT - 1}px)`);
    const onChange = () => {
      setIsMobile(window.innerWidth < MOBILE_BREAKPOINT);
    };
    mql.addEventListener("change", onChange);
    setIsMobile(window.innerWidth < MOBILE_BREAKPOINT);
    return () => mql.removeEventListener("change", onChange);
  }, []);

  return !!isMobile;
}
