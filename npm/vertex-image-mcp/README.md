# vertex-image-mcp

基于 Google 官方开源 `mcp-nanobanana-go`（Apache 2.0）扩展的 Vertex AI Nano Banana 本地 STDIO MCP 服务。支持 **Antigravity (`agy`)**、**Codex App** 与 **Codex CLI / TUI**。

## 5 个核心 MCP 工具

| 工具 | 说明 |
|---|---|
| `generate_image` | 单张生图 & 图片编辑（1K/2K/4K/8K、自定义 `WIDTHxHEIGHT`、14 种比例、最多 14 张参考图、透明背景、二值 PNG 蒙版、`upscale`、`svg_layering`、多轮编辑，默认存至 `./images`） |
| `batch_generate` | 批量生成：默认 `concurrent`（并发 3 张、原价），可选 `vertex_batch`（官方 Vertex AI Batch、约五折、异步） |
| `get_batch_status` | 查询并发批量任务或官方 Vertex AI Batch 任务进度 |
| `get_model_info` | 查询可用 Nano Banana 模型列表、单价、参数默认值与模型限制 |
| `check_cost_and_billing` | 生图前费用预估（原价/五折）+ 项目锁定、结算账号与本地累计消费检查 |

## 快速开始

### 1. 登录 Google Cloud ADC（一次性）

本服务严格使用 Vertex AI ADC，不回退到 `GEMINI_API_KEY` / `GOOGLE_API_KEY`：

```bash
gcloud auth application-default login
gcloud auth application-default set-quota-project 你的-GCP-项目ID
```

### 2. 配置客户端（把项目 ID 和结算账号填入空白处）

#### Antigravity（`~/.gemini/config/mcp_config.json`）

```json
{
  "mcpServers": {
    "vertex-image-mcp": {
      "command": "npx",
      "args": ["-y", "vertex-image-mcp"],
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

#### Codex App / Codex CLI（`~/.codex/config.toml`）

```toml
[mcp_servers.vertex-image-mcp]
command = "npx"
args = ["-y", "vertex-image-mcp"]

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

也可以运行交互向导生成配置：

```bash
npx -y vertex-image-mcp --init
```

## 费用与安全保护

- **项目锁定**：填入 `VERTEX_LOCKED_PROJECT_ID` 后，禁止自动切换到其他项目或付费账号。
- **结算账号校验**：可选填入 `VERTEX_EXPECTED_BILLING_ACCOUNT`，用于核对项目绑定的结算账号。
- **单次上限保护**：默认单次任务最高 `$1.00`、单批最多 `20` 张；超出自动停止，需确认后传入 `confirm_over_limit=true` 才继续。
