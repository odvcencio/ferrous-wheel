#!/bin/sh
set -eu

# Pinned installer for Ferrous Wheel (`ferrous-wheel`).
# Usage:
#   sh scripts/install.sh
#   FW_VERSION=v0.12.0 FW_INSTALL_DIR=/usr/local/bin sh scripts/install.sh
#   FW_VERSION=v0.12.0 sh scripts/install.sh --from-source

REPO="${FW_REPO:-odvcencio/ferrous-wheel}"
VERSION="${FW_VERSION:-latest}"
INSTALL_DIR="${FW_INSTALL_DIR:-${HOME}/.local/bin}"
FROM_SOURCE=0

for arg in "$@"; do
  case "$arg" in
    --from-source)
      FROM_SOURCE=1
      ;;
    -h|--help)
      echo "Usage: FW_VERSION=<tag|latest> FW_INSTALL_DIR=<dir> sh scripts/install.sh [--from-source]"
      exit 0
      ;;
    *)
      echo "error: unknown argument: $arg" >&2
      exit 1
      ;;
  esac
done

if ! printf '%s\n' "$REPO" | grep -Eq '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'; then
  echo "error: invalid FW_REPO: $REPO" >&2
  exit 1
fi
if [ "$VERSION" != "latest" ] && ! printf '%s\n' "$VERSION" | grep -Eq '^v[0-9A-Za-z._-]+$'; then
  echo "error: invalid FW_VERSION: $VERSION" >&2
  exit 1
fi

mkdir -p "$INSTALL_DIR"

if [ "$FROM_SOURCE" = "1" ]; then
  if ! command -v go >/dev/null 2>&1; then
    echo "error: go is required for --from-source" >&2
    exit 1
  fi
  ref="$VERSION"
  if [ "$ref" = "latest" ]; then
    ref="latest"
  fi
  GOBIN="$INSTALL_DIR" GOWORK=off go install "m31labs.dev/ferrous-wheel/cmd/ferrous-wheel@${ref}"
  echo "installed ${INSTALL_DIR}/ferrous-wheel (from source: ${ref})"
  exit 0
fi

raw_os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$raw_os" in
  linux*) os="linux"; ext="tar.gz"; bin="ferrous-wheel" ;;
  darwin*) os="darwin"; ext="tar.gz"; bin="ferrous-wheel" ;;
  mingw*|msys*|cygwin*) os="windows"; ext="zip"; bin="ferrous-wheel.exe" ;;
  *)
    echo "error: unsupported OS: $raw_os (try --from-source)" >&2
    exit 1
    ;;
esac

arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) arch="amd64" ;;
  arm64|aarch64) arch="arm64" ;;
  *)
    echo "error: unsupported architecture: $arch (try --from-source)" >&2
    exit 1
    ;;
esac

if [ "$VERSION" = "latest" ]; then
  base_url="https://github.com/${REPO}/releases/latest/download"
else
  base_url="https://github.com/${REPO}/releases/download/${VERSION}"
fi

archive="ferrous-wheel_${os}_${arch}.${ext}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

download() {
  url="$1"
  out="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url" -o "$out"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$out" "$url"
  else
    echo "error: curl or wget is required" >&2
    exit 1
  fi
}

echo "downloading ${base_url}/${archive}"
if ! download "${base_url}/${archive}" "${tmp}/${archive}"; then
  echo "error: failed to download ${archive} (pass --from-source to build with go install)" >&2
  exit 1
fi

if [ "${FW_SKIP_CHECKSUM:-0}" != "1" ]; then
  if ! download "${base_url}/SHA256SUMS" "${tmp}/SHA256SUMS"; then
    echo "error: failed to download SHA256SUMS (set FW_SKIP_CHECKSUM=1 to bypass)" >&2
    exit 1
  fi
  expected="$(awk -v f="$archive" '$2 == f || $2 == "*" f { print $1; exit }' "${tmp}/SHA256SUMS" | tr '[:upper:]' '[:lower:]')"
  if [ -z "$expected" ] || ! printf '%s\n' "$expected" | grep -Eq '^[0-9a-f]{64}$'; then
    echo "error: no valid 64-hex checksum entry found for ${archive} in SHA256SUMS (set FW_SKIP_CHECKSUM=1 to bypass)" >&2
    exit 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "${tmp}/${archive}" | awk '{print $1}')"
  elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "${tmp}/${archive}" | awk '{print $1}')"
  else
    echo "error: sha256sum or shasum is required to verify ${archive} (set FW_SKIP_CHECKSUM=1 to bypass)" >&2
    exit 1
  fi
  actual="$(printf '%s\n' "$actual" | tr '[:upper:]' '[:lower:]')"
  if [ "$actual" != "$expected" ]; then
    echo "error: SHA-256 mismatch for ${archive}: expected ${expected}, got ${actual}" >&2
    exit 1
  fi
fi

if [ "$ext" = "zip" ]; then
  if command -v unzip >/dev/null 2>&1; then
    unzip -q "${tmp}/${archive}" "$bin" -d "$tmp"
  else
    echo "error: unzip is required to extract ${archive}" >&2
    exit 1
  fi
else
  tar -xzf "${tmp}/${archive}" -C "$tmp" "$bin"
fi
install -m 0755 "${tmp}/${bin}" "${INSTALL_DIR}/${bin}"
echo "installed ${INSTALL_DIR}/${bin}"
