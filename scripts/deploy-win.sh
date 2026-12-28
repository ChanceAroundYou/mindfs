#!/usr/bin/env bash
# 部署 Windows 边控端（edge）：**pc 与 hasee 共用这一支**。
#
# 用法: bash scripts/deploy-win.sh [VERSION] [NODE]
#   VERSION 省略时从 git describe 推导。
#   NODE 取 pc | hasee（缺省 pc）；也可用 MINDFS_WIN_NODE 指定。
#
# 这支脚本只换二进制 / web 静态资源 / 辅助脚本并重启计划任务 `\mindfs`，
# **不装机、不改服务任务和 config，缺失或不匹配的登录托盘任务会补注册** —— 首次装机走 scripts/windows-installer/。
# 所以它必须能对着任意一台已装好的 Windows 节点跑，而节点之间真正不同的只有
# ssh 别名和安装目录；安装目录**从节点自己读**（HKCU\Software\MindFS 的 InstallDir，
# 读不到才回落到 %LOCALAPPDATA%\Programs\mindfs）。
#
# 2026-12-07 之前这里是 scripts/deploy-pcwin.sh，把 pc 的用户目录和 7331 都写死了：
# hasee 的用户目录是另一个名字（还带中文），根本装不上；健康检查又每次都探错端口、
# 打出假的「首页 unreachable」。现在两样都从节点实读，脚本里不再有节点专属的常量。
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.."; pwd)"
cd "$ROOT"

VERSION="${1:-${VERSION:-}}"
NODE="${2:-${MINDFS_WIN_NODE:-pc}}"
SSH_OPTS=(-o BatchMode=yes -o ConnectTimeout="${MINDFS_SSH_TIMEOUT:-10}")
PREFIX="${MIND_FS_BASE:-/mindfs}"

step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
warn() { printf '    \033[33m! %s\033[0m\n' "$*"; }
die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

# ── 节点表 ────────────────────────────────────────────────────────────
# 只登记 ssh 别名。**安装目录与监听端口刻意不进表**：前者逐台不同，后者取决于
# 计划任务有没有带 --addr（pc 带 0.0.0.0:7332，hasee 用 config 的 0.0.0.0:7331）。
# 这两样写进表里，加一台就错一台；从节点实读则加一台只要加一行别名。
win_nodes() { printf '%s\n' pc hasee; }

win_node_host() {
  case "$1" in
    pc)    printf '%s\n' "${MINDFS_PC_HOST:-pc}" ;;
    hasee) printf '%s\n' "${MINDFS_HASEE_HOST:-hasee}" ;;
    *)     return 1 ;;
  esac
}

WIN_HOST="$(win_node_host "$NODE")" \
  || die "未知节点 $NODE（已知：$(win_nodes | tr '\n' ' '))"

if [[ -z "$VERSION" ]]; then
  # 与 make build 一致：从 git describe 推导
  VERSION="$(git describe --tags --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*/*' --always 2>/dev/null || git rev-parse --short HEAD)"
fi

# Windows 侧一律走 -EncodedCommand（UTF-16LE + base64）：
#   ① `-Command` 的引号被 ssh / cmd 两层吃掉，$_ 这类变量到不了 PowerShell；
#   ② hasee 的路径含中文，按 ANSI 代码页裸传会散架。
# 这正是 scripts/win/*.ps1 必须保持纯 ASCII 的镜像约束 —— 那边是**文件**走代码页，
# 这边是**参数**走编码，两条路都碰不得非 ASCII 的裸传。
#
# 回程同样要治，两条都是 2026-12-07 实跑 hasee 时撞出来的：
#   ③ stdout 必须显式设成 UTF-8。ssh 会话没有控制台，PowerShell 按 OEM 代码页
#      （这两台是 cp936/GBK）写 stdout，中文路径回来的是 GBK 字节；再拼进下一条
#      命令就成了谁都不认识的乱码路径，Test-Path 恒 False。
#   ④ 输出要剥 \r。ssh 过来的是 CRLF，于是每个值都拖着 \r，
#      `[[ "$x" == "registry" ]]` 这类比较恒假 —— 表现是「注册表里没有 InstallDir」
#      和「找不到 exe」两条假警报，而节点其实装得好好的。
ps_run() {
  local enc
  enc="$(printf '%s\n%s\n' \
    '[Console]::OutputEncoding = [System.Text.Encoding]::UTF8' "$1" \
    | iconv -f UTF-8 -t UTF-16LE | base64 -w0)"
  # 末尾的 tr 不会吞掉 ssh 的失败：本脚本开着 pipefail。
  ssh "${SSH_OPTS[@]}" "$WIN_HOST" \
    "powershell -NoProfile -NonInteractive -EncodedCommand $enc" | tr -d '\r'
}

# 事实取回来是 KEY=VALUE 一行一条。只认行首键，路径里的字符混不进来。
fact() { sed -nE "s/^$2=//p" <<<"$1" | tail -1; }

