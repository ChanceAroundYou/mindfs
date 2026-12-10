"""设置页浮层层级端到端验证（Playwright + pytest）。

钉住两件用户可见的事：

1. 设置页生成的确认框必须显示在设置页**之上**。确认框、设置页、toast 都是
   portal 到 document.body 的兄弟节点，只靠 z-index 排序；设置页若压过确认框，
   用户必须关掉设置页才能看到弹窗。
2. 安装 / 更新 Agent 会在后台打开终端抽屉；抽屉挂在 app 壳内，层级上永远压不过
   body 上的设置页，所以命令派发成功后设置页必须收起。

跑法（隔离实例，绝不碰线上）：

    .venv/bin/python -m pytest e2e/test_settings_overlay_layers.py -v -p no:cacheprovider
"""

import json
import urllib.parse
import urllib.request

import pytest
from playwright.sync_api import sync_playwright

DESKTOP = {"width": 1440, "height": 900}
MOBILE = {"width": 390, "height": 844}

ADMIN = {"username": "e2e_layer_admin", "password": "e2e-temp-A7m2!Qz", "role": "admin"}
VICTIM = {"username": "e2e_layer_victim", "password": "e2e-temp-V4n8!Rk", "role": "user"}


def _post_json(url: str, payload: dict) -> dict:
    req = urllib.request.Request(
        url,
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read().decode() or "{}")


def _create_or_get_user(api_url: str, spec: dict) -> dict:
    created = _post_json(f"{api_url}/api/users", spec)
    user = created.get("user") or created
    assert user.get("username") == spec["username"], created
    return {**spec, **user}


@pytest.fixture(scope="module")
def browser():
    with sync_playwright() as p:
        instance = p.chromium.launch()
        try:
            yield instance
        finally:
            instance.close()


@pytest.fixture(scope="module")
def layer_accounts(backend, api_url, project_dir):
    admin = _create_or_get_user(api_url, ADMIN)
    victim = _create_or_get_user(api_url, VICTIM)
    # 文件树要有项目才渲染；顺手把临时项目挂到 admin 分区。
    user_query = f"user={urllib.parse.quote(str(admin.get('id') or ''))}"
    _post_json(f"{api_url}/api/dirs?{user_query}", {"path": str(project_dir)})
    return {"admin": admin, "victim": victim["username"]}


def _prepare_page(browser, viewport: dict):
    context = browser.new_context(viewport=viewport)
    page = context.new_page()
    page.on("pageerror", lambda err: print("PAGEERROR:", err))
    page.add_init_script("try { localStorage.setItem('mindfs-locale', 'en-US'); } catch (e) {}")
    return context, page


def _login(page, app_url: str, account: dict) -> None:
    page.goto(app_url, wait_until="domcontentloaded")
    page.wait_for_selector('input[autocomplete="username"]', timeout=60_000)
    page.fill('input[autocomplete="username"]', account["username"])
    page.fill('input[autocomplete="current-password"]', account["password"])
    page.press('input[autocomplete="current-password"]', "Enter")
    page.wait_for_selector('[role="tablist"]', timeout=60_000)
    try:
        page.click('button:has-text("Skip tour")', timeout=3_000)
    except Exception:  # noqa: BLE001 - 没有引导浮层是常态
        pass


def _open_settings(page, mobile: bool) -> None:
    if mobile:
        expand = page.locator('button[aria-label="Expand File sidebar"]')
        if expand.count() > 0 and expand.first.is_visible():
            expand.first.click()
    page.locator('button[aria-label="Open file tree menu"]').first.click(timeout=30_000)
    page.get_by_text("All settings", exact=True).first.click()
    page.wait_for_selector(".settings-page-overlay", state="visible", timeout=15_000)


def _click_account_nav(page) -> None:
    page.locator(".settings-nav-item").filter(has_text="Account").first.click()


