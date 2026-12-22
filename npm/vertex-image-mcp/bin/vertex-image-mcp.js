#!/usr/bin/env node
"use strict";

const { spawn } = require("child_process");
const fs = require("fs");
const os = require("os");
const path = require("path");
const readline = require("readline");

const pkg = require("../package.json");

function getPlatformPackageName() {
  const platform = process.platform;
  const arch = process.arch;
  const map = {
    "darwin-arm64": "darwin-arm64",
    "darwin-x64": "darwin-x64",
    "linux-x64": "linux-x64",
    "win32-x64": "win32-x64",
  };
  const suffix = map[`${platform}-${arch}`];
  if (!suffix) return null;

  // Support both unscoped ("vertex-image-mcp") and scoped ("@org/vertex-image-mcp") names.
  return `${pkg.name}-${suffix}`;
}

function resolveBinaryPath() {
  const exe = process.platform === "win32" ? "vertex-image-mcp.exe" : "vertex-image-mcp";
  const platPkg = getPlatformPackageName();

  // 1. Try installed optionalDependency platform package
  if (platPkg) {
    try {
      const pkgJsonPath = require.resolve(`${platPkg}/package.json`);
      const binPath = path.join(path.dirname(pkgJsonPath), "bin", exe);
      if (fs.existsSync(binPath)) return binPath;
    } catch (_) {
      // Fall through to local/sibling lookup
    }
  }

  // 2. Fallback: sibling platform directory (useful for local development / monorepo)
  if (platPkg) {
    const shortName = platPkg.includes("/") ? platPkg.split("/")[1] : platPkg;
    const siblingBin = path.resolve(__dirname, "..", "..", "platforms", shortName, "bin", exe);
    if (fs.existsSync(siblingBin)) return siblingBin;
  }

  // 3. Fallback: local repo bin/
  const repoBin = path.resolve(__dirname, "..", "..", "..", "bin", exe);
  if (fs.existsSync(repoBin)) return repoBin;

  return null;
}

async function runInitWizard() {
  const rl = readline.createInterface({ input: process.stdin, output: process.stdout });
  const ask = (q) => new Promise((resolve) => rl.question(q, (ans) => resolve(ans.trim())));

  console.log("\nvertex-image-mcp setup wizard\n");
  const projectId = await ask("Google Cloud Project ID (leave empty to configure later): ");
  const billingAccount = await ask("Expected Billing Account ID (optional, leave empty to skip): ");
  const maxCost = (await ask("Max cost per task in USD [1.0]: ")) || "1.0";
  const concurrency = (await ask("Default batch concurrency [3]: ")) || "3";
  rl.close();

  const home = os.homedir();
  const cfgDir = path.join(home, ".vertex-image-mcp");
  const cfgFile = path.join(cfgDir, "config.env");
  fs.mkdirSync(cfgDir, { recursive: true });

  const envLines = [
    "# Shared configuration for vertex-image-mcp",
    `VERTEX_LOCKED_PROJECT_ID=${projectId}`,
    `GOOGLE_CLOUD_PROJECT=${projectId}`,
    `VERTEX_EXPECTED_BILLING_ACCOUNT=${billingAccount}`,
    "GOOGLE_CLOUD_LOCATION=global",
    "VERTEX_DEFAULT_OUTPUT_DIR=images",
    `VERTEX_DEFAULT_CONCURRENCY=${concurrency}`,
    `VERTEX_MAX_COST_USD=${maxCost}`,
    "VERTEX_MAX_BATCH_COUNT=20",
    "",
  ];
  fs.writeFileSync(cfgFile, envLines.join("\n"), { mode: 0o600 });
  console.log(`\n[OK] Saved shared config -> ${cfgFile}`);

  const mcpEnv = {
    VERTEX_LOCKED_PROJECT_ID: projectId,
    GOOGLE_CLOUD_PROJECT: projectId,
    VERTEX_EXPECTED_BILLING_ACCOUNT: billingAccount,
    GOOGLE_CLOUD_LOCATION: "global",
    VERTEX_DEFAULT_OUTPUT_DIR: "images",
    VERTEX_DEFAULT_CONCURRENCY: concurrency,
    VERTEX_MAX_COST_USD: maxCost,
    VERTEX_MAX_BATCH_COUNT: "20",
    MCP_OUTPUT_ROOT: home,
  };

  console.log("\nPaste into Antigravity (~/.gemini/config/mcp_config.json):\n");
  console.log(
    JSON.stringify(
      {
        mcpServers: {
          "vertex-image-mcp": {
            command: "npx",
            args: ["-y", pkg.name],
            env: mcpEnv,
          },
        },
      },
      null,
      2
    )
  );

  console.log("\nOr paste into Codex (~/.codex/config.toml):\n");
  console.log(`[mcp_servers.vertex-image-mcp]`);
  console.log(`command = "npx"`);
  console.log(`args = ["-y", "${pkg.name}"]`);
  console.log(`\n[mcp_servers.vertex-image-mcp.env]`);
  for (const [k, v] of Object.entries(mcpEnv)) {
    console.log(`${k} = "${v}"`);
  }

  console.log("\nNext step: authenticate with Google Cloud ADC:");
  console.log("  gcloud auth application-default login");
  if (projectId) {
    console.log(`  gcloud auth application-default set-quota-project ${projectId}`);
  }
}

async function main() {
  const args = process.argv.slice(2);
  if (args.includes("--init") || args[0] === "init") {
    await runInitWizard();
    return;
  }

  const binPath = resolveBinaryPath();
  if (!binPath) {
    console.error(
      `[vertex-image-mcp] No prebuilt binary found for ${process.platform}-${process.arch}.\n` +
        `Supported platforms: darwin-arm64, darwin-x64, linux-x64, win32-x64.`
    );
    process.exit(1);
  }

  const child = spawn(binPath, args, { stdio: "inherit" });
  child.on("error", (err) => {
    console.error(`[vertex-image-mcp] Failed to start binary ${binPath}: ${err.message}`);
    process.exit(1);
  });
  child.on("exit", (code, signal) => {
    if (signal) process.kill(process.pid, signal);
    process.exit(code ?? 0);
  });
}

main();
