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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
	"github.com/mark3labs/mcp-go/mcp"
	"google.golang.org/genai"
)

type batchItemRecord struct {
	Index            int      `json:"index"`
	Prompt           string   `json:"prompt"`
	Model            string   `json:"model"`
	ImageSize        string   `json:"image_size"`
	AspectRatio      string   `json:"aspect_ratio,omitempty"`
	Status           string   `json:"status"`
	SavedFiles       []string `json:"saved_files,omitempty"`
	InteractionID    string   `json:"interaction_id,omitempty"`
	EstimatedCostUSD float64  `json:"estimated_cost_usd"`
	Error            string   `json:"error,omitempty"`
}

type batchJobRecord struct {
	BatchID           string            `json:"batch_id"`
	Mode              string            `json:"mode"` // "concurrent" or "vertex_batch"
	ProjectID         string            `json:"project_id"`
	Location          string            `json:"location"`
	Model             string            `json:"model,omitempty"`
	Status            string            `json:"status"`
	Concurrency       int               `json:"concurrency,omitempty"`
	TotalItems        int               `json:"total_items"`
	Succeeded         int               `json:"succeeded"`
	Failed            int               `json:"failed"`
	EstimatedTotalUSD float64           `json:"estimated_total_usd"`
	OutputDirectory   string            `json:"output_directory,omitempty"`
	OutputFilename    string            `json:"output_filename,omitempty"`
	DownloadedFiles   []string          `json:"downloaded_files,omitempty"`
	VertexJobName     string            `json:"vertex_job_name,omitempty"`
	InputGCSURI       string            `json:"input_gcs_uri,omitempty"`
	OutputGCSURI      string            `json:"output_gcs_uri,omitempty"`
	CreatedAt         string            `json:"created_at"`
	UpdatedAt         string            `json:"updated_at"`
	Items             []batchItemRecord `json:"items,omitempty"`
}

func saveBatchRecord(stateDir string, rec *batchJobRecord) {
	dir := filepath.Join(stateDir, "batches")
	_ = os.MkdirAll(dir, 0755)
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, rec.BatchID+".json"), b, 0600)
}

