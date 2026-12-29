import { expect, test, vi } from "vitest";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { handleTaskComposerPaste, TaskComposerAttachments } from "../src/components/task/TaskComposerAttachments";
import { I18nProvider } from "../src/i18n";

const image = { type: "image/png", name: "image.png" } as File;
function clipboard() {
  return { preventDefault: vi.fn(), clipboardData: { items: [{ kind: "file", type: "image/png", getAsFile: () => image }] } } as any;
}

test("shared paste appends images only when attachment input is enabled", () => {
  const add = vi.fn();
  const event = clipboard();
  handleTaskComposerPaste(event, false, add);
  expect(add).toHaveBeenCalledWith([image]);
  expect(event.preventDefault).toHaveBeenCalledOnce();
  const disabled = clipboard();
  handleTaskComposerPaste(disabled, true, add);
  handleTaskComposerPaste(disabled, false);
  expect(disabled.preventDefault).not.toHaveBeenCalled();
  expect(add).toHaveBeenCalledOnce();
});

test("shared attachment UI keeps file input optional and displays pending files", () => {
  const props = { attachments: [{ id: "1", file: image, isImage: false }], disabled: false, onRemove: () => {}, inputRef: React.createRef<HTMLInputElement>() };
  const render = (onChange?: React.ChangeEventHandler<HTMLInputElement>) => renderToStaticMarkup(React.createElement(I18nProvider, null, React.createElement(TaskComposerAttachments, { ...props, onChange, inputTestId: "attach" })));
  expect(render(() => {})).toContain('data-testid="attach"');
  expect(render(() => {})).toContain("image.png");
  expect(render()).not.toContain('data-testid="attach"');
});
