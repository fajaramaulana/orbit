#!/bin/sh
# orbit one-line installer (no Go toolchain required)
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/fajaramaulana/orbit/main/install.sh | sh
# Optional env vars:
#   ORBIT_VERSION=v0.8.0        Install a specific release tag (default: latest)
#   ORBIT_INSTALL_DIR=/usr/local/bin  Destination directory (default: ~/.local/bin, or /usr/local/bin as root)

set -eu

REPO="fajaramaulana/orbit"
BIN_NAME="orbit"

say() { printf '%s\n' "$*"; }
err() { printf 'orbit install error: %s\n' "$*" >&2; exit 1; }

need_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    err "required command '$1' not found"
  fi
}

detect_os() {
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case "$os" in
    linux)  printf 'linux' ;;
    darwin) printf 'darwin' ;;
    *)      err "unsupported OS: $os (supported: linux, darwin)" ;;
  esac
}

detect_arch() {
  arch=$(uname -m)
  case "$arch" in
    x86_64|amd64)   printf 'amd64' ;;
    arm64|aarch64)  printf 'arm64' ;;
    *)              err "unsupported architecture: $arch (supported: amd64, arm64)" ;;
  esac
}

resolve_version() {
  if [ -n "${ORBIT_VERSION:-}" ]; then
    case "$ORBIT_VERSION" in
      v*) printf '%s' "$ORBIT_VERSION" ;;
      *)  printf 'v%s' "$ORBIT_VERSION" ;;
    esac
    return
  fi
  # Follow /releases/latest redirect without requiring jq
  latest_url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest")
  tag=$(printf '%s' "$latest_url" | sed -n 's|.*/tag/\(v[^/?#]*\).*|\1|p')
  if [ -z "$tag" ]; then
    err "could not determine latest release tag from GitHub (set ORBIT_VERSION=v0.8.0 manually)"
  fi
  printf '%s' "$tag"
}

verify_checksum() {
  archive="$1"
  checksums="$2"
  expected=$(grep "  $(basename "$archive")\$" "$checksums" | awk '{print $1}' || true)
  if [ -z "$expected" ]; then
    err "checksum entry for $(basename "$archive") not found in checksums.txt"
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$archive" | awk '{print $1}')
  elif command -v shasum >/dev/null 2>&1; then
    actual=$(shasum -a 256 "$archive" | awk '{print $1}')
  else
    say "Warning: sha256sum/shasum not found; skipping checksum verification."
    return 0
  fi
  if [ "$expected" != "$actual" ]; then
    err "checksum mismatch for $(basename "$archive") (expected $expected, got $actual)"
  fi
}

main() {
  need_cmd curl
  need_cmd tar

  OS=$(detect_os)
  ARCH=$(detect_arch)
  TAG=$(resolve_version)
  VER=$(printf '%s' "$TAG" | sed 's/^v//')

  if [ -n "${ORBIT_INSTALL_DIR:-}" ]; then
    INSTALL_DIR="$ORBIT_INSTALL_DIR"
  elif [ "$(id -u)" -eq 0 ]; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="${HOME}/.local/bin"
  fi

  ARCHIVE="${BIN_NAME}_${VER}_${OS}_${ARCH}.tar.gz"
  BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"

  TMP_DIR=$(mktemp -d)
  trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

  say "Downloading ${BIN_NAME} ${TAG} (${OS}/${ARCH})..."
  curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMP_DIR}/${ARCHIVE}"
  curl -fsSL "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"

  verify_checksum "${TMP_DIR}/${ARCHIVE}" "${TMP_DIR}/checksums.txt"

  tar -xzf "${TMP_DIR}/${ARCHIVE}" -C "${TMP_DIR}"
  mkdir -p "${INSTALL_DIR}"
  install -m 0755 "${TMP_DIR}/${BIN_NAME}" "${INSTALL_DIR}/${BIN_NAME}"

  say "Installed ${BIN_NAME} ${TAG} -> ${INSTALL_DIR}/${BIN_NAME}"

  case ":${PATH}:" in
    *":${INSTALL_DIR}:"*) ;;
    *)
      say ""
      say "Add ${INSTALL_DIR} to your PATH:"
      say "  export PATH=\"${INSTALL_DIR}:\$PATH\""
      ;;
  esac

  say ""
  say "Next steps:"
  say "  orbit --version"
  say "  orbit doctor"
}

main "$@"
