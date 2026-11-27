#!/bin/sh
set -eu

case "$0" in
  */*) SELF_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd) ;;
  *) SELF_DIR=$(CDPATH= cd -- "$(dirname -- "$(command -v -- "$0")")" && pwd) ;;
esac

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "不支持的架构: $(uname -m)" >&2; exit 1 ;;
esac

BASE="${SELF_DIR}/bin/linux-${ARCH}"
SOCKET="/lzcapp/var/frp-manager/manager.sock"

TRUST_INGRESS="${LZCFRP_TRUST_INGRESS:-}"
if [ -z "${TRUST_INGRESS}" ]; then
  if [ -n "${LAZYCAT_APP_ID:-}" ]; then TRUST_INGRESS=1; else TRUST_INGRESS=0; fi
fi

case "${LZCFRP_ROLE:-standalone}" in
  gateway)
    exec "${BASE}/lzc-frp-manager" --listen=127.0.0.1:18080 --proxy-socket="${SOCKET}" "$@"
    ;;
  backend)
    set -- "--unix-socket=${SOCKET}" "$@"
    ;;
  standalone)
    set -- --listen=127.0.0.1:18080 "$@"
    ;;
  *)
    echo "未知运行角色: ${LZCFRP_ROLE}" >&2
    exit 1
    ;;
esac

exec "${BASE}/lzc-frp-manager" \
  --data-dir=/lzcapp/var/frp-manager \
  --client-bin="${BASE}/frp-panel-client" \
  --require-admin="${LZCFRP_REQUIRE_ADMIN:-1}" \
  --trust-ingress="${TRUST_INGRESS}" \
  "$@"
