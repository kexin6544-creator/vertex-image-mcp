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

package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/genai"

	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
)

var clientMu sync.Mutex

// ensureGenAIClient lazily initializes the global Vertex AI genai.Client.
// Strictly uses genai.BackendVertexAI (never falls back to Gemini Developer API keys).
func ensureGenAIClient(ctx context.Context) (*genai.Client, error) {
	clientMu.Lock()
	defer clientMu.Unlock()
	if genAIClient != nil {
		return genAIClient, nil
	}
	if err := policyConfig.ValidateProjectLock(); err != nil {
		return nil, err
	}

	clientCtx, cancel := context.WithTimeout(ctx, 1*time.Minute)
	defer cancel()

	clientConfig := &genai.ClientConfig{
		Backend:  genai.BackendVertexAI,
		Project:  appConfig.ProjectID,
		Location: appConfig.Location,
	}
	if appConfig.ApiEndpoint != "" {
		clientConfig.HTTPOptions.BaseURL = appConfig.ApiEndpoint
	}
	if err := common.InjectCaptureHeaders(clientCtx, appConfig, clientConfig); err != nil {
		log.Printf("Warning: Failed to inject capture headers: %v", err)
	}

	c, err := genai.NewClient(clientCtx, clientConfig)
	if err != nil {
		return nil, err
	}
	genAIClient = c
	return genAIClient, nil
}

// validateGeminiImageParams delegates to common.ValidateGeminiImageParams so
// upstream unit tests continue to pass unchanged.
func validateGeminiImageParams(info common.GeminiImageModelInfo, model, aspectRatio, imageSize string) (string, string) {
	return common.ValidateGeminiImageParams(info, model, aspectRatio, imageSize)
}

// modelsRejectingSeed lists the canonical Gemini image models that return an API
// error when a seed is supplied.
var modelsRejectingSeed = map[string]bool{
	"gemini-nano-banana-2.1": true,
	"gemini-nano-banana-3":   true,
}

func seedForModel(model string, seed *int32) *int32 {
	if seed != nil && modelsRejectingSeed[model] {
		log.Printf("Warning: seed is not supported by model %s and will be ignored.", model)
		return nil
	}
	return seed
}

func resolveDefaultOutputDir(args map[string]any) string {
	outputDir := common.ResolveOutputDirectory(args, "output_local_dir", "local_path")
	gcsBucketURI := resolveGCSBucket(args)
	returnInline, _ := args["return_inline"].(bool)
	if outputDir == "" && gcsBucketURI == "" && !returnInline {
		if policyConfig != nil && policyConfig.DefaultOutputDir != "" {
			return policyConfig.DefaultOutputDir
		}
		return "images"
	}
	return outputDir
}

func resolveGCSBucket(args map[string]any) string {
	gcsBucketURI := common.ResolveGCSBucketURI(args, "bucket", "output_gcs_bucket")
	if gcsBucketURI == "" && appConfig != nil && appConfig.GenmediaBucket != "" {
		gcsBucketURI = appConfig.GenmediaBucket + "/nanobanana_outputs/"
	}
	return gcsBucketURI
}

func editImageHandler(client *genai.Client, ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := request.GetArguments()
	hasImages := false
	if imgs, ok := args["images"].([]interface{}); ok && len(imgs) > 0 {
		hasImages = true
	}
	hasMask := strings.TrimSpace(stringArgOr(args, "base_image", "")) != "" || strings.TrimSpace(stringArgOr(args, "mask_image", "")) != ""
	hasPrev := strings.TrimSpace(stringArgOr(args, "previous_interaction_id", "")) != ""
	hasTask := strings.TrimSpace(stringArgOr(args, "task", "")) != ""

	if !hasImages && !hasMask && !hasPrev && !hasTask {
		return mcp.NewToolResultError(
			"edit_image requires at least one edit input: 'images' (source image paths/URIs), 'base_image'+'mask_image' (binary PNG mask), 'previous_interaction_id' (multi-turn edit), or 'task' ('upscale'/'svg_layering'). For text-to-image, use generate_image.",
		), nil
	}
	return nanobananaGenerateContentHandler(client, ctx, request)
}

