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
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>MindFS 本机管理</title>
<style>
:root{
  --bg:#f6f7f9;--bg2:#eef1f5;--card:#ffffff;--fg:#1f2937;--muted:#6b7280;
  --line:#dbe2ea;--line-strong:#c8d3df;--accent:#2563eb;--accent-soft:#eff6ff;
  --ok:#15803d;--ok-bg:#f0fdf4;--warn:#b45309;--warn-bg:#fffbeb;--err:#dc2626;--err-bg:#fef2f2;
  --radius:12px;--shadow:0 1px 2px rgba(15,23,42,.04),0 6px 16px rgba(15,23,42,.03);
  --mono:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;
  --sans:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Hiragino Sans GB","Microsoft YaHei",sans-serif;
}
@media (prefers-color-scheme: dark){
  :root{
    --bg:#111418;--bg2:#0c0f13;--card:#181d23;--fg:#e5e7eb;--muted:#9aa4b2;
    --line:#2a313b;--line-strong:#3a4452;--accent:#60a5fa;--accent-soft:#172235;
    --ok:#4ade80;--ok-bg:#142318;--warn:#fbbf24;--warn-bg:#2a2110;--err:#f87171;--err-bg:#2a1616;
    --shadow:none;
  }
}
*{box-sizing:border-box}
html,body{margin:0;padding:0}
body{font:14px/1.6 var(--sans);color:var(--fg);background:linear-gradient(180deg,var(--bg2),var(--bg) 120px);min-height:100vh}
.wrap{max-width:920px;margin:0 auto;padding:28px 20px 40px}
header{margin-bottom:20px}
.eyebrow{font-size:12px;color:var(--muted);letter-spacing:.02em;margin:0 0 6px}
h1{margin:0;font-size:24px;line-height:1.25;font-weight:650;color:var(--fg)}
.hint{margin:8px 0 0;color:var(--muted);font-size:13px;max-width:720px}
.grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:16px;align-items:start}
@media (max-width:760px){.grid{grid-template-columns:1fr}.wrap{padding:20px 14px 28px}}
.card{background:var(--card);border:1px solid var(--line);border-radius:var(--radius);padding:18px;box-shadow:var(--shadow)}
.card h2{margin:0 0 14px;font-size:15px;font-weight:650;color:var(--fg)}
.card-head{display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:14px}
.card-head h2{margin:0}
.status-pill{display:inline-flex;align-items:center;gap:6px;padding:3px 10px;border-radius:999px;font-size:12px;border:1px solid var(--line);background:var(--bg);color:var(--muted);white-space:nowrap}
.status-pill.ok{color:var(--ok);background:var(--ok-bg);border-color:transparent}
.status-pill.warn{color:var(--warn);background:var(--warn-bg);border-color:transparent}
.status-pill.err{color:var(--err);background:var(--err-bg);border-color:transparent}
dl{margin:0;display:grid;grid-template-columns:140px minmax(0,1fr);gap:10px 14px}
dt{color:var(--muted);font-size:13px}
dd{margin:0;min-width:0;overflow-wrap:anywhere;color:var(--fg);font-size:13px}
dd.mono{font-family:var(--mono);font-size:12px}
.muted{color:var(--muted)}
.row{display:flex;gap:10px;flex-wrap:wrap;align-items:center}
button{appearance:none;font:inherit;font-size:13px;line-height:1.2;padding:9px 14px;border-radius:8px;border:1px solid var(--line-strong);background:var(--card);color:var(--fg);cursor:pointer}
button:hover{background:var(--bg)}
button:disabled{opacity:.55;cursor:default}
button.primary{background:var(--accent);border-color:var(--accent);color:#fff}
button.primary:hover{filter:brightness(.96)}
button.small{padding:6px 10px;font-size:12px}
#profiles{list-style:none;margin:0;padding:0;display:flex;flex-direction:column;gap:10px}
.profile{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:10px 0;border-bottom:1px solid var(--line)}
.profile:last-child{border-bottom:none;padding-bottom:0}
.profile:first-child{padding-top:0}
.profile-name{display:flex;align-items:center;gap:8px;min-width:0;font-size:13px}
.profile-name strong{font-weight:600;overflow-wrap:anywhere}
.badge{display:inline-flex;align-items:center;padding:2px 8px;border-radius:999px;font-size:11px;color:var(--accent);background:var(--accent-soft);border:1px solid transparent;white-space:nowrap}
.empty{color:var(--muted);font-size:13px;padding:6px 0}
label{display:block;font-size:13px;color:var(--muted);margin:0 0 6px}
.field{margin-bottom:12px}
input[type="text"],input:not([type]){width:100%;font:inherit;font-size:13px;padding:9px 11px;border-radius:8px;border:1px solid var(--line-strong);background:var(--card);color:var(--fg);min-width:0}
input:focus,button:focus{outline:2px solid var(--accent);outline-offset:1px}
.check{display:flex;gap:10px;align-items:flex-start;font-size:13px;color:var(--fg);margin:12px 0}
.check input{margin-top:3px}
.note{margin:14px 0 0;font-size:12px;color:var(--muted)}
#msg{margin-top:16px;min-height:1.2em;font-size:13px;color:var(--muted)}
#msg.ok{color:var(--ok)}
#msg.err{color:var(--err)}
.footer{margin-top:16px;font-size:12px;color:var(--muted)}
code{font-family:var(--mono);font-size:12px}
</style>
</head>
<body>
<div class="wrap">
  <header>
    <p class="eyebrow">MindFS / Local</p>
    <h1>本机身份控制台</h1>
    <p class="hint">此页面只允许本机回环访问，用于查看与切换本机身份、重启本机服务，以及接受主控发起的身份交接。切换身份或重启会中断当前正在进行的回合。</p>
  </header>

  <div class="grid">
    <section class="card">
      <div class="card-head">
        <h2>当前身份</h2>
        <span id="s-badge" class="status-pill">加载中</span>
      </div>
      <dl>
        <dt>服务地址</dt><dd id="s-addr" class="mono">—</dd>
        <dt>角色</dt><dd id="s-role">—</dd>
        <dt>当前配置档</dt><dd id="s-profile">—</dd>
        <dt>配置来源</dt><dd id="s-explicit">—</dd>
        <dt>主控</dt><dd id="s-controller" class="mono">—</dd>
        <dt>服务状态</dt><dd id="s-busy">—</dd>
        <dt>最近错误</dt><dd id="s-error">—</dd>
      </dl>
    </section>

    <section class="card">
      <h2>本机操作</h2>
      <p class="hint" style="margin-top:-4px;margin-bottom:14px">刷新会重新读取本机状态；重启只影响这台机器上的 MindFS 服务。</p>
      <div class="row">
        <button id="btn-refresh" type="button">刷新状态</button>
        <button id="btn-restart" type="button" class="primary">重启本机服务</button>
      </div>
      <p class="note">如果服务未安装为托管任务，页面会提示你手动重启。</p>
    </section>

    <section class="card">
      <h2>身份档（profile）</h2>
      <p class="hint" style="margin-top:-4px;margin-bottom:14px">切换后会按所选身份档重启本机服务。</p>
      <ul id="profiles"><li class="empty">加载中…</li></ul>
    </section>

    <section class="card">
      <h2>交接接管</h2>
      <p class="hint" style="margin-top:-4px;margin-bottom:14px">把另一台设备导出的身份档接管到本机。通常由主控发起交接时使用。</p>
      <form id="transfer-form">
        <div class="field">
          <label for="transfer-id">transfer_id</label>
          <input id="transfer-id" name="transfer_id" autocomplete="off" spellcheck="false">
        </div>
        <div class="field">
          <label for="transfer-profile">profile_name</label>
          <input id="transfer-profile" name="profile_name" autocomplete="off" spellcheck="false">
        </div>
        <label class="check"><input id="transfer-confirm" type="checkbox"> <span>我确认将此身份接管到本机，原设备应停止使用该身份。</span></label>
        <div class="row">
          <button type="submit">接受交接</button>
        </div>
      </form>
    </section>
  </div>

  <div id="msg" aria-live="polite"></div>
  <p class="footer">接口基址：<code id="base-label"></code> · 仅本机回环可访问</p>
</div>
<script>
(function(){
  var base = location.pathname.replace(/\/local\/?$/, '/');
  document.getElementById('base-label').textContent = base + 'local/api/';
  function api(path){
    if (path.indexOf('api/') === 0) return base + 'local/' + path;
    return base + 'local/api/' + path;
  }
  function $(id){ return document.getElementById(id); }
  function text(id, value){ $(id).textContent = value == null || value === '' ? '—' : String(value); }
  function setMsg(msg, kind){
    var el = $('msg');
    el.textContent = msg || '';
    el.className = kind || '';
  }
  function esc(s){
    return String(s).replace(/[&<>"']/g, function(c){
      return ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'})[c];
    });
  }
  async function call(method, path, body){
    var res = await fetch(api(path), {
      method: method,
      headers: {'Content-Type': 'application/json', 'X-MindFS-Local': '1'},
      body: body ? JSON.stringify(body) : undefined
    });
    var data = await res.json().catch(function(){ return {}; });
    if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
    return data;
  }
  function setBusyBadge(busy, restartRequired){
    var el = $('s-badge');
    el.className = 'status-pill ' + (restartRequired ? 'warn' : (busy ? 'warn' : 'ok'));
    el.textContent = restartRequired ? '需要重启' : (busy ? '运行中（忙碌）' : '运行中');
  }
  async function refresh(){
    setMsg('正在读取本机状态…', '');
    try {
      var status = await call('GET', 'api/status');
      var prof = await call('GET', 'api/profiles');
      text('s-addr', status.addr);
      text('s-role', status.role);
      text('s-profile', (status.profile && status.profile.name) || '');
      text('s-explicit', status.profile && status.profile.explicit ? '固定配置（由 config 指定）' : '本地状态文件');
      text('s-controller', status.controller_url || '（本机为主控 / 未配置）');
      text('s-busy', status.busy ? '忙碌，有进行中的回合' : '空闲');
      text('s-error', (status.state && status.state.last_error) || '无');
      setBusyBadge(status.busy, status.restart && status.restart.requires_manual);
      var list = $('profiles');
      list.innerHTML = '';
      var items = (prof.profiles || []);
      if (!items.length) {
        list.innerHTML = '<li class="empty">没有可切换的身份档。</li>';
      }
      for (var i = 0; i < items.length; i++) {
        (function(p){
          var li = document.createElement('li');
          li.className = 'profile';
          var name = document.createElement('div');
          name.className = 'profile-name';
          name.innerHTML = '<strong>' + esc(p.name) + '</strong>' + (p.active ? ' <span class="badge">当前使用</span>' : '');
          var btn = document.createElement('button');
          btn.type = 'button';
          btn.className = 'small';
          btn.textContent = p.active ? '当前使用' : '切换到此身份';
          btn.disabled = !!p.active;
          btn.onclick = async function(){
            if (!window.confirm('切换到身份档「' + p.name + '」？\n\n这会重启本机服务并可能中断正在进行的回合。')) return;
            btn.disabled = true;
            setMsg('正在切换身份档…', '');
            try {
              await call('POST', 'api/profiles/activate', {name: p.name, restart: true});
              setMsg('已提交切换，请稍后刷新页面确认状态。', 'ok');
            } catch (e) {
              setMsg(String(e.message || e), 'err');
            }
            setTimeout(refresh, 1200);
          };
          li.appendChild(name);
          li.appendChild(btn);
          list.appendChild(li);
        })(items[i]);
      }
      setMsg('', '');
    } catch (e) {
      setMsg('读取失败：' + String(e.message || e), 'err');
      var badge = $('s-badge');
      badge.className = 'status-pill err';
      badge.textContent = '读取失败';
    }
  }
  $('btn-refresh').onclick = refresh;
  $('btn-restart').onclick = async function(){
    if (!window.confirm('确认重启本机服务？\n\n重启本机服务会中断正在进行的回合。')) return;
    setMsg('正在请求重启…', '');
    try {
      var r = await call('POST', 'api/restart', {reason: 'local console'});
      setMsg(r.restarting ? '重启已开始，页面稍后会恢复。' : '已记录重启请求，但当前进程未自动退出；请手动重启服务。', r.restarting ? 'ok' : 'err');
    } catch (e) {
      setMsg(String(e.message || e), 'err');
    }
  };
  $('transfer-form').onsubmit = async function(ev){
    ev.preventDefault();
    var transferId = $('transfer-id').value.trim();
    var profileName = $('transfer-profile').value.trim();
    var confirm = $('transfer-confirm').checked;
    if (!transferId || !profileName) { setMsg('transfer_id 和 profile_name 不能为空。', 'err'); return; }
    if (!confirm) { setMsg('请先勾选确认框。', 'err'); return; }
    if (!window.confirm('确认接受交接？\n\n接受交接会变更本机身份并接管该 profile。原设备应停止使用该身份。')) return;
    setMsg('正在提交交接…', '');
    try {
      await call('POST', 'api/transfer/accept', {transfer_id: transferId, profile_name: profileName, confirm: true});
      setMsg('交接已接受，正在刷新状态…', 'ok');
      $('transfer-confirm').checked = false;
    } catch (e) {
      setMsg(String(e.message || e), 'err');
    }
    setTimeout(refresh, 1200);
  };
  refresh();
}());
</script>
</body>
</html>`
