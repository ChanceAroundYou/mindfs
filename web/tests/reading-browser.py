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
              window.saved = () => new Map(JSON.parse(localStorage.getItem('mindfs.reading.v1')||'[]')).get('test::paging-test');
              window.visibleContent = () => scrollBox().firstElementChild.checkVisibility({opacityProperty:true,visibilityProperty:true});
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
        # An unavailable page must not leave the viewport at the head of
        # the tail window, or replace the saved position with that row.
        saved = page.evaluate("saved()")
        assert saved and saved["seq"] < 233, saved
        page.evaluate("check.failOlder(true); check.paging()")
        page.wait_for_function("document.querySelector('[data-index]') && visibleContent() && gap()<2")
        page.wait_for_timeout(400)
        assert page.evaluate("saved()") == saved
        page.evaluate("check.short()")
        page.wait_for_timeout(300)
        assert page.evaluate("saved()") == saved
        page.evaluate("check.failOlder(false)")
        page.evaluate("check.setPagingDelay(140)")
        page.evaluate("""() => {
          window.painted = [];
          check.paging();
          requestAnimationFrame(function sample() {
            if (visibleContent() && document.querySelector('[data-index]')) painted.push(marker());
            if (!window.sampleDone) requestAnimationFrame(sample);
          });
        }""")
        page.wait_for_function("painted.length >= 6")
        painted = page.evaluate("window.sampleDone=true; painted")
        assert painted and all(key == old[0] and abs(y-old[1])<3 for key,y in painted), (old,painted[:12])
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
        # A gesture during a pending read takes control before the next paint.
        mount()
        page.evaluate("""saved => {
          localStorage.setItem('mindfs.reading.v1', JSON.stringify([['test::paging-test',saved]]));
          check.setPagingDelay(350);
          check.paging();
        }""", saved)
        page.wait_for_function("check.prepends()===1 && !visibleContent()")
        page.evaluate("""() => {
          scrollBox().dispatchEvent(new WheelEvent('wheel',{deltaY:120}));
          scrollBox().scrollTop=2100;
        }""")
        assert page.evaluate("visibleContent()")
        # Virtual rows replace estimated heights with measurements. Compare
        # the actual reading row before/after the response, not scrollTop.
        page.wait_for_timeout(150)
        takeover = page.evaluate("marker()")
        page.wait_for_timeout(750)
        after = page.evaluate("marker()")
        assert takeover[0] == after[0] and abs(takeover[1]-after[1])<3, (takeover, after)
        assert page.evaluate("check.prepends()===1 && saved()?.seq>=233"), page.evaluate("[check.prepends(), saved()]")
        # Three successful reads take longer than the per-stall timeout.
        mount()
        page.evaluate("""() => {
          localStorage.setItem('mindfs.reading.v1', JSON.stringify([
            ['test::paging-test',{id:'p-219-9',seq:220,offset:-29}]
          ]));
          check.setPagingDelay(750);
          check.paging();
        }""")
        page.wait_for_function("visibleContent() && marker()[0]==='paging-test:p-219-9' && Math.abs(marker()[1]+29)<3")
        assert page.evaluate("check.prepends()===2")
        # A tap is not a scroll. Keep restoring through pointer down/up.
        mount()
        page.evaluate("check.setPagingDelay(250); check.paging()")
        page.wait_for_function("check.prepends()===1 && !visibleContent()")
        page.mouse.click(140, 320)
        page.wait_for_function("visibleContent() && marker()[0]==='paging-test:p-219-9'")
        # A deep stale ID must not fetch 29 older windows. A real deep
        # position must still work, and clicking latest must reach the tail.
        for seq, row_id in [(1, "deleted"), (4, "p-3-9")]:
            mount()
            page.evaluate("""anchor => {
              localStorage.setItem('mindfs.reading.v1', JSON.stringify([['test::paging-test', anchor]]));
              check.paging();
            }""", dict(id=row_id, seq=seq, offset=-29))
            page.wait_for_function("check.prepends()>0 && visibleContent()")
            if seq == 1:
                assert page.evaluate("check.prepends()===1 && gap()<2 && !saved()")
            else:
                assert page.evaluate("check.prepends()<=4 && marker()[0]==='paging-test:p-3-9'"), page.evaluate("[check.prepends(),marker()]")
                button.click()
                page.wait_for_function("gap()<2 && scrollBox().innerText.includes('Answer 240')")
        # An idle tab must not delete another reader's newer position on exit.
        mount()
        page.evaluate("check.paging()")
        page.wait_for_function("scrollBox().scrollTop>0 && gap()<2")
        page.evaluate("""anchor => {
          localStorage.setItem('mindfs.reading.v1', JSON.stringify([['test::paging-test', anchor]]));
          check.short();
        }""", saved)
        page.wait_for_function("scrollBox().innerText.includes('User question 0')")
        assert page.evaluate("saved()") == saved
        # A search request is consumed once, even if the panel remounts.
        mount()
        page.evaluate("check.search(21,'first')")
        page.wait_for_function("document.querySelector('[data-session-seq=\"21\"]') && gap()>500")
        button.click()
        page.wait_for_function("gap()<2")
        page.evaluate("check.toggle()")
        page.wait_for_function("!document.querySelector('[data-mindfs-session-content-width]')")
        page.evaluate("check.toggle()")
        page.wait_for_timeout(600)
        assert page.evaluate("gap()<2")
        page.evaluate("check.search(21,'second')")
        page.wait_for_function("document.querySelector('[data-session-seq=\"21\"]') && gap()>500")
        # Missing result and failed virtual reveal must keep the same reading row.
        page.wait_for_timeout(550)
        before = page.evaluate("marker()")
        page.evaluate("check.search(999999,'absent')")
        page.wait_for_timeout(300)
        assert page.evaluate("marker()") == before
        page.evaluate("""() => {
          const box = scrollBox(), query = box.querySelector.bind(box);
          window.blocked = 0;
          box.querySelector = selector => {
            if (selector.startsWith('[data-reading-index=') && blocked < 40) {
              blocked++;
              return null;
            }
            return query(selector);
          };
          check.search(3,'unmounted');
        }""")
        page.wait_for_function("blocked === 40")
        page.wait_for_timeout(600)
        after = page.evaluate("marker()")
        assert before[0] == after[0] and abs(before[1]-after[1]) < 3, (before,after)
        # Removing a target while I/O is pending cancels the old request.
        mount()
        page.evaluate("localStorage.removeItem('mindfs.reading.v1');check.setPagingDelay(300);check.paging()")
        page.wait_for_function("scrollBox().scrollTop>0 && gap()<2")
        page.evaluate("check.search(220,'cancel')")
        page.wait_for_function("check.prepends()===1")
        page.evaluate("check.jump(0)")
        page.wait_for_timeout(800)
        assert page.evaluate("check.prepends()===1 && gap()<2")
        page.evaluate("scrollBox().firstElementChild.style.paddingBottom='450px'")
        page.wait_for_timeout(250)
        assert page.evaluate("gap()<2"), "cancelled search broke following"
        # Router tool rows have no exchange seq of their own.
        page.evaluate("check.router('project-tools',true)")
        page.wait_for_function("scrollBox().innerText.includes('Question 0')")
        page.evaluate("""() => {
          window.toolTop = () => document.querySelector('[data-reading-index="7"]').firstElementChild.getBoundingClientRect().top-scrollBox().getBoundingClientRect().top;
          scrollBox().dispatchEvent(new WheelEvent('wheel', {deltaY:-100}));
          scrollBox().scrollTop += toolTop()+4;
        }""")
        page.wait_for_function("Math.abs(toolTop()+4)<2")
        page.evaluate("check.router('project-b')")
        page.wait_for_function("!scrollBox().innerText.includes('Question 0')")
        tool = page.evaluate("new Map(JSON.parse(localStorage.getItem('mindfs.reading.v1'))).get('project-tools')")
        assert tool and tool["seq"] == 6 and tool["id"] == "project-m2-1", tool
        page.evaluate("check.router('project-tools')")
        page.wait_for_function("visibleContent() && scrollBox().innerText.includes('Question 0') && Math.abs(toolTop()+4)<2")
        page.close()
        print(width, "passed")
    browser.close()