func nanobananaGenerateContentHandler(client *genai.Client, ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	tr := otel.Tracer(serviceName)
	ctx, span := tr.Start(ctx, "nanobanana_generate_content")
	defer span.End()

	args := request.GetArguments()

	// --- Strict Parameter Parsing & Model Validation ---
	parsed, err := StrictValidateGeminiImageArgs(args, appConfig)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	seed, err := common.ParseOptionalNonNegativeInt32(args, "seed")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	seed = seedForModel(parsed.Model, seed)

	// --- Cost Estimation & Safety Guard ---
	est := estimateSingleImageCost(parsed.Model, parsed.ImageSize, parsed.Task, len(parsed.Images), "concurrent")
	confirmOverLimit, _ := args["confirm_over_limit"].(bool)
	if policyConfig != nil {
		if err := policyConfig.ValidateExecutionGuard(est.UnitCostUSD, 1, confirmOverLimit); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
	}

	outputDir := resolveDefaultOutputDir(args)
	gcsBucketURI := resolveGCSBucket(args)

	span.SetAttributes(
		attribute.String("prompt", parsed.Prompt),
		attribute.String("model", parsed.Model),
		attribute.String("aspect_ratio", parsed.AspectRatio),
		attribute.String("image_size", parsed.ImageSize),
		attribute.String("thinking_level", parsed.ThinkingLevel),
		attribute.String("task", parsed.Task),
		attribute.String("background", parsed.Background),
		attribute.String("output_directory", outputDir),
		attribute.String("gcs_bucket_uri", gcsBucketURI),
	)
	if seed != nil {
		span.SetAttributes(attribute.Int("seed", int(*seed)))
	}

	// --- Interactions API Path (NB3 transparency, upscale, svg_layering, binary masks, multi-turn) ---
	if parsed.UseInteractions() {
		log.Printf("Calling GenerateGeminiImageInteraction with Model: %s, Task: %q, Background: %q", parsed.Model, parsed.Task, parsed.Background)
		startTime := time.Now()
		res, err := common.GenerateGeminiImageInteraction(ctx, appConfig, parsed)
		apiCallDuration := time.Since(startTime)
		log.Printf("GenerateGeminiImageInteraction call took: %v", apiCallDuration)
		span.SetAttributes(attribute.Float64("duration_ms", float64(apiCallDuration.Milliseconds())))
		if err != nil {
			span.RecordError(err)
			return mcp.NewToolResultError(fmt.Sprintf("error calling Gemini Interactions API: %v", err)), nil
		}
		if policyConfig != nil {
			recordEstimatedSpend(policyConfig.StateDir, policyConfig.ProjectID, est.UnitCostUSD, maxOrDefault(len(res.Artifacts), 1))
		}
		return processInteractionImageResponse(ctx, res, args, outputDir, gcsBucketURI)
	}

	// --- Ensure Vertex AI Client ---
	if client == nil {
		client, err = ensureGenAIClient(ctx)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("error initializing Vertex AI client: %v", err)), nil
		}
	}

	// --- Construct Gemini GenerateContent Request ---
	var parts []*genai.Part
	parts = append(parts, genai.NewPartFromText(parsed.Prompt))

	for _, imgPath := range parsed.Images {
		if strings.HasPrefix(imgPath, "gs://") {
			parts = append(parts, genai.NewPartFromURI(imgPath, inferMimeType(imgPath)))
		} else {
			imgData, err := common.ReadLocalInputFile(imgPath, common.DefaultMaxInlineInputBytes)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to read image file %s: %v", imgPath, err)), nil
			}
			parts = append(parts, genai.NewPartFromBytes(imgData, inferMimeType(imgPath)))
		}
	}

	// --- API Call ---
	log.Printf("Calling GenerateContent with Model: %s, Prompt: \"%s\"", parsed.Model, parsed.Prompt)
	startTime := time.Now()

	config := common.BuildGeminiImageGenerateContentConfig(parsed, seed)
	contents := &genai.Content{Parts: parts, Role: "USER"}

	resp, err := client.Models.GenerateContent(ctx, parsed.Model, []*genai.Content{contents}, config)

	apiCallDuration := time.Since(startTime)
	log.Printf("GenerateContent call took: %v", apiCallDuration)
	span.SetAttributes(attribute.Float64("duration_ms", float64(apiCallDuration.Milliseconds())))

	if err != nil {
		span.RecordError(err)
		return mcp.NewToolResultError(fmt.Sprintf("error calling Gemini API: %v", err)), nil
	}

	if policyConfig != nil {
		recordEstimatedSpend(policyConfig.StateDir, policyConfig.ProjectID, est.UnitCostUSD, 1)
	}

	return processImageResponse(ctx, resp, args, outputDir, gcsBucketURI)
}

