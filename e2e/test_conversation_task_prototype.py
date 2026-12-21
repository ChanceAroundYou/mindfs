#!/usr/bin/env python3
"""
对话式任务原型端到端测试（G-WTQ 最终契约）

验证：
1. 后端 API 创建任务（对话模型：name + 首条留言，不再接受 title/description/stages）
2. 留言入口 POST /api/tasks/{id}/messages（真值 message_queue）
3. GET /api/tasks/{id}/messages 返回未消费留言，新留言可查询
4. 旧 /api/tasks/{id}/activities 运行时路由已退役：GET/POST 都 404
5. Router 会话转录端点可达（会话未建时 404 属预期）
6. 任务投影（GET /api/tasks?root=）能查回刚建的任务

契约迁移注记（G-WTQ，2026-12-22）：旧版此脚本钉的是 GET/POST
/api/tasks/{id}/activities 与 task_activities 活动流，该运行时路由已随活动流退役；
对话面现在是 message_queue（POST/GET/DELETE /messages）+ Router 会话转录
（/router-session/transcript）。为保证确定性，这里总是新建一个不启动的任务：
留言进队列后没有回合消费它，不会被「已消费」过滤掉。
"""

import json
import os
import sys
from playwright.sync_api import sync_playwright

# 测试实例配置
TEST_PORT = os.environ.get("MINDFS_TEST_PORT", "7431")
BASE_URL = f"http://127.0.0.1:{TEST_PORT}"


