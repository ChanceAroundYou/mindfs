"""Serve a local Vite build under /mindfs and verify Chromium's actual offline cache."""
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import sys
from threading import Thread
from playwright.sync_api import sync_playwright

root = Path(sys.argv[1]).resolve()
worker = (root / "mindfs/service-worker.js").read_text()
workspace = json.loads(worker.split("const WORKSPACE_URLS = ")[1].split(";")[0])
assert all(any(name in path for path in workspace) for name in ("CodeTextEditor-", "WorkflowCanvas-", "App-"))

class Static(SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        if self.path == "/mindfs/fixture":
            self.send_response(200)
            self.send_header("Content-Type", "text/html")
            self.end_headers()
            self.wfile.write(b"<!doctype html><title>Offline fixture</title>")
        else:
            super().do_GET()

with ThreadingHTTPServer(("127.0.0.1", 0), partial(Static, directory=root)) as server, sync_playwright() as pw:
    Thread(target=server.serve_forever, daemon=True).start()
    browser = pw.chromium.launch()
    context = browser.new_context()
    page = context.new_page()
    page.goto(f"http://127.0.0.1:{server.server_port}/mindfs/fixture")
    page.evaluate("async () => { await navigator.serviceWorker.register('./service-worker.js'); await navigator.serviceWorker.ready; }")
    page.wait_for_function("!!navigator.serviceWorker.controller")
    assert page.evaluate("async urls => (await Promise.all(urls.map(u => caches.match(u)))).every(r => !r)", workspace)
    page.evaluate("navigator.serviceWorker.controller.postMessage({type:'mindfs:cache-workspace'})")
    page.wait_for_function("async () => !!(await caches.match('./__mindfs_workspace_cached__'))")
    context.set_offline(True)
    failures = page.evaluate("""async urls => {
      const failed = [];
      for (const url of urls) {
        try {
          const response = await fetch(url);
          if (!response.ok || !(await response.arrayBuffer()).byteLength) failed.push(url);
        } catch { failed.push(url); }
      }
      return failed;
    }""", workspace)
    assert not failures, failures
    response = page.goto(f"http://127.0.0.1:{server.server_port}/mindfs/", wait_until="domcontentloaded")
    assert response.ok and page.locator("#root").count() == 1
    print("Offline shell and", len(workspace), "workspace assets passed")
    browser.close()
    server.shutdown()