// executeSingleGeminiImage runs a single generation/edit call for concurrent batch execution
// and returns the saved paths/URIs and optional Interaction ID.
func executeSingleGeminiImage(
	ctx context.Context,
	client *genai.Client,
	parsed common.GeminiImageRequest,
	args map[string]any,
	outputDir string,
	gcsBucketURI string,
) ([]string, string, error) {
	if parsed.UseInteractions() {
		res, err := common.GenerateGeminiImageInteraction(ctx, appConfig, parsed)
		if err != nil {
			return nil, "", err
		}
		saved, err := persistInteractionArtifacts(ctx, res, args, outputDir, gcsBucketURI)
		return saved, res.InteractionID, err
	}

	var parts []*genai.Part
	parts = append(parts, genai.NewPartFromText(parsed.Prompt))
	for _, imgPath := range parsed.Images {
		if strings.HasPrefix(imgPath, "gs://") {
			parts = append(parts, genai.NewPartFromURI(imgPath, inferMimeType(imgPath)))
		} else {
			imgData, err := common.ReadLocalInputFile(imgPath, common.DefaultMaxInlineInputBytes)
			if err != nil {
				return nil, "", fmt.Errorf("failed to read image file %s: %w", imgPath, err)
			}
			parts = append(parts, genai.NewPartFromBytes(imgData, inferMimeType(imgPath)))
		}
	}

	seed, err := common.ParseOptionalNonNegativeInt32(args, "seed")
	if err != nil {
		return nil, "", err
	}
	seed = seedForModel(parsed.Model, seed)

	config := common.BuildGeminiImageGenerateContentConfig(parsed, seed)
	contents := &genai.Content{Parts: parts, Role: "USER"}
	resp, err := client.Models.GenerateContent(ctx, parsed.Model, []*genai.Content{contents}, config)
	if err != nil {
		return nil, "", err
	}

	saved, err := persistGenerateContentArtifacts(ctx, resp, args, outputDir, gcsBucketURI)
	return saved, "", err
}

func persistInteractionArtifacts(ctx context.Context, res *common.GeminiImageInteractionResult, args map[string]any, outputDir, gcsBucketURI string) ([]string, error) {
	gentime := time.Now().Format("20060102150405")
	expiry := common.SignedURLExpiryFromEnv("NANOBANANA_SIGNED_URL_EXPIRY_HOURS")
	mimeTypes := make([]string, len(res.Artifacts))
	for i, a := range res.Artifacts {
		mimeTypes[i] = a.MimeType
	}
	base := common.ResolveOutputFilename(args)
	names, err := common.BuildMixedOutputFilenames(base, mimeTypes)
	if err != nil {
		return nil, err
	}
	var saved []string
	for i, artifact := range res.Artifacts {
		fileName := defaultImageFilename(gentime, i, artifact.MimeType)
		if names != nil {
			fileName = names[i]
		}
		persisted, err := persistMediaOutputs(ctx, common.MediaArtifact{
			Data:     artifact.Data,
			MimeType: artifact.MimeType,
			FileName: fileName,
		}, outputDir, gcsBucketURI, expiry)
		if err != nil {
			return saved, err
		}
		if persisted.LocalPath != "" {
			saved = append(saved, persisted.LocalPath)
		}
		if persisted.GCSURI != "" {
			saved = append(saved, persisted.GCSURI)
		}
	}
	return saved, nil
}

