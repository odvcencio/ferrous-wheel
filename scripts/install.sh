#!/bin/sh
set -eu

# Pinned installer for Ferrous Wheel (`ferrous-wheel`).
# Usage:
#   sh scripts/install.sh
#   FW_VERSION=v0.9.1 FW_INSTALL_DIR=/usr/local/bin sh scripts/install.sh
#   FW_VERSION=v0.9.1 sh scripts/install.sh --from-source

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

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) arch="amd64" ;;
  arm64|aarch64) arch="arm64" ;;
  *)
    echo "error: unsupported architecture: $arch (try --from-source)" >&2
    exit 1
    ;;
esac

case "$os" in
  linux|darwin) ;;
  *)
    echo "error: unsupported OS: $os (try --from-source)" >&2
    exit 1
    ;;
esac

if [ "$VERSION" = "latest" ]; then
  base_url="https://github.com/${REPO}/releases/latest/download"
else
  base_url="https://github.com/${REPO}/releases/download/${VERSION}"
fi

tarball="ferrous-wheel_${os}_${arch}.tar.gz"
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

echo "downloading ${base_url}/${tarball}"
if ! download "${base_url}/${tarball}" "${tmp}/${tarball}"; then
  if command -v go >/dev/null 2>&1; then
    echo "release archive unavailable; falling back to go install" >&2
    GOBIN="$INSTALL_DIR" GOWORK=off go install "m31labs.dev/ferrous-wheel/cmd/ferrous-wheel@${VERSION}"
    exit 0
  fi
  echo "error: failed to download ${tarball} and go is not installed" >&2
  exit 1
fi

if download "${base_url}/SHA256SUMS" "${tmp}/SHA256SUMS"; then
  expected="$(grep " ${tarball}\$" "${tmp}/SHA256SUMS" | awk '{print $1}' | head -n 1 || true)"
  if [ -n "$expected" ]; then
    if command -v sha256sum >/dev/null 2>&1; then
      actual="$(sha256sum "${tmp}/${tarball}" | awk '{print $1}')"
    elif command -v shasum >/dev/null 2>&1; then
      actual="$(shasum -a 256 "${tmp}/${tarball}" | awk '{print $1}')"
    else
      echo "error: sha256sum or shasum is required to verify ${tarball}" >&2
      exit 1
    fi
    if [ "$actual" != "$expected" ]; then
      echo "error: SHA-256 mismatch for ${tarball}: expected ${expected}, got ${actual}" >&2
      exit 1
    fi
  fi
fi

tar -xzf "${tmp}/${tarball}" -C "$tmp"
install -m 0755 "${tmp}/ferrous-wheel" "${INSTALL_DIR}/ferrous-wheel"
echo "installed ${INSTALL_DIR}/ferrous-wheel"
