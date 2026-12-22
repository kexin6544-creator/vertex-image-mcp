---
name: vertex-image
description: Use vertex-image-mcp to generate, edit, upscale, layer-decompose, or batch-generate images with Google Vertex AI Nano Banana models (Nano Banana 3 / 2.1 / 2 / Pro) while enforcing parameter validation and cost protection.
---

# Vertex AI Nano Banana Image Workflow (`vertex-image-mcp`)

Use this skill whenever the user asks to generate images, edit images, remove/make transparent backgrounds, upscale, produce layered SVGs, batch-generate visual assets, or check Nano Banana parameters and pricing via `vertex-image-mcp`.

## Tool Map (6 Tools)

- `get_model_info`: Query supported Nano Banana models, pricing, parameter defaults, allowed values, and model-specific constraints.
- `check_cost_and_billing`: Estimate USD cost (standard concurrent vs 50%-off `vertex_batch`) and check locked project / billing linkage / local tracked spend.
- `generate_image`: Single-image generation and editing (text-to-image, up to 14 reference images, binary PNG mask `base_image`+`mask_image`, `task="upscale"`, `task="svg_layering"`, `background="transparent"`, `thinking_level`, `grounding`, multi-turn `previous_interaction_id`).
- `batch_generate`: Batch generation in `concurrent` mode (default, concurrency=3, fast, standard price) or `vertex_batch` mode (~50% off, async; uses `gcs_bucket_uri` / `GENMEDIA_BUCKET` or auto-provisions `gs://vertex-image-mcp-<project-id>/`).
- `get_batch_status`: Check status and output paths/URIs for a batch job. For completed `vertex_batch` jobs, automatically extracts and downloads generated images from GCS JSONL to `output_directory` (or `download_to`).
- `manage_gcs_bucket`: Inspect and manage the project's GCS bucket (`list`, `usage`, `delete`, `cleanup`). Destructive actions always preview (dry-run) unless `confirm_delete=true`.

## Operating Rules

1. **Never guess model parameters**: When asked about supported resolutions, aspect ratios, transparent backgrounds, tasks, or seed support, call `get_model_info` instead of relying on memory.
2. **Estimate before high-cost runs**: Before generating `4K`/`8K` images or any batch, call `check_cost_and_billing` and report the estimated USD cost.
3. **Respect the cost & project guard**:
   - The server is locked to the user's configured Vertex AI project and never falls back to API keys.
   - If a call is stopped by the `$1.00` per-task cap or batch-size limit, present the exact estimated cost to the user and **only** retry with `confirm_over_limit=true` after explicit user confirmation.
4. **Choose the right batch mode**:
   - Small/urgent batches (e.g. 2–20 images): use `batch_generate` with `mode="concurrent"` (default `concurrency=3`).
   - Large cost-sensitive batches with a GCS bucket configured: suggest `mode="vertex_batch"` (~50% off, typically completes within 24h).
5. **Output paths**: Images default to `./images/` in the current working directory. If the user specifies a target folder in their project (e.g. `assets/` or `public/images/`), pass `output_directory` and `output_filename`.
