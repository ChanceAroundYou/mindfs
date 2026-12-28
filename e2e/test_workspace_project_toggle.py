"""跨项目工作台支持筛选，点击看板图标进入对应项目并支持返回。"""

from __future__ import annotations

import json
from urllib.parse import parse_qs, urlparse
import urllib.request

import pytest
from playwright.sync_api import Page, expect, TimeoutError as PWTimeout

TASK_NAME = "工作台摘要跳转验收 E2E"


def _post_json(url: str, payload: dict) -> dict:
    req = urllib.request.Request(
        url,
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=20) as resp:
        return json.loads(resp.read().decode() or "{}")


@pytest.fixture(scope="module")
def workspace_task(api_url: str, user_query: str, project: dict) -> dict:
    root_id = str(project["id"])
    detail = _post_json(
        f"{api_url}/api/tasks?{user_query}",
        {
            "root_id": root_id,
            "input": "工作台摘要跳转验收夹具，不需要执行。",
            "name": TASK_NAME,
            "create_worktree": False,
            "start_immediately": False,
        },
    )
    task = detail.get("task") or {}
    assert task.get("id"), f"创建任务失败：{detail}"
    _post_json(f"{api_url}/api/tasks/{task['id']}/complete?{user_query}", {"root_id": root_id})
    return {"id": task["id"], "root_id": root_id}




def test_workspace_project_summary_opens_board_and_returns(
    authed_page: Page, workspace_task: dict
) -> None:
    page = authed_page
    page.reload(wait_until="domcontentloaded")
    try:
        page.click('button:has-text("Skip tour")', timeout=3_000)
    except PWTimeout:
        pass

    page.get_by_role("tab", name="Workspace", exact=True).first.click()
    rows = page.get_by_test_id("workspace-project-summary")
    row = rows.and_(page.locator('[title*="' + workspace_task["root_id"] + '"]')).first
    row.wait_for(state="visible", timeout=20_000)
    assert not row.locator("button").count()
    row.click()
    expect(row).to_have_attribute("aria-pressed", "true")
    row.locator("..").get_by_test_id("workspace-open-board").click()
    page.wait_for_url("**view=board**")
    assert parse_qs(urlparse(page.url).query)["root"] == [workspace_task["root_id"]]
    page.go_back()
    row.wait_for(state="visible", timeout=20_000)