func loadBatchRecord(stateDir, batchID string) (*batchJobRecord, error) {
	p := filepath.Join(stateDir, "batches", batchID+".json")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var rec batchJobRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func batchGenerateTool() mcp.Tool {
	return mcp.NewTool(
		"batch_generate",
		mcp.WithDescription("Batch generate multiple images with Nano Banana models. Supports two modes: (1) 'concurrent' (default, fast, standard price, default concurrency=3), and (2) 'vertex_batch' (official Vertex AI Batch Prediction, ~50% off, async typically <24h; uses gcs_bucket_uri / GENMEDIA_BUCKET or auto-creates gs://vertex-image-mcp-<project-id>/). Supports either repeating one prompt `count` times OR providing an `items` array with per-image prompts, reference images, and parameters. Enforces cost estimation and safety caps before execution."),
		mcp.WithString("mode", mcp.DefaultString("concurrent"), mcp.Description("Batch execution mode: 'concurrent' (default, fast, standard pricing) or 'vertex_batch' (official Vertex AI Batch API, ~50% off, requires GCS bucket).")),
		mcp.WithNumber("concurrency", mcp.Description("Max parallel requests in 'concurrent' mode (default 3, range 1-10).")),
		mcp.WithString("prompt", mcp.Description("Shared prompt when generating `count` variations (or fallback prompt for `items`).")),
		mcp.WithNumber("count", mcp.Description("Number of images to generate from `prompt` (used when `items` is omitted).")),
		mcp.WithArray("items", mcp.Description("Optional array of per-image parameter objects. Each object can specify its own prompt, model, aspect_ratio, image_size, images, output_mime_type, background, thinking_level, grounding, task, base_image, mask_image, output_filename."), mcp.Items(map[string]any{"type": "object"})),
		mcp.WithString("model", mcp.DefaultString(common.DefaultGeminiImageModel), mcp.Description("Default model ID or alias for all items (can be overridden per item).")),
		mcp.WithString("aspect_ratio", mcp.Description("Default aspect ratio for all items.")),
		mcp.WithString("image_size", mcp.Description("Default resolution tier ('1K', '2K', '4K', '8K', or 'WIDTHxHEIGHT') for all items.")),
		mcp.WithArray("images", mcp.Description("Default reference image paths or gs:// URIs for all items."), mcp.Items(map[string]any{"type": "string"})),
		mcp.WithString("output_mime_type", mcp.Description("Default output MIME type: 'image/png' or 'image/jpeg'.")),
		mcp.WithString("background", mcp.Description("Default background mode (Nano Banana 3): 'auto', 'opaque', or 'transparent'.")),
		mcp.WithString("thinking_level", mcp.Description("Default thinking level: 'minimal', 'medium', or 'high'.")),
		mcp.WithArray("grounding", mcp.Description("Default Google Search grounding: ['web_search'], ['image_search'], or both."), mcp.Items(map[string]any{"type": "string"})),
		mcp.WithString("task", mcp.Description("Default specialized task (Nano Banana 3): 'upscale' or 'svg_layering'.")),
		mcp.WithString("output_directory", mcp.Description("Local directory to save generated images (defaults to ./images).")),
		mcp.WithString("gcs_bucket_uri", mcp.Description("GCS URI prefix (required for vertex_batch unless GENMEDIA_BUCKET is set; optional in concurrent mode).")),
		mcp.WithString("output_filename", mcp.Description("Optional base filename prefix (auto-numbered _001, _002, ...).")),
		mcp.WithBoolean("confirm_over_limit", mcp.Description("Set true ONLY after explicit user confirmation when estimated cost exceeds max_cost_usd ($1 default) or count exceeds max_batch_count.")),
	)
}

func getBatchStatusTool() mcp.Tool {
	return mcp.NewTool(
		"get_batch_status",
		mcp.WithDescription("Query the status, progress, saved files, or Vertex AI Batch Job state for a batch created by batch_generate. When a vertex_batch job succeeds, automatically extracts and downloads generated images from GCS JSONL into output_directory (or download_to)."),
		mcp.WithString("batch_id", mcp.Required(), mcp.Description("The batch_id returned by batch_generate, or a full Vertex AI batch job resource name (projects/.../locations/.../batchPredictionJobs/...).")),
		mcp.WithBoolean("download", mcp.Description("Optional (vertex_batch only). Automatically download and extract generated images from GCS when job state is JOB_STATE_SUCCEEDED (default true).")),
		mcp.WithString("download_to", mcp.Description("Optional (vertex_batch only). Override local directory to save extracted images (defaults to the output_directory passed to batch_generate, or ./images).")),
	)
}

func batchGenerateHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	mode := strings.ToLower(strings.TrimSpace(stringArgOr(args, "mode", "concurrent")))
	if mode == "batch" {
		mode = "vertex_batch"
	}
	if mode != "concurrent" && mode != "vertex_batch" {
		return mcp.NewToolResultError(fmt.Sprintf("unsupported batch mode %q: must be 'concurrent' or 'vertex_batch'", mode)), nil
	}

	confirmOverLimit, _ := args["confirm_over_limit"].(bool)
	concurrency := clampInt(int(parseFloatArg(args, "concurrency", float64(policyConfig.DefaultConcurrency))), 1, 10)

	// Build per-item argument maps.
	itemArgsList, err := expandBatchItems(args)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	// Strict upfront validation + cost estimation across all items BEFORE any API call.
	parsedItems := make([]common.GeminiImageRequest, len(itemArgsList))
	totalEstUSD := 0.0
	itemEstimates := make([]float64, len(itemArgsList))
	for i, itemArgs := range itemArgsList {
		req, err := StrictValidateGeminiImageArgs(itemArgs, appConfig)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("item #%d validation failed: %v", i+1, err)), nil
		}
		if mode == "vertex_batch" && req.UseInteractions() {
			return mcp.NewToolResultError(fmt.Sprintf(
				"item #%d uses Interactions API features (background/task/mask/multi-turn), which are not supported in official vertex_batch JSONL mode. Use mode='concurrent' instead.",
				i+1,
			)), nil
		}
		parsedItems[i] = req
		est := estimateSingleImageCost(req.Model, req.ImageSize, req.Task, len(req.Images), mode)
		itemEstimates[i] = est.UnitCostUSD
		totalEstUSD += est.UnitCostUSD
	}
	totalEstUSD = roundUSD(totalEstUSD)

	// Enforce project lock + cost limit + batch count limit.
	if err := policyConfig.ValidateExecutionGuard(totalEstUSD, len(parsedItems), confirmOverLimit); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	// Ensure GenAI client is ready.
	client, err := ensureGenAIClient(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to initialize Vertex AI client: %v", err)), nil
	}

	batchID := fmt.Sprintf("batch_%s", time.Now().Format("20060102_150405"))
	outputDir := resolveDefaultOutputDir(args)
	gcsBucketURI := resolveGCSBucket(args)

	if mode == "vertex_batch" {
		basePrefix := strings.TrimSpace(common.ResolveOutputFilename(args))
		if basePrefix != "" {
			basePrefix = strings.TrimSuffix(basePrefix, filepath.Ext(basePrefix))
		}
		return runVertexBatch(ctx, client, batchID, parsedItems, itemEstimates, totalEstUSD, gcsBucketURI, outputDir, basePrefix)
	}

	return runConcurrentBatch(ctx, client, batchID, concurrency, itemArgsList, parsedItems, itemEstimates, totalEstUSD, outputDir, gcsBucketURI)
}

