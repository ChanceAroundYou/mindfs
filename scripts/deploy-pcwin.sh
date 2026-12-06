#!/usr/bin/env bash
# 单独部署 pc（Windows 边控端：新角色 edge；旧称 pc-win，旧配置写 role=control +
# control_sync.role=edge，启动时归一为 edge），安装器把 addr 写进 config
# （0.0.0.0:7331，计划任务不再硬编码端口）。
# 用法: bash scripts/deploy-pcwin.sh [VERSION]
#   VERSION 省略时从 git derive。
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.."; pwd)"
cd "$ROOT"

PC_HOST="${MINDFS_PC_HOST:-pc}"
VERSION="${1:-${VERSION:-}}"
if [[ -z "$VERSION" ]]; then
  # 从 git describe 推导，与 make build 一致
  VERSION="$(git describe --tags --always 2>/dev/null || git rev-parse --short HEAD)"
fi

step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

step "交叉编译 Windows 二进制（pc-win）"
# 发布清单公钥必须一起编进去：update.Service.canAutoUpdate() 读的就是它，
# 缺了这行 pc-win 的 /api/app/update 永远返回「需要配置公钥」，自更新静默失效
# （症状只有「点了更新什么都不发生」，日志里也只有一行 unsupported）。
# 与 scripts/build-all.sh 同一个变量、同一个 -X 目标。
PCWIN_LDFLAGS="-H windowsgui -X main.version=$VERSION -X mindfs/internal/deploy.Prefix=${MIND_FS_BASE:-/mindfs}"
if [[ -n "${MINDFS_RELEASE_PUBLIC_KEY:-}" ]]; then
  PCWIN_LDFLAGS="$PCWIN_LDFLAGS -X mindfs/server/internal/update.releaseManifestPublicKey=${MINDFS_RELEASE_PUBLIC_KEY}"
fi
GOOS=windows GOARCH=amd64 go build \
  -ldflags "$PCWIN_LDFLAGS" \
  -o /tmp/mindfs-pcwin.exe ./cli/cmd \
  || die "Windows 交叉编译失败"
ok "Windows 二进制已构建"

step "推送产物到 pc-win"
scp -o BatchMode=yes -o ConnectTimeout=10 /tmp/mindfs-pcwin.exe "$PC_HOST:C:/Users/10178/mindfs.exe.new" \
  || die "产物传输失败（$PC_HOST）"
ok "产物已推送"

step "pc-win 安装"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" 'schtasks /end /tn mindfs' >/dev/null 2>&1 || true
# schtasks /end 只结束 S4U 计划任务启动的 Session 0 实例。Session 1 托盘启动的同名
# mindfs.exe 也锁着目标文件（2026-11-28 实测：Move-Item 报 IOException），所以按目标
# 路径停掉所有占用者；这里用 -EncodedCommand 跑多行 PowerShell，避免 ssh 引号吞掉 $_。
stop_ps="/tmp/mindfs-pcwin-stop.ps1"
cat > "$stop_ps" <<'PS'
$target = 'C:\Users\10178\AppData\Local\Programs\MindFS\bin\mindfs.exe'
$procs = @(Get-Process -Name mindfs -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $target })
foreach ($p in $procs) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
for ($i = 0; $i -lt 10; $i++) {
  $left = @(Get-Process -Name mindfs -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $target })
  if ($left.Count -eq 0) { exit 0 }
  Start-Sleep -Milliseconds 500
}
exit 1
PS
stop_enc="$(iconv -f UTF-8 -t UTF-16LE "$stop_ps" | base64 -w0)"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -NoProfile -NonInteractive -EncodedCommand $stop_enc" \
  || die "仍有 mindfs 进程占用目标二进制"
rm -f "$stop_ps"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -NoProfile -Command \"Remove-Item -Force 'C:/Users/10178/AppData/Local/Programs/mindfs/bin/mindfs.exe' -ErrorAction Stop\"" >/dev/null 2>&1 \
  || die "旧二进制删除失败（可能被占用）"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -Command \"Move-Item -Force 'C:/Users/10178/mindfs.exe.new' 'C:/Users/10178/AppData/Local/Programs/mindfs/bin/mindfs.exe'\"" \
  || die "移动二进制失败"
