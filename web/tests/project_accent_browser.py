"""Check live project recoloring on the isolated Router fixture."""
from playwright.sync_api import expect


def check_project_accent(browser, root, open_workspace):
    page, errors = open_workspace(browser, root, 390, 840, theme=True)
    page.set_default_timeout(15000)
    page.locator(".pr-tabs button").last.click()
    editor = page.locator("[data-composer-input] [contenteditable]").first
    expect(editor).to_be_visible()
    page.evaluate("""() => {
      snapshot.tools = { [snapshot.messages[0].id]: Array.from({length: 29}, (_, i) =>
        ({id:i+1, name:'project_inspect', status:'complete'})) };
      document.dispatchEvent(new Event('visibilitychange'));
    }""")
    group = page.get_by_text("29 个工具调用", exact=True).locator("../..")
    expect(group).to_be_visible()
    editor.click()
    page.keyboard.insert_text("保留草稿")
    old_border = None
    for theme, color, rgb in [("dark", "#f59e0b", "rgb(245, 158, 11)"),
                              ("light", "#7c6bd6", "rgb(124, 107, 214)")]:
        page.evaluate("""([theme, color]) => {
          document.documentElement.dataset.theme = theme;
          changeColor(color);
        }""", [theme, color])
        expect(page.locator(".pr-tabs [aria-pressed=true]")).to_have_css("color", rgb)
        expect(page.locator(".mindfs-agent-memory-badge")).to_have_css("color", rgb)
        expect(page.get_by_role("button", name="编辑消息").first).to_have_css("color", rgb)
        expect(page.locator("nav [aria-selected=true]")).to_have_css("color", rgb)
        expect(page.locator("[data-composer-input]")).to_have_css("border-top-color", rgb)
        expect(editor).to_contain_text("保留草稿")
        border = group.evaluate("el => getComputedStyle(el).borderTopColor")
        assert border != old_border
        old_border = border
    expect(page.locator("nav [role=tab]")).to_have_count(4)
    for tab in page.locator("nav [role=tab]").all():
        tab.click()
        expect(tab).to_have_css("color", rgb)
        expect(tab.locator("svg")).to_have_css("color", rgb)
    page.locator(".mindfs-agent-memory-badge").click()
    expect(page.locator("dialog[aria-labelledby=agent-memory-title] button").last).to_have_css("background-color", rgb)
    assert not errors, errors
    page.close()