# ── 服务在跑与否：包通道与旧内联通道共用 ─────────────────────────────
# 「发出了运行请求」不等于「进程在跑」：计划任务 \mindfs 的 MultipleInstancesPolicy
# 是 IgnoreNew，上一个实例还没退出时 `schtasks /run` 被静默吞掉、退出码仍是 0。
# 所以两条通道都必须回头实读进程与端口，不能信触发结果。
# 用安装目录锁定本次更新的实例，路径作为数据传给 PowerShell。
win_instance_ps() {
  local encoded
  encoded="$(printf '%s' "$EXE" | base64 -w0)"
  ps_run "\$exe = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('$encoded'))
$1"
}

win_wait_pid() {
  local pid="" _
  for _ in 1 2 3 4 5; do
    sleep 4
    pid="$(win_instance_ps "$(cat <<'PS'
$ErrorActionPreference = 'SilentlyContinue'
$ProgressPreference = 'SilentlyContinue'
$listeners = @(Get-NetTCPConnection -State Listen | Select-Object -ExpandProperty OwningProcess)
Get-Process mindfs -ErrorAction SilentlyContinue |
  Where-Object { $_.SessionId -eq 0 -and $_.Path -eq $exe -and $listeners -contains $_.Id } |
  Select-Object -First 1 -ExpandProperty Id
PS
)" 2>/dev/null | tr -d '\r\n ' || true)"
    [[ -n "$pid" ]] && break
  done
  printf '%s' "$pid"
}

# 监听端口从进程实读：pc 的任务还带 --addr 0.0.0.0:7332，hasee 用 config 的 7331。
# 写死一个必然探错另一台，打出假的 unreachable —— 2026-12-07 之前就是这么来的。
win_listening_ports() {
  win_instance_ps "$(cat <<'PS'
$ErrorActionPreference = 'SilentlyContinue'
$ProgressPreference = 'SilentlyContinue'
foreach ($p in @(Get-Process mindfs -ErrorAction SilentlyContinue | Where-Object { $_.SessionId -eq 0 -and $_.Path -eq $exe })) {
  Get-NetTCPConnection -State Listen -OwningProcess $p.Id |
    Select-Object -ExpandProperty LocalPort | Sort-Object -Unique
}
PS
)" 2>/dev/null | tr -d '\r' | grep -oE '[0-9]+' | sort -un || true
}

# 逐端口探 $PREFIX/health。mindfs 除服务端口外还有一个随重启变的回环内部端口
# （2026-12-07 实测 hasee 127.0.0.1:56533），它不回 /health 是正常的：
# 只在「一个都没通」时才逐条列出，免得打出「服务半死」的假象。
win_probe_health() {
  local ports port code health="" internal="" page
  ports="$(win_listening_ports)"
  if [[ "${MINDFS_CLI_ONLY:-0}" == 1 ]]; then
    [[ "$PREFIX" =~ ^/[a-zA-Z0-9/_-]*$ ]] || die "CLI 前缀无效"
    for port in $ports; do
      code="$(win_instance_ps "
\$env:MINDFS_ADDR = 'http://127.0.0.1:$port$PREFIX'
\$s = & \$exe status --json | Out-String | ConvertFrom-Json
if (\$LASTEXITCODE -eq 0 -and \$s.role -eq 'edge') { \$s.version }
" 2>/dev/null || true)"
      if [[ "$code" == "$VERSION" ]]; then
        ok "$NODE CLI 确认 role=edge 端口 $port 版本 $code"
        return 0
      fi
    done
    die "$NODE CLI 未确认边控运行版本 $VERSION"
  fi
  if [[ -z "$ports" ]]; then
    warn "$NODE: 取不到 mindfs 的监听端口，无法核对 health"
    return 0
  fi
  for port in $ports; do
    code="$(ps_run "$(cat <<PS
\$ErrorActionPreference = 'SilentlyContinue'
try {
  (Invoke-WebRequest -UseBasicParsing -Uri 'http://127.0.0.1:$port$PREFIX/health' -TimeoutSec 8).StatusCode
} catch { 'unreachable' }
PS
)" 2>/dev/null | tr -d '\r\n ' || true)"
    if [[ "$code" == "200" && -z "$health" ]]; then health="$port"; else internal="${internal}${internal:+ }$port"; fi
  done
  if [[ -z "$health" ]]; then
    for port in $internal; do
      printf '      端口 %s → %s/health 未响应\n' "$port" "$PREFIX"
    done
    warn "$NODE: 每个监听端口（$(echo "$internal" | tr ' ' '/')）都没回 $PREFIX/health 200 —— 服务可能还在起，或前缀不对"
    return 0
  fi
  ok "$NODE health 200（端口 $health）"
  [[ -n "$internal" ]] && printf '      （另有内部端口 %s 不回 /health，正常）\n' "$internal"
  page="$(ps_run "$(cat <<PS
\$ErrorActionPreference = 'SilentlyContinue'
try {
  (Invoke-WebRequest -UseBasicParsing -Uri 'http://127.0.0.1:$health$PREFIX/' -TimeoutSec 8).StatusCode
} catch { 'unreachable' }
PS
)" 2>/dev/null | tr -d '\r\n ' || true)"
  if [[ "$page" == "200" ]]; then
    ok "首页 $PREFIX/ 返回 200"
  else
    warn "首页 $PREFIX/ 返回 ${page:-取不到}：静态资源未生效或前缀不对，浏览器会白屏"
  fi
  return 0
}

