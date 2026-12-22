// Copyright 2026 vertex-image-mcp contributors
// Licensed under MIT + NO CLAUDE License (MITNC-1.0)

package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
	"github.com/mark3labs/mcp-go/mcp"
	"google.golang.org/api/iterator"
)

var nonBucketCharRe = regexp.MustCompile(`[^a-z0-9-]+`)

// defaultBatchBucketName returns a deterministic, globally unique GCS bucket
// name scoped to the active Google Cloud project ID.
func defaultBatchBucketName(projectID string) string {
	clean := nonBucketCharRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(projectID)), "-")
	clean = strings.Trim(clean, "-")
	name := "vertex-image-mcp-" + clean
	if len(name) > 63 {
		name = strings.TrimRight(name[:63], "-")
	}
	return name
}

// ensureVertexBatchBucket ensures a GCS bucket exists for Vertex AI Batch
// JSONL input/output. If gcsBucketURI is empty, it falls back to
// vertex-image-mcp-<project-id> and auto-creates it in US multi-region unless
// VERTEX_AUTO_CREATE_BUCKET=false.
func ensureVertexBatchBucket(ctx context.Context, projectID, gcsBucketURI string) (string, error) {
	bucketURI := strings.TrimSpace(gcsBucketURI)
	autoBucket := false
	if bucketURI == "" {
		bucketName := defaultBatchBucketName(projectID)
		bucketURI = "gs://" + bucketName + "/vertex-batch/"
		autoBucket = true
	}

	bucketName, _ := common.ParseGCSBucketAndPrefix(bucketURI)
	if bucketName == "" {
		return "", fmt.Errorf("invalid gcs_bucket_uri %q: could not parse bucket name", bucketURI)
	}

	autoCreate := !strings.EqualFold(strings.TrimSpace(os.Getenv("VERTEX_AUTO_CREATE_BUCKET")), "false")
	storageClient, err := storage.NewClient(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to initialize Google Cloud Storage client: %w", err)
	}
	defer storageClient.Close()

	bkt := storageClient.Bucket(bucketName)
	if _, err := bkt.Attrs(ctx); err == nil {
		return bucketURI, nil
	} else if !errors.Is(err, storage.ErrBucketNotExist) {
		// If we don't have storage.buckets.get permission, we may still have object permissions
		// on an explicitly provided bucket; only fail early when auto-provisioning.
		if !autoBucket {
			log.Printf("Warning: could not inspect bucket %q (%v); proceeding with explicit gcs_bucket_uri.", bucketName, err)
			return bucketURI, nil
		}
		return "", fmt.Errorf("failed to check GCS bucket %q: %w", bucketName, err)
	}

	if !autoCreate {
		return "", fmt.Errorf(
			"GCS bucket %q does not exist and VERTEX_AUTO_CREATE_BUCKET=false. Create it first (gcloud storage buckets create gs://%s --project=%s --location=US) or pass an existing gcs_bucket_uri.",
			bucketName, bucketName, projectID,
		)
	}

	bucketLocation := strings.TrimSpace(os.Getenv("VERTEX_BATCH_BUCKET_LOCATION"))
	if bucketLocation == "" {
		bucketLocation = "US"
	}

	log.Printf("Auto-creating GCS bucket gs://%s in project %s (location=%s) for Vertex AI Batch...", bucketName, projectID, bucketLocation)
	attrs := &storage.BucketAttrs{
		Location: bucketLocation,
		UniformBucketLevelAccess: storage.UniformBucketLevelAccess{
			Enabled: true,
		},
	}
	if err := bkt.Create(ctx, projectID, attrs); err != nil {
		return "", fmt.Errorf(
			"failed to auto-create GCS bucket gs://%s in project %s: %w. "+
				"Ensure Cloud Storage API is enabled and your account has storage.buckets.create permission, "+
				"or create a bucket manually and set GENMEDIA_BUCKET / gcs_bucket_uri.",
			bucketName, projectID, err,
		)
	}
	log.Printf("Created GCS bucket gs://%s successfully.", bucketName)
	return bucketURI, nil
}

