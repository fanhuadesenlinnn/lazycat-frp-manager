#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FRP_PANEL_DIR="${FRP_PANEL_DIR:-${ROOT_DIR}/../frp-panel}"
VERSION="${VERSION:-1.0.0}"

for ARCH in amd64 arm64; do
  OUT_DIR="${ROOT_DIR}/content/bin/linux-${ARCH}"
  mkdir -p "${OUT_DIR}"
  echo "==> Building lzc-frp-manager (linux/${ARCH})"
  (
    cd "${ROOT_DIR}"
    CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o "${OUT_DIR}/lzc-frp-manager" .
  )
  if [ -d "${FRP_PANEL_DIR}" ]; then
    echo "==> Building frp-panel-client (linux/${ARCH}) from ${FRP_PANEL_DIR}"
    (
      cd "${FRP_PANEL_DIR}"
      CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath \
        -ldflags "-s -w" \
        -o "${OUT_DIR}/frp-panel-client" ./cmd/frppc
    )
  fi
done
echo "Done."