# 两条部署路径都会结束桌面壳。服务正常不代表登录会话有可用的前端。
win_restore_tray() {
  local result
  result="$(win_instance_ps "$(cat <<'PS'
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
if (!(Get-Process mindfs | Where-Object { $_.SessionId -eq 0 -and $_.Path -eq $exe })) { exit 1 }
$task = Get-ScheduledTask -TaskName mindfs-tray -ErrorAction SilentlyContinue
if (!$task -or $task.Actions.Execute -ne $exe -or $task.Actions.Arguments -ne '--desktop-tray' -or $task.Principal.LogonType -ne 'Interactive') {
  $p = Start-Process -Wait -PassThru -FilePath $exe -ArgumentList '--register-tray'
  if ($p.ExitCode -ne 0) { exit 1 }
}
$desktops = @(Get-Process explorer -ErrorAction SilentlyContinue | Select-Object -ExpandProperty SessionId)
if (!$desktops.Count) { 'NO_DESKTOP'; exit 0 }
for ($i = 0; $i -lt 10; $i++) {
  $shells = @(Get-Process mindfs -ErrorAction SilentlyContinue |
    Where-Object { $_.SessionId -gt 0 -and $desktops -contains $_.SessionId -and $_.Path -eq $exe })
  if ($shells.Count) {
    $parents = @(Get-CimInstance Win32_Process -Filter "Name='msedgewebview2.exe'" | Select-Object -ExpandProperty ParentProcessId)
    foreach ($shell in $shells) {
      if ($parents -contains $shell.Id) { "SHELL=$($shell.Id) SESSION=$($shell.SessionId)"; exit 0 }
    }
  } elseif ($i -eq 0) {
    & schtasks.exe /run /tn mindfs-tray | Out-Null
    if ($LASTEXITCODE -ne 0) { exit 1 }
  }
  Start-Sleep -Seconds 1
}
exit 1
PS
)" 2>/dev/null)" || { warn "$NODE 登录托盘及 WebView2 未确认，请检查 mindfs-tray 任务"; return 0; }
  case "$result" in
    SHELL=*) ok "$NODE 登录桌面壳和 WebView2 已运行：$result" ;;
    NO_DESKTOP) warn "$NODE 无桌面会话，托盘等待下次登录" ;;
    *) warn "$NODE 托盘状态未确认" ;;
  esac
}

step "解析 $NODE 的安装位置（ssh $WIN_HOST）"
# InstallDir 由安装器写进 HKCU\Software\MindFS（scripts/windows-installer/mindfs.nsi）。
# pc 那份写的是 ...\Programs\MindFS，hasee 是 ...\Programs\mindfs —— Windows 大小写
# 不敏感，两种都能用，但**必须用节点自己那份**：拼出来的第三种谁都不认识。
facts="$(ps_run "$(cat <<'PS'
$ErrorActionPreference = 'SilentlyContinue'
$ProgressPreference = 'SilentlyContinue'
$install = (Get-ItemProperty -Path 'HKCU:\Software\MindFS' -Name InstallDir).InstallDir
if ($install) {
  Write-Output 'INSTALL_SOURCE=registry'
} else {
  $install = Join-Path $env:LOCALAPPDATA 'Programs\mindfs'
  Write-Output 'INSTALL_SOURCE=fallback'
}
$install = ([string]$install).TrimEnd('\')
if (-not $install) { exit 1 }
$bin = Join-Path $install 'bin'
Write-Output "INSTALL_DIR=$install"
Write-Output "BIN_DIR=$bin"
Write-Output "EXE=$bin\mindfs.exe"
Write-Output "WEB=$install\share\mindfs\web"
Write-Output "EXE_EXISTS=$([bool](Test-Path -LiteralPath (Join-Path $bin 'mindfs.exe') -PathType Leaf))"
Write-Output "TASK_EXISTS=$([bool](schtasks /query /tn mindfs 2>$null))"
exit 0
PS
)")" || die "读不出 $NODE 的安装位置（ssh 不通？）"

INSTALL_DIR="$(fact "$facts" INSTALL_DIR)"
BIN_DIR="$(fact "$facts" BIN_DIR)"
EXE="$(fact "$facts" EXE)"
WEB_DIR="$(fact "$facts" WEB)"
INSTALL_SOURCE="$(fact "$facts" INSTALL_SOURCE)"
[[ -n "$INSTALL_DIR" && -n "$EXE" && -n "$WEB_DIR" ]] || die "安装位置解析失败：${facts:-<空>}"
# 这三个值要拼进 PowerShell 单引号串；含引号/反引号/$ 的会在两处同时散架。
for v in INSTALL_DIR BIN_DIR EXE WEB_DIR; do
  case "${!v}" in
    *"'"*|*'"'*|*'`'*|*'$'*) die "$v 含 shell/PowerShell 特殊字符，无法安全传参：${!v}" ;;
  esac
done
[[ "$INSTALL_SOURCE" == "registry" ]] \
  || warn "注册表里没有 InstallDir，回落到 LOCALAPPDATA\\Programs\\mindfs：$INSTALL_DIR"
