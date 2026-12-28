"""Verify a real virtual timeline while reading upwards past delayed images."""
from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright


def run(page):
    page.set_content('<div id="root"></div><div id="preview" class="markdown-viewer"></div>')
    page.add_style_tag(path="src/styles/markdown.css")
    page.add_script_tag(path=str(bundle))
    page.wait_for_selector('[data-index="0"]')
    page.eval_on_selector("#scroll", "s=>s.scrollTop=6600")
    page.wait_for_selector('[data-index="40"]')
    # Start a backward scroll, then finish a tall image above the viewport.
    drift = page.evaluate("""async () => {
      const el = document.querySelector('#scroll')
      const row = i => document.querySelector('[data-index="'+i+'"]')
      const frame = () => new Promise(requestAnimationFrame)
      await frame(); await frame(); await frame()
      el.scrollTop = 6440
      await frame()
      const y = () => row(40).getBoundingClientRect().top
      const before = y()
      row(36).firstChild.style.height = '960px'
      await frame(); await frame(); await frame()
      const above = y() - before
      row(40).firstChild.style.height = '940px'
      await frame(); await frame(); await frame()
      return [above, y() - before]
    }""")
    initial = page.locator("#preview img")
    initial.evaluate("img=>img.decode()")
    height = initial.bounding_box()["height"]
    page.evaluate("document.dispatchEvent(new Event('remount'))")
    placeholder = page.locator("#preview span")
    assert abs(placeholder.bounding_box()["height"] - height) <= 1
    print("Reading position drift (px)", drift)
    assert all(abs(distance) <= 1 for distance in drift)


if __name__ == "__main__":
    bundle = Path("node_modules/.cache/timeline-resize.js")
    bundle.parent.mkdir(parents=True, exist_ok=True)
    # Substitute a delayed blob without network access or credentials.
    subprocess.run(["node", "-e", """
      require('esbuild').build({
        entryPoints:['tests/fixtures/timeline-resize.tsx'], bundle:true,
        define:{'import.meta.env':'{}'}, outfile:process.argv[1],
        plugins:[{name:'fixture', setup(build) {
          build.onResolve({filter:/useProtectedBlobUrl$/},()=>({path:'blob',namespace:'fixture'}))
          build.onLoad({filter:/.*/,namespace:'fixture'},()=>({contents:`
            let first = true;
            export const protectedBlobNode = () => "fixture";
            export function useProtectedBlobUrl() {
              if (!first) return ''
              first = false
              return 'data:image/svg+xml,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="900" height="800"/>')
            }
          `}))
        }}]
      })
    """, str(bundle)], check=True)
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch()
        for width in (390, 1280):
            run(browser.new_page(viewport={"width": width, "height": 800}))
        browser.close()
