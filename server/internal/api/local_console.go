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
:root{--bg:#f5f7fa;--panel:#ffffff;--panel2:#f0f2f5;--border:#e3e6eb;--text:#1d2129;--muted:#6b7280;--accent:#2563eb;--accent-soft:rgba(37,99,235,.12);--danger:#dc2626;--ok:#16a34a;--shadow:0 8px 24px rgba(0,0,0,.06);--radius:12px}
html[data-theme="dark"]{--bg:#0f172a;--panel:#1e293b;--panel2:#172033;--border:#334155;--text:#e2e8f0;--muted:#94a3b8;--accent:#60a5fa;--accent-soft:rgba(96,165,250,.14);--shadow:0 8px 24px rgba(0,0,0,.35)}
html[data-theme="meadow"]{--bg:#f4faf6;--panel:#ffffff;--border:#d7e7da;--accent:#16a34a;--accent-soft:rgba(22,163,74,.12)}
html[data-theme="moss"]{--bg:#1f2a24;--panel:#27332d;--border:#3a4a42;--text:#e6efe9;--muted:#9fb3a6;--accent:#4ade80;--accent-soft:rgba(74,222,128,.14);--shadow:0 8px 24px rgba(0,0,0,.35)}
*{box-sizing:border-box}
body{font:14px/1.6 system-ui,-apple-system,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;max-width:820px;margin:2rem auto;padding:0 1rem;color:var(--text);background:var(--bg);min-height:100vh}
h1{font-size:1.35rem;margin:0 0 .25rem}h2{font-size:1.05rem;margin:0 0 .75rem}
header.note{color:var(--muted);font-size:.85rem;margin-bottom:1.25rem}
.card{background:var(--panel);border:1px solid var(--border);border-radius:var(--radius);padding:1.25rem 1.5rem;margin-bottom:1rem;box-shadow:var(--shadow)}
.dl{display:grid;grid-template-columns:9rem 1fr;gap:.35rem .75rem;margin:0}
.dl dt{color:var(--muted);font-weight:500}.dl dd{margin:0;overflow-wrap:anywhere}
ul{list-style:none;padding:0;margin:0}li{padding:.4rem 0;border-bottom:1px solid var(--border)}li:last-child{border-bottom:none}
button{padding:.45rem 1rem;border:1px solid var(--border);background:var(--panel2);color:var(--text);border-radius:8px;cursor:pointer;font:inherit;transition:background .15s,border-color .15s}
button:hover{border-color:var(--accent);background:var(--accent-soft)}
button.primary{background:var(--accent);color:#fff;border-color:var(--accent)}
button.primary:hover{filter:brightness(1.05)}
label{display:inline-block;min-width:7rem;color:var(--muted)}
input{padding:.4rem .6rem;border:1px solid var(--border);border-radius:8px;font:inherit;background:var(--panel);color:var(--text);width:22rem;max-width:100%}
input[type=checkbox]{width:auto}
.row{display:flex;gap:.5rem;align-items:center;flex-wrap:wrap}
.log{white-space:pre-wrap;min-height:2rem;color:var(--muted);font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.85rem;background:var(--panel2);border:1px solid var(--border);border-radius:8px;padding:.75rem;margin-top:1rem}
.hint{color:var(--muted);font-size:.85rem}
@media(max-width:600px){.dl{grid-template-columns:1fr}body{margin:1rem auto}}
</style>
<script>
(function(){try{var m=localStorage.getItem('mindfs-appearance-mode');if(m)document.documentElement.setAttribute('data-theme',m);}catch(e){}})();
</head>
<body>
<main>
<header><h1>本机身份控制台</h1><p class="hint">仅本机回环可用。桌面端也可在「设置 → 节点」操作；切换身份或重启会影响本机服务。</p></header>
<section class="card">
<h2>当前身份</h2>
<dl class="dl">
<dt>角色</dt><dd id="s-role">—</dd>
<dt>profile</dt><dd id="s-profile">—</dd>
<dt>controller_url</dt><dd id="s-controller">—</dd>
<dt>busy</dt><dd id="s-busy">—</dd>
<dt>last_error</dt><dd id="s-error">—</dd>
</dl>
</section>
<section class="card">
<h2>身份档（profile）</h2>
<ul id="profiles"><li>加载中…</li></ul>
</section>
<section class="card">
<h2>本机操作</h2>
<p class="row"><button id="btn-refresh" type="button">刷新</button> <button id="btn-restart" type="button">重启本机服务</button></p>
</section>
<section class="card">
<h2>交接接管</h2>
<form id="transfer-form">
<p><label for="f-controller">controller_url</label><input id="f-controller" name="controller_url" required></p>
<p><label for="f-transfer">transfer_id</label><input id="f-transfer" name="transfer_id" required></p>
<p><label for="f-profile">profile</label><input id="f-profile" name="profile"></p>
<p><label for="f-force">force</label><input id="f-force" name="force" type="checkbox"></p>
<p><button type="submit" class="primary">接受交接</button></p>
</form>
</section>
<div id="log" class="log" role="status" aria-live="polite"></div>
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