def _assert_dialog_on_top(page) -> None:
    dialog = page.locator('div[role="dialog"][aria-modal="true"]')
    dialog.wait_for(state="visible", timeout=10_000)
    assert page.locator(".settings-page-overlay").is_visible(), "确认框出现时设置页仍应在下方"

    # trial click 只跑 Playwright 的可点击性检查（可见 / 稳定 / 不被拦截）而不真的点。
    # 命中测试直接用浏览器对真实用户点击的判定，比手算 z-index 或 elementFromPoint 可靠。
    action = dialog.get_by_role("button", name="Cancel").first
    action.wait_for(state="visible", timeout=5_000)
    try:
        action.click(trial=True, timeout=5_000)
    except Exception as exc:  # noqa: BLE001 - 任何拦截都说明被下层浮层盖住
        raise AssertionError(f"确认框按钮被遮挡，用户点不到：{exc}") from None


@pytest.mark.parametrize("viewport,mobile", [(DESKTOP, False), (MOBILE, True)], ids=["desktop", "mobile"])
def test_settings_confirm_dialog_is_above_settings(browser, app_url, layer_accounts, viewport, mobile):
    context, page = _prepare_page(browser, viewport)
    try:
        _login(page, app_url, layer_accounts["admin"])
        _open_settings(page, mobile)
        _click_account_nav(page)

        victim = layer_accounts["victim"]
        row = page.locator(
            f"xpath=//*[normalize-space(text())='{victim}']/ancestor::*[.//button[@aria-label='Delete']][1]"
        )
        row.first.locator("button[aria-label='Delete']").first.click()

        _assert_dialog_on_top(page)

        # 能点到取消，且弹窗消失、设置页仍在：这是用户路径，Playwright 的
        # actionability 检查同时证明取消按钮没有被设置页拦截。
        page.locator('div[role="dialog"][aria-modal="true"] button').filter(has_text="Cancel").first.click(timeout=5_000)
        page.locator('div[role="dialog"][aria-modal="true"]').wait_for(state="detached", timeout=5_000)
        assert page.locator(".settings-page-overlay").is_visible()
    finally:
        context.close()


def test_agent_install_closes_settings(browser, app_url, layer_accounts):
    """安装命令派发成功后设置页收起，露出后台终端抽屉。

    用 WebSocket 路由拦住真正的 ``session.message/command`` 帧：前端照常拿到
    「发送成功」并收起设置页，但后端不会真的执行安装命令。
    """
    context, page = _prepare_page(browser, DESKTOP)
    dropped = {"command": 0}

    def handle_ws(ws):
        server = ws.connect_to_server()

        def from_page(message):
            text = message if isinstance(message, str) else message.decode("utf-8", "replace")
            try:
                parsed = json.loads(text)
                payload = parsed.get("payload") or {}
            except Exception:  # noqa: BLE001 - 非 JSON 帧原样转发
                payload = {}
            if payload.get("type") == "command":
                dropped["command"] += 1
                return
            server.send(message)

        ws.on_message(from_page)
        server.on_message(lambda message: ws.send(message))

    try:
        # 必须在登录/建连之前挂路由，否则会话 WebSocket 已经直连服务器，拦不住 command 帧。
        page.route_web_socket("**/ws**", handle_ws)
        _login(page, app_url, layer_accounts["admin"])
        # 终端抽屉只在文件态显示（SessionSheet: isOpen && mainView === "files"）。
        page.locator('button[role="tab"][title="Files"]').click()
        _open_settings(page, mobile=False)
        page.locator(".settings-nav-item").filter(has_text="Agent").first.click()

        action = page.locator('button[title="Install"], button[title="Update"]').first
        action.wait_for(state="visible", timeout=20_000)
        action.click()

        page.locator(".settings-page-overlay").wait_for(state="detached", timeout=15_000)
        assert dropped["command"] >= 1, "应拦截到一条 command 帧（避免真的执行安装）"

        # 终端抽屉的遮罩已打开（inset:0 / fixed / pointer-events:auto）。
        sheet_open = page.evaluate(
            """() => [...document.querySelectorAll('div')].some((d) => {
                const s = getComputedStyle(d);
                return s.position === 'fixed' && s.top === '0px' && s.left === '0px'
                    && s.zIndex === '1000' && s.pointerEvents === 'auto';
            })"""
        )
        assert sheet_open, "设置页收起后应能看到后台终端抽屉"
    finally:
        context.close()