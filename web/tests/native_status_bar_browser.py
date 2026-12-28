"""Run the native lifecycle with the real Router tab CSS and a recording Capacitor bridge."""
from pathlib import Path
import subprocess
from playwright.sync_api import sync_playwright


def verify(page, bundle):
    page.set_content("""
      <style>body{margin:0;background:var(--mindfs-topbar-bg)}
        header{padding-top:var(--mindfs-safe-area-top)}
        .pr-tabs{justify-content:center; padding-left:64px}</style>
      <header class="pr-tabs"><div role="group">
        <button aria-pressed="false">任务看板</button>
        <button aria-pressed="true">项目对话</button>
      </div></header><div id="root"></div>
    """)
    for style in ["tokens", "themeDark", "themeMeadow", "themeMoss"]:
        page.add_style_tag(path=f"src/styles/{style}.css")
    page.add_style_tag(path="src/components/task/projectWorkspace.css")
    page.evaluate("""() => {
      document.documentElement.style.setProperty('--mindfs-safe-area-top','42px');
      document.documentElement.dataset.theme = 'light';
      window.__MIND_FS_NATIVE_PLATFORM__ = 'android';
      window.Capacitor = { isPluginAvailable: name => name === 'StatusBar' };
      window.calls = [];
    }""")
    page.add_script_tag(path=str(bundle))
    page.wait_for_function("window.calls.length > 0", timeout=4000)
    assert page.evaluate("calls.at(-1)") == ["LIGHT", "#ffffff"], page.evaluate("calls")
    page.evaluate("""() => {
      const group = document.querySelector('[role=group]');
      group.querySelectorAll('button').forEach(b => b.setAttribute('aria-pressed', b.ariaPressed==='true'?'false':'true'));
      group.append(document.createElement('span'));
    }""")
    page.evaluate("new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true))))")
    assert page.evaluate("calls.length") == 1
    for theme, style, color in [("dark", "DARK", "#020617"), ("meadow", "LIGHT", "#f4efe6"),
                                ("moss", "LIGHT", "#dfe5d4"), ("light", "LIGHT", "#ffffff")]:
        page.evaluate("t=>document.documentElement.dataset.theme=t", theme)
        page.wait_for_function("pair=>calls.at(-1).join()===pair.join()", arg=[style, color], timeout=3000)
    page.evaluate("document.documentElement.removeAttribute('data-theme')")
    page.emulate_media(color_scheme="dark")
    page.wait_for_function("calls.at(-1)[0]==='DARK'", timeout=3000)
    page.evaluate("() => {calls.length=0; dispatchEvent(new Event('mindfs:native-theme-changed'))}")
    page.wait_for_function("calls.at(-1)?.[0]==='DARK'", timeout=3000)


if __name__ == "__main__":
    bundle = Path("node_modules/.cache/native-status-bar.js")
    bundle.parent.mkdir(parents=True, exist_ok=True)
    subprocess.run(["node", "-e", """
      require('esbuild').build({
        stdin:{contents:`
          import React from 'react';
          import {createRoot} from 'react-dom/client';
          import {useNativeShellLifecycle} from './src/app/useNativeShellLifecycle';
          function Shell(){useNativeShellLifecycle();return null}
          createRoot(document.querySelector('#root')).render(React.createElement(Shell))
        `,resolveDir:process.cwd()},
        bundle:true, define:{'import.meta.env':'{}'}, outfile:process.argv[1],
        plugins:[{name:'fixture', setup(build) {
          build.onResolve({filter:/^@capacitor\\/status-bar$/},()=>({path:'bar',namespace:'fixture'}))
          build.onLoad({filter:/.*/,namespace:'fixture'},()=>({contents:`
            export const Style={Dark:'DARK',Light:'LIGHT'}
            export const StatusBar={
              async setOverlaysWebView(){},
              async setStyle({style}){this.style=style},
              async setBackgroundColor({color}){window.calls.push([this.style,color])}
            }
          `}))
        }}]
      })
    """, str(bundle)], check=True)
    with sync_playwright() as pw:
        browser = pw.chromium.launch()
        verify(browser.new_page(viewport={"width": 390, "height": 844}), bundle)
        browser.close()
        print("Native status bar theme and Router tab checks passed")