// downloadVertexBatchOutputs reads all prediction .jsonl files from a completed
// Vertex AI Batch output GCS prefix, decodes generated base64 images, and saves
// them to outputDir with deterministic numbering.
func downloadVertexBatchOutputs(ctx context.Context, outputGCSPrefix, outputDir, basePrefix string) ([]string, []string, error) {
	bucketName, prefix := common.ParseGCSBucketAndPrefix(outputGCSPrefix)
	if bucketName == "" {
		return nil, nil, fmt.Errorf("invalid output GCS URI %q", outputGCSPrefix)
	}

	confinedDir, err := common.ResolveConfinedOutputDir(outputDir)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid output_directory %q: %w", outputDir, err)
	}
	if err := os.MkdirAll(confinedDir, 0755); err != nil {
		return nil, nil, fmt.Errorf("failed to create output directory %q: %w", confinedDir, err)
	}

	storageClient, err := storage.NewClient(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create GCS client: %w", err)
	}
	defer storageClient.Close()

	bkt := storageClient.Bucket(bucketName)
	it := bkt.Objects(ctx, &storage.Query{Prefix: prefix})
	var jsonlObjects []string
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("failed to list GCS objects under gs://%s/%s: %w", bucketName, prefix, err)
		}
		if strings.HasSuffix(strings.ToLower(attrs.Name), ".jsonl") {
			jsonlObjects = append(jsonlObjects, attrs.Name)
		}
	}
	sort.Strings(jsonlObjects)
	if len(jsonlObjects) == 0 {
		return nil, nil, fmt.Errorf("no .jsonl output files found under gs://%s/%s", bucketName, prefix)
	}

	if basePrefix == "" {
		basePrefix = "vertex_batch"
	}

	var savedFiles []string
	var itemErrors []string
	imgCounter := 0

	type inlineDataJSON struct {
		MimeType string `json:"mimeType"`
		Data     string `json:"data"`
	}
	type partJSON struct {
		Thought    bool            `json:"thought"`
		InlineData *inlineDataJSON `json:"inlineData"`
	}
	type candidateJSON struct {
		Content struct {
			Parts []partJSON `json:"parts"`
		} `json:"content"`
	}
	type batchLineJSON struct {
		Status   string `json:"status"`
		Response struct {
			Candidates []candidateJSON `json:"candidates"`
		} `json:"response"`
	}

	for _, objName := range jsonlObjects {
		r, err := bkt.Object(objName).NewReader(ctx)
		if err != nil {
			itemErrors = append(itemErrors, fmt.Sprintf("open %s: %v", objName, err))
			continue
		}

		// Use a large buffer (up to 64 MiB per line) for high-resolution 4K/8K base64 images.
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 1024*1024), 64*1024*1024)

		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var parsed batchLineJSON
			if err := json.Unmarshal([]byte(line), &parsed); err != nil {
				itemErrors = append(itemErrors, fmt.Sprintf("%s line %d: parse error: %v", objName, lineNo, err))
				continue
			}
			if parsed.Status != "" {
				itemErrors = append(itemErrors, fmt.Sprintf("%s line %d: status=%s", objName, lineNo, parsed.Status))
			}
			for _, cand := range parsed.Response.Candidates {
				for _, part := range cand.Content.Parts {
					if part.Thought || part.InlineData == nil || part.InlineData.Data == "" {
						continue
					}
					raw, err := base64.StdEncoding.DecodeString(part.InlineData.Data)
					if err != nil {
						itemErrors = append(itemErrors, fmt.Sprintf("%s line %d: base64 decode: %v", objName, lineNo, err))
						continue
					}
					imgCounter++
					ext := extForMimeType(part.InlineData.MimeType)
					fileName := fmt.Sprintf("%s_%03d%s", basePrefix, imgCounter, ext)
					destPath := filepath.Join(confinedDir, fileName)
					if err := os.WriteFile(destPath, raw, 0644); err != nil {
						itemErrors = append(itemErrors, fmt.Sprintf("write %s: %v", destPath, err))
						continue
					}
					savedFiles = append(savedFiles, destPath)
				}
			}
		}
		if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
			itemErrors = append(itemErrors, fmt.Sprintf("scan %s: %v", objName, err))
		}
		_ = r.Close()
	}

	return savedFiles, itemErrors, nil
}

// --- MCP Tool: manage_gcs_bucket ---

func manageGCSBucketTool() mcp.Tool {
	return mcp.NewTool(
		"manage_gcs_bucket",
		mcp.WithDescription("Inspect and manage objects in the project's GCS bucket (list files, inspect storage usage by folder, delete specific objects/prefixes, or clean up old batch caches). Destructive actions ('delete', 'cleanup') perform a safe dry-run preview unless confirm_delete=true."),
		mcp.WithString("action", mcp.Required(), mcp.Description("Action to perform: 'list', 'usage', 'delete', or 'cleanup'.")),
		mcp.WithString("gcs_bucket_uri", mcp.Description("Optional bucket name or gs://bucket/prefix/ URI (defaults to GENMEDIA_BUCKET or vertex-image-mcp-<project-id>).")),
		mcp.WithString("prefix", mcp.Description("Optional object prefix filter (e.g. 'vertex-batch/' or 'icml2027-batch/').")),
		mcp.WithArray("objects", mcp.Description("Optional exact object paths to delete when action='delete'."), mcp.Items(map[string]any{"type": "string"})),
		mcp.WithNumber("older_than_days", mcp.Description("Age threshold in days for action='cleanup' (default 7).")),
		mcp.WithNumber("limit", mcp.Description("Max objects to return in action='list' (default 100, max 500).")),
		mcp.WithBoolean("confirm_delete", mcp.Description("Must be true to execute deletion in 'delete' or 'cleanup'; otherwise returns a dry-run preview.")),
	)
}

func manageGCSBucketHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if err := policyConfig.ValidateProjectLock(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	args := request.GetArguments()
	action := strings.ToLower(strings.TrimSpace(stringArgOr(args, "action", "")))
	if action != "list" && action != "usage" && action != "delete" && action != "cleanup" {
		return mcp.NewToolResultError(fmt.Sprintf("unsupported action %q: must be 'list', 'usage', 'delete', or 'cleanup'", action)), nil
	}

	bucketURI := strings.TrimSpace(stringArgOr(args, "gcs_bucket_uri", ""))
	if bucketURI == "" && appConfig != nil && appConfig.GenmediaBucket != "" {
		bucketURI = appConfig.GenmediaBucket
	}
	if bucketURI == "" {
		bucketURI = defaultBatchBucketName(policyConfig.ProjectID)
	}

	bucketName, uriPrefix := common.ParseGCSBucketAndPrefix(bucketURI)
	if bucketName == "" {
		return mcp.NewToolResultError(fmt.Sprintf("could not parse bucket name from %q", bucketURI)), nil
	}
	prefix := strings.TrimSpace(stringArgOr(args, "prefix", uriPrefix))
	confirmDelete, _ := args["confirm_delete"].(bool)

	storageClient, err := storage.NewClient(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to initialize GCS client: %v", err)), nil
	}
	defer storageClient.Close()

	bkt := storageClient.Bucket(bucketName)
	bktAttrs, err := bkt.Attrs(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to access bucket gs://%s: %v", bucketName, err)), nil
	}

	switch action {
	case "list":
		limit := clampInt(int(parseFloatArg(args, "limit", 100)), 1, 500)
		type objInfo struct {
			Name      string `json:"name"`
			GCSURI    string `json:"gcs_uri"`
			SizeBytes int64  `json:"size_bytes"`
			Updated   string `json:"updated"`
		}
		var items []objInfo
		var totalBytes int64
		truncated := false

		it := bkt.Objects(ctx, &storage.Query{Prefix: prefix})
		for {
			attrs, err := it.Next()
			if errors.Is(err, iterator.Done) {
				break
			}
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to list objects: %v", err)), nil
			}
			totalBytes += attrs.Size
			if len(items) < limit {
				items = append(items, objInfo{
					Name:      attrs.Name,
					GCSURI:    fmt.Sprintf("gs://%s/%s", bucketName, attrs.Name),
					SizeBytes: attrs.Size,
					Updated:   attrs.Updated.UTC().Format(time.RFC3339),
				})
			} else {
				truncated = true
			}
		}

		resp := map[string]any{
			"bucket":        bucketName,
			"location":      bktAttrs.Location,
			"prefix":        prefix,
			"shown_count":   len(items),
			"truncated":     truncated,
			"total_size_mb": roundUSD(float64(totalBytes) / (1024.0 * 1024.0)),
			"objects":       items,
		}
		b, _ := json.MarshalIndent(resp, "", "  ")
		return mcp.NewToolResultText(string(b)), nil

	case "usage":
		type folderStat struct {
			Count  int     `json:"count"`
			SizeMB float64 `json:"size_mb"`
		}
		byFolderBytes := make(map[string]int64)
		byFolderCount := make(map[string]int)
		totalCount := 0
		var totalBytes int64

		it := bkt.Objects(ctx, &storage.Query{Prefix: prefix})
		for {
			attrs, err := it.Next()
			if errors.Is(err, iterator.Done) {
				break
			}
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to scan bucket usage: %v", err)), nil
			}
			totalCount++
			totalBytes += attrs.Size
			folder := "(root)"
			if idx := strings.Index(attrs.Name, "/"); idx > 0 {
				folder = attrs.Name[:idx+1]
			}
			byFolderBytes[folder] += attrs.Size
			byFolderCount[folder]++
		}

		folders := make(map[string]folderStat, len(byFolderBytes))
		for k, sz := range byFolderBytes {
			folders[k] = folderStat{
				Count:  byFolderCount[k],
				SizeMB: roundUSD(float64(sz) / (1024.0 * 1024.0)),
			}
		}

		resp := map[string]any{
			"bucket":            bucketName,
			"location":          bktAttrs.Location,
			"prefix":            prefix,
			"total_objects":     totalCount,
			"total_size_mb":     roundUSD(float64(totalBytes) / (1024.0 * 1024.0)),
			"by_top_folder":     folders,
			"console_url":       fmt.Sprintf("https://console.cloud.google.com/storage/browser/%s?project=%s", bucketName, policyConfig.ProjectID),
			"est_monthly_usd":   roundUSD((float64(totalBytes) / (1024.0 * 1024.0 * 1024.0)) * 0.02),
		}
		b, _ := json.MarshalIndent(resp, "", "  ")
		return mcp.NewToolResultText(string(b)), nil

	case "delete":
		var targets []string
		if rawObjs, ok := args["objects"].([]interface{}); ok && len(rawObjs) > 0 {
			for _, o := range rawObjs {
				if s, ok := o.(string); ok && strings.TrimSpace(s) != "" {
					clean := strings.TrimPrefix(strings.TrimSpace(s), fmt.Sprintf("gs://%s/", bucketName))
					targets = append(targets, clean)
				}
			}
		} else if prefix != "" {
			it := bkt.Objects(ctx, &storage.Query{Prefix: prefix})
			for {
				attrs, err := it.Next()
				if errors.Is(err, iterator.Done) {
					break
				}
				if err != nil {
					return mcp.NewToolResultError(fmt.Sprintf("failed to list objects for delete: %v", err)), nil
				}
				targets = append(targets, attrs.Name)
			}
		} else {
			return mcp.NewToolResultError("action='delete' requires either 'objects' or a non-empty 'prefix' to prevent accidental full-bucket deletion."), nil
		}

		if !confirmDelete {
			resp := map[string]any{
				"bucket":         bucketName,
				"dry_run":        true,
				"matched_count":  len(targets),
				"sample_targets": targets[:min(len(targets), 20)],
				"note":           "Dry-run only. Re-run with confirm_delete=true after confirming with the user to permanently delete these objects.",
			}
			b, _ := json.MarshalIndent(resp, "", "  ")
			return mcp.NewToolResultText(string(b)), nil
		}

		deleted := 0
		var delErrors []string
		for _, obj := range targets {
			if err := bkt.Object(obj).Delete(ctx); err != nil {
				delErrors = append(delErrors, fmt.Sprintf("%s: %v", obj, err))
			} else {
				deleted++
			}
		}
		resp := map[string]any{
			"bucket":        bucketName,
			"dry_run":       false,
			"deleted_count": deleted,
			"errors":        delErrors,
		}
		b, _ := json.MarshalIndent(resp, "", "  ")
		return mcp.NewToolResultText(string(b)), nil

	case "cleanup":
		days := parseFloatArg(args, "older_than_days", 7)
		if days < 0 {
			days = 0
		}
		cutoff := time.Now().UTC().Add(-time.Duration(days * float64(24*time.Hour)))
		var targets []string
		var reclaimBytes int64

		it := bkt.Objects(ctx, &storage.Query{Prefix: prefix})
		for {
			attrs, err := it.Next()
			if errors.Is(err, iterator.Done) {
				break
			}
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("failed to scan objects for cleanup: %v", err)), nil
			}
			if attrs.Updated.Before(cutoff) {
				targets = append(targets, attrs.Name)
				reclaimBytes += attrs.Size
			}
		}

		if !confirmDelete {
			resp := map[string]any{
				"bucket":          bucketName,
				"prefix":          prefix,
				"older_than_days": days,
				"cutoff_utc":      cutoff.Format(time.RFC3339),
				"dry_run":         true,
				"matched_count":   len(targets),
				"reclaim_size_mb": roundUSD(float64(reclaimBytes) / (1024.0 * 1024.0)),
				"sample_targets":  targets[:min(len(targets), 20)],
				"note":            "Dry-run only. Re-run with confirm_delete=true after confirming with the user to permanently delete these old objects.",
			}
			b, _ := json.MarshalIndent(resp, "", "  ")
			return mcp.NewToolResultText(string(b)), nil
		}

		deleted := 0
		var delErrors []string
		for _, obj := range targets {
			if err := bkt.Object(obj).Delete(ctx); err != nil {
				delErrors = append(delErrors, fmt.Sprintf("%s: %v", obj, err))
			} else {
				deleted++
			}
		}
		resp := map[string]any{
			"bucket":            bucketName,
			"dry_run":           false,
			"deleted_count":     deleted,
			"reclaimed_size_mb": roundUSD(float64(reclaimBytes) / (1024.0 * 1024.0)),
			"errors":            delErrors,
		}
		b, _ := json.MarshalIndent(resp, "", "  ")
		return mcp.NewToolResultText(string(b)), nil
	}

	return mcp.NewToolResultError("unreachable"), nil
}
