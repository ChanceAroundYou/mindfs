#!/usr/bin/env bash
# 把一版产物发布到内网镜像目录（上游换成镜像，而不是 GitHub release）。
#
# 用法: bash scripts/publish-mirror.sh <TAG> [MIRROR_ROOT] [DIST_DIR]
#   MIRROR_ROOT 缺省 ~/.local/share/mindfs-mirror
#   DIST_DIR    缺省 dist
#
# 由 `make mirror TAG=<TAG>` 调用；前置的构建与签名由 Makefile 的 dist-signed 做完，
# 这里只做「摆成镜像要的形状」+ 自检。两条上游共享同一条链路，分岔只在产物送到哪。
#
# 镜像目录形状（节点侧 release_base / raw_base 指过来）：
#   <root>/raw/release-notes.md                       版本号只看它的首行
#   <root>/rel/releases/download/<TAG>/mindfs_<TAG>_*  产物与签名 manifest
#
# 旧版本目录不删：回滚要把指针改回去，得还能取到旧产物。
set -euo pipefail

TAG="${1:-}"
ROOT="${2:-$HOME/.local/share/mindfs-mirror}"
DIST_DIR="${3:-dist}"

if [[ -z "$TAG" ]]; then
  echo "usage: bash scripts/publish-mirror.sh <TAG> [MIRROR_ROOT] [DIST_DIR]" >&2
  exit 1
fi

NOTES="release-notes.md"
MANIFEST="${DIST_DIR}/mindfs_${TAG}_manifest.json"

# 版本号只认 release-notes.md 首行——节点的更新检查读的就是这一行。
first_version="$(sed -nE '1s/^#[[:space:]]+MindFS[[:space:]]+(v?[0-9]+(\.[0-9]+){1,3}[^[:space:]]*).*$/\1/p' "$NOTES")"
if [[ "$first_version" != "$TAG" ]]; then
  echo "Error: $NOTES 首行版本 '$first_version' 与 TAG '$TAG' 不一致；镜像会把旧版当新版推给所有节点。" >&2
  exit 1
fi

if [[ ! -f "$MANIFEST" ]]; then
  echo "Error: 找不到签名 manifest：$MANIFEST" >&2; exit 1
fi
echo "manifest: $MANIFEST"

# 产物必须齐：缺一个就会让某台节点在下载阶段失败，而不是在这里被发现。
shopt -s nullglob
artifacts=( "${DIST_DIR}"/mindfs_"${TAG}"_* )
if [[ ${#artifacts[@]} -eq 0 ]]; then
  echo "Error: ${DIST_DIR} 里没有 mindfs_${TAG}_* 产物；先跑 make dist-signed TAG=${TAG}" >&2
  exit 1
fi

dest_rel="${ROOT}/rel/releases/download/${TAG}"
dest_raw="${ROOT}/raw"
mkdir -p "$dest_rel" "$dest_raw"

copied=0
for f in "${artifacts[@]}"; do
  # 目录（如 nsis-payload）与中间产物不推。
  [[ -f "$f" ]] || continue
  cp -f "$f" "$dest_rel/"
  copied=$((copied + 1))
done
if [[ $copied -eq 0 ]]; then
  echo "Error: 没有可发布的文件产物" >&2
  exit 1
fi

# release-notes.md 整份推：节点只读首行判版本，正文按下一个标题截断。
cp -f "$NOTES" "${dest_raw}/release-notes.md"

echo
echo "已发布 $TAG 到 $ROOT"
echo "  产物 $copied 个 → rel/releases/download/$TAG/"
echo "  版本指针 → raw/release-notes.md（$first_version）"
echo
if [[ -n "${MIRROR_BASE_URL:-}" ]]; then
  echo "节点侧 config.json（MIRROR_BASE_URL=${MIRROR_BASE_URL}）："
  printf '  "update": {\n    "release_base": "%s/rel",\n    "raw_base": "%s/raw"\n  }\n' \
    "${MIRROR_BASE_URL%/}" "${MIRROR_BASE_URL%/}"
else
  echo "镜像目录已就绪，但还没说它用什么 HTTP 地址对外服务。"
  echo "把这个目录以 HTTP 暴露之后，节点侧 config.json 这样配（<地址> 换成实际暴露地址）："
  echo '  "update": { "release_base": "<地址>/rel", "raw_base": "<地址>/raw" }'
  echo "重跑时带上地址即可打出可直接粘贴的 JSON：MIRROR_BASE_URL=http://... bash scripts/publish-mirror.sh ..."
fi
echo
echo "注意：raw/release-notes.md 一旦指向新版，所有指向本镜像的节点都会看到这一版为最新；"
echo "      想让某台停在旧版，把它的 release_base 指向保留的旧版本目录或改回 GitHub。"