def test_conversation_task_api():
    """测试对话式任务 API 端点（messages/转录/旧路由 404 钉死）"""

    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        context = browser.new_context()
        page = context.new_page()

        # 1. 先通过登录页面建立会话
        page.goto(f"{BASE_URL}/mindfs/")

        # 等待页面加载，检查是否有密码输入框（登录页）或者项目列表（已登录）
        try:
            page.wait_for_selector('input[type="password"]', timeout=2000)
            # 需要登录
            page.fill('input[type="password"]', 'test123')
            page.locator('button:has-text("登录"), button:has-text("Login"), button[type="submit"]').first.click()
            page.wait_for_load_state('networkidle', timeout=10000)
        except Exception:
            # 可能已经登录或者是其他界面，继续
            pass

        # 2. 获取第一个项目的 root_id
        response = page.request.get(f"{BASE_URL}/mindfs/api/dirs")
        assert response.status == 200, f"GET /api/dirs 失败: {response.status}"
        dirs = response.json()
        assert len(dirs) > 0, "需要至少一个项目"
        root_id = dirs[0]['id']
        print(f"✓ 使用项目: {root_id}")

        # 3. 新建测试任务（对话模型：name + 首条留言；不启动，留言留在队列里）
        response = page.request.post(
            f"{BASE_URL}/mindfs/api/tasks",
            data=json.dumps({
                "root_id": root_id,
                "name": "E2E 测试任务",
                "input": "",
                "create_worktree": False,
                "start_immediately": False,
            }),
            headers={"Content-Type": "application/json"}
        )
        if response.status != 200:
            print(f"创建任务失败: {response.status}")
            print(f"响应: {response.text()}")
            raise AssertionError(f"创建任务失败: {response.status}")
        task_data = response.json()
        task_id = (task_data.get('task') or {}).get('id')
        assert task_id, f"创建响应缺 task.id: {task_data}"
        print(f"✓ 创建测试任务: {task_id}")

        # 4. 测试 GET /api/tasks/{id}/messages（真值 message_queue）
        response = page.request.get(
            f"{BASE_URL}/mindfs/api/tasks/{task_id}/messages",
            params={"root_id": root_id}
        )
        assert response.status == 200, f"GET /messages 失败: {response.status}"
        data = response.json()
        assert 'messages' in data
        messages = data['messages']
        print(f"✓ GET messages 成功，返回 {len(messages)} 条")

        # 5. 测试 POST /api/tasks/{id}/messages
        test_message = "测试留言 - E2E validation"
        response = page.request.post(
            f"{BASE_URL}/mindfs/api/tasks/{task_id}/messages",
            data=json.dumps({
                "root_id": root_id,
                "body": test_message,
                "workflow_choice": "empty"
            }),
            headers={"Content-Type": "application/json"}
        )
        assert response.status == 200, f"POST /messages 失败: {response.status} {response.text()}"
        message = response.json().get('message') or {}
        assert message.get('id'), f"POST /messages 应返回留言行: {response.text()}"
        print(f"✓ POST 留言成功: {message['id']}")

        # 6. 验证新留言出现在未消费列表里
        response = page.request.get(
            f"{BASE_URL}/mindfs/api/tasks/{task_id}/messages",
            params={"root_id": root_id}
        )
        assert response.status == 200
        new_messages = response.json().get('messages') or []
        assert len(new_messages) > len(messages), "新留言应该被添加"

        found = False
        for message in new_messages:
            if message.get('body') == test_message:
                found = True
                break
        assert found, "应该能找到刚才添加的留言"
        print("✓ 新留言已添加并可查询")

        # 7. 旧 /activities 运行时路由已退役：GET/POST 都 404
        response = page.request.get(
            f"{BASE_URL}/mindfs/api/tasks/{task_id}/activities",
            params={"root": root_id}
        )
        assert response.status == 404, f"旧 GET /activities 应 404: {response.status}"
        response = page.request.post(
            f"{BASE_URL}/mindfs/api/tasks/{task_id}/activities",
            data=json.dumps({"root_id": root_id, "body": test_message}),
            headers={"Content-Type": "application/json"}
        )
        assert response.status == 404, f"旧 POST /activities 应 404: {response.status}"
        print("✓ 旧 /activities 路由已退役（GET/POST 都 404）")

        # 8. Router 会话转录：任务未启动过会话未建，404 属预期；建过则应有 turns 列表
        response = page.request.get(
            f"{BASE_URL}/mindfs/api/tasks/{task_id}/router-session/transcript",
            params={"root_id": root_id}
        )
        assert response.status in (200, 404), f"转录端点意外状态: {response.status}"
        if response.status == 200:
            assert isinstance(response.json().get('turns'), list), "转录应返回 turns 列表"
            print("✓ Router 会话转录可查")
        else:
            print("✓ Router 会话未建（转录 404 属预期）")

        # 9. 任务投影能查回刚建的任务
        response = page.request.get(
            f"{BASE_URL}/mindfs/api/tasks",
            params={"root": root_id}
        )
        assert response.status == 200
        tasks = response.json().get('items', [])
        projected = next((item.get('task') or item for item in tasks
                          if (item.get('task') or item).get('id') == task_id), None)
        assert projected, "任务投影里应能找到刚建的任务"
        print(f"✓ 任务投影可查: status={projected.get('status') or '-'}")

        browser.close()
        print("\n✅ 对话式任务 API 测试通过")


def test_conversation_task_ui():
    """测试前端对话式任务 UI 组件（需要组件被集成到页面中）"""

    # 注：当前前端组件已创建但尚未集成到任务详情页
    # 此测试作为未来集成后的验证预留
    print("⚠️  前端 UI 测试跳过 - 组件尚未集成到任务详情页")


if __name__ == "__main__":
    try:
        print(f"测试目标: {BASE_URL}\n")
        test_conversation_task_api()
        # test_conversation_task_ui()  # 集成后启用
        print("\n✅ 所有测试通过")
        sys.exit(0)
    except AssertionError as e:
        print(f"\n❌ 测试失败: {e}", file=sys.stderr)
        import traceback
        traceback.print_exc()
        sys.exit(1)
    except Exception as e:
        print(f"\n❌ 测试异常: {e}", file=sys.stderr)
        import traceback
        traceback.print_exc()
        sys.exit(1)