[[ "$(fact "$facts" EXE_EXISTS)" == "True" ]] \
  || die "$NODE 上找不到 $EXE：这台还没装过，先跑 scripts/windows-installer/ 的安装器"
[[ "$(fact "$facts" TASK_EXISTS)" == "True" ]] \
  || warn "$NODE 上没有计划任务 \\mindfs：装完不会自启，本脚本也拉不起来（先跑安装器）"
ok "安装目录 $INSTALL_DIR（来源 $INSTALL_SOURCE）"

step "交叉编译 Windows 二进制（$NODE）"
# 发布清单公钥必须一起编进去：update.Service.canAutoUpdate() 读的就是它，
# 缺了这行 Windows 节点的 /api/app/update 永远返回「需要配置公钥」，自更新静默失效
# （症状只有「点了更新什么都不发生」，日志里也只有一行 unsupported）。
# 与 scripts/build-all.sh 同一个变量、同一个 -X 目标。2026-12-07 实测 pc 就停在这个
# 状态：部署 shell 没设 MINDFS_RELEASE_PUBLIC_KEY，装完 auto_update_supported=false。
# 公钥不是秘密（私钥才只走 MINDFS_RELEASE_PRIVATE_KEY_FILE），所以缺省去本机密钥
# 目录找；显式给的环境变量优先。
if [[ -z "${MINDFS_RELEASE_PUBLIC_KEY:-}" && -f "${MINDFS_RELEASE_PUBLIC_KEY_FILE:-$HOME/.android/keys/mindfs-release.pub}" ]]; then
  MINDFS_RELEASE_PUBLIC_KEY="$(cat "${MINDFS_RELEASE_PUBLIC_KEY_FILE:-$HOME/.android/keys/mindfs-release.pub}")"
  ok "发布清单公钥取自 ${MINDFS_RELEASE_PUBLIC_KEY_FILE:-~/.android/keys/mindfs-release.pub}"
fi
WIN_LDFLAGS="-H windowsgui -X main.version=$VERSION -X mindfs/internal/deploy.Prefix=$PREFIX"
if [[ -n "${MINDFS_RELEASE_PUBLIC_KEY:-}" ]]; then
  WIN_LDFLAGS="$WIN_LDFLAGS -X mindfs/server/internal/update.releaseManifestPublicKey=${MINDFS_RELEASE_PUBLIC_KEY}"
else
  warn "拿不到发布清单公钥：产物将不支持自更新（/api/app/update 会报未配置公钥）"
fi
WIN_EXE="/tmp/mindfs-win-$NODE.exe"
GOOS=windows GOARCH=amd64 go build \
  -ldflags "$WIN_LDFLAGS" \
  -o "$WIN_EXE" ./cli/cmd \
  || die "Windows 交叉编译失败"
ok "Windows 二进制已构建（$VERSION）"

# ── 包通道（默认，G-ZO）──────────────────────────────────────────────
# 更新不再往家目录塞暂存文件：本机产物打包成 packages\<VERSION>\ + current.json
# 推到节点包目录（缺省 %LOCALAPPDATA%\mindfs\packages，可 MINDFS_WIN_PACKAGE_ROOT 覆盖），
# 由常驻更新器 mindfs-updater.ps1 一次完成「验哈希→备份→替换→拉起→回滚」。
# 本脚本只负责传输与触发。MINDFS_WIN_LEGACY=1 时回退到下面的旧内联替换通道
# （对账/排障用；两条通道的构建产物与公钥 ldflags 完全一致，可互换）。
# 包目录不写死盘符：边控端是 per-user 安装，%LOCALAPPDATA% 与安装前缀同源，
# 且不假设目标机有 D:（hasee 只有 C:）。包目录在盘符上可变，故一律向节点现取。
WIN_PACKAGE_ROOT="${MINDFS_WIN_PACKAGE_ROOT:-}"
if [[ -z "$WIN_PACKAGE_ROOT" ]]; then
  WIN_PACKAGE_ROOT="$(ps_run 'Write-Output (Join-Path $env:LOCALAPPDATA (Join-Path "mindfs" "packages"))')"
  [[ -n "$WIN_PACKAGE_ROOT" ]] \
    || die "$NODE 取不到 LOCALAPPDATA；用 MINDFS_WIN_PACKAGE_ROOT 显式指定包目录"
fi
case "$WIN_PACKAGE_ROOT" in
  *"'"*|*'"'*|*'`'*|*'$'*) die "包目录含引号/反引号/\$，拒绝拼进 PowerShell: $WIN_PACKAGE_ROOT" ;;
esac
if [[ "${MINDFS_WIN_LEGACY:-0}" != "1" ]]; then
  # manifest 与包条目先在本机生成：哈希、路径、版本三者同源，节点侧零计算。
  PKG_TMP="$(mktemp -d)"
  trap 'rm -rf "$PKG_TMP"' EXIT
  if [[ ! -f "$ROOT/web/dist/index.html" ]]; then
    die "缺少 web/dist/index.html：先跑 make build-web 再部署"
  fi
  printf '%s\n' "$VERSION" > "$ROOT/web/dist/BUILD_VERSION"
  tar -C "$ROOT/web/dist" -czf "$PKG_TMP/web.tgz" . || die "打包 web/dist 失败"
  EXE_SHA="$(sha256sum "$WIN_EXE" | awk '{print $1}')"
  WEB_SHA="$(sha256sum "$PKG_TMP/web.tgz" | awk '{print $1}')"
  [[ -n "$EXE_SHA" && -n "$WEB_SHA" ]] || die "算不出产物哈希"
  command -v python3 >/dev/null 2>&1 || die "需要 python3 生成 manifest"
  python3 - "$PKG_TMP/current.json" "$VERSION" "$EXE_SHA" "$WEB_SHA" "$PREFIX" <<'PY'