func expandBatchItems(args map[string]any) ([]map[string]any, error) {
	sharedKeys := []string{
		"prompt", "model", "aspect_ratio", "image_size", "images",
		"output_mime_type", "background", "thinking_level", "grounding",
		"task", "base_image", "mask_image", "output_directory", "gcs_bucket_uri",
	}

	if rawItems, ok := args["items"].([]interface{}); ok && len(rawItems) > 0 {
		out := make([]map[string]any, 0, len(rawItems))
		for i, raw := range rawItems {
			itemMap, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("items[%d] must be an object", i)
			}
			merged := make(map[string]any)
			for _, k := range sharedKeys {
				if v, exists := args[k]; exists && v != nil {
					merged[k] = v
				}
			}
			for k, v := range itemMap {
				merged[k] = v
			}
			out = append(out, merged)
		}
		return out, nil
	}

	count := int(parseFloatArg(args, "count", 0))
	if count < 1 {
		return nil, fmt.Errorf("batch_generate requires either 'items' (non-empty array) or 'prompt' + 'count' (>= 1)")
	}
	out := make([]map[string]any, count)
	for i := 0; i < count; i++ {
		item := make(map[string]any)
		for _, k := range sharedKeys {
			if v, exists := args[k]; exists && v != nil {
				item[k] = v
			}
		}
		out[i] = item
	}
	return out, nil
}

