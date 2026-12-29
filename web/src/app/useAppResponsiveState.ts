import { useState } from "react";
import { isMobileWidth, useResponsive } from "../hooks/useResponsive";

/** 响应式壳层与侧栏显示状态。 */
export function useAppResponsiveState() {
  const { isMobile, isTablet } = useResponsive();
  const [isLeftOpen, setIsLeftOpen] = useState(() => !isMobileWidth(window.innerWidth));
  const [isRightOpen, setIsRightOpen] = useState(() => !isMobileWidth(window.innerWidth));
  return {
    isMobile, isTablet, isLeftOpen, setIsLeftOpen, isRightOpen, setIsRightOpen,
  };
}
