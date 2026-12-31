"""Isolated prefetch/expand/rebind regression; no network service is contacted."""
import subprocess
from playwright.sync_api import sync_playwright

bundle = subprocess.run(['node_modules/.bin/esbuild', 'tests/fixtures/task-executor-prefetch.tsx', '--bundle',
                '--define:import.meta.env={}', '--log-level=error'], check=True, stdout=subprocess.PIPE, text=True).stdout
with sync_playwright() as p:
    browser = p.chromium.launch()
    page = browser.new_page()
    page.set_content('<div id="root"></div>')
    page_evaluate_source = '''() => { window.calls = []; window.fetch = async (url) => {
      const u = new URL(url, 'http://fixture'); const task = u.pathname.includes('task-b') ? 'task-b' : 'task-a';
      const run = task === 'task-a' ? (window.generation === 2 ? 'run-new' : 'run-a') : 'run-b';
      window.calls.push([task, u.pathname.endsWith('/engine') ? 'engine' : (u.searchParams.has('current_run_id') ? 'current' : 'history')]);
      if (u.pathname.endsWith('/engine')) return new Response(JSON.stringify({engine: {task_id: task, engine:'workflow', runflow_id:run}}), {status:200});
      const row = { id:'worker', runflow_id:run, graph_node_id:'a', status:'running', agent:task === 'task-a' ? (window.generation === 2 ? 'gamma' : 'alpha') : 'beta', session_key:'session' };
      const group = {id:run, task_id:task, revision:1, runflow_nodes:[row]};
      return new Response(JSON.stringify({current_only:!window.oldServer && u.searchParams.has('current_run_id'), runflow_nodes:[row], runs:[group]}), {status:200});
    }; }'''
    page.evaluate(page_evaluate_source)
    page.add_script_tag(content=bundle)
    page.wait_for_function("document.querySelector('#executor').textContent === 'alpha'")
    assert page.evaluate('window.calls') == [['task-a', 'engine'], ['task-a', 'current']]
    page.click('#toggle')
    page.wait_for_function("window.calls.some(x => x[1] === 'history')")
    page.wait_for_function("document.querySelector('#executor').textContent === 'alpha'")
    page.click('#toggle')
    assert page.locator('#executor').inner_text() == 'alpha'
    page.click('#toggle')
    assert page.locator('#executor').inner_text() == 'alpha'
    assert len([x for x in page.evaluate('window.calls') if x[1] == 'history']) == 1
    page.evaluate('window.generation = 2')
    page.click('#refresh')
    page.wait_for_function("document.querySelector('#executor').textContent === 'gamma'")
    page.click('#switch')
    page.wait_for_function("document.querySelector('#executor').textContent === 'beta'")
    page.click('#toggle')
    assert page.locator('#executor').inner_text() == 'beta'
    page.close()
    old = browser.new_page()
    old.set_content('<div id="root"></div>')
    # Older servers may ignore current_run_id; their response has no marker.
    old.evaluate(page_evaluate_source)
    old.evaluate('window.oldServer = true')
    old.add_script_tag(content=bundle)
    old.wait_for_function("window.calls.some(x => x[1] === 'current')")
    assert old.locator('#executor').inner_text() == 'unknown'
    old.click('#toggle')
    old.wait_for_function("document.querySelector('#executor').textContent === 'alpha'")
    old.close()
    browser.close()
print('prefetch, expansion, collapse and task switch passed')
