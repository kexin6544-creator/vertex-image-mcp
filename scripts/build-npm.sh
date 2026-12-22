#!/usr/bin/env bash
set -euo pipefail

# Cross-compile Go binaries and assemble npm platform packages + main package.
# Usage:
#   ./scripts/build-npm.sh                  # builds unscoped "vertex-image-mcp"
#   NPM_SCOPE=@myorg ./scripts/build-npm.sh # builds scoped "@myorg/vertex-image-mcp"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION="${VERSION:-0.1.0}"
NPM_SCOPE="${NPM_SCOPE:-}"

if [[ -n "${NPM_SCOPE}" ]]; then
  PKG_PREFIX="${NPM_SCOPE}/vertex-image-mcp"
else
  PKG_PREFIX="vertex-image-mcp"
fi

PLATFORMS=(
  "darwin:arm64:darwin:arm64:vertex-image-mcp"
  "darwin:amd64:darwin:x64:vertex-image-mcp"
  "linux:amd64:linux:x64:vertex-image-mcp"
  "windows:amd64:win32:x64:vertex-image-mcp.exe"
)

rm -rf "${ROOT_DIR}/npm/platforms" "${ROOT_DIR}/dist/npm"
mkdir -p "${ROOT_DIR}/npm/platforms" "${ROOT_DIR}/dist/npm"

echo "==> Building ${PKG_PREFIX}@${VERSION} for 4 platforms..."

for entry in "${PLATFORMS[@]}"; do
  IFS=":" read -r GOOS GOARCH NPM_OS NPM_CPU EXE_NAME <<< "${entry}"
  PLAT_DIR_NAME="vertex-image-mcp-${NPM_OS}-${NPM_CPU}"
  PLAT_PKG_NAME="${PKG_PREFIX}-${NPM_OS}-${NPM_CPU}"
  PLAT_DIR="${ROOT_DIR}/npm/platforms/${PLAT_DIR_NAME}"

  mkdir -p "${PLAT_DIR}/bin"
  echo "  [..] Compiling ${GOOS}/${GOARCH} -> ${PLAT_DIR_NAME}"
  (
    cd "${ROOT_DIR}/cmd-nanobanana"
    CGO_ENABLED=0 GOOS="${GOOS}" GOARCH="${GOARCH}" \
      go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
      -o "${PLAT_DIR}/bin/${EXE_NAME}" .
  )
  chmod +x "${PLAT_DIR}/bin/${EXE_NAME}"

  cat > "${PLAT_DIR}/package.json" <<EOF
{
  "name": "${PLAT_PKG_NAME}",
  "version": "${VERSION}",
  "description": "Prebuilt ${NPM_OS}/${NPM_CPU} binary for ${PKG_PREFIX}",
  "license": "SEE LICENSE IN LICENSE",
  "os": ["${NPM_OS}"],
  "cpu": ["${NPM_CPU}"],
  "files": ["bin/"]
}
EOF
done

# Update main package.json with current name/version/optionalDependencies
node - "${ROOT_DIR}/npm/vertex-image-mcp/package.json" "${PKG_PREFIX}" "${VERSION}" <<'JS'
const fs = require("fs");
const [pkgPath, prefix, version] = process.argv.slice(2);
const pkg = JSON.parse(fs.readFileSync(pkgPath, "utf8"));
pkg.name = prefix;
pkg.version = version;
pkg.optionalDependencies = {
  [`${prefix}-darwin-arm64`]: version,
  [`${prefix}-darwin-x64`]: version,
  [`${prefix}-linux-x64`]: version,
  [`${prefix}-win32-x64`]: version,
};
fs.writeFileSync(pkgPath, JSON.stringify(pkg, null, 2) + "\n");
JS

chmod +x "${ROOT_DIR}/npm/vertex-image-mcp/bin/vertex-image-mcp.js"

echo "==> Packing npm tarballs into dist/npm/..."
for dir in "${ROOT_DIR}/npm/platforms"/* "${ROOT_DIR}/npm/vertex-image-mcp"; do
  (cd "${dir}" && npm pack --pack-destination "${ROOT_DIR}/dist/npm" >/dev/null)
done

ls -lh "${ROOT_DIR}/dist/npm"
echo ""
echo "Publish order:"
echo "  1. Publish platform packages in npm/platforms/* first (npm publish --access public)"
echo "  2. Publish main package in npm/vertex-image-mcp (npm publish --access public)"
