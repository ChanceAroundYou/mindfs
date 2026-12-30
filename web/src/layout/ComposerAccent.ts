import { createContext } from "react";

// Portals keep React context but lose the editor’s inherited CSS variables.
export const ComposerAccent = createContext<string | null>(null);