import json, sys
out, version, exe_sha, web_sha, prefix = sys.argv[1:6]
for name, v in (("exe_sha256", exe_sha), ("web_sha256", web_sha)):
    if len(v) != 64 or any(c not in "0123456789abcdef" for c in v):
        sys.exit(f"deploy-win: {name} 不是 64 位小写 hex: {v!r}")
manifest = {
    "version": version,
    "exe_file": f"packages/{version}/mindfs.exe",
    "web_file": f"packages/{version}/web.tgz",
    "exe_sha256": exe_sha,
    "web_sha256": web_sha,
    "live_exe_sha256": exe_sha,
    "expected_prefix": prefix,
}
with open(out, "w", encoding="utf-8") as f:
    json.dump(manifest, f, indent=2, ensure_ascii=False)
    f.write("\n")
PY
  pkg_root_scp="${WIN_PACKAGE_ROOT//\\//}"
  step "推送包目录条目与 manifest 到 $NODE"
  # 包条目先落家目录暂存再搬进 packages\<VERSION>\：scp 直推深路径在 Windows
  # OpenSSH 上要看反斜杠脸色，逐个文件搬与辅助脚本段同一手法。
  scp "${SSH_OPTS[@]}" "$WIN_EXE" "$WIN_HOST:mindfs-$NODE-pkg.exe" >/dev/null 2>&1 \
    || die "包 exe 传输失败（$WIN_HOST）"
  scp "${SSH_OPTS[@]}" "$PKG_TMP/web.tgz" "$WIN_HOST:mindfs-$NODE-web.tgz" >/dev/null 2>&1 \
    || die "包 web 传输失败（$WIN_HOST）"
  scp "${SSH_OPTS[@]}" "$PKG_TMP/current.json" "$WIN_HOST:mindfs-$NODE-current.json" >/dev/null 2>&1 \
    || die "manifest 传输失败（$WIN_HOST）"
  scp "${SSH_OPTS[@]}" "$ROOT/scripts/win/mindfs-updater.ps1" "$WIN_HOST:mindfs-$NODE-updater.ps1" >/dev/null 2>&1 \
    || die "更新器传输失败（$WIN_HOST）"
  ps_run "$(cat <<PS
\$ErrorActionPreference = 'Stop'
\$ProgressPreference = 'SilentlyContinue'
\$root = '$WIN_PACKAGE_ROOT'
\$ver = '$VERSION'
\$pkgDir = Join-Path \$root (Join-Path 'packages' \$ver)
\$manDir = Join-Path \$root 'manifest'
New-Item -ItemType Directory -Force \$pkgDir | Out-Null
New-Item -ItemType Directory -Force \$manDir | Out-Null
New-Item -ItemType Directory -Force (Join-Path \$root 'backups') | Out-Null
New-Item -ItemType Directory -Force (Join-Path \$root 'logs') | Out-Null
Move-Item -Force (Join-Path \$env:USERPROFILE 'mindfs-$NODE-pkg.exe') (Join-Path \$pkgDir 'mindfs.exe')
Move-Item -Force (Join-Path \$env:USERPROFILE 'mindfs-$NODE-web.tgz') (Join-Path \$pkgDir 'web.tgz')
Move-Item -Force (Join-Path \$env:USERPROFILE 'mindfs-$NODE-current.json') (Join-Path \$manDir 'current.json')
Move-Item -Force (Join-Path \$env:USERPROFILE 'mindfs-$NODE-updater.ps1') (Join-Path \$root 'mindfs-updater.ps1')
exit 0
PS
)" || die "包目录落地失败（$WIN_HOST）"
  ok "包目录已就绪（$pkg_root_scp/packages/$VERSION + manifest/current.json）"

  step "$NODE 更新（mindfs-updater.ps1 无参）"
  UPDATER_RC=0
  health_arg=""
  if [[ "${MINDFS_CLI_ONLY:-0}" == 1 ]]; then health_arg=" -CliOnly"; fi
  ssh "${SSH_OPTS[@]}" "$WIN_HOST" \
    "powershell -NoProfile -ExecutionPolicy Bypass -File \"${WIN_PACKAGE_ROOT}\\mindfs-updater.ps1\" -PackageRoot \"${WIN_PACKAGE_ROOT}\"${health_arg}" \
    || UPDATER_RC=$?
  if [[ "$UPDATER_RC" -ne 0 ]]; then
    # 更新器失败时已尝试自动回滚；这里到节点日志里核对是回滚成功还是真故障，
    # 两者都不能靠退出码猜。取不到日志就明说，绝不把「更新失败」说成「部署完成」。
    warn "$NODE 更新器返回 $UPDATER_RC：拉取最近日志核对回滚结果"
    ssh "${SSH_OPTS[@]}" "$WIN_HOST" \
      "powershell -NoProfile -NonInteractive -Command \"Get-Content -LiteralPath '${WIN_PACKAGE_ROOT}\\logs\\updater-*.log' -Tail 20 -ErrorAction SilentlyContinue\"" \
      2>/dev/null | tr -d '\r' | tail -20 || true
    die "$NODE 更新失败（更新器已自动回滚到更新前版本；细节见上）"
  fi
  ok "$NODE 更新完成（更新器已验哈希并健康检查通过）"

  step "$NODE 对账（-VerifyOnly）"
  VERIFY_RC=0
  ssh "${SSH_OPTS[@]}" "$WIN_HOST" \
    "powershell -NoProfile -ExecutionPolicy Bypass -File \"${WIN_PACKAGE_ROOT}\\mindfs-updater.ps1\" -PackageRoot \"${WIN_PACKAGE_ROOT}\" -VerifyOnly" \
    || VERIFY_RC=$?
  [[ "$VERIFY_RC" -eq 0 ]] \
    || die "$NODE 对账不通过（-VerifyOnly=$VERIFY_RC）：包内/线上三方哈希不一致，见节点 logs"
  ok "$NODE 三方哈希一致（包 exe / 包 web / 线上 exe）"

  step "$NODE 服务状态核对"
  # 哈希一致只证明字节装对了，不证明服务在跑：更新器重启用的是
  # `schtasks /run /tn mindfs`，而该任务的 MultipleInstancesPolicy 是 IgnoreNew，
  # 上一个实例未退出时这次触发会被静默吞掉、退出码仍是 0。只能回头实读进程与端口。
  pkg_pid="$(win_wait_pid)"
  if [[ -z "$pkg_pid" ]]; then
    warn "$NODE 查不到 mindfs 进程：字节已对账但**未确认在跑**。手动核对：ssh $WIN_HOST \"netstat -ano | findstr LISTENING\""
    echo "$NODE 部署完成（未确认在跑）$VERSION（包通道）"
    exit 0
  fi
  ok "$NODE 已启动：PID ${pkg_pid}（Session 0，由计划任务启动）"
  win_probe_health
  win_restore_tray

  echo "$NODE 部署完成 $VERSION（包通道）"
  exit 0
