# vertex-image-mcp

[![Release](https://img.shields.io/github/v/release/kexin6544-creator/vertex-image-mcp)](https://github.com/kexin6544-creator/vertex-image-mcp/releases/latest)
[![License](https://img.shields.io/badge/License-MITNC--1.0-orange.svg)](./LICENSE)

基于 Google 官方开源 [mcp-nanobanana-go](https://github.com/GoogleCloudPlatform/genmedia-creative-studio/tree/main/experiments/mcp-genmedia/mcp-genmedia-go/mcp-nanobanana-go)（Apache 2.0）二次开发的 **Vertex AI Nano Banana 本地 STDIO MCP 服务**。

一份原生二进制程序，同时适配 **Antigravity (`agy`)**、**Codex App** 与 **Codex CLI / TUI**，零外部运行时依赖（无需安装 Go / Python / Node）。

---

## 核心特性

- **完整保留原生参数**：覆盖 Nano Banana 3 / 2.1 / 2 / 2 Lite / Pro，支持 `1K/2K/4K/8K`、自定义 `WIDTHxHEIGHT`、14 种比例、最多 14 张参考图、透明背景（RGBA PNG）、二值 PNG 蒙版局部重绘、放大（`upscale`）、可编辑分层 SVG（`svg_layering`）、联网搜索/图片搜索、思考等级与多轮编辑。
- **精简 6 工具设计**：高信噪比、低上下文占用，并自带**严格参数校验**（不同模型不支持的参数直接明确提示，不静默降级）。
- **双模式批量生成**：默认 `concurrent`（并发 3 张，快、原价），按需切换 `vertex_batch`（官方 Vertex AI Batch，约五折、异步）；支持单提示词批量出图与多提示词/多参考图异构批量出图，自动编号保存。
- **费用与账号保护**：
  - 锁定 Google Cloud 项目 ID（`VERTEX_LOCKED_PROJECT_ID`），禁止自动切到其他付费账号；
  - 强制走 Vertex AI ADC，自动忽略 `GEMINI_API_KEY` / `GOOGLE_API_KEY`；
  - 生图前按官方 Token 定价预估费用；
  - 默认单次任务上限 `$1.00`、单批上限 `20` 张，超限自动停止，需用户明确确认后传 `confirm_over_limit=true` 才继续。

---

## 快速开始（3 分钟搞定）

### 第 1 步：安装原生二进制

#### 方式 A：一行命令安装（macOS / Linux，推荐）

将 `你的-GCP-项目ID` 替换为你的 Google Cloud 项目 ID：

```bash
curl -fsSL https://raw.githubusercontent.com/kexin6544-creator/vertex-image-mcp/main/install-online.sh | bash -s -- --project 你的-GCP-项目ID
```

常用可选参数：
- `--billing-account <结算账号ID>`：可选，在 `check_cost_and_billing` 中核对项目绑定的结算账号
- `--max-cost 1.0`：单次任务消费上限（美元，默认 `1.0`）
- `--concurrency 3`：默认并发数（默认 `3`）
- `--proxy http://127.0.0.1:10808`：可选，如需代理时指定

#### 方式 B：手动下载原生压缩包

前往 [GitHub Releases](https://github.com/kexin6544-creator/vertex-image-mcp/releases/latest) 下载对应平台包：

| 平台 | 文件名 |
|---|---|
| macOS (Apple Silicon / M 系列) | `vertex-image-mcp-darwin-arm64.tar.gz` |
| macOS (Intel) | `vertex-image-mcp-darwin-amd64.tar.gz` |
| Linux (x86_64) | `vertex-image-mcp-linux-amd64.tar.gz` |
| Windows (x86_64) | `vertex-image-mcp-windows-amd64.zip` |

解压后执行：
```bash
./install.sh --project 你的-GCP-项目ID
```

### 第 2 步：登录 Google Cloud ADC（一次性）

如未安装 `gcloud`，macOS 可先运行 `brew install --cask google-cloud-sdk`。随后执行：

```bash
gcloud auth application-default login
gcloud auth application-default set-quota-project 你的-GCP-项目ID
```

### 第 3 步：重启客户端并开始使用

重启或刷新 **Antigravity / Codex**，在任意项目目录中直接用自然语言调用即可，例如：
- *“Nano Banana 3 支持哪些尺寸？透明背景怎么设置？”*
- *“帮我估算一下用 Nano Banana 3 生成 8 张 2K 封面图要多少钱？”*
- *“生成一张 16:9 2K 的极简产品海报，保存到当前项目的 `assets/hero.png`”*
- *“按这 5 个提示词批量生成素材，并发 3 张”*

---

## 6 个 MCP 工具说明

| 工具 | 功能 |
|---|---|
| `generate_image` | 单张生图与图片编辑（文本生图、参考图编辑、二值 PNG 蒙版、`upscale`、`svg_layering`、透明背景、多轮编辑），默认保存至当前目录的 `images/` |
| `batch_generate` | 批量生成：支持 `concurrent`（默认并发 3 张，原价）与 `vertex_batch`（官方 Vertex AI Batch，约五折；未指定 `gcs_bucket_uri` / `GENMEDIA_BUCKET` 时自动创建项目专属桶 `gs://vertex-image-mcp-<project-id>/`） |
| `get_batch_status` | 查询并发批量任务或官方 Vertex AI Batch 任务状态；`vertex_batch` 完成后自动从 GCS JSONL 解码并下载图片到本地目录 |
| `get_model_info` | 实时查询支持的 Nano Banana 模型、单价、参数默认值与模型级限制 |
| `check_cost_and_billing` | 生图前费用预估（原价/五折）+ 锁定项目、结算账号绑定与本地累计消费检查 |
| `manage_gcs_bucket` | 管理项目 GCS 存储桶：`list` 列文件、`usage` 查容量与目录分布、`delete` / `cleanup` 清理旧缓存（默认 dry-run 预览，需 `confirm_delete=true` 才真删） |

---

## 支持的模型与参考价格

基于 Vertex AI 官方 Nano Banana 输出 Token 定价（标准 `$30 / 1M tokens`，Batch 五折 `$15 / 1M tokens`）：

| 模型 ID | 常用别名 | 支持分辨率 | 特色能力 |
|---|---|---|---|
| `gemini-nano-banana-3`（默认） | Nano Banana 3 | `1K`、`2K`、`4K`、`8K`、自定义 `WIDTHxHEIGHT` | 透明背景、二值蒙版、`upscale`、`svg_layering`、多轮编辑、14 张参考图、`thinking_level`、`global` 端点 |
| `gemini-nano-banana-2.1` | Nano Banana 2.1 | `1K`、`2K`、`4K` | 性价比均衡、`thinking_level` |
| `gemini-3.1-flash-image` | Nano Banana 2 | `512`、`1K`、`2K`、`4K` | 高速生图、支持 `seed` |
| `gemini-3.1-flash-lite-image` | Nano Banana 2 Lite | `1K` | 轻量低成本、支持 `seed` |
| `gemini-3-pro-image` | Nano Banana Pro | `1K`、`2K`、`4K` | 复杂推理与高精度、支持 `seed` |

| 分辨率 | 标准单价（并发） | 官方 Batch 单价（五折） |
|---|---|---|
| `1K`（默认） | ~$0.034 / 张 | ~$0.017 / 张 |
| `2K` | ~$0.050 / 张 | ~$0.025 / 张 |
| `4K` | ~$0.113 / 张 | ~$0.057 / 张 |
| `8K`（NB3） | ~$0.340 / 张 | ~$0.170 / 张 |

---

## 手动配置参考

如果你没有使用 `install.sh`，可将以下配置手动加入对应客户端（项目 ID 与结算账号请自行填写）：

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

### Codex App & Codex CLI / TUI（`~/.codex/config.toml`）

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

### 全部环境变量说明

| 变量 | 默认值 | 说明 |
|---|---|---|
| `VERTEX_LOCKED_PROJECT_ID` | 无 | 锁定的 GCP 项目 ID，不匹配则拒绝调用 |
| `GOOGLE_CLOUD_PROJECT` | 同上 | Vertex AI 目标项目 ID |
| `VERTEX_EXPECTED_BILLING_ACCOUNT` | 无 | 可选，用于核对项目绑定的结算账号 ID |
| `GOOGLE_CLOUD_LOCATION` | `global` | Vertex AI 区域（Nano Banana 3 必须为 `global`） |
| `VERTEX_DEFAULT_OUTPUT_DIR` | `images` | 默认本地保存目录 |
| `VERTEX_DEFAULT_CONCURRENCY` | `3` | `batch_generate` 并发模式默认并发数（1–10） |
| `VERTEX_MAX_COST_USD` | `1.0` | 单次任务预估消费上限（美元） |
| `VERTEX_MAX_BATCH_COUNT` | `20` | 单批最大生图张数 |
| `VERTEX_CREDIT_BUDGET_USD` | 无 | 可选，本地累计预估消费硬上限（美元） |
| `GENMEDIA_BUCKET` | 自动创建 | 可选，默认 GCS 存储桶；`vertex_batch` 未传时自动使用/创建 `vertex-image-mcp-<project-id>` |
| `VERTEX_AUTO_CREATE_BUCKET` | `true` | `vertex_batch` 未指定存储桶时是否自动创建项目专属 GCS 桶（设为 `false` 可关闭） |
| `VERTEX_BATCH_BUCKET_LOCATION` | `US` | 自动创建 GCS 桶的区域（默认 `US` 多区域） |
| `MCP_OUTPUT_ROOT` | 当前目录 | 允许写入本地文件的根目录边界（建议设为你的 `$HOME`） |

> 也可以统一写在 `~/.vertex-image-mcp/config.env`（参考 [config.env.example](./config.env.example)），三端自动共享读取。

---

## 常见问题（FAQ）

1. **提示 `could not find default credentials`？**
   执行 `gcloud auth application-default login` 完成一次浏览器授权即可。
2. **报错超出 `$1.00` 上限被拦截怎么办？**
   这是费用保护机制。确认费用可接受后，告诉 Agent 确认继续（它会传入 `confirm_over_limit=true`），或在环境变量中调大 `VERTEX_MAX_COST_USD`。
3. **如何查真实的赠金余额？**
   Google Cloud Billing API 仅返回结算账号绑定关系，不直接返回赠金实时余额；可通过 `check_cost_and_billing` 返回的 `billing_console_url` 打开控制台查看，或设置 `VERTEX_CREDIT_BUDGET_USD` 做本地硬上限控制。
4. **团队多人如何共用一个赠金项目？**
   在 GCP IAM 中给成员授予目标项目的 `Vertex AI User (roles/aiplatform.user)`，成员使用**各自的** Google 账号执行 `gcloud auth application-default login`，无需共享私钥文件。

---

## 从源码构建 / 打包 npm

```bash
make test       # 运行单元测试
make build      # 编译当前平台二进制 -> bin/vertex-image-mcp
make package    # 打当前平台原生压缩包 -> dist/
make npm-build  # 交叉编译 4 平台并生成 npm 分发包 -> dist/npm/
```

## 开源协议与致谢

本项目新增扩展部分采用 **[MIT + NO CLAUDE License (MITNC-1.0)](./LICENSE)**（`SPDX-License-Identifier: LicenseRef-MITNC-1.0`）。

上游基础组件来自 Google 官方开源项目 [GoogleCloudPlatform/genmedia-creative-studio](https://github.com/GoogleCloudPlatform/genmedia-creative-studio)（`mcp-nanobanana-go` 与 `mcp-common`，Apache License 2.0），相关版权声明保留于 [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md)。
