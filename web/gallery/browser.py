"""Offline smoke and visual matrix. Run from web with python3 gallery/browser.py."""
from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright

out = Path("node_modules/.cache/gallery")
out.mkdir(parents=True, exist_ok=True)
subprocess.run(["node_modules/.bin/esbuild", "gallery/main.tsx", "--bundle", "--jsx=automatic",
                "--define:import.meta.env={}", "--format=esm", "--splitting", "--outdir="+str(out), "--entry-names=ui", "--log-level=error",
                "--loader:.woff2=file", "--loader:.woff=file", "--loader:.ttf=file"], check=True)

def contrast(a, b):
    def lum(rgb):
        c = [x/255 for x in rgb[:3]]
        return sum(w*(x/12.92 if x <= .04045 else ((x+.055)/1.055)**2.4)
                   for w,x in zip((.2126,.7152,.0722),c))
    low,high = sorted([lum(a),lum(b)])
    return (high+.05)/(low+.05)

with sync_playwright() as pw:
    browser = pw.chromium.launch()
    for w in (390, 1280):
        page = browser.new_page(viewport={"width":w,"height":880},locale="zh-CN")
        page.set_default_timeout(6500)
        errors=[]
        page.on("pageerror",lambda error: errors.append(str(error)))
        attempts = []
        def fixture(route):
            name = route.request.url.split("/")[-1].split("?")[0]
            if not name:
                return route.fulfill(content_type="text/html", body='<body style="margin:0"><div id="gallery"></div></body>')
            if name.startswith("WorkflowCanvas-") and name.endswith(".js"):
                attempts.append(name)
                if len(attempts) == 1:
                    return route.abort()
            if (out/name).is_file():
                return route.fulfill(path=out/name)
            return route.abort()
        page.route("**/*", fixture)
        page.goto("https://fixture.invalid/")
        page.add_style_tag(path=out/"ui.css")
        page.add_script_tag(type="module",url="https://fixture.invalid/ui.js")
        page.get_by_role("button", name="light", exact=True).wait_for()
        page.wait_for_timeout(500)
        assert not errors, errors
        for theme in ("light","dark","meadow","moss"):
            page.get_by_role("button",name=theme,exact=True).click()
            page.wait_for_timeout(350)
            assert page.locator("article").count() == 6
            assert page.evaluate("document.documentElement.scrollWidth<=innerWidth")
            badge = page.locator('[data-gallery="session-worktree"] [role="img"]')
            saving = page.get_by_role("button", name="请求缩减 32K")
            pressure = page.get_by_role("button", name="请求缩减 57.3K")
            amber = pressure.evaluate("el => getComputedStyle(el).color")
            assert amber == "rgb(245, 158, 11)", (theme, amber)
            assert pressure.bounding_box()["height"] == saving.bounding_box()["height"]
            enabled = page.locator('[data-worktree="enabled"]').first
            for icon in (badge, enabled):
                assert icon.inner_text() == "" and icon.locator("svg").count() == 1
            assert badge.evaluate("""el => {
              const s = getComputedStyle(el);
              return s.borderTopWidth === "0px" && s.backgroundColor === "rgba(0, 0, 0, 0)"
                && s.pointerEvents === "auto" && el.offsetHeight === 14 && el.offsetWidth === 14;
            }""")
            assert badge.evaluate("el => getComputedStyle(el).color") == saving.evaluate("el => getComputedStyle(el).color")
            for icon in page.locator('[data-worktree="enabled"]').all():
                assert icon.evaluate("""el => {
                  const ref = document.createElement("span");
                  el.append(ref);
                  ref.style.color = "var(--status-ok)";
                  const matches = getComputedStyle(el).color === getComputedStyle(ref).color;
                  ref.remove();
                  return matches;
                }""")
            colors=page.locator("[data-tone]").evaluate_all("""spans => spans.map(el=>{
                const rgb=s=>s.match(/[0-9]+/g).map(Number);
                return [rgb(getComputedStyle(el).color),rgb(getComputedStyle(el.closest("section")).backgroundColor)];
            })""")
            ratios=[round(contrast(*pair),2) for pair in colors]
            print(w,theme,ratios)
            assert len(ratios)==3 and min(ratios)>=4.5
            page.screenshot(path=out/f"{w}-{theme}.png",full_page=True)
            page.get_by_role("button",name="查看详情").click()
            page.get_by_role("dialog").wait_for()
            page.keyboard.press("Escape")
            page.get_by_role("dialog").wait_for(state="hidden")
            assert page.get_by_role("button",name="查看详情").evaluate("el=>document.activeElement===el")
            page.locator('[role=combobox]').first.click()
            menu=page.get_by_role("listbox")
            menu.wait_for()
            box=menu.bounding_box()
            assert box["x"]>=0 and box["x"]+box["width"]<=w+1 and box["y"]>=0 and box["y"]+box["height"]<=881
            page.keyboard.press("Escape")
            page.locator('button[aria-haspopup=dialog]').first.click()
            page.get_by_role("dialog").get_by_role("button").last.click()
            assert not errors, errors
        assert not attempts
        page.get_by_role("button",name="切换画布").click()
        page.get_by_role("button",name="重试").click()
        page.get_by_test_id("workflow-canvas-readonly").wait_for(state="attached")
        assert len(attempts) == 2, attempts
        assert all("Failed to fetch dynamically imported module" in e for e in errors), errors
        page.close()
    browser.close()
