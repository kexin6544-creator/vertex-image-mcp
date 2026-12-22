#!/usr/bin/env bash
set -euo pipefail

# Native online installer for vertex-image-mcp from GitHub Releases
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/kexin6544-creator/vertex-image-mcp/main/install-online.sh | bash
#   curl -fsSL https://raw.githubusercontent.com/kexin6544-creator/vertex-image-mcp/main/install-online.sh | bash -s -- --project YOUR_GCP_PROJECT_ID

REPO="${VERTEX_MCP_REPO:-kexin6544-creator/vertex-image-mcp}"
VERSION="${VERTEX_MCP_VERSION:-latest}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"

case "${OS}" in
  darwin) OS="darwin" ;;
  linux) OS="linux" ;;
  *)
    echo "Unsupported OS: ${OS}. For Windows, download the .zip from https://github.com/${REPO}/releases" >&2
    exit 1
    ;;
esac

case "${ARCH}" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64) ARCH="amd64" ;;
  *)
    echo "Unsupported architecture: ${ARCH}" >&2
    exit 1
    ;;
esac

ASSET="vertex-image-mcp-${OS}-${ARCH}.tar.gz"
if [[ "${VERSION}" == "latest" ]]; then
  URL="https://github.com/${REPO}/releases/latest/download/${ASSET}"
else
  URL="https://github.com/${REPO}/releases/download/${VERSION}/${ASSET}"
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

echo "==> Downloading ${URL}"
curl -fL --progress-bar "${URL}" -o "${TMP_DIR}/${ASSET}"
tar -xzf "${TMP_DIR}/${ASSET}" -C "${TMP_DIR}"

INSTALL_DIR="$(find "${TMP_DIR}" -maxdepth 1 -mindepth 1 -type d | head -n 1)"
chmod +x "${INSTALL_DIR}/install.sh"
"${INSTALL_DIR}/install.sh" "$@"