# 版本号必须在服务启动前读
remote_version="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -Command \"& (Join-Path \$env:USERPROFILE 'AppData/Local/Programs/mindfs/bin/mindfs.exe') --version\"" 2>&1 | sed -nE 's/^mindfs version: (.*)$/\1/p' | tail -1)"
[[ -n "$remote_version" ]] || die "读不出 pc-win 的版本号"
[[ "$remote_version" == "$VERSION" ]] || die "版本不一致：pc-win=$remote_version 本机=$VERSION"
ok "pc-win 已安装 $remote_version"

step "分发 web 静态资源"
# 只换 exe 会留下旧/缺的前端：index.html 引用的 hash chunk 404，浏览器就是一片白。
# edge 的 ServesUI=true，静态目录必须与二进制同批更新。
if [[ ! -f "$ROOT/web/dist/index.html" ]]; then
  die "缺少 web/dist/index.html：先跑 make build-web 再部署"
fi
web_asset="$(grep -oE 'assets/[^"]+\.js' "$ROOT/web/dist/index.html" | head -1 || true)"
[[ -n "$web_asset" ]] || die "web/dist/index.html 里找不到 assets/*.js 引用"
tar -C "$ROOT/web/dist" -czf /tmp/mindfs-pcwin-web.tgz . || die "打包 web/dist 失败"
scp -o BatchMode=yes -o ConnectTimeout=10 /tmp/mindfs-pcwin-web.tgz "$PC_HOST:C:/Users/10178/mindfs-web.tgz" \
  || die "web 资源传输失败（$PC_HOST）"
web_ps="/tmp/mindfs-pcwin-web.ps1"
cat > "$web_ps" <<'PS'
$ErrorActionPreference = 'Stop'
$webRoot = 'C:\Users\10178\AppData\Local\Programs\mindfs\share\mindfs\web'
$tmp = 'C:\Users\10178\mindfs-web-extract'
Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force $tmp | Out-Null
tar -xzf 'C:\Users\10178\mindfs-web.tgz' -C $tmp
if (-not (Test-Path (Join-Path $tmp 'index.html'))) { exit 2 }
New-Item -ItemType Directory -Force $webRoot | Out-Null
Get-ChildItem -Force $webRoot | Remove-Item -Recurse -Force -ErrorAction SilentlyContinue
Copy-Item -Recurse -Force (Join-Path $tmp '*') $webRoot
Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
Remove-Item -Force 'C:\Users\10178\mindfs-web.tgz' -ErrorAction SilentlyContinue
exit 0
PS
web_enc="$(iconv -f UTF-8 -t UTF-16LE "$web_ps" | base64 -w0)"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -NoProfile -NonInteractive -EncodedCommand $web_enc" \
  || die "web 静态资源安装失败（$PC_HOST）"
rm -f "$web_ps"
asset_ok="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -NoProfile -Command \"Test-Path 'C:/Users/10178/AppData/Local/Programs/mindfs/share/mindfs/web/$web_asset'\"" 2>/dev/null | tr -d '\r\n ' || true)"
[[ "$asset_ok" == "True" ]] || die "远端缺少 index.html 引用的资源 $web_asset（仍会白屏）"
ok "web 静态资源已同步（$web_asset）"

step "pc-win 辅助脚本与 PATH"
# 两个辅助脚本装到 mindfs 的 bin 目录（同一目录已进用户 PATH）：
#   codex-switch  —— 本地切换 Codex 共享 profile（走运行中服务的本地 API）
#   register-user-path.ps1 —— 幂等把 bin 目录写进用户 PATH
scp -o BatchMode=yes -o ConnectTimeout=10 \
  "$ROOT/scripts/pcwin/codex-switch.ps1" "$ROOT/scripts/pcwin/codex-switch.cmd" \
  "$PC_HOST:C:/Users/10178/AppData/Local/Programs/mindfs/bin/" \
  || die "辅助脚本传输失败（$PC_HOST）"
