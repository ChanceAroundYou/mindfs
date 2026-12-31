"""Run from web/ with the repository Python environment."""
from pathlib import Path
import subprocess

from playwright.sync_api import expect, sync_playwright

bundle = Path("node_modules/.cache/composer-desktop.js")
subprocess.run(["node_modules/.bin/esbuild", "tests/fixtures/composer-desktop.tsx", "--bundle",
                "--define:import.meta.env={}", f"--outfile={bundle}", "--log-level=error"], check=True)

with sync_playwright() as playwright:
    browser = playwright.chromium.launch(args=["--password-store=basic"])
    page = browser.new_page(viewport={"width": 1024, "height": 800}, locale="zh-CN")
    page.set_default_timeout(5000)
    # The fixture uses the real composer. Its attachment and history interactions are local.
    page.route("**/*", lambda route: route.abort())
    page.set_content('<div id="root" style="width:460px"></div>')
    page.add_style_tag(path="src/styles/tokens.css")
    page.add_style_tag(path=str(bundle.with_suffix(".css")))
    page.add_script_tag(path=str(bundle))
    editor = page.locator(".token-editor-input").first

    def enter_text(text):
        editor.fill(text)
        expect(editor).to_have_text(text, use_inner_text=True)
        editor.press("Control+End")

    def caret():
        return editor.evaluate("""el => {
            const range = getSelection().getRangeAt(0);
            const prefix = range.cloneRange();
            prefix.selectNodeContents(el);
            prefix.setEnd(range.startContainer, range.startOffset);
            return prefix.toString().length;
        }""")

    multiline = "第一行文字\n第二行文字\n第三行文字"
    enter_text(multiline)
    editor.press("ArrowUp")
    expect(editor).to_have_text(multiline, use_inner_text=True)
    assert 5 < caret() <= 10
    editor.press("ArrowUp")
    assert caret() <= 5
    editor.press("ArrowUp")
    expect(editor).to_have_text("newer")
    editor.press("ArrowDown")
    expect(editor).to_have_text(multiline, use_inner_text=True)

    enter_text(multiline)
    editor.press("Shift+Enter")
    editor.press("ArrowUp")
    expect(editor).to_have_text(multiline, use_inner_text=True)
    assert 10 <= caret() < 15
    editor.press("Control+a")
    editor.press("Backspace")
    expect(editor).to_have_text("")

    wrapped = "word " * 40 + "last"
    enter_text(wrapped)
    editor.press("ArrowUp")
    expect(editor).to_have_text(wrapped)
    assert 0 < caret() < len(wrapped)
    editor.press("Control+Home")
    editor.press("ArrowUp")
    expect(editor).to_have_text("newer")
    editor.press("ArrowDown")
    expect(editor).to_have_text(wrapped)
    editor.press("Control+Home")
    editor.press("Shift+ArrowRight")
    editor.press("ArrowUp")
    expect(editor).to_have_text(wrapped)

    enter_text(multiline)
    editor.press("Control+Home")
    editor.press("ArrowUp")
    expect(editor).to_have_text("newer")
    editor.press("ArrowUp")
    expect(editor).to_have_text("older")
    editor.press("ArrowDown")
    expect(editor).to_have_text("newer")
    editor.press("ArrowDown")
    expect(editor).to_have_text(multiline, use_inner_text=True)

    hint = page.locator(".chat-attachment-drop")
    conversation = page.get_by_test_id("conversation")

    def transfer(*names):
        return page.evaluate_handle("""names => {
            const transfer = new DataTransfer();
            for (const name of names) transfer.items.add(new File(['sample'], name, {type: 'text/plain'}));
            return transfer;
        }""", names)

    files = transfer("notes.txt", "report.txt")
    conversation.locator("p").dispatch_event("dragover", {"dataTransfer": files})
    expect(hint).to_be_visible()
    conversation.locator("p").dispatch_event("drop", {"dataTransfer": files})
    expect(hint).to_have_count(0)
    for name in ("notes.txt", "report.txt"):
        expect(page.get_by_text(name, exact=True)).to_have_count(1)
    expect(editor).to_have_text(multiline, use_inner_text=True)

    file = transfer("editor.txt")
    editor.dispatch_event("dragover", {"dataTransfer": file})
    expect(hint).to_be_visible()
    editor.dispatch_event("drop", {"dataTransfer": file})
    expect(hint).to_have_count(0)
    expect(page.get_by_text("editor.txt", exact=True)).to_have_count(1)

    other = page.get_by_test_id("other-conversation")
    file = transfer("other.txt")
    other.dispatch_event("dragover", {"dataTransfer": file})
    expect(other.locator(".chat-attachment-drop")).to_be_visible()
    other.dispatch_event("drop", {"dataTransfer": file})
    expect(other.get_by_text("other.txt", exact=True)).to_have_count(1)
    expect(page.get_by_text("other.txt", exact=True)).to_have_count(1)

    text = page.evaluate_handle("""() => {
        const transfer = new DataTransfer();
        transfer.setData('text/plain', 'ordinary text drag');
        return transfer;
    }""")
    conversation.dispatch_event("dragover", {"dataTransfer": text})
    expect(hint).to_have_count(0)

    outside = page.locator("body")
    file = transfer("abandoned.txt")
    conversation.dispatch_event("dragenter", {"dataTransfer": file})
    expect(hint).to_be_visible()
    conversation.dispatch_event("dragleave", {"dataTransfer": file, "relatedTarget": outside.element_handle()})
    expect(hint).to_have_count(0)
    expect(page.get_by_text("abandoned.txt", exact=True)).to_have_count(0)

    page.set_viewport_size({"width": 390, "height": 800})
    conversation.dispatch_event("dragover", {"dataTransfer": files})
    expect(hint).to_have_count(0)
    browser.close()
    print("Desktop composer history and attachments passed")
