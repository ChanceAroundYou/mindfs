import { useCallback, useEffect, useRef, useState } from "react";
import { readComposerDraft, subscribeComposerDraft, writeComposerDraft } from "../components/action/composerDraft";

// Editor typing already updated the DOM. Only restore the editor for changes
// from elsewhere (navigation, submission, rejection or session promotion).
export function useComposerDraft(key: string, restoreEditor: (text: string) => void) {
  const [text, setText] = useState(() => readComposerDraft(key));
  const current = useRef(text);
  const update = useCallback<typeof setText>((value) => {
    const next = typeof value === "function" ? value(current.current) : value;
    // Lexical echoes programmatic changes. Rewriting an identical blank
    // would make a subsequent rejection look like it followed a user edit.
    if (current.current === next) return;
    current.current = next;
    writeComposerDraft(key, next);
    setText(next);
  }, [key]);

  useEffect(() => {
    const restore = (value: string) => {
      current.current = value;
      setText(value);
      restoreEditor(value);
    };
    restore(readComposerDraft(key));
    return subscribeComposerDraft(changed => {
      if (changed !== key) return;
      const next = readComposerDraft(key);
      if (current.current !== next) restore(next);
    });
  }, [key, restoreEditor]);

  return [text, update] as const;
}