fi


# ── 旧内联替换通道（MINDFS_WIN_LEGACY=1 回退用；默认走上面的包通道）────
# scp 目标一律用**相对路径**：Windows OpenSSH 的默认目录就是 %USERPROFILE%，
# 于是 hasee 的 C:\Users\粘粘包 这个中文路径根本不出现在 scp 参数里。
# 2026-12-07 实测绝对路径也能过，但少一次踩编码坑的机会总是好的。
step "推送产物到 $NODE"
scp "${SSH_OPTS[@]}" "$WIN_EXE" "$WIN_HOST:mindfs-$NODE.exe.new" >/dev/null 2>&1 \
  || die "产物传输失败（$WIN_HOST）"
ok "产物已推送（$WIN_HOST:mindfs-$NODE.exe.new）"

step "$NODE 安装"
ssh "${SSH_OPTS[@]}" "$WIN_HOST" 'schtasks /end /tn mindfs' >/dev/null 2>&1 || true
# schtasks /end 只结束 S4U 计划任务启动的 Session 0 实例。Session 1 托盘启动的同名
# mindfs.exe 也锁着目标文件（2026-11-28 实测：Move-Item 报 IOException），所以按目标
# 路径停掉占用者。按**路径**匹配而不是按名字全杀：等几秒的代价远小于杀错进程。
ps_run "$(cat <<PS
\$ErrorActionPreference = 'SilentlyContinue'
\$ProgressPreference = 'SilentlyContinue'
\$target = '$EXE'
foreach (\$p in @(Get-Process -Name mindfs -ErrorAction SilentlyContinue |
                  Where-Object { \$_.Path -eq \$target })) {
  Stop-Process -Id \$p.Id -Force -ErrorAction SilentlyContinue
}
for (\$i = 0; \$i -lt 20; \$i++) {
  \$left = @(Get-Process -Name mindfs -ErrorAction SilentlyContinue |
             Where-Object { \$_.Path -eq \$target })
  if (\$left.Count -eq 0) { exit 0 }
  Start-Sleep -Milliseconds 500
}
exit 1
PS
)" || die "仍有 mindfs 进程占用 $EXE"