# 脚本不能带中文：Windows PowerShell 按 ANSI 代码页读 .ps1，非 ASCII 会吃掉换行。
# 用 -File 而不是 `-Command -`：后者在 Windows PowerShell 5.1 上对 stdin 静默不执行。
scp -o BatchMode=yes -o ConnectTimeout=10 \
  "$ROOT/scripts/pcwin/register-user-path.ps1" "$PC_HOST:C:/Users/10178/register-user-path.ps1" \
  || die "PATH 注册脚本传输失败（$PC_HOST）"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" \
  'powershell -NoProfile -ExecutionPolicy Bypass -File C:\Users\10178\register-user-path.ps1' \
  || die "注册用户 PATH 失败"
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" \
  'powershell -NoProfile -Command "Remove-Item -Force C:\Users\10178\register-user-path.ps1 -ErrorAction SilentlyContinue"' \
  >/dev/null 2>&1 || true
ok "codex-switch 已安装，mindfs bin 目录在用户 PATH 中"

step "pc-win 启动并核对"
# 计划任务 \mindfs 的登录类型是 S4U（2026-11-07 改的，原先是 InteractiveToken），
# 所以它跑在 Session 0、不管用户是否登录都会起，`schtasks /run` 从 ssh 触发也真的生效。
# 但「发出了运行请求」不等于「进程在跑」——这里轮询取回 PID 与 health，取不到就明说。
ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" 'schtasks /run /tn mindfs' >/dev/null 2>&1 || true
pid=""
for _ in 1 2 3; do
  sleep 4
  pid="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -NoProfile -Command \"Get-Process mindfs -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Id\"" 2>/dev/null | tr -d '\r\n ' || true)"
  [[ -n "$pid" ]] && break
done
if [[ -n "$pid" ]]; then
  health="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -NoProfile -Command \"try { (Invoke-WebRequest -UseBasicParsing -Uri http://127.0.0.1:7331/mindfs/health -TimeoutSec 8).StatusCode } catch { 'unreachable' }\"" 2>/dev/null | tr -d '\r\n' || true)"
  ok "pc-win 已启动：PID ${pid}，health ${health:-取不到}（Session 0，由计划任务启动）"
  page="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" "powershell -NoProfile -Command \"try { (Invoke-WebRequest -UseBasicParsing -Uri http://127.0.0.1:7331/mindfs/ -TimeoutSec 8).StatusCode } catch { 'unreachable' }\"" 2>/dev/null | tr -d '\r\n' || true)"
  if [[ "$page" == "200" ]]; then
    ok "首页 /mindfs/ 返回 200"
  else
    printf '    \033[33m! 首页 /mindfs/ 返回 %s：静态资源未生效或前缀不对，浏览器会白屏\033[0m\n' "${page:-取不到}"
  fi
  # 旧安装的计划任务 XML 自带 `--addr 0.0.0.0:7332`，flag 优先于 config，
  # 只换 exe 不会改注册。这里必须明说，不能让部署日志看起来像端口已经迁完。
  task_xml="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$PC_HOST" 'schtasks /query /tn mindfs /xml' 2>/dev/null || true)"
  if grep -q -- '--addr' <<<"$task_xml"; then
    printf '    \033[33m! 计划任务仍带 --addr（旧端口配置）：本脚本只替换二进制，不改任务注册。\n      需在 pc 上重跑安装器完成迁移；在此之前服务监听任务里的端口，不是 config.addr=0.0.0.0:7331。\033[0m\n'
  fi
else
  # 不 die：产物已经装对、版本已核对过，这里失败只代表进程没起来（PC 睡眠/任务被禁用等），
  # 但绝不能把这一步说成「已重启」。
  printf '    \033[33m! pc-win 查不到 mindfs 进程：产物已装但**未确认在跑**。手动核对：ssh %s "netstat -ano | findstr :7331"\033[0m\n' "$PC_HOST"
fi

echo "pc-win 部署完成 $VERSION"
