// Copyright 2026 Google LLC / vertex-image-mcp contributors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
	"github.com/mark3labs/mcp-go/mcp"
)

// Pricing constants based on Vertex AI Gemini Nano Banana token pricing:
// - Standard image output: $30.00 / 1M output tokens
// - Vertex Batch (50% off): $15.00 / 1M output tokens
// - Input reference images: 1,120 tokens/image (~$0.002/image conservative estimate)
const (
	standardRatePerMillionOutputTokens = 30.0
	batchRatePerMillionOutputTokens    = 15.0
	refImageCostUSDStandard            = 0.002
	refImageCostUSDBatch               = 0.001
)

type CostItemEstimate struct {
	Model              string  `json:"model"`
	ImageSize          string  `json:"image_size"`
	Mode               string  `json:"mode"`
	ReferenceImages    int     `json:"reference_images"`
	OutputTokens       int     `json:"output_tokens_per_image"`
	EstimatedLayers    int     `json:"estimated_layers"`
	UnitCostUSD        float64 `json:"unit_cost_usd"`
	TotalCostUSD       float64 `json:"total_cost_usd"`
	Count              int     `json:"count"`
	PricingAssumptions string  `json:"pricing_assumptions"`
}

func outputTokensForSize(imageSize string) (int, string) {
	s := strings.TrimSpace(strings.ToUpper(imageSize))
	if s == "" || s == "1K" {
		return 1120, "1K"
	}
	switch s {
	case "512":
		return 747, "512"
	case "2K":
		return 1680, "2K"
	case "4K":
		return 3780, "4K"
	case "8K":
		return 11340, "8K"
	}
	if w, h, ok := common.ParseCustomImageDimensions(imageSize); ok {
		if w*h <= 1024*1024 {
			return 1120, fmt.Sprintf("%dx%d (~1K tier)", w, h)
		}
		return 1680, fmt.Sprintf("%dx%d (~2K tier)", w, h)
	}
	return 1120, "1K (default)"
}

func estimateSingleImageCost(model, imageSize, task string, refImageCount int, mode string) CostItemEstimate {
	if model == "" {
		model = common.DefaultGeminiImageModel
	}
	if info, ok := common.ResolveGeminiImageModel(model, false); ok {
		model = info.CanonicalName
	}
	tokens, normalizedSize := outputTokensForSize(imageSize)
	layers := 1
	if strings.EqualFold(strings.TrimSpace(task), common.GeminiImageTaskSVGLayering) {
		layers = 2 // SVG + companion preview PNG
	}

	isBatch := strings.EqualFold(strings.TrimSpace(mode), "vertex_batch") || strings.EqualFold(strings.TrimSpace(mode), "batch")
	rate := standardRatePerMillionOutputTokens
	refRate := refImageCostUSDStandard
	modeLabel := "concurrent"
	if isBatch {
		rate = batchRatePerMillionOutputTokens
		refRate = refImageCostUSDBatch
		modeLabel = "vertex_batch"
	}

	outputCost := (float64(tokens*layers) / 1_000_000.0) * rate
	refCost := float64(refImageCount) * refRate
	unit := roundUSD(outputCost + refCost)

	return CostItemEstimate{
		Model:              model,
		ImageSize:          normalizedSize,
		Mode:               modeLabel,
		ReferenceImages:    refImageCount,
		OutputTokens:       tokens,
		EstimatedLayers:    layers,
		UnitCostUSD:        unit,
		TotalCostUSD:       unit,
		Count:              1,
		PricingAssumptions: fmt.Sprintf("$%.2f/1M image output tokens (%s); %d ref image(s)", rate, modeLabel, refImageCount),
	}
}

