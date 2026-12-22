package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
	"github.com/mark3labs/mcp-go/mcp"
)

func TestListModelsAndGetParameters(t *testing.T) {
	policyConfig = &PolicyConfig{
		LockedProjectID:    "example-credit-proj",
		ProjectID:          "example-credit-proj",
		Location:           "global",
		MaxCostUSD:         1.0,
		MaxBatchCount:      20,
		DefaultConcurrency: 3,
		DefaultOutputDir:   "images",
	}

	res, err := listModelsHandler(context.Background(), mcp.CallToolRequest{})
	if err != nil || res.IsError {
		t.Fatalf("list_models failed: err=%v, res=%+v", err, res)
	}
	txt := res.Content[0].(mcp.TextContent).Text
	if !strings.Contains(txt, "gemini-nano-banana-3") || !strings.Contains(txt, "gemini-nano-banana-2.1") {
		t.Fatalf("expected Nano Banana 3 and 2.1 in list_models output: %s", txt)
	}

	paramReq := mcp.CallToolRequest{}
	paramReq.Params.Arguments = map[string]any{
		"model":     "Nano Banana 3",
		"parameter": "background",
	}
	pRes, err := getParametersHandler(context.Background(), paramReq)
	if err != nil || pRes.IsError {
		t.Fatalf("get_parameters failed: err=%v, res=%+v", err, pRes)
	}
	pTxt := pRes.Content[0].(mcp.TextContent).Text
	if !strings.Contains(pTxt, "transparent") || !strings.Contains(pTxt, `"supported_on_model": true`) {
		t.Fatalf("expected transparent background supported on NB3: %s", pTxt)
	}
}

func TestStrictValidationRejectsUnsupportedParams(t *testing.T) {
	cfg := &common.Config{}

	cases := []struct {
		name    string
		args    map[string]any
		wantErr string
	}{
		{
			name:    "NB3 rejects 9:21 aspect ratio",
			args:    map[string]any{"prompt": "cat", "model": "gemini-nano-banana-3", "aspect_ratio": "9:21"},
			wantErr: "aspect_ratio",
		},
		{
			name:    "NB2.1 rejects 8K size",
			args:    map[string]any{"prompt": "cat", "model": "gemini-nano-banana-2.1", "image_size": "8K"},
			wantErr: "image_size",
		},
		{
			name:    "NB3 rejects seed",
			args:    map[string]any{"prompt": "cat", "model": "gemini-nano-banana-3", "seed": float64(42)},
			wantErr: "seed",
		},
		{
			name:    "NB3 rejects custom size + aspect_ratio together",
			args:    map[string]any{"prompt": "cat", "model": "gemini-nano-banana-3", "image_size": "1024x768", "aspect_ratio": "4:3"},
			wantErr: "mutually exclusive",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := StrictValidateGeminiImageArgs(tc.args, cfg)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestEstimateCostAndExecutionGuard(t *testing.T) {
	policyConfig = &PolicyConfig{
		LockedProjectID: "example-proj",
		ProjectID:       "example-proj",
		Location:        "global",
		MaxCostUSD:      1.0,
		MaxBatchCount:   20,
		StateDir:        t.TempDir(),
	}

	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{
		"model":      "gemini-nano-banana-3",
		"image_size": "8K",
		"count":      float64(4),
		"mode":       "concurrent",
	}
	res, err := estimateCostHandler(context.Background(), req)
	if err != nil || res.IsError {
		t.Fatalf("estimate_cost failed: err=%v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if parsed["exceeds_limit"] != true {
		t.Fatalf("4x 8K standard (~$1.36) should exceed $1.00 limit: %+v", parsed)
	}

	// Same 4x 8K in vertex_batch (50% off, ~$0.68) should be under $1.00.
	req.Params.Arguments.(map[string]any)["mode"] = "vertex_batch"
	resBatch, _ := estimateCostHandler(context.Background(), req)
	var parsedBatch map[string]any
	_ = json.Unmarshal([]byte(resBatch.Content[0].(mcp.TextContent).Text), &parsedBatch)
	if parsedBatch["exceeds_limit"] != false {
		t.Fatalf("4x 8K vertex_batch (~$0.68) should be within $1.00 limit: %+v", parsedBatch)
	}

	// Guard blocks over-limit unless confirm_over_limit=true.
	if err := policyConfig.ValidateExecutionGuard(1.36, 4, false); err == nil {
		t.Fatal("expected guard to block $1.36 > $1.00")
	}
	if err := policyConfig.ValidateExecutionGuard(1.36, 4, true); err != nil {
		t.Fatalf("expected guard to allow with confirm_over_limit=true, got %v", err)
	}

	// Guard blocks project lock mismatch.
	badPolicy := &PolicyConfig{LockedProjectID: "example-proj", ProjectID: "other-paid-proj", MaxCostUSD: 1.0, MaxBatchCount: 20}
	if err := badPolicy.ValidateExecutionGuard(0.03, 1, false); err == nil || !strings.Contains(err.Error(), "project lock violation") {
		t.Fatalf("expected project lock violation error, got %v", err)
	}
}
