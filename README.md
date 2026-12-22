# vertex-image-mcp

基于 Google 官方开源 [mcp-nanobanana-go](https://github.com/GoogleCloudPlatform/genmedia-creative-studio/tree/main/experiments/mcp-genmedia/mcp-genmedia-go/mcp-nanobanana-go)（Apache 2.0）扩展实现的本地 STDIO MCP 服务，专为 Vertex AI **Nano Banana 系列**模型（Nano Banana 3 / 2.1 / 2 / 2 Lite / Pro）打造，统一支持 **Antigravity (`agy`)**、**Codex App** 与 **Codex CLI / TUI**。

## 5 个核心 MCP 工具

| 工具 | 说明 |
|---|---|
| `generate_image` | 单张生图 & 图片编辑（1K/2K/4K/8K、自定义 `WIDTHxHEIGHT`、14 种比例、最多 14 张参考图、透明背景、二值 PNG 蒙版、`upscale`、`svg_layering`、多轮编辑，默认存至 `./images`） |
| `batch_generate` | 批量生成：默认 `concurrent`（并发 3 张、原价），可选 `vertex_batch`（官方 Vertex AI Batch、约五折、异步） |
| `get_batch_status` | 查询并发批量任务或官方 Vertex AI Batch 任务进度 |
| `get_model_info` | 查询可用 Nano Banana 模型列表、单价、参数默认值与模型级限制 |
| `check_cost_and_billing` | 生图前费用预估（原价/五折）+ 项目锁定、结算账号核对与本地累计消费检查 |

---

## 安装与使用（原生下载，无需 Go / Node）

### 方式一：一行命令安装（macOS / Linux，推荐）

```bash
curl -fsSL https://raw.githubusercontent.com/kexin6544-creator/vertex-image-mcp/main/install-online.sh | bash -s -- --project 你的-GCP-项目ID
```

可选参数（项目 ID 与结算账号均由你自行填写）：
- `--project <GCP_PROJECT_ID>`：锁定使用的 Google Cloud 项目 ID
- `--billing-account <BILLING_ACCOUNT_ID>`：可选，核对项目绑定的结算账号 ID
- `--max-cost 1.0`：单次任务消费上限（默认 `$1.00`）
- `--concurrency 3`：批量并发数（默认 `3`）
- `--proxy http://127.0.0.1:10808`：可选，如需代理时指定

### 方式二：直接下载原生压缩包

前往 [GitHub Releases](https://github.com/kexin6544-creator/vertex-image-mcp/releases/latest) 下载对应平台压缩包：

- macOS (Apple Silicon): `vertex-image-mcp-darwin-arm64.tar.gz`
- macOS (Intel): `vertex-image-mcp-darwin-amd64.tar.gz`
- Linux (x64): `vertex-image-mcp-linux-amd64.tar.gz`
- Windows (x64): `vertex-image-mcp-windows-amd64.zip`

解压后运行：
```bash
./install.sh --project 你的-GCP-项目ID
```

### 最后一步：登录 Google Cloud ADC（一次性）

本服务严格使用 Vertex AI ADC，**禁止**回退到 `GEMINI_API_KEY` / `GOOGLE_API_KEY`：

```bash
gcloud auth application-default login
gcloud auth application-default set-quota-project 你的-GCP-项目ID
```

重启或刷新 Antigravity / Codex 客户端即可在任意项目里直接生图。

---

## 手动配置示例（项目 ID 与结算账号请自行填写）

### Antigravity（`~/.gemini/config/mcp_config.json`）

```json
{
  "mcpServers": {
    "vertex-image-mcp": {
      "command": "~/.local/bin/vertex-image-mcp",
      "args": [],
      "env": {
        "VERTEX_LOCKED_PROJECT_ID": "",
        "GOOGLE_CLOUD_PROJECT": "",
        "VERTEX_EXPECTED_BILLING_ACCOUNT": "",
        "GOOGLE_CLOUD_LOCATION": "global",
        "VERTEX_DEFAULT_OUTPUT_DIR": "images",
        "VERTEX_DEFAULT_CONCURRENCY": "3",
        "VERTEX_MAX_COST_USD": "1.0",
        "VERTEX_MAX_BATCH_COUNT": "20"
      }
    }
  }
}
```

### Codex App / Codex CLI（`~/.codex/config.toml`）

```toml
[mcp_servers.vertex-image-mcp]
command = "~/.local/bin/vertex-image-mcp"
args = []

[mcp_servers.vertex-image-mcp.env]
VERTEX_LOCKED_PROJECT_ID = ""
GOOGLE_CLOUD_PROJECT = ""
VERTEX_EXPECTED_BILLING_ACCOUNT = ""
GOOGLE_CLOUD_LOCATION = "global"
VERTEX_DEFAULT_OUTPUT_DIR = "images"
VERTEX_DEFAULT_CONCURRENCY = "3"
VERTEX_MAX_COST_USD = "1.0"
VERTEX_MAX_BATCH_COUNT = "20"
```

## 费用与安全保护

- **项目锁定**：`VERTEX_LOCKED_PROJECT_ID` 锁定目标项目，防止误切其他付费账号。
- **结算账号校验**：可选填写 `VERTEX_EXPECTED_BILLING_ACCOUNT`，在 `check_cost_and_billing` 中核对绑定关系。
- **禁用 API Key 回退**：自动忽略 `GEMINI_API_KEY` / `GOOGLE_API_KEY`，严格走 Vertex AI ADC。
- **单次上限保护**：默认单次任务最高 `$1.00`、单批最多 `20` 张；超限自动停止，需确认后传入 `confirm_over_limit=true` 才继续。

## License

Apache 2.0（基于 Google 官方开源 `mcp-nanobanana-go` 扩展）。