# 落地成「一个文件」，而不是「往某个东西里塞一份副本」。
#
# 先删再搬是必须的：Move-Item 对已存在的目标会失败，而 `-Force` 在文件被占用时只是把
# IOException 咽下去 —— 2026-11-28 那次「看着成功、其实还是旧二进制」就是这么来的。
# 但只删不够：2026-12-07 实跑时目标位置是个**目录**，于是 Move-Item 把新二进制搬进了
# 那个目录里（`bin\mindfs.exe\mindfs-win-hasee.exe`），真正的 exe 没了、服务再也起不来，
# 而脚本一路打绿。所以这里三件事缺一不可：
#   ① 先确认暂存文件在（不在就别碰目标，否则是纯破坏）；
#   ② 目标是目录就递归清掉，是文件就删掉（staged 每轮都重推，清掉不丢唯一副本）；
#   ③ 搬完再验一次落地的是**文件**，不是目录。
# 一律用 -LiteralPath：目标路径来自注册表，含通配字符时位置参数会被当模式匹配。
ps_run "$(cat <<PS
\$ErrorActionPreference = 'Stop'
\$ProgressPreference = 'SilentlyContinue'
\$exe = '$EXE'
\$staged = Join-Path \$env:USERPROFILE 'mindfs-$NODE.exe.new'
if (-not (Test-Path -LiteralPath \$staged -PathType Leaf)) { exit 2 }
if ((Get-Item -LiteralPath \$staged).Length -le 0) { exit 3 }
if (Test-Path -LiteralPath \$exe -PathType Container) {
  Remove-Item -Recurse -Force -LiteralPath \$exe
} elseif (Test-Path -LiteralPath \$exe) {
  Remove-Item -Force -LiteralPath \$exe -ErrorAction Stop
}
Move-Item -LiteralPath \$staged -Destination \$exe -Force
if (-not (Test-Path -LiteralPath \$exe -PathType Leaf)) { exit 4 }
exit 0
PS
)" || die "替换二进制失败（目标不是文件、或被占用；核对 $EXE）"

# 装对没有，用**字节**判，不用 `--version` 的输出判。
#
# 为什么不再读 `mindfs.exe --version`：Windows 目标编成 GUI 子系统（-H windowsgui），
# main 开头就 attachParentConsole()，只要父进程有控制台就把 os.Stdout 换成 CONOUT$
# （cli/cmd/console_windows.go:28）。从 ssh 过来时 AttachConsole 恒成功，于是 --version
# 写进了控制台屏幕缓冲区，脚本这边一个字都收不到 —— 2026-12-07 实测 pc 与 hasee
# 两台都是空输出。这不是脚本能绕的，别把它「修」回去。
#
# 哈希比对是更强的判据，也正是 ship 铁律 6 说的那句「推过去的就是本机那个二进制文件，
# 必须完全相同」：版本串只能证明 ldflags 编对了，哈希能证明装上去的就是这份文件。
# 「在跑的是哪个版本」由后面 health 回报的 version 字段回答。
local_sha="$(sha256sum "$WIN_EXE" | awk '{print $1}')"
[[ -n "$local_sha" ]] || die "算不出本地产物哈希"
remote_sha="$(ps_run "$(cat <<PS
\$ErrorActionPreference = 'Stop'
(Get-FileHash -LiteralPath '$EXE' -Algorithm SHA256).Hash
PS
)" 2>/dev/null | tr -d '[:space:]' | tr 'A-Z' 'a-z' || true)"
[[ "$remote_sha" == "$local_sha" ]] \
  || die "二进制哈希不一致：$NODE=${remote_sha:-<读不到>} 本机=$local_sha"
ok "$NODE 已安装 $VERSION（exe sha256 $local_sha，与本机产物逐字相同）"

step "分发 web 静态资源"
# 只换 exe 会留下旧/缺的前端：index.html 引用的 hash chunk 404，浏览器就是一片白。
# edge 的 ServesUI=true，静态目录必须与二进制同批更新。
if [[ ! -f "$ROOT/web/dist/index.html" ]]; then
  die "缺少 web/dist/index.html：先跑 make build-web 再部署"
fi
web_asset="$(grep -oE 'assets/[^"]+\.js' "$ROOT/web/dist/index.html" | head -1 || true)"
[[ -n "$web_asset" ]] || die "web/dist/index.html 里找不到 assets/*.js 引用"
tar -C "$ROOT/web/dist" -czf "/tmp/mindfs-win-$NODE-web.tgz" . || die "打包 web/dist 失败"
scp "${SSH_OPTS[@]}" "/tmp/mindfs-win-$NODE-web.tgz" "$WIN_HOST:mindfs-$NODE-web.tgz" >/dev/null 2>&1 \
  || die "web 资源传输失败（$WIN_HOST）"
web_dir_scp="${WEB_DIR//\\//}"
ps_run "$(cat <<PS
\$ErrorActionPreference = 'Stop'
\$ProgressPreference = 'SilentlyContinue'
\$webRoot = '$WEB_DIR'
\$tmp = Join-Path \$env:TEMP 'mindfs-web-dist'
Remove-Item -Recurse -Force \$tmp -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force \$tmp | Out-Null
tar -xzf (Join-Path \$env:USERPROFILE 'mindfs-$NODE-web.tgz') -C \$tmp
if (-not (Test-Path (Join-Path \$tmp 'index.html'))) { exit 1 }
New-Item -ItemType Directory -Force \$webRoot | Out-Null
Get-ChildItem -Force \$webRoot | Remove-Item -Recurse -Force -ErrorAction SilentlyContinue
Copy-Item -Recurse -Force (Join-Path \$tmp '*') \$webRoot
Remove-Item -Recurse -Force \$tmp -ErrorAction SilentlyContinue
Remove-Item -Force (Join-Path \$env:USERPROFILE 'mindfs-$NODE-web.tgz') -ErrorAction SilentlyContinue
exit 0
PS
)" || die "web 静态资源安装失败（$WIN_HOST）"
asset_ok="$(ps_run "$(cat <<PS
\$ErrorActionPreference = 'SilentlyContinue'
Test-Path '$web_dir_scp/$web_asset'
PS
)" 2>/dev/null | tr -d '\r\n ' || true)"
[[ "$asset_ok" == "True" ]] || die "远端缺少 index.html 引用的资源 $web_asset（仍会白屏）"
ok "web 静态资源已同步（$web_asset）"

