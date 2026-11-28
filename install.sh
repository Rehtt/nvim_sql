#!/bin/sh
# 从 GitHub Releases 下载最新版 nsql 到插件目录的 bin/。
set -eu

repo="Rehtt/nvim_sql"
root=$(cd "$(dirname "$0")" && pwd)

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  MINGW* | MSYS* | CYGWIN*) os=windows ;;
  *) echo "不支持的系统：$(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "不支持的架构：$(uname -m)" >&2; exit 1 ;;
esac
ext=""
[ "$os" = windows ] && ext=".exe"
asset="nsql-$os-$arch$ext"
base="https://github.com/$repo/releases/latest/download"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "下载 $base/$asset"
curl -fsSL -o "$tmp/$asset" "$base/$asset"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"

if command -v sha256sum >/dev/null 2>&1; then
  sum=$(sha256sum "$tmp/$asset" | cut -d' ' -f1)
else
  sum=$(shasum -a 256 "$tmp/$asset" | cut -d' ' -f1)
fi
if ! grep -q "^$sum  $asset\$" "$tmp/checksums.txt"; then
  echo "校验和不匹配：$asset" >&2
  exit 1
fi

mkdir -p "$root/bin"
chmod +x "$tmp/$asset"
mv -f "$tmp/$asset" "$root/bin/nsql$ext"
echo "已安装 $root/bin/nsql$ext"
