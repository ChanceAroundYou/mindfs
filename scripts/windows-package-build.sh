#!/usr/bin/env bash
# Windows 边控端包目录构建（Linux 侧）：把一版构建产物落成
#   <out>/<version>/mindfs.exe
#   <out>/<version>/web.tgz
#   <out>/current.json        ← manifest（exe_file / web_file / 三组 sha256）
#
# 这是 docs/windows-package-update.md 的发布者一侧：常驻更新器
# （scripts/win/mindfs-updater.ps1）只认 current.json，版本号与哈希从不写死在
# 脚本正文里。维护者更新一版的固定动作 = 构建 → 跑本脚本 → scp 包目录条目
# + current.json → ssh 触发 mindfs-updater.ps1（无参更新 / -VerifyOnly）。
#
# 用法:
#   bash scripts/windows-package-build.sh [VERSION] [OUT_DIR]
#     VERSION  省略时从 git describe 推导（与 make build 一致）。
#     OUT_DIR  缺省 dist/windows-packages（本机暂存目录，进 .gitignore）。
#
# 输入（与 scripts/deploy-win.sh 同一份产物，零新增构建逻辑）：
#   web/dist/index.html（缺了直接 die，不先编七个平台再说）；
#   Go 交叉编译 cli/cmd（-H windowsgui，发布公钥 ldflags 与 deploy-win.sh 一字不差）。
# 产物 exe 用相对路径 scp 到节点包目录后，manifest 的 exe_file 仍是包内相对路径，
# 节点侧由更新器 Resolve-InPackage 拼回 PackageRoot，并做越界拦截。
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.."; pwd)"
cd "$ROOT"

VERSION="${1:-${VERSION:-}}"
OUT_DIR="${2:-dist/windows-packages}"
PREFIX="${MIND_FS_BASE:-/mindfs}"

step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
warn() { printf '    \033[33m! %s\033[0m\n' "$*"; }
die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

command -v python3 >/dev/null 2>&1 || die "需要 python3 生成 manifest（JSON 转义与字段校验交给它，别在 bash 里拼字符串）"

if [[ -z "$VERSION" ]]; then
  VERSION="$(git describe --tags --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*/*' --always 2>/dev/null || git rev-parse --short HEAD)"
fi
[[ -n "$VERSION" ]] || die "版本号推导失败（git describe 无输出），显式传参：bash scripts/windows-package-build.sh <VERSION>"

if [[ ! -f "$ROOT/web/dist/index.html" ]]; then
  die "缺少 web/dist/index.html：先跑 make build-web 再打包"
fi

# 与 scripts/deploy-win.sh 完全相同的 ldflags（含发布公钥回落路径）：两条部署
# 通道必须产出可互换的二进制，否则 manifest 的哈希对账先红、维护者先疯。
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

step "构建 Windows 二进制（$VERSION）"
PKG_DIR="$OUT_DIR/$VERSION"
mkdir -p "$PKG_DIR"
GOOS=windows GOARCH=amd64 go build \
  -ldflags "$WIN_LDFLAGS" \
  -o "$PKG_DIR/mindfs.exe" ./cli/cmd \
  || die "Windows 交叉编译失败"
ok "Windows 二进制已构建（$PKG_DIR/mindfs.exe）"

step "打包 web 静态资源"
# BUILD_VERSION 写进 dist 再打包：边缘对账「装进去的这一版是谁」靠它（与
# build-all.sh 的口径一致）。
printf '%s\n' "$VERSION" > "$ROOT/web/dist/BUILD_VERSION"
tar -C "$ROOT/web/dist" -czf "$PKG_DIR/web.tgz" . || die "打包 web/dist 失败"
ok "web 资源已打包（$PKG_DIR/web.tgz）"

step "生成 manifest（$OUT_DIR/current.json）"
EXE_SHA="$(sha256sum "$PKG_DIR/mindfs.exe" | awk '{print $1}')"
WEB_SHA="$(sha256sum "$PKG_DIR/web.tgz" | awk '{print $1}')"
[[ -n "$EXE_SHA" && -n "$WEB_SHA" ]] || die "算不出产物哈希"
python3 - "$OUT_DIR/current.json" "$VERSION" "$VERSION" "$EXE_SHA" "$WEB_SHA" "$PREFIX" <<'PY'
import json, sys
out, version, pkg, exe_sha, web_sha, prefix = sys.argv[1:7]
for name, v in (("exe_sha256", exe_sha), ("web_sha256", web_sha)):
    if len(v) != 64 or any(c not in "0123456789abcdef" for c in v):
        sys.exit(f"windows-package-build: {name} 不是 64 位小写 hex: {v!r}")
manifest = {
    "version": version,
    "exe_file": f"packages/{pkg}/mindfs.exe",
    "web_file": f"packages/{pkg}/web.tgz",
    "exe_sha256": exe_sha,
    "web_sha256": web_sha,
    "live_exe_sha256": exe_sha,
    "expected_prefix": prefix,
}
with open(out, "w", encoding="utf-8") as f:
    json.dump(manifest, f, indent=2, ensure_ascii=False)
    f.write("\n")
print(f"manifest written: {out} (version={version}, exe_sha256={exe_sha[:12]}...)")
PY
ok "manifest 已生成（live_exe_sha256 = exe_sha256：装完即对账）"

cat <<EOF

下一步（节点侧，见 docs/windows-package-update.md）：
  scp -r $PKG_DIR <node>:<PackageRoot>/packages/$VERSION/
  scp $OUT_DIR/current.json <node>:<PackageRoot>/manifest/current.json
  ssh <node> "powershell -NoProfile -ExecutionPolicy Bypass -File <PackageRoot>\\mindfs-updater.ps1 -PackageRoot <PackageRoot>"
EOF
