import { createContext } from "react";

// The header belongs to the list view. Its menu is mounted only while open.
export const ProjectWorkspaceHeader = createContext<{
  controls: HTMLDivElement | null;
  menu: HTMLDivElement | null;
  closeMenu: () => void;
} | null>(null);