func runConcurrentBatch(
	ctx context.Context,
	client *genai.Client,
	batchID string,
	concurrency int,
	itemArgsList []map[string]any,
	parsedItems []common.GeminiImageRequest,
	itemEstimates []float64,
	totalEstUSD float64,
	defaultOutputDir string,
	defaultGCSURI string,
) (*mcp.CallToolResult, error) {
	rec := &batchJobRecord{
		BatchID:           batchID,
		Mode:              "concurrent",
		ProjectID:         policyConfig.ProjectID,
		Location:          policyConfig.Location,
		Status:            "running",
		Concurrency:       concurrency,
		TotalItems:        len(parsedItems),
		EstimatedTotalUSD: totalEstUSD,
		OutputDirectory:   defaultOutputDir,
		CreatedAt:         time.Now().UTC().Format(time.RFC3339),
		Items:             make([]batchItemRecord, len(parsedItems)),
	}
	for i, req := range parsedItems {
		rec.Items[i] = batchItemRecord{
			Index:            i + 1,
			Prompt:           req.Prompt,
			Model:            req.Model,
			ImageSize:        req.ImageSize,
			AspectRatio:      req.AspectRatio,
			Status:           "pending",
			EstimatedCostUSD: itemEstimates[i],
		}
	}
	saveBatchRecord(policyConfig.StateDir, rec)

	basePrefix := strings.TrimSpace(common.ResolveOutputFilename(itemArgsList[0]))
	if basePrefix != "" {
		basePrefix = strings.TrimSuffix(basePrefix, filepath.Ext(basePrefix))
	} else {
		basePrefix = batchID
	}

	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex

	for i := range parsedItems {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			itemArgs := itemArgsList[idx]
			req := parsedItems[idx]

			itemOutDir := common.ResolveOutputDirectory(itemArgs, "output_local_dir", "local_path")
			if itemOutDir == "" {
				itemOutDir = defaultOutputDir
			}
			itemGCS := common.ResolveGCSBucketURI(itemArgs, "bucket", "output_gcs_bucket")
			if itemGCS == "" {
				itemGCS = defaultGCSURI
			}

			// Assign auto-numbered filename unless the item explicitly set its own output_filename.
			if strings.TrimSpace(common.ResolveOutputFilename(itemArgs)) == "" {
				itemArgs["output_filename"] = fmt.Sprintf("%s_%03d.png", basePrefix, idx+1)
			}

			saved, interactionID, execErr := executeSingleGeminiImage(ctx, client, req, itemArgs, itemOutDir, itemGCS)

			mu.Lock()
			if execErr != nil {
				rec.Items[idx].Status = "failed"
				rec.Items[idx].Error = execErr.Error()
				rec.Failed++
			} else {
				rec.Items[idx].Status = "succeeded"
				rec.Items[idx].SavedFiles = saved
				rec.Items[idx].InteractionID = interactionID
				rec.Succeeded++
				recordEstimatedSpend(policyConfig.StateDir, policyConfig.ProjectID, itemEstimates[idx], maxOrDefault(len(saved), 1))
			}
			saveBatchRecord(policyConfig.StateDir, rec)
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	if rec.Failed == 0 {
		rec.Status = "completed"
	} else if rec.Succeeded == 0 {
		rec.Status = "failed"
	} else {
		rec.Status = "completed_with_errors"
	}
	saveBatchRecord(policyConfig.StateDir, rec)

	b, _ := json.MarshalIndent(rec, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}

func runVertexBatch(
	ctx context.Context,
	client *genai.Client,
	batchID string,
	parsedItems []common.GeminiImageRequest,
	itemEstimates []float64,
	totalEstUSD float64,
	gcsBucketURI string,
	outputDir string,
	outputFilename string,
) (*mcp.CallToolResult, error) {
	resolvedBucketURI, err := ensureVertexBatchBucket(ctx, policyConfig.ProjectID, gcsBucketURI)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	gcsBucketURI = resolvedBucketURI

	// Vertex AI Batch Prediction runs one model per job; verify all items share a single model.
	model := parsedItems[0].Model
	for i, item := range parsedItems {
		if item.Model != model {
			return mcp.NewToolResultError(fmt.Sprintf(
				"vertex_batch requires all items in one job to use the same model (item #1=%q, item #%d=%q). Use mode='concurrent' for mixed models.",
				model, i+1, item.Model,
			)), nil
		}
	}

	// Build JSONL payload.
	var buf bytes.Buffer
	for i, item := range parsedItems {
		parts := []map[string]any{
			{"text": item.Prompt},
		}
		for _, imgPath := range item.Images {
			mime := inferMimeType(imgPath)
			if strings.HasPrefix(imgPath, "gs://") {
				parts = append(parts, map[string]any{
					"fileData": map[string]any{
						"fileUri":  imgPath,
						"mimeType": mime,
					},
				})
			} else {
				data, err := common.ReadLocalInputFile(imgPath, common.DefaultMaxInlineInputBytes)
				if err != nil {
					return mcp.NewToolResultError(fmt.Sprintf("item #%d failed to read local image %q: %v", i+1, imgPath, err)), nil
				}
				parts = append(parts, map[string]any{
					"inlineData": map[string]any{
						"mimeType": mime,
						"data":     base64.StdEncoding.EncodeToString(data),
					},
				})
			}
		}

		imgCfg := map[string]any{}
		if item.AspectRatio != "" {
			imgCfg["aspectRatio"] = item.AspectRatio
		}
		if item.ImageSize != "" {
			imgCfg["imageSize"] = item.ImageSize
		}
		if item.OutputMIMEType != "" {
			imgCfg["outputMimeType"] = item.OutputMIMEType
		}

		genCfg := map[string]any{
			"responseModalities": []string{"IMAGE", "TEXT"},
			"imageConfig":        imgCfg,
		}
		if item.ThinkingLevel != "" {
			genCfg["thinkingConfig"] = map[string]any{
				"thinkingLevel": strings.ToUpper(item.ThinkingLevel),
			}
		}

		lineObj := map[string]any{
			"request": map[string]any{
				"contents": []map[string]any{
					{"role": "user", "parts": parts},
				},
				"generationConfig": genCfg,
			},
		}
		lineBytes, err := json.Marshal(lineObj)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("failed to marshal batch item #%d: %v", i+1, err)), nil
		}
		buf.Write(lineBytes)
		buf.WriteByte('\n')
	}

	bucketName, prefix := common.ParseGCSBucketAndPrefix(gcsBucketURI)
	inputObj := fmt.Sprintf("%s%s/input.jsonl", prefix, batchID)
	outputPrefix := fmt.Sprintf("gs://%s/%s%s/output/", bucketName, prefix, batchID)
	inputURI := fmt.Sprintf("gs://%s/%s", bucketName, inputObj)

	if err := common.UploadToGCS(ctx, bucketName, inputObj, "application/jsonl", buf.Bytes()); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to upload batch JSONL to %s: %v", inputURI, err)), nil
	}

	log.Printf("Submitting Vertex AI Batch Job %s for model %s (%d items) -> %s", batchID, model, len(parsedItems), outputPrefix)
	job, err := client.Batches.Create(
		ctx,
		model,
		&genai.BatchJobSource{
			Format: "jsonl",
			GCSURI: []string{inputURI},
		},
		&genai.CreateBatchJobConfig{
			DisplayName: batchID,
			Dest: &genai.BatchJobDestination{
				Format: "jsonl",
				GCSURI: outputPrefix,
			},
		},
	)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to submit Vertex AI batch job: %v", err)), nil
	}

	rec := &batchJobRecord{
		BatchID:           batchID,
		Mode:              "vertex_batch",
		ProjectID:         policyConfig.ProjectID,
		Location:          policyConfig.Location,
		Model:             model,
		Status:            string(job.State),
		TotalItems:        len(parsedItems),
		EstimatedTotalUSD: totalEstUSD,
		OutputDirectory:   outputDir,
		OutputFilename:    outputFilename,
		VertexJobName:     job.Name,
		InputGCSURI:       inputURI,
		OutputGCSURI:      outputPrefix,
		CreatedAt:         time.Now().UTC().Format(time.RFC3339),
	}
	saveBatchRecord(policyConfig.StateDir, rec)
	recordEstimatedSpend(policyConfig.StateDir, policyConfig.ProjectID, totalEstUSD, len(parsedItems))

	b, _ := json.MarshalIndent(rec, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}

func getBatchStatusHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	batchID := strings.TrimSpace(stringArgOr(args, "batch_id", ""))
	if batchID == "" {
		return mcp.NewToolResultError("batch_id is required"), nil
	}

	download := true
	if rawDL, present := args["download"]; present {
		if b, ok := rawDL.(bool); ok {
			download = b
		}
	}
	downloadTo := strings.TrimSpace(stringArgOr(args, "download_to", ""))

	// Direct Vertex AI resource name lookup.
	if strings.HasPrefix(batchID, "projects/") {
		return fetchVertexBatchStatus(ctx, batchID, nil, download, downloadTo)
	}

	rec, err := loadBatchRecord(policyConfig.StateDir, batchID)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("batch_id %q not found in %s: %v", batchID, filepath.Join(policyConfig.StateDir, "batches"), err)), nil
	}

	if rec.Mode == "vertex_batch" && rec.VertexJobName != "" {
		return fetchVertexBatchStatus(ctx, rec.VertexJobName, rec, download, downloadTo)
	}

	b, _ := json.MarshalIndent(rec, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}

func fetchVertexBatchStatus(ctx context.Context, jobName string, rec *batchJobRecord, download bool, downloadTo string) (*mcp.CallToolResult, error) {
	if err := policyConfig.ValidateProjectLock(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	client, err := ensureGenAIClient(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to initialize Vertex AI client: %v", err)), nil
	}
	job, err := client.Batches.Get(ctx, jobName, nil)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to get Vertex AI batch job %q: %v", jobName, err)), nil
	}

	if rec != nil {
		rec.Status = string(job.State)
		saveBatchRecord(policyConfig.StateDir, rec)
	}

	resp := map[string]any{
		"vertex_job_name": job.Name,
		"display_name":    job.DisplayName,
		"model":           job.Model,
		"state":           string(job.State),
		"create_time":     job.CreateTime,
		"start_time":      job.StartTime,
		"end_time":        job.EndTime,
		"update_time":     job.UpdateTime,
		"error":           job.Error,
		"dest":            job.Dest,
	}
	if rec != nil {
		resp["batch_id"] = rec.BatchID
		resp["estimated_total_usd"] = rec.EstimatedTotalUSD
		resp["total_items"] = rec.TotalItems
		resp["output_directory"] = rec.OutputDirectory
	}

	// Automatically extract & download generated images from GCS JSONL once succeeded.
	if download && string(job.State) == "JOB_STATE_SUCCEEDED" {
		outGCS := ""
		if job.Dest != nil && job.Dest.GCSURI != "" {
			outGCS = job.Dest.GCSURI
		} else if rec != nil {
			outGCS = rec.OutputGCSURI
		}
		targetDir := downloadTo
		if targetDir == "" && rec != nil && rec.OutputDirectory != "" {
			targetDir = rec.OutputDirectory
		}
		if targetDir == "" {
			targetDir = policyConfig.DefaultOutputDir
		}
		prefix := "vertex_batch"
		if rec != nil && rec.OutputFilename != "" {
			prefix = rec.OutputFilename
		} else if rec != nil && rec.BatchID != "" {
			prefix = rec.BatchID
		}

		if outGCS != "" {
			saved, dlErrs, dlErr := downloadVertexBatchOutputs(ctx, outGCS, targetDir, prefix)
			if dlErr != nil {
				resp["download_error"] = dlErr.Error()
			} else {
				resp["downloaded_count"] = len(saved)
				resp["downloaded_files"] = saved
				if len(dlErrs) > 0 {
					resp["download_warnings"] = dlErrs
				}
				if rec != nil {
					rec.DownloadedFiles = saved
					rec.Succeeded = len(saved)
					saveBatchRecord(policyConfig.StateDir, rec)
				}
			}
		}
	}

	b, _ := json.MarshalIndent(resp, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}
