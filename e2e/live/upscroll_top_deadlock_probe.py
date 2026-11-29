"""上线后只读回归探针：快速上翻到顶部后仍能继续加载更早消息。

只发 GET；登录走页面表单；不 POST sync、不发消息、不重启、不改服务端配置。
PASS 条件：14 步 900ms 快滚不连翻（<=4 个窗口请求），且 wheel-up 能恢复加载：
合成 wheel 与真实 mouse.wheel 各触发至少一次新窗口请求。
"""

from __future__ import annotations

from playwright.sync_api import sync_playwright

from harness import dump, load_env, skip_tour

URL = (
    "https://home.xiaokubao.space/mindfs/"
    "?root=llm-deploy&session=1795153550-b2ba5c5c4723&view=chat"
)

INIT_JS = r"""
window.__wins = [];
const f = window.fetch.bind(window);
window.fetch = async function (...args) {
  const res = await f(...args);
  try {
    const req = args[0];
    const u = typeof req === 'string' ? req : (req && req.url);
    if (u && String(u).indexOf('/api/sessions/1795153550') !== -1
        && String(u).indexOf('/context-saving') === -1) {
      res.clone().json().then((d) => {
        const xs = d.exchanges || [];
        const seqs = xs.map((x) => Number(x.seq || 0)).filter(Number.isFinite);
        window.__wins.push({
          t: Date.now(),
          q: String(u).split('?')[1] || '',
          meta: d.window_meta,
          min: seqs.length ? Math.min(...seqs) : null,
          max: seqs.length ? Math.max(...seqs) : null,
        });
      }).catch(() => {});
    }
  } catch (e) {}
  return res;
};
"""

ROOT_JS = r"""() => {
  const row = document.querySelector('[data-timeline-key]');
  if (!row) return null;
  let el = row.parentElement;
  while (el && !(/auto|scroll/.test(getComputedStyle(el).overflowY)
         && el.scrollHeight > el.clientHeight + 40)) el = el.parentElement;
  window.__root = el;
  return el ? {top: el.scrollTop, height: el.scrollHeight, client: el.clientHeight} : null;
}"""

TOP_JS = r"""() => {
  const r = window.__root;
  if (!r) return null;
  r.scrollTop = 0;
  return r.scrollTop;
}"""

METRICS_JS = r"""() => {
  const wins = window.__wins;
  const before = wins.map(w => w.q.match(/before_seq=(\d+)/)).filter(Boolean).map(m => Number(m[1]));
  const rows = [...document.querySelectorAll('[data-timeline-key]')];
  const seqs = rows.map(r => {
    const m = (r.dataset.timelineKey || '').match(/:(?:block|user):s?(\d+):/);
    return m ? Number(m[1]) : null;
  }).filter(Number.isFinite);
  return {
    requests: wins.length,
    beforeSeqs: before,
    minSeq: seqs.length ? Math.min(...seqs) : null,
    maxSeq: seqs.length ? Math.max(...seqs) : null,
    scrollTop: window.__root ? window.__root.scrollTop : null,
    lastMeta: wins.length ? wins[wins.length - 1].meta : null,
  };
}"""


def live_login(page, env: dict[str, str]) -> None:
    page.goto(env["MINDFS_LIVE_URL"], wait_until="domcontentloaded", timeout=60_000)
    page.wait_for_selector('input[autocomplete="username"]', timeout=60_000)
    page.fill('input[autocomplete="username"]', env["MINDFS_LIVE_USER"])
    page.fill('input[autocomplete="current-password"]', env["MINDFS_LIVE_PASS"])
    page.press('input[autocomplete="current-password"]', "Enter")
    page.wait_for_selector("text=Workspace", timeout=60_000)
    skip_tour(page)


def main() -> None:
    env = load_env()
    result: dict[str, object] = {"url": URL}
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        ctx = browser.new_context(service_workers="block", viewport={"width": 1440, "height": 900})
        page = ctx.new_page()
        page.add_init_script(INIT_JS)
        live_login(page, env)
        page.goto(URL, wait_until="domcontentloaded", timeout=60_000)
        page.wait_for_selector("[data-timeline-key]", state="attached", timeout=60_000)
        page.wait_for_timeout(2_000)
        result["root"] = page.evaluate(ROOT_JS)

        for _ in range(14):
            page.evaluate(TOP_JS)
            page.wait_for_timeout(900)
        result["after_fast_scroll"] = page.evaluate(METRICS_JS)

        before_wheel = page.evaluate("() => window.__wins.length")
        page.evaluate(
            """() => {
              const r = window.__root;
              if (r) r.dispatchEvent(new WheelEvent('wheel', {
                deltaY: -500, bubbles: true, cancelable: true,
              }));
            }"""
        )
        page.wait_for_timeout(2_000)
        result["after_wheel"] = page.evaluate(METRICS_JS)
        result["wheel_added_request"] = (
            page.evaluate("() => window.__wins.length") > before_wheel
        )

        # 真实输入事件：合成事件能过监听器，但滚轮/触摸的冒泡路径要单独确认。
        page.evaluate(TOP_JS)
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
        result["after_native_wheel"] = page.evaluate(METRICS_JS)
        browser.close()

    fast = result["after_fast_scroll"]
    ok_no_chain = int(fast["requests"]) <= 4
    ok_wheel = bool(result["wheel_added_request"])
    ok_native = int(result["native_wheel_added"]) >= 1
    ok_more = bool(fast["lastMeta"] and fast["lastMeta"].get("hasMore"))
    result["pass"] = ok_no_chain and ok_wheel and ok_native and ok_more
    print(dump(result))
    if not result["pass"]:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