func persistGenerateContentArtifacts(ctx context.Context, resp *genai.GenerateContentResponse, args map[string]any, outputDir, gcsBucketURI string) ([]string, error) {
	gentime := time.Now().Format("20060102150405")
	expiry := common.SignedURLExpiryFromEnv("NANOBANANA_SIGNED_URL_EXPIRY_HOURS")
	imageCount := 0
	firstImageMime := ""
	for _, candidate := range resp.Candidates {
		if candidate == nil || candidate.Content == nil {
			continue
		}
		for _, part := range candidate.Content.Parts {
			if part == nil || part.Thought || part.InlineData == nil {
				continue
			}
			if imageCount == 0 {
				firstImageMime = part.InlineData.MIMEType
			}
			imageCount++
		}
	}
	base := common.ResolveOutputFilename(args)
	names, err := buildImageFilenames(base, imageCount, firstImageMime)
	if err != nil {
		return nil, err
	}
	var saved []string
	imgIdx := 0
	for _, candidate := range resp.Candidates {
		if candidate == nil || candidate.Content == nil {
			continue
		}
		for n, part := range candidate.Content.Parts {
			if part == nil || part.Thought || part.InlineData == nil {
				continue
			}
			fileName := defaultImageFilename(gentime, n, part.InlineData.MIMEType)
			if names != nil {
				fileName = names[imgIdx]
			}
			imgIdx++
			persisted, err := persistMediaOutputs(ctx, common.MediaArtifact{
				Data:     part.InlineData.Data,
				MimeType: part.InlineData.MIMEType,
				FileName: fileName,
			}, outputDir, gcsBucketURI, expiry)
			if err != nil {
				return saved, err
			}
			if persisted.LocalPath != "" {
				saved = append(saved, persisted.LocalPath)
			}
			if persisted.GCSURI != "" {
				saved = append(saved, persisted.GCSURI)
			}
		}
	}
	return saved, nil
}

