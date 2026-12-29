import { useEffect, useState } from "react";
export const MOBILE_BREAKPOINT = 768;
export const TABLET_BREAKPOINT = 1024;
export const isMobileWidth = (width: number) => width < MOBILE_BREAKPOINT;
export function useResponsive() {
  const [width, setWidth] = useState(() => typeof window === "undefined" ? TABLET_BREAKPOINT : window.innerWidth);
  useEffect(() => {
    const checkSize = () => setWidth(window.innerWidth);
    checkSize();
    window.addEventListener("resize", checkSize);
    return () => window.removeEventListener("resize", checkSize);
  }, []);
  return { isMobile: isMobileWidth(width), isTablet: width >= MOBILE_BREAKPOINT && width < TABLET_BREAKPOINT };
}
