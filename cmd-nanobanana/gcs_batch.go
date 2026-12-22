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

	"cloud.google.com/go/storage"
	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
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
