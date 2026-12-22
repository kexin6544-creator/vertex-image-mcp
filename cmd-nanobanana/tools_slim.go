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
	"strings"

	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
	"github.com/mark3labs/mcp-go/mcp"
)

func getModelInfoTool() mcp.Tool {
	return mcp.NewTool(
		"get_model_info",
		mcp.WithDescription("Query available Nano Banana models, pricing, and detailed parameter specifications (defaults, allowed values, and model-specific constraints). Omit 'model' to list all models; provide 'model' and/or 'parameter' to inspect parameter specs."),
		mcp.WithString("model", mcp.Description("Optional. Model ID or alias (e.g. 'gemini-nano-banana-3', 'Nano Banana 3'). Omit to list all supported models.")),
		mcp.WithString("parameter", mcp.Description("Optional. Specific parameter name to inspect (e.g. 'image_size', 'background', 'aspect_ratio', 'thinking_level', 'task').")),
	)
}

func getModelInfoHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	modelArg := strings.TrimSpace(stringArgOr(args, "model", ""))
	paramArg := strings.TrimSpace(stringArgOr(args, "parameter", ""))

	if modelArg == "" && paramArg == "" {
		return listModelsHandler(ctx, request)
	}
	return getParametersHandler(ctx, request)
}

func checkCostAndBillingTool() mcp.Tool {
	return mcp.NewTool(
		"check_cost_and_billing",
		mcp.WithDescription("Estimate Vertex AI generation cost (standard concurrent vs 50%-off vertex_batch) AND/OR inspect locked project billing status, ADC auth status, and local tracked spend."),
		mcp.WithString("action", mcp.DefaultString("both"), mcp.Description("What to check: 'estimate' (cost estimate only), 'billing' (project/billing/credit status only), or 'both' (default).")),
		mcp.WithString("model", mcp.DefaultString(common.DefaultGeminiImageModel), mcp.Description("Model ID or alias for cost estimation.")),
		mcp.WithString("image_size", mcp.DefaultString("1K"), mcp.Description("Resolution tier: 512, 1K, 2K, 4K, 8K, or WIDTHxHEIGHT.")),
		mcp.WithString("task", mcp.Description("Optional specialized task ('upscale' or 'svg_layering').")),
		mcp.WithNumber("reference_image_count", mcp.Description("Number of input reference images per generated image (default 0).")),
		mcp.WithNumber("count", mcp.Description("Number of images to generate (default 1).")),
		mcp.WithString("mode", mcp.DefaultString("concurrent"), mcp.Description("Pricing mode: 'concurrent' (standard price) or 'vertex_batch' (50% off).")),
		mcp.WithArray("items", mcp.Description("Optional array of per-image specs for heterogeneous batch cost estimation."), mcp.Items(map[string]any{"type": "object"})),
	)
}

func checkCostAndBillingHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	action := strings.ToLower(strings.TrimSpace(stringArgOr(args, "action", "both")))

	switch action {
	case "estimate":
		return estimateCostHandler(ctx, request)
	case "billing":
		return getCreditBalanceHandler(ctx, request)
	default:
		costRes, err := estimateCostHandler(ctx, request)
		if err != nil {
			return nil, err
		}
		billRes, err := getCreditBalanceHandler(ctx, request)
		if err != nil {
			return nil, err
		}
		var costObj, billObj any
		if len(costRes.Content) > 0 {
			if tc, ok := costRes.Content[0].(mcp.TextContent); ok {
				_ = json.Unmarshal([]byte(tc.Text), &costObj)
			}
		}
		if len(billRes.Content) > 0 {
			if tc, ok := billRes.Content[0].(mcp.TextContent); ok {
				_ = json.Unmarshal([]byte(tc.Text), &billObj)
			}
		}
		combined := map[string]any{
			"cost_estimate":  costObj,
			"billing_status": billObj,
		}
		b, _ := json.MarshalIndent(combined, "", "  ")
		return mcp.NewToolResultText(string(b)), nil
	}
}
