#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

DOCKER="${DOCKER:-docker}"
DOCKERFILE="${DOCKERFILE:-Dockerfile.lpk}"
PLATFORMS="${PLATFORMS:-linux/amd64,linux/arm64}"
PUSH=0
LATEST=1
REPO=""
TAG=""

while [ $# -gt 0 ]; do
  case "$1" in
    --push) PUSH=1; shift ;;
    --no-latest) LATEST=0; shift ;;
    --repo) REPO="$2"; shift 2 ;;
    --tag) TAG="$2"; shift 2 ;;
    --platforms) PLATFORMS="$2"; shift 2 ;;
    *) echo "未知参数: $1" >&2; exit 1 ;;
  esac
done

VERSION="$(sed -n 's/^version:[[:space:]]*//p' package.yml | head -n1 | tr -d '"'"'"' \r')"
IMAGE_REF="$(sed -n 's/^[[:space:]]*image:[[:space:]]*//p' lzc-manifest.yml | head -n1 | tr -d '"'"'"' \r')"
MANIFEST_REPO="${IMAGE_REF%:*}"
REPO="${REPO:-$MANIFEST_REPO}"
TAG="${TAG:-$VERSION}"

if [[ "$PUSH" = 1 && "$REPO" == registry.lazycat.cloud/* ]]; then
  echo "请先推到 GHCR 等源仓库，再通过 lzc-cli copy-image 转存到 registry.lazycat.cloud。" >&2
  exit 1
fi

for arch in ${PLATFORMS//,/ }; do
  arch="${arch##*/}"
  for bin in lzc-frp-manager frp-panel-client; do
    if [ ! -f "content/bin/linux-$arch/$bin" ]; then
      echo "错误: 缺少 content/bin/linux-$arch/$bin，请先运行 scripts/build-binaries.sh" >&2
      exit 1
    fi
  done
done

args=(buildx build --platform "$PLATFORMS" -f "$DOCKERFILE" -t "$REPO:$TAG")
if [ "$TAG" = "$VERSION" ] && [ "$LATEST" = 1 ]; then
  args+=(-t "$REPO:latest")
fi
if [ "$PUSH" = "1" ]; then
  args+=(--push)
fi

echo "==> docker ${args[*]} ."
"$DOCKER" "${args[@]}" .
