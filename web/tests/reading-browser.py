"""Run from web/. Exercise the real SessionViewer with in-memory history."""
from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright

bundle = Path("node_modules/.cache/reading.js")
subprocess.run(["node_modules/.bin/esbuild", "tests/session-virtualization.tsx", "--bundle",
                "--define:import.meta.env={}", f"--outfile={bundle}", "--log-level=error",
                "--loader:.woff2=file", "--loader:.woff=file", "--loader:.ttf=file"], check=True)
with sync_playwright() as pw:
    browser = pw.chromium.launch()
    for width in (390, 1024):
        page = browser.new_page(viewport={"width": width, "height": 780}, locale="zh-CN")
        page.set_default_timeout(8000)
        page.on("pageerror", lambda e: print(e))
        page.route("**/*", lambda route: route.fulfill(content_type="text/html", body='<body style="margin:0"><div id="root"></div></body>'))
        def mount():
            page.goto("https://fixture.invalid/")
            page.add_script_tag(path=str(bundle))
            page.wait_for_function("!!window.check")
            page.evaluate("""() => {
              window.scrollBox = () => document.querySelector('[data-mindfs-session-content-width]').parentElement;
              window.gap = () => {const el=scrollBox();return el.scrollHeight-el.scrollTop-el.clientHeight};
              window.marker = () => {
                const y=scrollBox().getBoundingClientRect().top;
                const row=[...document.querySelectorAll('[data-timeline-key]')].find(e=>e.getBoundingClientRect().bottom>y+1);
                return [row?.dataset.timelineKey, row?.getBoundingClientRect().top-y];
              };
            }""")
        mount()
        # A vanished streaming row has no cursor. Reopening must never walk
        # backwards through unrelated history looking for its old transient ID.
        page.evaluate("""localStorage.setItem('mindfs.reading.v1', JSON.stringify([
          ['test::paging-test', {id:'expired-live-row', seq:0, offset:-52}]
        ]))""")
        page.evaluate("check.setPagingDelay(65)")
        page.evaluate("check.paging()")
        page.wait_for_timeout(1300)
        assert page.evaluate("check.prepends() === 0 && gap() < 2"), page.evaluate("[check.prepends(),gap(),marker()]")
        page.evaluate("check.setPagingDelay(0)")
        page.evaluate("scrollBox().scrollTop -= Math.floor(scrollBox().clientHeight/2)")
        page.wait_for_timeout(350)
        assert page.evaluate("gap() > 20"), "shallow reading should not snap back while open"
        page.evaluate("check.short()")
        page.wait_for_timeout(250)
        page.evaluate("check.paging()")
        page.wait_for_timeout(600)
        page.wait_for_function("document.querySelector('[data-index]') && gap() < 2")
        page.wait_for_timeout(350)
        # Late content growth must follow the tail even after settling.
        page.evaluate("scrollBox().firstElementChild.style.paddingBottom='480px'")
        page.wait_for_timeout(450)
        assert page.evaluate("gap()<2"), page.evaluate("[gap(),marker()]")
        page.evaluate("scrollBox().firstElementChild.style.paddingBottom=''")
        page.wait_for_timeout(300)
        page.evaluate("scrollBox().scrollTop=0")
        page.wait_for_function("check.prepends()>0")
        page.wait_for_timeout(700)
        page.evaluate("scrollBox().scrollTop=1700")
        page.wait_for_timeout(550)
        old = page.evaluate("marker()")
        assert old[0], old
        page.evaluate("check.short()")
        page.wait_for_timeout(300)
        page.evaluate("check.setPagingDelay(140)")
        page.evaluate("check.paging()")
        page.wait_for_timeout(1500)
        def verify():
            now = page.evaluate("marker()")
            assert now[0] == old[0] and abs(now[1]-old[1]) < 3, (width,old,now,page.evaluate("localStorage.getItem('mindfs.reading.v1')"))
        verify()
        # A late restore must not move another session. Reopen before its
        # initial read finishes, then check the saved anchor again after refresh.
        page.evaluate("check.short()")
        page.wait_for_timeout(220)
        page.evaluate("check.setPagingDelay(350)")
        page.evaluate("check.paging()")
        page.wait_for_function("!scrollBox().innerText.includes('User question 0')")
        page.evaluate("check.short()")
        page.wait_for_timeout(650)
        assert page.evaluate("scrollBox().innerText.includes('User question 0')")
        mount()
        page.evaluate("check.paging()")
        page.wait_for_timeout(1100)
        verify()
        button = page.locator("button[aria-keyshortcuts=ArrowUp]")
        button.press("ArrowUp")
        page.wait_for_timeout(600)
        assert page.evaluate("""[...document.querySelectorAll('[data-user-message-index]')].some(e=>
          Math.abs(e.getBoundingClientRect().top-scrollBox().getBoundingClientRect().top-8)<3)"""), page.evaluate("marker()")
        button.click()
        page.wait_for_function("gap() < 2")
        page.wait_for_timeout(350)
        assert not button.count()
        page.evaluate("check.replaceSession({key:'split-turn', exchanges:[]})")
        page.wait_for_function("gap() < 2 && scrollBox().scrollTop > 800")
        page.wait_for_timeout(400)
        page.evaluate("scrollBox().dispatchEvent(new WheelEvent('wheel',{deltaY:-220})); scrollBox().scrollTop -= 220")
        button.press("ArrowUp")
        page.wait_for_function("document.querySelector('[data-user-message-index]') && scrollBox().scrollTop < 60")
        button.click()
        page.wait_for_function("gap() < 2")
        page.wait_for_timeout(350)
        page.evaluate("scrollBox().scrollTop = 1450")
        page.wait_for_timeout(350)
        page.evaluate("""() => {
          window.paragraphTop = () => document.querySelectorAll('[data-session-seq=\"2\"] p')[32]?.getBoundingClientRect().top-scrollBox().getBoundingClientRect().top;
          window.paragraph = paragraphTop();
        }""")
        page.evaluate("check.router('project-a',true)")
        page.wait_for_timeout(300)
        page.wait_for_function("scrollBox().innerText.includes('User question 0') && gap()<2")
        page.evaluate("scrollBox().dispatchEvent(new WheelEvent('wheel',{deltaY:-220})); scrollBox().scrollTop=202")
        page.wait_for_timeout(350)
        page.evaluate("check.router('project-b')")
        page.wait_for_timeout(300)
        assert page.evaluate("gap()") < 2
        page.evaluate("check.router('project-a')")
        page.wait_for_timeout(750)
        page.wait_for_function("scrollBox().innerText.includes('User question 0') && Math.abs(scrollBox().scrollTop-202)<3")
        page.evaluate("check.router('')")
        # On re-entry the prompt is on a different page, so absolute scrollTop
        # changes. The same paragraph must keep its screen position.
        page.wait_for_function("() => document.querySelector('[data-session-seq] p') && Math.abs(paragraphTop()-paragraph)<3")
        page.close()
        print(width, "passed")
    browser.close()