// processInteractionImageResponse persists artifacts returned by the Nano Banana 3
// Interactions API and surfaces any stored Interaction ID for multi-turn chaining.
func processInteractionImageResponse(ctx context.Context, res *common.GeminiImageInteractionResult, args map[string]any, outputDir, gcsBucketURI string) (*mcp.CallToolResult, error) {
	var responseText strings.Builder
	var savedFiles []string
	var mediaResults []common.MediaResult
	returnImageDataInResponse := outputDir == "" && gcsBucketURI == ""
	var responseImages []mcp.Content
	var omittedInlineSVGSizes []int64

	if res.SherlogLink != "" {
		fmt.Fprintf(&responseText, "Optional header capture: %s\n\n", res.SherlogLink)
	}
	if res.Text != "" {
		responseText.WriteString(res.Text)
	}

	gentime := time.Now().Format("20060102150405")
	expiry := common.SignedURLExpiryFromEnv("NANOBANANA_SIGNED_URL_EXPIRY_HOURS")

	mimeTypes := make([]string, len(res.Artifacts))
	for i, a := range res.Artifacts {
		mimeTypes[i] = a.MimeType
	}
	base := common.ResolveOutputFilename(args)
	names, err := common.BuildMixedOutputFilenames(base, mimeTypes)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	artifactCount := len(res.Artifacts)
	for i, artifact := range res.Artifacts {
		var fileName string
		if names != nil {
			fileName = names[i]
		} else {
			fileName = defaultImageFilename(gentime, i, artifact.MimeType)
		}

		persisted, err := persistMediaOutputs(ctx, common.MediaArtifact{
			Data:     artifact.Data,
			MimeType: artifact.MimeType,
			FileName: fileName,
		}, outputDir, gcsBucketURI, expiry)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}

		if persisted.LocalPath != "" {
			savedFiles = append(savedFiles, persisted.LocalPath)
		}
		if persisted.GCSError != nil {
			log.Printf("failed to upload image to gs://%s/%s: %v", persisted.GCSBucket, persisted.GCSObject, persisted.GCSError)
			fmt.Fprintf(&responseText, "\n\n[Warning: failed to upload generated image to GCS: %v]", persisted.GCSError)
		}
		if persisted.GCSURI != "" {
			savedFiles = append(savedFiles, persisted.GCSURI)
			mediaResults = append(mediaResults, common.MediaResultFromPersisted(
				persisted, artifact.MimeType,
				fmt.Sprintf("nanobanana output %d of %d", i+1, artifactCount),
			))
		}
		if persisted.SignedURL != "" {
			fmt.Fprintf(&responseText, "\n\nSigned URL for %s (valid %s):\n%s", persisted.GCSObject, expiry, persisted.SignedURL)
		}
		if returnImageDataInResponse {
			mimeType := common.NormalizeImageMIMEType(artifact.MimeType)
			if common.IsInlineMCPImageMIMEType(mimeType) {
				responseImages = append(responseImages, mcp.ImageContent{
					Type:     "image",
					Data:     base64.StdEncoding.EncodeToString(artifact.Data),
					MIMEType: mimeType,
				})
			} else {
				omittedInlineSVGSizes = append(omittedInlineSVGSizes, int64(len(artifact.Data)))
			}
		}
	}

	finalMessage := responseText.String()
	if len(savedFiles) > 0 {
		finalMessage += fmt.Sprintf("\n\nGenerated and saved %d image(s): %s", len(savedFiles), strings.Join(savedFiles, ", "))
	}
	if len(responseImages) > 0 {
		finalMessage += "\n\nImage(s) are included in this MCP response as base64 data."
	}
	if svgNote := common.FormatOmittedInlineSVGNote(omittedInlineSVGSizes, true); svgNote != "" {
		finalMessage += "\n\n" + svgNote
	}
	if res.InteractionID != "" {
		finalMessage += fmt.Sprintf("\n\nInteraction ID: %s", res.InteractionID)
	}

	content := []mcp.Content{mcp.TextContent{Type: "text", Text: strings.TrimSpace(finalMessage)}}
	content = append(content, responseImages...)
	content = common.AppendMediaContent(content, mediaResults)
	return &mcp.CallToolResult{Content: content}, nil
}

// persistMediaOutputs is the persistence seam used by handlers and unit tests.
var persistMediaOutputs = common.PersistMediaOutputs

