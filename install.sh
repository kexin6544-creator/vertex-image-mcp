#!/usr/bin/env bash
set -euo pipefail

# One-click installer for vertex-image-mcp
# Supports: Antigravity (agy), Codex App, and Codex CLI / TUI
# Usage:
#   ./install.sh --project YOUR_GCP_PROJECT_ID [--billing-account XXXXXX-XXXXXX-XXXXXX] [--max-cost 1.0] [--concurrency 3] [--proxy http://127.0.0.1:10808]

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_BIN_DIR="${HOME}/.local/bin"
INSTALL_BIN="${INSTALL_BIN_DIR}/vertex-image-mcp"
CONFIG_DIR="${HOME}/.vertex-image-mcp"
CONFIG_ENV="${CONFIG_DIR}/config.env"

PROJECT_ID="${VERTEX_LOCKED_PROJECT_ID:-${GOOGLE_CLOUD_PROJECT:-}}"
BILLING_ACCOUNT="${VERTEX_EXPECTED_BILLING_ACCOUNT:-}"
LOCATION="${GOOGLE_CLOUD_LOCATION:-global}"
MAX_COST="${VERTEX_MAX_COST_USD:-1.0}"
MAX_BATCH="${VERTEX_MAX_BATCH_COUNT:-20}"
CONCURRENCY="${VERTEX_DEFAULT_CONCURRENCY:-3}"
OUTPUT_DIR="${VERTEX_DEFAULT_OUTPUT_DIR:-images}"
PROXY_URL=""
SKIP_CLIENTS="false"
SKILL_SCOPE="global"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --project) PROJECT_ID="$2"; shift 2 ;;
    --billing-account) BILLING_ACCOUNT="$2"; shift 2 ;;
    --location) LOCATION="$2"; shift 2 ;;
    --max-cost) MAX_COST="$2"; shift 2 ;;
    --max-batch) MAX_BATCH="$2"; shift 2 ;;
    --concurrency) CONCURRENCY="$2"; shift 2 ;;
    --output-dir) OUTPUT_DIR="$2"; shift 2 ;;
    --proxy) PROXY_URL="$2"; shift 2 ;;
    --scope) SKILL_SCOPE="$2"; shift 2 ;;
    --skip-clients) SKIP_CLIENTS="true"; shift 1 ;;
    -h|--help)
      sed -n '3,12p' "$0"
      exit 0
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 1
      ;;
  esac
done

echo "==> Installing vertex-image-mcp"

mkdir -p "${INSTALL_BIN_DIR}" "${CONFIG_DIR}"

# 1. Install prebuilt binary if present, otherwise build from source with Go.
if [[ -x "${SCRIPT_DIR}/bin/vertex-image-mcp" ]]; then
  cp "${SCRIPT_DIR}/bin/vertex-image-mcp" "${INSTALL_BIN}"
  chmod +x "${INSTALL_BIN}"
  echo "  [OK] Installed prebuilt binary -> ${INSTALL_BIN}"
elif [[ -x "${SCRIPT_DIR}/vertex-image-mcp" ]]; then
  cp "${SCRIPT_DIR}/vertex-image-mcp" "${INSTALL_BIN}"
  chmod +x "${INSTALL_BIN}"
  echo "  [OK] Installed prebuilt binary -> ${INSTALL_BIN}"
elif [[ -d "${SCRIPT_DIR}/cmd-nanobanana" ]]; then
  if ! command -v go >/dev/null 2>&1; then
    echo "  [ERROR] Prebuilt binary not found and 'go' is not installed. Install Go 1.24+ or use a prebuilt release tarball." >&2
    exit 1
  fi
  echo "  [..] Building from source..."
  (cd "${SCRIPT_DIR}/cmd-nanobanana" && go build -o "${INSTALL_BIN}" .)
  echo "  [OK] Built and installed -> ${INSTALL_BIN}"
else
  echo "  [ERROR] Could not locate binary or source directory." >&2
  exit 1
fi

# 2. Prompt for project ID if running interactively and not provided.
if [[ -z "${PROJECT_ID}" && -t 0 ]]; then
  read -r -p "Enter your Google Cloud Project ID (for Vertex AI): " PROJECT_ID
fi

# 3. Write shared ~/.vertex-image-mcp/config.env
cat > "${CONFIG_ENV}" <<EOF
# Shared configuration for vertex-image-mcp
VERTEX_LOCKED_PROJECT_ID=${PROJECT_ID}
GOOGLE_CLOUD_PROJECT=${PROJECT_ID}
VERTEX_EXPECTED_BILLING_ACCOUNT=${BILLING_ACCOUNT}
GOOGLE_CLOUD_LOCATION=${LOCATION}
VERTEX_DEFAULT_OUTPUT_DIR=${OUTPUT_DIR}
VERTEX_DEFAULT_CONCURRENCY=${CONCURRENCY}
VERTEX_MAX_COST_USD=${MAX_COST}
VERTEX_MAX_BATCH_COUNT=${MAX_BATCH}
EOF
chmod 600 "${CONFIG_ENV}"
echo "  [OK] Wrote shared config -> ${CONFIG_ENV}"

# 4. Configure Antigravity & Codex clients (safe merge + backup)
if [[ "${SKIP_CLIENTS}" != "true" ]]; then
  python3 - "${INSTALL_BIN}" "${PROJECT_ID}" "${BILLING_ACCOUNT}" "${LOCATION}" "${OUTPUT_DIR}" "${CONCURRENCY}" "${MAX_COST}" "${MAX_BATCH}" "${PROXY_URL}" <<'PY'
import json, os, re, shutil, sys, time

