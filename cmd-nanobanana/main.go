// Copyright 2025 Google LLC
// Extended for vertex-image-mcp (Apache 2.0)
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

// Package main implements the vertex-image-mcp server extending Google's official
// mcp-nanobanana-go with parameter discovery, strict validation, concurrent &
// Vertex Batch generation, and strict project-locked cost protection.

package main

import (
	"context"
	"flag"
	"log"

	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/genai"
)

var (
	policyConfig *PolicyConfig
	appConfig    *common.Config
	genAIClient  *genai.Client
	transport    string
	port         int
)

const (
	serviceName = "vertex-image-mcp"
)

var version = "0.1.0"

func init() {
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	flag.StringVar(&transport, "t", "stdio", "Transport type (stdio, sse, or http)")
	flag.StringVar(&transport, "transport", "stdio", "Transport type (stdio, sse, or http)")
	flag.IntVar(&port, "p", 0, "Port for SSE/HTTP server (defaults to PORT env var or 8080/8081)")
	flag.IntVar(&port, "port", 0, "Port for SSE/HTTP server (defaults to PORT env var or 8080/8081)")
}

func imageToolOptions(extraDesc string) []mcp.ToolOption {
	opts := common.GeminiImageToolOptions(true)
	if extraDesc != "" {
		opts = append(opts, mcp.WithDescription(extraDesc))
	}
	opts = append(opts,
		mcp.WithBoolean("confirm_over_limit", mcp.Description("Optional. Set true ONLY after explicit user confirmation if estimated cost exceeds max_cost_usd ($1 default).")),
		mcp.WithBoolean("return_inline", mcp.Description("Optional. Set true to return base64 image data inline instead of saving to the default ./images directory.")),
	)
	return opts
}

func main() {
	flag.Parse()

	policyConfig, appConfig = loadPolicyAndConfig()

	tp, err := common.InitTracerProvider(serviceName, version)
	if err != nil {
		log.Printf("Warning: failed to initialize tracer provider: %v", err)
	} else if tp != nil {
		defer func() {
			_ = tp.Shutdown(context.Background())
		}()
	}

	if policyConfig.ProjectID != "" {
		if _, err := ensureGenAIClient(context.Background()); err != nil {
			log.Printf("Warning: Deferring Vertex AI client initialization to runtime: %v", err)
		} else {
			log.Printf("Vertex AI client initialized for project %q (location: %q).", appConfig.ProjectID, appConfig.Location)
		}
	} else {
		log.Printf("No GOOGLE_CLOUD_PROJECT / VERTEX_LOCKED_PROJECT_ID set yet; read-only tools (list_models, get_parameters, estimate_cost, get_credit_balance) are active, generation tools will require project configuration.")
	}

	s := server.NewMCPServer(
		"vertex-image-mcp",
		version,
		server.WithResourceCapabilities(true, true),
		server.WithInstructions(
			"Vertex AI Nano Banana image generation MCP server (strictly Vertex AI ADC, never API-key fallback). "+
				"Workflow rules: "+
				"(1) Call get_model_info before guessing model-specific resolutions, aspect ratios, background, or task support. "+
				"(2) Call check_cost_and_billing before generating 4K/8K images or batches. "+
				"(3) Use generate_image for single generation/editing (saves to ./images by default), batch_generate with mode='concurrent' (default concurrency=3) for fast batches, or mode='vertex_batch' (~50% off, requires GCS bucket) for large async batches. "+
				"(4) If blocked by the $1.00/task or batch-count safety cap, show the estimated cost to the user and only pass confirm_over_limit=true after explicit user approval.",
		),
	)

	// Upstream resource: machine-readable capability matrix.
	s.AddResource(mcp.NewResource(
		"nanobanana://models",
		"Supported Gemini Image (Nano Banana) Models",
		mcp.WithResourceDescription("A machine-readable capability matrix of supported Gemini Image (Nano Banana) models, aliases, aspect ratios, and image sizes."),
		mcp.WithMIMEType("application/json"),
	), func(ctx context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		return common.MarshalModelsResource("nanobanana://models", common.SupportedGeminiImageModels)
	})

	// 1. Model & parameter discovery (merged: list_models + get_parameters)
	s.AddTool(getModelInfoTool(), getModelInfoHandler)

	// 2. Unified single-image generation & editing (all native Nano Banana parameters preserved)
	genHandler := func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return nanobananaGenerateContentHandler(genAIClient, ctx, request)
	}
	s.AddTool(mcp.NewTool("generate_image", imageToolOptions("Generate or edit images using Vertex AI Nano Banana models (defaults to gemini-nano-banana-3). Supports text-to-image, reference-image editing (up to 14 images), binary PNG mask inpainting (base_image + mask_image), upscaling (task='upscale'), layered SVG (task='svg_layering'), transparent RGBA PNGs (background='transparent'), thinking_level, Google Search grounding, and stateful multi-turn editing (previous_interaction_id). Saves to ./images by default.")...), genHandler)

	// 3. Batch generation & status (concurrent default=3 + official 50%-off Vertex Batch)
	s.AddTool(batchGenerateTool(), batchGenerateHandler)
	s.AddTool(getBatchStatusTool(), getBatchStatusHandler)

	// 4. Cost estimation & billing/credit check (merged: estimate_cost + get_credit_balance)
	s.AddTool(checkCostAndBillingTool(), checkCostAndBillingHandler)

	// 5. GCS bucket management (list, usage, delete, cleanup with dry-run safety)
	s.AddTool(manageGCSBucketTool(), manageGCSBucketHandler)

	if err := common.ServeMCP(s, common.ServeOptions{
		ServiceName: serviceName,
		Version:     version,
		Transport:   transport,
		Port:        port,
	}); err != nil {
		log.Fatalf("%v", err)
	}
}
