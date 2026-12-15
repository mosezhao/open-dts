#!/usr/bin/env bash
# ============================================================
# open-dts 一键发布脚本
# 用法: ./scripts/release.sh [--yes] <版本号>
#       --yes 跳过交互确认（非交互环境自动生效）
# 示例: ./scripts/release.sh v0.1.0
#       ./scripts/release.sh --yes v0.1.0   # CI/沙箱环境
#
# 流程: 前置检查 → 代码验证 → 交叉编译 → 压缩 → checksum → tag → 双 remote push
# 产物: bin/open-dts-<version>-<os>-<arch> + .tar.gz/.zip + sha256.txt
# ============================================================

set -euo pipefail

# ---------- 参数解析 ----------
YES=0
VERSION=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --yes) YES=1; shift ;;
    -h|--help) sed -n '2,10p' "$0"; exit ;;
    *) VERSION="$1"; shift ;;
  esac
done

# 非交互环境自动开启 --yes
if [[ ! -t 0 ]]; then
  YES=1
fi

confirm() {
  local msg="$1"
  [[ $YES -eq 1 ]] && { echo "(auto-yes: $msg)"; return 0; }
  read -rp "$msg (y/N) " ans
  [[ "$ans" =~ ^[Yy]$ ]] || { echo "已中止"; exit 1; }
}

# ---------- 颜色输出 ----------
RED='\033[0;31m'
GRN='\033[0;32m'
YLW='\033[0;33m'
CYN='\033[0;36m'
NC='\033[0m'

info()  { echo -e "${CYN}[INFO]${NC}  $*"; }
ok()    { echo -e "${GRN}[OK]${NC}    $*"; }
warn()  { echo -e "${YLW}[WARN]${NC}  $*"; }
fail()  { echo -e "${RED}[FAIL]${NC}  $*"; exit 1; }

# ============================================================
# 1. 前置检查
# ============================================================
info "==== 1. 前置检查 ===="

VERSION="${VERSION:-}"
[[ -z "$VERSION" ]] && fail "缺少版本号，用法: $0 [--yes] v0.1.0"
[[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+ ]] || fail "版本号格式错误，应为 vX.Y.Z (如 v0.1.0)"

command -v go >/dev/null 2>&1 || fail "未检测到 go，请先安装 Go"
command -v git >/dev/null 2>&1 || fail "未检测到 git"
command -v tar >/dev/null 2>&1 || fail "未检测到 tar"

# 仓库根目录（脚本在 scripts/ 下）
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

# git 干净性检查
if [[ -n "$(git status --porcelain)" ]]; then
    warn "工作区有未提交的改动:"
    git status --short
    confirm "确认继续发布？"
fi

# tag 冲突检查
git rev-parse "$VERSION" >/dev/null 2>&1 && fail "tag $VERSION 已存在"

# ============================================================
# 2. 读取仓库信息（动态，不硬编码）
# ============================================================
info "==== 2. 仓库信息 ===="

GITHUB_URL="$(git remote get-url origin 2>/dev/null || echo "")"
GITEE_URL="$(git remote get-url gitee 2>/dev/null || echo "")"
MODULE_NAME="$(head -1 go.mod | awk '{print $2}')"
COMMIT_HASH="$(git rev-parse --short HEAD)"

ok "module:    $MODULE_NAME"
ok "commit:     $COMMIT_HASH"
ok "github:     $GITHUB_URL"
ok "gitee:      $GITEE_URL"
ok "版本:       $VERSION"
[[ $YES -eq 1 ]] && ok "模式:       自动确认(--yes)"

# ============================================================
# 3. 代码验证
# ============================================================
info "==== 3. 代码验证 ===="
go vet ./... || fail "go vet 未通过"
go build -o /dev/null . || fail "基础构建未通过"
ok "go vet + 基础构建 均通过"

# ============================================================
# 4. 交叉编译
# ============================================================
info "==== 4. 交叉编译 ===="

BIN_DIR="bin"
rm -rf "$BIN_DIR"
mkdir -p "$BIN_DIR"

LDFLAGS="-s -w"  # 去除调试符号，二进制体积减半

targets=(
  "darwin arm64 tar.gz"
  "linux  amd64 tar.gz"
  "linux  arm64 tar.gz"
  "windows amd64 zip"
)

PLATFORM_FILES=()

for t in "${targets[@]}"; do
  read -r os arch ext <<< "$t"
  name="open-dts-${VERSION#v}-${os}-${arch}"
  bin_name="open-dts"
  [[ "$os" == "windows" ]] && bin_name="open-dts.exe"

  info "构建 $os/$arch ..."
  out="$BIN_DIR/${bin_name}"
  env GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "$LDFLAGS" -o "$out" .

  archive="$BIN_DIR/${name}.${ext}"
  if [[ "$ext" == "tar.gz" ]]; then
    tar -czf "$archive" -C "$BIN_DIR" "$bin_name"
  else
    zip -q "$archive" -j "$BIN_DIR/$bin_name"
  fi
  rm "$BIN_DIR/$bin_name"

  size="$(du -h "$archive" | awk '{print $1}')"
  ok "  ✓ ${name}.${ext} ($size)"
  PLATFORM_FILES+=("${name}.${ext}")
done

# ============================================================
# 5. 生成 checksum
# ============================================================
info "==== 5. 生成 SHA256 checksum ===="
( cd "$BIN_DIR" && shasum -a 256 "${PLATFORM_FILES[@]}" > sha256.txt )
ok "bin/sha256.txt"
cat "$BIN_DIR/sha256.txt"

# ============================================================
# 6. 打 tag + push 双 remote
# ============================================================
info "==== 6. 打 tag + 推送 ===="
confirm "开始打 tag $VERSION 并推送到双 remote？"

git tag -a "$VERSION" -m "Release $VERSION"
ok "已创建 tag $VERSION"

if [[ -n "$GITHUB_URL" ]]; then
  git push origin "$VERSION"
  ok "已推送到 origin(GitHub)"
fi

if [[ -n "$GITEE_URL" ]]; then
  git push gitee "$VERSION"
  ok "已推送到 gitee(Gitee)"
fi

# ============================================================
# 7. 完成提示
# ============================================================
info "==== 7. 发布完成 ===="

# SSH URL → HTTPS 可打开 URL
to_web_url() {
  local url="$1"
  # git@host:org/repo.git → https://host/org/repo
  url="${url%\.git}"
  if [[ "$url" =~ ^git@([^:]+):(.+)$ ]]; then
    url="https://${BASH_REMATCH[1]}/${BASH_REMATCH[2]}"
  fi
  echo "$url"
}

GITHUB_WEB="$(to_web_url "$GITHUB_URL")"
GITEE_WEB="$(to_web_url "$GITEE_URL")"

echo ""
ok "tag:       $VERSION"
ok "commit:    $COMMIT_HASH"
ok "产物目录:  $BIN_DIR/"
echo ""
echo -e "${YLW}📦 接下来手动上传附件到 Release 页面:${NC}"
[[ -n "$GITHUB_WEB" ]] && echo "  GitHub:  $GITHUB_WEB/releases/new?tag=$VERSION"
[[ -n "$GITEE_WEB" ]] && echo "  Gitee:   $GITEE_WEB/releases/new?tag=$VERSION"
echo ""
echo -e "${CYN}📋 bin/ 目录内容 (拖到 Release 附件区即可):${NC}"
ls -lh "$BIN_DIR/"
