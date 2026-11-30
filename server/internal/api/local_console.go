package api

import (
	"net/http"
)

// handleLocalConsole 提供不依赖 web/dist 的回环身份页：worker 没有静态目录，
// 但本机管理员仍需要一个入口查看/切换身份、重启与接管。
// 页面本身是常量，不从查询串注入任何内容；所有数据由浏览器在页面加载后
// 经相对路径的回环 API 取得，因此部署前缀无关。
func (h *HTTPHandler) handleLocalConsole(w http.ResponseWriter, r *http.Request) {
	if !h.localGuard(w, r, false) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// 页面是单文件常量，脚本必须内联；除自身脚本外不允许任何外部来源，
	// fetch 只能打同源的回环管理面。
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "+
			"connect-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'; "+
			"form-action 'self'")
	_, _ = w.Write([]byte(localConsoleHTML))
}

// localConsoleHTML 不使用模板占位符，不含 token/凭据。路径以 api/... 形式
// 拼到当前路径的目录下，/local、/local/、/mindfs/local/ 都能正确解析。
const localConsoleHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>MindFS 身份控制台</title>
<style>
body{font:14px/1.6 system-ui,sans-serif;max-width:760px;margin:2rem auto;padding:0 1rem;color:#222}
h1{font-size:1.4rem}h2{font-size:1.1rem;margin-top:1.8rem}
section{border-top:1px solid #ddd;padding-top:.6rem}
dl{display:grid;grid-template-columns:8rem 1fr;gap:.2rem .6rem}
dt{color:#666}dd{margin:0;overflow-wrap:anywhere}
li{margin:.3rem 0}button{padding:.3rem .8rem;cursor:pointer}
label{display:inline-block;min-width:7rem}input{padding:.3rem;width:22rem;max-width:100%}
.hint{color:#666}#log{white-space:pre-wrap;min-height:2rem;color:#444}
</style>
</head>
<body>
<main>
<h1>本机身份控制台</h1>
<p class="hint">仅本机回环可用。切换身份或重启会影响本机服务。</p>
<section>
<h2>当前身份</h2>
<dl>
<dt>角色</dt><dd id="s-role">—</dd>
<dt>profile</dt><dd id="s-profile">—</dd>
<dt>controller_url</dt><dd id="s-controller">—</dd>
<dt>busy</dt><dd id="s-busy">—</dd>
<dt>last_error</dt><dd id="s-error">—</dd>
</dl>
</section>
<section>
<h2>身份档（profile）</h2>
<ul id="profiles"><li>加载中…</li></ul>
</section>
<section>
<h2>本机操作</h2>
<p><button id="btn-refresh" type="button">刷新</button> <button id="btn-restart" type="button">重启本机服务</button></p>
</section>
<section>
<h2>交接接管</h2>
<form id="transfer-form">
<p><label for="f-controller">controller_url</label><input id="f-controller" name="controller_url" required></p>
<p><label for="f-transfer">transfer_id</label><input id="f-transfer" name="transfer_id" required></p>
<p><label for="f-profile">profile</label><input id="f-profile" name="profile"></p>
<p><label for="f-force">force</label><input id="f-force" name="force" type="checkbox"></p>
<p><button type="submit">接受交接</button></p>
</form>
</section>
<pre id="log" role="status" aria-live="polite"></pre>
</main>
<script>
(function () {
'use strict';
var base = location.pathname.replace(/\/?$/, '/');
function el(id) { return document.getElementById(id); }
function show(value) { return value === undefined || value === null || value === '' ? '—' : String(value); }
function log(text) { el('log').textContent = text; }
function roleLabel(st) {
  var role = String((st && st.role) || '').toLowerCase();
  if (role === 'controller' || role === 'control') return '主控';
  if (role === 'worker') return '运行节点';
  if (role === 'edge') return '边控';
  return show(st && st.role);
}
function request(method, path, body) {
  var opts = {
    method: method,
    headers: {'X-MindFS-Local': '1', 'Content-Type': 'application/json'},
    cache: 'no-store',
    credentials: 'same-origin'
  };
  if (body !== undefined) opts.body = JSON.stringify(body);
  return fetch(base + path, opts).then(function (resp) {
    return resp.text().then(function (text) {
      var data = null;
      try { data = text ? JSON.parse(text) : null; } catch (e) { data = null; }
      if (!resp.ok) {
        var msg = (data && (data.error || data.message)) || text || ('HTTP ' + resp.status);
        throw new Error(String(msg));
      }
      return data;
    });
  });
}
function renderStatus(st) {
  el('s-role').textContent = roleLabel(st);
  el('s-profile').textContent = show(st && st.profile && (st.profile.name || st.profile.active));
  el('s-controller').textContent = show(st && st.controller_url);
  el('s-busy').textContent = st && st.busy ? '是' : '否';
  el('s-error').textContent = show(st && st.state && st.state.last_error);
}
function renderProfiles(data) {
  var list = el('profiles');
  list.textContent = '';
  var profiles = (data && data.profiles) || [];
  if (!profiles.length) { list.textContent = '无可用身份档'; return; }
  profiles.forEach(function (item) {
    var name = typeof item === 'string' ? item : (item.name || '');
    var li = document.createElement('li');
    var btn = document.createElement('button');
    btn.type = 'button';
    btn.textContent = '切换到 ' + name;
    btn.addEventListener('click', function () {
      if (!window.confirm('切换到 ' + name + ' 会重启本机服务并可能中断正在进行的回合。确认继续？')) return;
      log('切换中：' + name);
      request('POST', 'api/profiles/activate', {name: name})
        .then(function () { log('已切换：' + name); return refresh(); })
        .catch(function (err) { log('切换失败：' + err.message); });
    });
    li.appendChild(document.createTextNode(name + ' '));
    li.appendChild(btn);
    list.appendChild(li);
  });
}
function refresh() {
  return Promise.all([request('GET', 'api/status'), request('GET', 'api/profiles')])
    .then(function (results) { renderStatus(results[0]); renderProfiles(results[1]); log('已刷新'); })
    .catch(function (err) { log('读取失败：' + err.message); });
}
el('btn-refresh').addEventListener('click', function () { refresh(); });
el('btn-restart').addEventListener('click', function () {
  if (!window.confirm('重启本机服务会中断正在进行的回合。确认继续？')) return;
  log('重启中…');
  request('POST', 'api/restart', {reason: 'local-console'})
    .then(function (result) { log(result && result.requires_manual ? '需手动重启本机服务' : '重启已触发'); })
    .catch(function (err) { log('重启失败：' + err.message); });
});
el('transfer-form').addEventListener('submit', function (event) {
  event.preventDefault();
  if (!window.confirm('接受交接会变更本机身份与本机服务状态。确认继续？')) return;
  var body = {
    controller_url: el('f-controller').value.trim(),
    transfer_id: el('f-transfer').value.trim(),
    profile: el('f-profile').value.trim(),
    force: el('f-force').checked
  };
  log('接管中…');
  request('POST', 'api/transfer/accept', body)
    .then(function (result) { log('接管完成：' + show(result && result.state)); return refresh(); })
    .catch(function (err) { log('接管失败：' + err.message); });
});
refresh();
}());
</script>
</body>
</html>
`
