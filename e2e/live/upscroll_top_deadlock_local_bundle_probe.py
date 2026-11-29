"""部署前只读回归探针：把本地 web/dist 注入线上页面，验证上翻触顶修复。

只发 GET；登录走页面表单；不 POST sync、不发消息、不重启、不改服务端配置。
页面从线上获取，但 HTML 与 /mindfs/assets/* 由本地构建产物提供，因此测的是待部署 bundle。
PASS 条件与 upscroll_top_deadlock_probe.py 一致：快滚不连翻，合成/真实 wheel 各恢复一页。
"""

from __future__ import annotations

import importlib.util
import os
import re
import sys
from pathlib import Path
from urllib.parse import urlparse

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "e2e" / "live"))

spec = importlib.util.spec_from_file_location(
    "upscroll_probe", ROOT / "e2e" / "live" / "upscroll_top_deadlock_probe.py"
)
assert spec and spec.loader
probe = importlib.util.module_from_spec(spec)
spec.loader.exec_module(probe)

from harness import dump, load_env  # noqa: E402
from playwright.sync_api import sync_playwright  # noqa: E402

DIST = ROOT / "web" / "dist"


def build_html(api_base: str) -> bytes:
    html = (DIST / "index.html").read_bytes()
    # 线上服务端会往 index.html 注入这个 meta；本地构建文件里没有。
    meta = f'<meta name="mindfs-api-base-url" content="{api_base}">'.encode()
    return html.replace(b"</head>", meta + b"</head>")


def make_routes(html: bytes):
    def is_doc(url: str) -> bool:
        return urlparse(url).path == "/mindfs/"

    def is_asset(url: str) -> bool:
        return urlparse(url).path.startswith("/mindfs/assets/")

    def serve_doc(route) -> None:
        route.fulfill(status=200, content_type="text/html; charset=utf-8", body=html)

    def serve_asset(route) -> None:
        name = os.path.basename(urlparse(route.request.url).path)
        path = DIST / "assets" / name
        if not path.is_file():
            route.continue_()
            return
        if name.endswith(".js"):
            content_type = "text/javascript"
        elif name.endswith(".css"):
            content_type = "text/css"
        else:
            content_type = "application/octet-stream"
        route.fulfill(status=200, content_type=content_type, body=path.read_bytes())

    return is_doc, is_asset, serve_doc, serve_asset


def main() -> None:
    env = load_env()
    live = urlparse(env["MINDFS_LIVE_URL"])
    api_base = f"{live.scheme}://{live.netloc}{live.path.rstrip('/')}"
    html = build_html(api_base)
    asset = re.search(rb'src="(/mindfs/assets/index-[^"]+\.js)"', html)
    result: dict[str, object] = {
        "bundle": asset.group(1).decode() if asset else "unknown",
        "api_base": api_base,
    }

    with sync_playwright() as p:
        # 本地 HTML 让节点地址变成跨源请求；仅此探针进程放宽检查，不动生产页面。
        browser = p.chromium.launch(
            headless=True,
            args=["--disable-web-security", "--disable-features=PrivateNetworkAccessCheck"],
        )
        ctx = browser.new_context(service_workers="block", viewport={"width": 1440, "height": 900})
        page = ctx.new_page()
        page.add_init_script(probe.INIT_JS)
        probe.live_login(page, env)

        is_doc, is_asset, serve_doc, serve_asset = make_routes(html)
        page.route(is_doc, serve_doc)
        page.route(is_asset, serve_asset)
        page.goto(probe.URL, wait_until="domcontentloaded", timeout=60_000)
        page.wait_for_selector("[data-timeline-key]", state="attached", timeout=60_000)
        page.wait_for_timeout(2_000)
        result["root"] = page.evaluate(probe.ROOT_JS)

        for _ in range(14):
            page.evaluate(probe.TOP_JS)
            page.wait_for_timeout(900)
        result["after_fast_scroll"] = page.evaluate(probe.METRICS_JS)

        before = page.evaluate("() => window.__wins.length")
        page.evaluate(
            """() => {
              const r = window.__root;
              if (r) r.dispatchEvent(new WheelEvent('wheel', {
                deltaY: -500, bubbles: true, cancelable: true,
              }));
            }"""
        )
        page.wait_for_timeout(2_000)
        result["synthetic_wheel_added"] = (
            page.evaluate("() => window.__wins.length") - before
        )
        result["after_synthetic_wheel"] = page.evaluate(probe.METRICS_JS)

        page.evaluate(probe.TOP_JS)
        page.wait_for_timeout(500)
        row = page.locator("[data-timeline-key]").first
        box = row.bounding_box()
        if box:
            page.mouse.move(
                box["x"] + max(box["width"] / 2, 10),
                box["y"] + min(box["height"] / 2, 100),
            )
        before_native = page.evaluate("() => window.__wins.length")
        page.mouse.wheel(0, -700)
        page.wait_for_timeout(2_000)
        result["native_wheel_added"] = (
            page.evaluate("() => window.__wins.length") - before_native
        )
        result["after_native_wheel"] = page.evaluate(probe.METRICS_JS)
        browser.close()

    fast = result["after_fast_scroll"]
    result["pass"] = (
        int(fast["requests"]) <= 4
        and int(result["synthetic_wheel_added"]) >= 1
        and int(result["native_wheel_added"]) >= 1
        and bool(fast["lastMeta"] and fast["lastMeta"].get("hasMore"))
    )
    print(dump(result))
    if not result["pass"]:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