func processImageResponse(ctx context.Context, resp *genai.GenerateContentResponse, args map[string]any, outputDir, gcsBucketURI string) (*mcp.CallToolResult, error) {
	var responseText strings.Builder
	var savedFiles []string
	var mediaResults []common.MediaResult
	returnImageDataInResponse := outputDir == "" && gcsBucketURI == ""
	var responseImages []mcp.Content
	var omittedInlineSVGSizes []int64

	if resp.SDKHTTPResponse != nil && resp.SDKHTTPResponse.Headers != nil {
		if link := resp.SDKHTTPResponse.Headers.Get("x-goog-sherlog-link"); link != "" {
			fmt.Fprintf(&responseText, "Optional header capture: %s\n\n", link)
		}
	}
	gentime := time.Now().Format("20060102150405")
	expiry := common.SignedURLExpiryFromEnv("NANOBANANA_SIGNED_URL_EXPIRY_HOURS")

	imageCount := 0
	firstImageMime := ""
	for _, candidate := range resp.Candidates {
		if candidate == nil || candidate.Content == nil {
			continue
		}
		for _, part := range candidate.Content.Parts {
			if part == nil || part.Thought {
				continue
			}
			if part.InlineData != nil {
				if imageCount == 0 {
					firstImageMime = part.InlineData.MIMEType
				}
				imageCount++
			}
		}
	}

	base := common.ResolveOutputFilename(args)
	names, err := buildImageFilenames(base, imageCount, firstImageMime)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	imgIdx := 0
	for _, candidate := range resp.Candidates {
		if candidate == nil || candidate.Content == nil {
			continue
		}
		for n, part := range candidate.Content.Parts {
			if part == nil || part.Thought {
				continue
			}
			if part.Text != "" {
				responseText.WriteString(part.Text)
			}
			if part.InlineData != nil {
				log.Printf("part %d mime-type: %s", n, part.InlineData.MIMEType)

				var fileName string
				if names != nil {
					fileName = names[imgIdx]
				} else {
					fileName = defaultImageFilename(gentime, n, part.InlineData.MIMEType)
				}
				imgIdx++

				persisted, err := persistMediaOutputs(ctx, common.MediaArtifact{
					Data:     part.InlineData.Data,
					MimeType: part.InlineData.MIMEType,
					FileName: fileName,
				}, outputDir, gcsBucketURI, expiry)
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}

				if persisted.LocalPath != "" {
					savedFiles = append(savedFiles, persisted.LocalPath)
				}
				if persisted.GCSError != nil {
					log.Printf("failed to upload image to gs://%s/%s: %v", persisted.GCSBucket, persisted.GCSObject, persisted.GCSError)
					fmt.Fprintf(&responseText, "\n\n[Warning: failed to upload generated image to GCS: %v]", persisted.GCSError)
				}
				if persisted.GCSURI != "" {
					savedFiles = append(savedFiles, persisted.GCSURI)
					mediaResults = append(mediaResults, common.MediaResultFromPersisted(
						persisted, part.InlineData.MIMEType,
						fmt.Sprintf("nanobanana output %d of %d", imgIdx, imageCount),
					))
				}
				if persisted.SignedURL != "" {
					fmt.Fprintf(&responseText, "\n\nSigned URL for %s (valid %s):\n%s", persisted.GCSObject, expiry, persisted.SignedURL)
				}

				if returnImageDataInResponse {
					mimeType := common.NormalizeImageMIMEType(part.InlineData.MIMEType)
					if common.IsInlineMCPImageMIMEType(mimeType) {
						responseImages = append(responseImages, mcp.ImageContent{
							Type:     "image",
							Data:     base64.StdEncoding.EncodeToString(part.InlineData.Data),
							MIMEType: mimeType,
						})
					} else {
						omittedInlineSVGSizes = append(omittedInlineSVGSizes, int64(len(part.InlineData.Data)))
					}
				}
			}
		}
	}

	finalMessage := responseText.String()
	if len(savedFiles) > 0 {
		finalMessage += fmt.Sprintf("\n\nGenerated and saved %d image(s): %s", len(savedFiles), strings.Join(savedFiles, ", "))
	}
	if len(responseImages) > 0 {
		finalMessage += "\n\nImage(s) are included in this MCP response as base64 data."
	}
	if svgNote := common.FormatOmittedInlineSVGNote(omittedInlineSVGSizes, true); svgNote != "" {
		finalMessage += "\n\n" + svgNote
	}

	content := []mcp.Content{mcp.TextContent{Type: "text", Text: strings.TrimSpace(finalMessage)}}
	content = append(content, responseImages...)
	content = common.AppendMediaContent(content, mediaResults)
	return &mcp.CallToolResult{Content: content}, nil
}

func inferMimeType(path string) string {
	return common.InferGeminiInputMIMEType(path)
}

func buildImageFilenames(base string, count int, mimeType string) ([]string, error) {
	if strings.TrimSpace(base) == "" || count < 1 {
		return nil, nil
	}
	return common.BuildOutputFilenames(base, count, mimeType)
}

func defaultImageFilename(gentime string, partIndex int, mimeType string) string {
	return fmt.Sprintf("gemini_%s_%d%s", gentime, partIndex, extForMimeType(mimeType))
}

func extForMimeType(mimeType string) string {
	switch mimeType {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/svg+xml":
		return ".svg"
	case "image/png":
		return ".png"
	default:
		return ".png"
	}
}