bin_path, proj, billing, loc, out_dir, conc, max_cost, max_batch, proxy = sys.argv[1:10]
home = os.path.expanduser("~")
ts = time.strftime("%Y%m%d-%H%M%S")

env_map = {
    "GOOGLE_CLOUD_LOCATION": loc,
    "VERTEX_DEFAULT_OUTPUT_DIR": out_dir,
    "VERTEX_DEFAULT_CONCURRENCY": conc,
    "VERTEX_MAX_COST_USD": max_cost,
    "VERTEX_MAX_BATCH_COUNT": max_batch,
    "MCP_OUTPUT_ROOT": home,
}
if proj:
    env_map["VERTEX_LOCKED_PROJECT_ID"] = proj
    env_map["GOOGLE_CLOUD_PROJECT"] = proj
if billing:
    env_map["VERTEX_EXPECTED_BILLING_ACCOUNT"] = billing
if proxy:
    env_map["HTTP_PROXY"] = proxy
    env_map["HTTPS_PROXY"] = proxy
    env_map["NO_PROXY"] = "localhost,127.0.0.1,::1"

# --- Antigravity (~/.gemini/config/mcp_config.json) ---
agy_dir = os.path.join(home, ".gemini", "config")
agy_cfg = os.path.join(agy_dir, "mcp_config.json")
os.makedirs(agy_dir, exist_ok=True)
data = {"mcpServers": {}}
if os.path.exists(agy_cfg) and os.path.getsize(agy_cfg) > 0:
    shutil.copy2(agy_cfg, f"{agy_cfg}.bak-{ts}")
    with open(agy_cfg, "r", encoding="utf-8") as f:
        data = json.load(f)
data.setdefault("mcpServers", {})["vertex-image-mcp"] = {
    "command": bin_path,
    "args": [],
    "env": env_map,
}
with open(agy_cfg, "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2)
    f.write("\n")
print(f"  [OK] Configured Antigravity -> {agy_cfg}")

# --- Codex App + CLI/TUI (~/.codex/config.toml) ---
codex_dir = os.path.join(home, ".codex")
codex_cfg = os.path.join(codex_dir, "config.toml")
if os.path.isdir(codex_dir):
    content = ""
    if os.path.exists(codex_cfg):
        shutil.copy2(codex_cfg, f"{codex_cfg}.bak-{ts}")
        with open(codex_cfg, "r", encoding="utf-8") as f:
            content = f.read()
    # Remove any existing vertex-image-mcp sections before appending fresh one
    content = re.sub(
        r'\n?\[mcp_servers\.vertex-image-mcp\][\s\S]*?(?=\n\[|\Z)',
        '',
        content,
    )
    content = re.sub(
        r'\n?\[mcp_servers\.vertex-image-mcp\.env\][\s\S]*?(?=\n\[|\Z)',
        '',
        content,
    )
    lines = [
        "",
        "[mcp_servers.vertex-image-mcp]",
        f'command = "{bin_path}"',
        "args = []",
        "",
        "[mcp_servers.vertex-image-mcp.env]",
    ]
    for k, v in env_map.items():
        lines.append(f'{k} = "{v}"')
    lines.append("")
    with open(codex_cfg, "w", encoding="utf-8") as f:
        f.write(content.rstrip() + "\n" + "\n".join(lines))
    print(f"  [OK] Configured Codex App & CLI/TUI -> {codex_cfg}")
else:
    print(f"  [SKIP] ~/.codex not found (install Codex if needed)")
PY
fi

# 4b. Install companion vertex-image Skill (default: global for Antigravity & Codex; or --scope project)
SKILL_SRC="${SCRIPT_DIR}/skills/vertex-image/SKILL.md"
if [[ -f "${SKILL_SRC}" && "${SKIP_CLIENTS}" != "true" ]]; then
  if [[ "${SKILL_SCOPE}" == "project" ]]; then
    mkdir -p ".agents/skills/vertex-image"
    cp "${SKILL_SRC}" ".agents/skills/vertex-image/SKILL.md"
    echo "  [OK] Installed project-level Skill -> .agents/skills/vertex-image/SKILL.md"
  else
    mkdir -p "${HOME}/.gemini/config/skills/vertex-image"
    cp "${SKILL_SRC}" "${HOME}/.gemini/config/skills/vertex-image/SKILL.md"
    echo "  [OK] Installed global Antigravity Skill -> ${HOME}/.gemini/config/skills/vertex-image/SKILL.md"
    if [[ -d "${HOME}/.codex" ]]; then
      mkdir -p "${HOME}/.codex/skills/vertex-image"
      cp "${SKILL_SRC}" "${HOME}/.codex/skills/vertex-image/SKILL.md"
      echo "  [OK] Installed global Codex Skill -> ${HOME}/.codex/skills/vertex-image/SKILL.md"
    fi
  fi
fi

# 5. Check gcloud & ADC status
echo ""
echo "==> Next step: Google Cloud Authentication (ADC)"
if command -v gcloud >/dev/null 2>&1; then
  echo "  [OK] gcloud found: $(command -v gcloud)"
else
  echo "  [WARN] gcloud CLI not found. Install it first:"
  echo "         macOS: brew install --cask google-cloud-sdk"
fi
if [[ -f "${HOME}/.config/gcloud/application_default_credentials.json" ]]; then
  echo "  [OK] ADC credentials detected."
else
  echo "  [ACTION] Run once to authenticate with your Vertex AI account:"
  if [[ -n "${PROJECT_ID}" ]]; then
    echo "           gcloud auth application-default login"
    echo "           gcloud auth application-default set-quota-project ${PROJECT_ID}"
  else
    echo "           gcloud auth application-default login"
  fi
fi
echo ""
echo "Done! Restart or refresh Antigravity / Codex to load vertex-image-mcp."