step "$NODE 辅助脚本与 PATH"
# 两个辅助脚本装到 mindfs 的 bin 目录（同一目录已进用户 PATH）：
#   codex-switch  —— 本地切换 Codex 共享 profile（走运行中服务的本地 API）
#   register-user-path.ps1 —— 幂等把 bin 目录写进用户 PATH
# 先落到家目录再搬进 bin：scp 的目标写成目录在 Windows OpenSSH 上要看反斜杠
# 转义脸色，逐个文件搬更笨但确定。
for f in codex-switch.ps1 codex-switch.cmd register-user-path.ps1; do
  scp "${SSH_OPTS[@]}" "$ROOT/scripts/win/$f" "$WIN_HOST:mindfs-$NODE-$f" >/dev/null 2>&1 \
    || die "辅助脚本 $f 传输失败（$WIN_HOST）"
done
bin_dir_scp="${BIN_DIR//\\//}"
ps_run "$(cat <<PS
\$ErrorActionPreference = 'Stop'
\$ProgressPreference = 'SilentlyContinue'
\$bin = '$BIN_DIR'
New-Item -ItemType Directory -Force \$bin | Out-Null
foreach (\$f in @('codex-switch.ps1', 'codex-switch.cmd')) {
  Move-Item -Force (Join-Path \$env:USERPROFILE "mindfs-$NODE-\$f") (Join-Path \$bin \$f)
}
# 用 -File 而不是 stdin 的 -Command 形式：后者在 Windows PowerShell 5.1 上静默不执行。
# （这段是 here-doc 里的注释，反引号与美元符都会被 bash 吃掉 —— 2026-12-07 实跑时
#  一对反引号变成了一次 "-Command: command not found"。here-doc 不引号化时，
#  美元符、反引号、反斜杠三个字符都要躲。）
# bin 目录按节点实读的路径传进去，不靠 LOCALAPPDATA 拼 —— pc 装的是 Programs\MindFS。
& powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path \$env:USERPROFILE 'mindfs-$NODE-register-user-path.ps1') -BinDir \$bin
if (\$LASTEXITCODE -ne 0) { exit 1 }
Remove-Item -Force (Join-Path \$env:USERPROFILE 'mindfs-$NODE-register-user-path.ps1') -ErrorAction SilentlyContinue
exit 0
PS
)" || die "辅助脚本安装 / 用户 PATH 注册失败（$WIN_HOST）"
ok "codex-switch 已安装，$BIN_DIR 在用户 PATH 中"

step "$NODE 启动并核对"
# 计划任务 \mindfs 的登录类型是 S4U（2026-11-07 改的，原先是 InteractiveToken），
# 所以它跑在 Session 0、不管用户是否登录都会起，`schtasks /run` 从 ssh 触发也真的生效。
# 但「发出了运行请求」不等于「进程在跑」——这里轮询取回 PID，取不到就明说。
ssh "${SSH_OPTS[@]}" "$WIN_HOST" 'schtasks /run /tn mindfs' >/dev/null 2>&1 || true
pid="$(win_wait_pid)"
if [[ -z "$pid" ]]; then
  # 不 die：产物已经装对、版本已核对过，这里失败只代表进程没起来（机器睡眠/任务被禁用等），
  # 但绝不能把这一步说成「已重启」。
  warn "$NODE 查不到 mindfs 进程：产物已装但**未确认在跑**。手动核对：ssh $WIN_HOST \"netstat -ano | findstr LISTENING\""
  echo "$NODE 部署完成（未确认在跑）$VERSION"
  exit 0
fi
ok "$NODE 已启动：PID ${pid}（Session 0，由计划任务启动）"

win_probe_health
win_restore_tray

# 旧安装的计划任务 XML 自带 `--addr`，flag 优先于 config，只换 exe 不会改注册。
# 这里必须明说，不能让部署日志看起来像端口已经迁完。
task_xml="$(ssh "${SSH_OPTS[@]}" "$WIN_HOST" 'schtasks /query /tn mindfs /xml' 2>/dev/null || true)"
if grep -q -- '--addr' <<<"$task_xml"; then
  addr="$(grep -oE -- '--addr[ =]+[^ <]+' <<<"$task_xml" | head -1 | sed -E 's/^--addr[ =]+//' || true)"
  [[ -n "$addr" ]] || addr="(端口取不出来，见任务 XML)"
  warn "$NODE: 计划任务仍带 --addr $addr（旧端口配置）：本脚本只替换二进制，不改任务注册。"
  warn "  需在 $NODE 上重跑安装器完成迁移；在此之前服务监听任务里的端口，不是 config.addr。"
fi

echo "$NODE 部署完成 $VERSION"