func roundUSD(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// StrictValidateGeminiImageArgs checks model-specific parameter compatibility
// BEFORE calling the API and returns a clear, actionable error if any parameter
// is unsupported by the selected model (instead of silently dropping or falling back).
func StrictValidateGeminiImageArgs(args map[string]any, cfg *common.Config) (common.GeminiImageRequest, error) {
	allowUnsafe := cfg != nil && cfg.AllowUnsafeModels

	// 1. Validate model exists in registry unless ALLOW_UNSAFE_MODELS=true.
	modelArg := common.ResolveModel(args, "model_id", "model_name")
	if modelArg == "" {
		modelArg = common.DefaultGeminiImageModel
	}
	modelInfo, found := common.ResolveGeminiImageModel(modelArg, allowUnsafe)
	if !found {
		return common.GeminiImageRequest{}, fmt.Errorf(
			"unsupported model %q. Call list_models to see available Nano Banana models (default: %s).",
			modelArg, common.DefaultGeminiImageModel,
		)
	}

	// 2. Check seed rejection explicitly on NB3 / NB2.1.
	if rawSeed, present := args["seed"]; present && rawSeed != nil {
		if modelsRejectingSeed[modelInfo.CanonicalName] {
			return common.GeminiImageRequest{}, fmt.Errorf(
				"parameter 'seed' is not supported by model %q (the API rejects seed/temperature/topP/topK). Remove 'seed' or choose a model that supports it (e.g. gemini-3.1-flash-image, gemini-3-pro-image).",
				modelInfo.CanonicalName,
			)
		}
	}

	// 3. Check aspect_ratio and image_size strictly against modelInfo before ParseGeminiImageArgs silently normalizes them.
	rawAR, _ := args["aspect_ratio"].(string)
	rawAR = strings.TrimSpace(rawAR)
	rawSize, _ := args["image_size"].(string)
	rawSize = strings.TrimSpace(rawSize)

	if rawSize != "" {
		if _, _, isCustom := common.ParseCustomImageDimensions(rawSize); isCustom {
			if !modelInfo.SupportsCustomDimensions {
				return common.GeminiImageRequest{}, fmt.Errorf(
					"custom image_size %q (WIDTHxHEIGHT) is not supported by model %q. Supported sizes: %v (custom WIDTHxHEIGHT requires gemini-nano-banana-3).",
					rawSize, modelInfo.CanonicalName, modelInfo.SupportedImageSizes,
				)
			}
			if rawAR != "" {
				return common.GeminiImageRequest{}, fmt.Errorf(
					"custom image_size %q and aspect_ratio %q are mutually exclusive on %q; omit aspect_ratio when specifying WIDTHxHEIGHT.",
					rawSize, rawAR, modelInfo.CanonicalName,
				)
			}
		} else if strings.Contains(strings.ToLower(rawSize), "x") {
			return common.GeminiImageRequest{}, fmt.Errorf(
				"invalid custom image_size %q: WIDTHxHEIGHT must be within ~512x512 to ~2048x2048 pixels and aspect ratio 1:8 to 8:1.",
				rawSize,
			)
		} else {
			matched := false
			for _, allowed := range modelInfo.SupportedImageSizes {
				if strings.EqualFold(rawSize, allowed) {
					matched = true
					break
				}
			}
			if !matched {
				return common.GeminiImageRequest{}, fmt.Errorf(
					"image_size %q is not supported by model %q. Supported sizes: %v.",
					rawSize, modelInfo.CanonicalName, modelInfo.SupportedImageSizes,
				)
			}
		}
	}

	if rawAR != "" && !slices.Contains(modelInfo.SupportedAspectRatios, rawAR) {
		return common.GeminiImageRequest{}, fmt.Errorf(
			"aspect_ratio %q is not supported by model %q. Supported aspect ratios: %v.",
			rawAR, modelInfo.CanonicalName, modelInfo.SupportedAspectRatios,
		)
	}

	// 4. Check thinking_level support explicitly.
	if rawTL, ok := args["thinking_level"].(string); ok && strings.TrimSpace(rawTL) != "" {
		if len(modelInfo.SupportedThinkingLevels) == 0 && !allowUnsafe {
			return common.GeminiImageRequest{}, fmt.Errorf(
				"thinking_level %q is not supported by model %q (supported on gemini-nano-banana-3 and gemini-nano-banana-2.1).",
				rawTL, modelInfo.CanonicalName,
			)
		}
	}

	// 5. Delegate full parsing (task, background, output_mime_type, grounding, images, base/mask, multi-turn) to upstream common.
	req, err := common.ParseGeminiImageArgs(args, cfg)
	if err != nil {
		return req, err
	}

	// 6. Enforce reference image ceiling if declared.
	if modelInfo.MaxReferenceImages > 0 && len(req.Images) > modelInfo.MaxReferenceImages {
		return req, fmt.Errorf(
			"too many reference images (%d) for model %q; maximum supported is %d.",
			len(req.Images), modelInfo.CanonicalName, modelInfo.MaxReferenceImages,
		)
	}

	return req, nil
}

// --- MCP Tools: list_models, get_parameters, estimate_cost ---

func listModelsTool() mcp.Tool {
	return mcp.NewTool(
		"list_models",
		mcp.WithDescription("List all available Nano Banana (Gemini Image) models on Vertex AI, including canonical IDs, aliases, endpoint requirements, supported resolutions, aspect ratios, tasks, thinking levels, and per-image pricing."),
	)
}

func listModelsHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	type modelSummary struct {
		CanonicalName                string             `json:"canonical_name"`
		Default                      bool               `json:"is_default"`
		Aliases                      []string           `json:"aliases"`
		Endpoint                     string             `json:"endpoint"`
		SupportedImageSizes          []string           `json:"supported_image_sizes"`
		SupportsCustomDimensions     bool               `json:"supports_custom_dimensions"`
		SupportedAspectRatios        []string           `json:"supported_aspect_ratios"`
		SupportsInteractionsFeatures bool               `json:"supports_interactions_features"`
		SupportedTasks               []string           `json:"supported_tasks,omitempty"`
		SupportedThinkingLevels      []string           `json:"supported_thinking_levels,omitempty"`
		SupportsSeed                 bool               `json:"supports_seed"`
		MaxReferenceImages           int                `json:"max_reference_images,omitempty"`
		EstimatedPriceUSDStandard    map[string]float64 `json:"estimated_price_usd_standard"`
		EstimatedPriceUSDBatch       map[string]float64 `json:"estimated_price_usd_batch_50pct_off"`
		Description                  string             `json:"description"`
	}

	keys := make([]string, 0, len(common.SupportedGeminiImageModels))
	for k := range common.SupportedGeminiImageModels {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	models := make([]modelSummary, 0, len(keys))
	for _, k := range keys {
		info := common.SupportedGeminiImageModels[k]
		stdPrices := make(map[string]float64)
		batchPrices := make(map[string]float64)
		for _, sz := range info.SupportedImageSizes {
			stdPrices[sz] = estimateSingleImageCost(info.CanonicalName, sz, "", 0, "concurrent").UnitCostUSD
			batchPrices[sz] = estimateSingleImageCost(info.CanonicalName, sz, "", 0, "vertex_batch").UnitCostUSD
		}
		endpoint := "global (recommended)"
		if info.CanonicalName == "gemini-nano-banana-3" {
			endpoint = "global (required)"
		}
		models = append(models, modelSummary{
			CanonicalName:                info.CanonicalName,
			Default:                      info.CanonicalName == common.DefaultGeminiImageModel,
			Aliases:                      info.Aliases,
			Endpoint:                     endpoint,
			SupportedImageSizes:          info.SupportedImageSizes,
			SupportsCustomDimensions:     info.SupportsCustomDimensions,
			SupportedAspectRatios:        info.SupportedAspectRatios,
			SupportsInteractionsFeatures: info.SupportsInteractionsFeatures,
			SupportedTasks:               info.SupportedTasks,
			SupportedThinkingLevels:      info.SupportedThinkingLevels,
			SupportsSeed:                 !modelsRejectingSeed[info.CanonicalName],
			MaxReferenceImages:           info.MaxReferenceImages,
			EstimatedPriceUSDStandard:    stdPrices,
			EstimatedPriceUSDBatch:       batchPrices,
			Description:                  info.Description,
		})
	}

	payload := map[string]any{
		"default_model":  common.DefaultGeminiImageModel,
		"locked_project": policyConfig.LockedProjectID,
		"active_project": policyConfig.ProjectID,
		"location":       policyConfig.Location,
		"models":         models,
	}
	b, _ := json.MarshalIndent(payload, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}

func getParametersTool() mcp.Tool {
	return mcp.NewTool(
		"get_parameters",
		mcp.WithDescription("Query detailed parameter documentation, defaults, allowed values, and model-specific constraints for Nano Banana image generation and editing."),
		mcp.WithString("model", mcp.Description("Optional. Model ID or alias (defaults to gemini-nano-banana-3) to filter model-specific allowed values and constraints.")),
		mcp.WithString("parameter", mcp.Description("Optional. Specific parameter name to inspect (e.g. 'image_size', 'background', 'aspect_ratio', 'thinking_level', 'task'). Omit to list all parameters.")),
	)
}

func getParametersHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	modelArg, _ := args["model"].(string)
	if strings.TrimSpace(modelArg) == "" {
		modelArg = common.DefaultGeminiImageModel
	}
	info, ok := common.ResolveGeminiImageModel(modelArg, appConfig != nil && appConfig.AllowUnsafeModels)
	if !ok {
		return mcp.NewToolResultError(fmt.Sprintf("unknown model %q; call list_models to see supported models", modelArg)), nil
	}

	paramFilter, _ := args["parameter"].(string)
	paramFilter = strings.ToLower(strings.TrimSpace(paramFilter))

	type paramSpec struct {
		Name          string `json:"name"`
		Type          string `json:"type"`
		Required      bool   `json:"required"`
		Supported     bool   `json:"supported_on_model"`
		Default       any    `json:"default,omitempty"`
		AllowedValues any    `json:"allowed_values,omitempty"`
		Constraints   string `json:"constraints,omitempty"`
		Description   string `json:"description"`
	}

	defaultOutDir := "images"
	maxCost := 1.0
	maxBatch := 20
	defConc := 3
	if policyConfig != nil {
		defaultOutDir = policyConfig.DefaultOutputDir
		maxCost = policyConfig.MaxCostUSD
		maxBatch = policyConfig.MaxBatchCount
		defConc = policyConfig.DefaultConcurrency
	}

	sizeConstraints := "Standard resolution tiers."
	if info.SupportsCustomDimensions {
		sizeConstraints = "Supports presets plus custom WIDTHxHEIGHT (~512x512 to ~2048x2048, aspect ratio 1:8 to 8:1). Mutually exclusive with aspect_ratio."
	}

	allParams := []paramSpec{
		{
			Name:        "prompt",
			Type:        "string",
			Required:    true,
			Supported:   true,
			Constraints: "Required except when task='upscale' with an input image.",
			Description: "Text prompt for image generation or editing.",
		},
		{
			Name:          "model",
			Type:          "string",
			Supported:     true,
			Default:       common.DefaultGeminiImageModel,
			AllowedValues: []string{"gemini-nano-banana-3", "gemini-nano-banana-2.1", "gemini-3.1-flash-image", "gemini-3.1-flash-lite-image", "gemini-3-pro-image"},
			Description:   "Canonical model ID or alias (e.g. 'Nano Banana 3').",
		},
		{
			Name:          "image_size",
			Type:          "string",
			Supported:     len(info.SupportedImageSizes) > 0,
			Default:       "1K",
			AllowedValues: info.SupportedImageSizes,
			Constraints:   sizeConstraints,
			Description:   "Output resolution tier or custom WIDTHxHEIGHT (Nano Banana 3).",
		},
		{
			Name:          "aspect_ratio",
			Type:          "string",
			Supported:     len(info.SupportedAspectRatios) > 0,
			Default:       "1:1",
			AllowedValues: info.SupportedAspectRatios,
			Constraints:   "Omit when using custom WIDTHxHEIGHT image_size.",
			Description:   "Preset output aspect ratio.",
		},
		{
			Name:        "images",
			Type:        "string[]",
			Supported:   true,
			Constraints: fmt.Sprintf("Local file paths or gs:// URIs. Max %d reference images on %s.", maxOrDefault(info.MaxReferenceImages, 14), info.CanonicalName),
			Description: "Input reference images (plus videos/PDFs).",
		},
		{
			Name:          "output_mime_type",
			Type:          "string",
			Supported:     true,
			Default:       "image/png",
			AllowedValues: []string{"image/png", "image/jpeg"},
			Constraints:   "Forced to image/png when background='transparent'.",
			Description:   "Desired output image MIME type.",
		},
		{
			Name:          "background",
			Type:          "string",
			Supported:     info.SupportsInteractionsFeatures,
			Default:       "auto",
			AllowedValues: []string{"auto", "opaque", "transparent"},
			Constraints:   "Nano Banana 3 via Interactions API. 'transparent' outputs RGBA PNG.",
			Description:   "Background transparency mode.",
		},
		{
			Name:          "thinking_level",
			Type:          "string",
			Supported:     len(info.SupportedThinkingLevels) > 0,
			Default:       "medium",
			AllowedValues: info.SupportedThinkingLevels,
			Constraints:   "Supported on Nano Banana 3 and Nano Banana 2.1.",
			Description:   "Internal reasoning depth: minimal (fast), medium (default), high (complex layouts/text).",
		},
		{
			Name:          "grounding",
			Type:          "string[]",
			Supported:     true,
			AllowedValues: []string{"web_search", "image_search"},
			Description:   "Enable Google Search grounding (web_search, image_search, or both).",
		},
		{
			Name:          "task",
			Type:          "string",
			Supported:     len(info.SupportedTasks) > 0,
			AllowedValues: info.SupportedTasks,
			Constraints:   "Nano Banana 3 via Interactions API. 'upscale' upsamples an input image; 'svg_layering' returns layered .svg + preview .png.",
			Description:   "Specialized image task.",
		},
		{
			Name:        "base_image",
			Type:        "string",
			Supported:   info.SupportsInteractionsFeatures,
			Constraints: "Must be paired with mask_image of identical pixel dimensions (Nano Banana 3).",
			Description: "Local path or gs:// URI of opaque base image for binary mask editing.",
		},
		{
			Name:        "mask_image",
			Type:        "string",
			Supported:   info.SupportsInteractionsFeatures,
			Constraints: "Must be lossless .png (white=edit, black=keep) paired with base_image (Nano Banana 3).",
			Description: "Binary PNG mask for local inpainting/editing.",
		},
		{
			Name:        "store_interaction",
			Type:        "boolean",
			Supported:   info.SupportsInteractionsFeatures,
			Default:     false,
			Constraints: "Nano Banana 3 via Interactions API. Retains server-side state for 7 days.",
			Description: "Store interaction server-side and return an Interaction ID for multi-turn editing.",
		},
		{
			Name:        "previous_interaction_id",
			Type:        "string",
			Supported:   info.SupportsInteractionsFeatures,
			Constraints: "Nano Banana 3 via Interactions API. Implies store_interaction=true.",
			Description: "Chain a follow-up edit onto a previous stored Interaction ID.",
		},
		{
			Name:        "output_directory",
			Type:        "string",
			Supported:   true,
			Default:     defaultOutDir,
			Description: "Local directory to save generated images (defaults to ./images; pass temporary path to override).",
		},
		{
			Name:        "gcs_bucket_uri",
			Type:        "string",
			Supported:   true,
			Description: "Optional GCS URI prefix (gs://bucket/prefix/ or bucket/prefix/) to upload images (required for vertex_batch mode unless GENMEDIA_BUCKET is set).",
		},
		{
			Name:        "output_filename",
			Type:        "string",
			Supported:   true,
			Description: "Optional predictable base filename (auto-suffixed _001, _002 in batch mode).",
		},
		{
			Name:        "seed",
			Type:        "integer",
			Supported:   !modelsRejectingSeed[info.CanonicalName],
			Constraints: "Rejected by gemini-nano-banana-3 and gemini-nano-banana-2.1 (HTTP 400). Only supported on Nano Banana 2 / 2 Lite / Pro.",
			Description: "Non-negative integer seed for best-effort reproducibility.",
		},
		{
			Name:        "confirm_over_limit",
			Type:        "boolean",
			Supported:   true,
			Default:     false,
			Constraints: fmt.Sprintf("Required when estimated cost > $%.2f or batch count > %d.", maxCost, maxBatch),
			Description: "Explicit user confirmation flag to proceed when cost or batch size exceeds configured safety limits.",
		},
		{
			Name:          "batch_options",
			Type:          "object (batch_generate)",
			Supported:     true,
			Default:       map[string]any{"mode": "concurrent", "concurrency": defConc},
			AllowedValues: []string{"concurrent", "vertex_batch"},
			Constraints:   fmt.Sprintf("concurrent: fast, standard price, default concurrency=%d. vertex_batch: ~50%% off, async (typically <24h), requires GCS bucket.", defConc),
			Description:   "Batch generation mode and concurrency settings.",
		},
	}

	filtered := allParams
	if paramFilter != "" {
		filtered = nil
		for _, p := range allParams {
			if strings.EqualFold(p.Name, paramFilter) || strings.Contains(strings.ToLower(p.Name), paramFilter) {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			return mcp.NewToolResultError(fmt.Sprintf("parameter %q not found; omit 'parameter' to list all parameters", paramFilter)), nil
		}
	}

	resp := map[string]any{
		"model":      info.CanonicalName,
		"aliases":    info.Aliases,
		"parameters": filtered,
	}
	b, _ := json.MarshalIndent(resp, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}

func maxOrDefault(v, d int) int {
	if v > 0 {
		return v
	}
	return d
}

func estimateCostTool() mcp.Tool {
	return mcp.NewTool(
		"estimate_cost",
		mcp.WithDescription("Estimate Vertex AI generation cost in USD before generating images. Supports both single-image and batch (concurrent or 50%-off vertex_batch) requests."),
		mcp.WithString("model", mcp.DefaultString(common.DefaultGeminiImageModel), mcp.Description("Model ID or alias.")),
		mcp.WithString("image_size", mcp.DefaultString("1K"), mcp.Description("Resolution tier: 512, 1K, 2K, 4K, 8K, or WIDTHxHEIGHT.")),
		mcp.WithString("task", mcp.Description("Optional specialized task ('upscale' or 'svg_layering').")),
		mcp.WithNumber("reference_image_count", mcp.Description("Number of input reference images per generated image (default 0).")),
		mcp.WithNumber("count", mcp.Description("Number of images to generate (default 1).")),
		mcp.WithString("mode", mcp.DefaultString("concurrent"), mcp.Description("Pricing mode: 'concurrent' (standard price) or 'vertex_batch' (50% off).")),
		mcp.WithArray("items", mcp.Description("Optional array of per-image specs (each may have model, image_size, task, images) for heterogeneous batch cost estimation."), mcp.Items(map[string]any{"type": "object"})),
	)
}

func estimateCostHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	defaultModel, _ := args["model"].(string)
	if strings.TrimSpace(defaultModel) == "" {
		defaultModel = common.DefaultGeminiImageModel
	}
	defaultSize, _ := args["image_size"].(string)
	if strings.TrimSpace(defaultSize) == "" {
		defaultSize = "1K"
	}
	defaultTask, _ := args["task"].(string)
	mode, _ := args["mode"].(string)
	if strings.TrimSpace(mode) == "" {
		mode = "concurrent"
	}
	refCount := int(parseFloatArg(args, "reference_image_count", 0))
	count := int(parseFloatArg(args, "count", 1))
	if count < 1 {
		count = 1
	}

	var breakdown []CostItemEstimate
	totalUSD := 0.0
	totalImages := 0

	if rawItems, ok := args["items"].([]interface{}); ok && len(rawItems) > 0 {
		for _, raw := range rawItems {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			itemModel := stringArgOr(m, "model", defaultModel)
			itemSize := stringArgOr(m, "image_size", defaultSize)
			itemTask := stringArgOr(m, "task", defaultTask)
			itemRefs := refCount
			if imgs, ok := m["images"].([]interface{}); ok {
				itemRefs = len(imgs)
			}
			est := estimateSingleImageCost(itemModel, itemSize, itemTask, itemRefs, mode)
			breakdown = append(breakdown, est)
			totalUSD += est.TotalCostUSD
			totalImages++
		}
	} else {
		est := estimateSingleImageCost(defaultModel, defaultSize, defaultTask, refCount, mode)
		est.Count = count
		est.TotalCostUSD = roundUSD(est.UnitCostUSD * float64(count))
		breakdown = append(breakdown, est)
		totalUSD = est.TotalCostUSD
		totalImages = count
	}

	totalUSD = roundUSD(totalUSD)
	maxCost := 1.0
	maxBatch := 20
	if policyConfig != nil {
		maxCost = policyConfig.MaxCostUSD
		maxBatch = policyConfig.MaxBatchCount
	}

	result := map[string]any{
		"mode":                       mode,
		"total_images":               totalImages,
		"estimated_total_usd":        totalUSD,
		"max_cost_usd_limit":         maxCost,
		"max_batch_count_limit":      maxBatch,
		"exceeds_limit":              (maxCost > 0 && totalUSD > maxCost) || totalImages > maxBatch,
		"requires_user_confirmation": (maxCost > 0 && totalUSD > maxCost) || totalImages > maxBatch,
		"breakdown":                  breakdown,
		"note":                       "Estimates are based on published Vertex AI Nano Banana image output token pricing ($30/1M standard, $15/1M batch). Actual GCP billing may vary slightly with prompt text/thinking tokens and has reporting latency.",
	}
	b, _ := json.MarshalIndent(result, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}

func parseFloatArg(args map[string]any, key string, fallback float64) float64 {
	if v, ok := args[key]; ok && v != nil {
		switch n := v.(type) {
		case float64:
			return n
		case int:
			return float64(n)
		}
	}
	return fallback
}

func stringArgOr(args map[string]any, key, fallback string) string {
	if s, ok := args[key].(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return fallback
}
