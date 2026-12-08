"""任务分组「归档」的浏览器端到端验收（2026-12-08 回归）。

现场：分组三点菜单里的 archived 是**当前**聚合态（文案 `archive ? 取消归档 : 归档`
靠它），而 archiveTaskGroup / onArchive 的契约是**目标**态。调用点忘了取反，
点「归档」发出去的是 archived=false，会话一条都没归档，用户看到「点了没反应」。

这里走真实 UI：分组菜单 → 归档 → 确认，断言每个归档请求的目标态是 true，
且归档后分组从主列表消失。会话列表与归档响应用路由桩给出，不动真实数据。

跑法同其它 e2e（刻意不进常规门禁）：

    .venv/bin/python -m pytest e2e/test_task_group_archive.py -v -p no:cacheprovider
"""
import json
import re
import urllib.parse
from datetime import datetime, timezone

from playwright.sync_api import Page, expect

TASK_ID = "task_e2e_group_archive"
GROUP_HEADING = re.compile(r"E2E 任务\s*#\s*999")
# e2e 夹具跑缺省（英文）locale，菜单与确认按钮按英文文案定位。
MENU_LABEL = re.compile(r"Task group menu|任务分组菜单")
ARCHIVE_LABEL = re.compile(r"^Archive$|^归档$")
CONFIRM_LABEL = re.compile(r"^Confirm$|^确认$")
SESSIONS = {
    "e2e-group-a": "E2E 任务 / #999 · 第一条",
    "e2e-group-b": "E2E 任务 / #999 · 第二条",
}


def _iso() -> str:
    return datetime.now(tz=timezone.utc).isoformat().replace("+00:00", "Z")


def _is_sessions_list(url: str) -> bool:
    parts = urllib.parse.urlsplit(str(url))
    return "/api/sessions" in parts.path and "multi_root=1" in parts.query


def _is_replying(url: str) -> bool:
    return "/api/replying-sessions" in urllib.parse.urlsplit(str(url)).path


def _is_archive(url: str) -> bool:
    parts = urllib.parse.urlsplit(str(url))
    return "/api/sessions/" in parts.path and parts.path.endswith("/archive")


def test_task_group_archive_sends_target_state_and_hides_group(
    authed_page: Page, project: dict
) -> None:
    page = authed_page
    root_id = str(project["id"])
    stamp = _iso()
    archive_posts: list[dict] = []
    archived_keys: set[str] = set()

    def sessions_handler(route) -> None:
        # 桩要有状态：真实后端归档后列表就不再返回这些会话。无状态桩会让
        # 归档后的重拉把整组原样送回，分组永远不消失（假红）。
        items = [
            {
                "key": key,
                "name": name,
                "root_id": root_id,
                "updated_at": stamp,
                "created_at": stamp,
                "type": "chat",
                "agent": "claude",
                "model": "sonnet",
                "task_id": TASK_ID,
                "archived_at": stamp if key in archived_keys else None,
            }
            for key, name in SESSIONS.items()
            if key not in archived_keys
        ]
        groups = [] if not items else [
            {
                "rootId": root_id,
                "rootName": "E2E",
                "latestSessionTime": stamp,
                "totalCount": len(items),
                "pinnedKeys": [],
                "pinnedItems": [],
                "items": items,
            }
        ]
        route.fulfill(
            status=200,
            content_type="application/json",
            body=json.dumps({"groups": groups}),
        )

    def replying_handler(route) -> None:
        route.fulfill(
            status=200,
            content_type="application/json",
            body=json.dumps({"sessions": []}),
        )

    def archive_handler(route) -> None:
        request = route.request
        key = urllib.parse.urlsplit(request.url).path.split("/")[-2]
        archive_posts.append({"key": key, "body": json.loads(request.post_data or "{}")})
        target = json.loads(request.post_data or "{}").get("archived")
        if target:
            archived_keys.add(key)
        else:
            archived_keys.discard(key)
        route.fulfill(
            status=200,
            content_type="application/json",
            body=json.dumps(
                {
                    "key": key,
                    "root_id": root_id,
                    "archived_at": stamp,
                }
            ),
        )

    page.route(_is_sessions_list, sessions_handler)
    page.route(_is_replying, replying_handler)
    page.route(_is_archive, archive_handler)
    try:
        page.reload(wait_until="domcontentloaded")
        page.wait_for_selector('[role="tablist"]', timeout=60_000)
        # 全新构建后首次加载可能被上一版 Service Worker 缓存拦下（旧 bundle 不认
        # 新断言）。注销后重载一次，确保跑的是刚构建的产物。
        unregistered = page.evaluate(
            "async () => { const rs = await navigator.serviceWorker.getRegistrations();"
            " await Promise.all(rs.map((r) => r.unregister())); return rs.length; }"
        )
        if unregistered:
            page.reload(wait_until="domcontentloaded")
            page.wait_for_selector('[role="tablist"]', timeout=60_000)

        heading = page.get_by_text(GROUP_HEADING)
        for attempt in range(3):
            try:
                heading.first.wait_for(state="visible", timeout=10_000)
                break
            except Exception:  # noqa: BLE001 - 受保护 API 就绪竞态，重载兜最后一次
                if attempt == 2:
                    raise
                page.reload(wait_until="domcontentloaded")
                page.wait_for_selector('[role="tablist"]', timeout=60_000)

        menu = page.get_by_role("button", name=MENU_LABEL).first
        menu.click()
        # 弹层挂在菜单按钮的父容器里，避免撞上侧栏顶部的全局「Archive」入口。
        menu.locator("xpath=..").get_by_role("button", name=ARCHIVE_LABEL).click()
        dialog = page.get_by_role("dialog")
        dialog.get_by_role("button", name=CONFIRM_LABEL).click()

        expect(page.get_by_text(GROUP_HEADING)).to_have_count(0, timeout=20_000)

        assert len(archive_posts) == len(SESSIONS), "每条成员会话都应收到归档请求"
        assert {post["key"] for post in archive_posts} == set(SESSIONS), "请求覆盖全部成员"
        assert all(post["body"].get("archived") is True for post in archive_posts), (
            f"归档请求必须带目标态 archived=true，实际: {[p['body'] for p in archive_posts]}"
        )
    finally:
        page.unroute(_is_sessions_list, sessions_handler)
        page.unroute(_is_replying, replying_handler)
        page.unroute(_is_archive, archive_handler)