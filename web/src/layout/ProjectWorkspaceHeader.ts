import { createContext } from "react";

// undefined 表示独立渲染，null 表示宿主顶栏尚未挂载。
export const ProjectWorkspaceHeader = createContext<HTMLDivElement | null | undefined>(undefined);
