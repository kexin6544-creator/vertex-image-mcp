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
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	common "github.com/GoogleCloudPlatform/genmedia-creative-studio/experiments/mcp-genmedia/mcp-genmedia-go/mcp-common"
	"github.com/joho/godotenv"
)

// PolicyConfig holds safety, cost-control, project-locking, and default
// settings for vertex-image-mcp.
type PolicyConfig struct {
	LockedProjectID        string
	ProjectID              string
	ExpectedBillingAccount string
	Location               string
	MaxCostUSD             float64
	MaxBatchCount          int
	DefaultConcurrency     int
	DefaultOutputDir       string
	CreditBudgetUSD        float64 // Optional local credit budget cap (0 = unset)
	StateDir               string
	IgnoredAPIKeys         []string
}

func loadPolicyAndConfig() (*PolicyConfig, *common.Config) {
	// Load optional shared user config (~/.vertex-image-mcp/config.env) first,
	// then local .env. Existing process env vars always take precedence.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		_ = godotenv.Load(filepath.Join(home, ".vertex-image-mcp", "config.env"))
	}
	_ = godotenv.Load()

	policy := &PolicyConfig{
		LockedProjectID:        strings.TrimSpace(os.Getenv("VERTEX_LOCKED_PROJECT_ID")),
		ExpectedBillingAccount: strings.TrimSpace(os.Getenv("VERTEX_EXPECTED_BILLING_ACCOUNT")),
		MaxCostUSD:             parseFloatEnv("VERTEX_MAX_COST_USD", 1.0),
		MaxBatchCount:      parseIntEnv("VERTEX_MAX_BATCH_COUNT", 20),
		DefaultConcurrency: clampInt(parseIntEnv("VERTEX_DEFAULT_CONCURRENCY", 3), 1, 10),
		DefaultOutputDir:   strings.TrimSpace(os.Getenv("VERTEX_DEFAULT_OUTPUT_DIR")),
		CreditBudgetUSD:    parseFloatEnv("VERTEX_CREDIT_BUDGET_USD", 0),
		StateDir:           strings.TrimSpace(os.Getenv("VERTEX_STATE_DIR")),
	}
	if policy.DefaultOutputDir == "" {
		policy.DefaultOutputDir = "images"
	}
	if policy.StateDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			policy.StateDir = filepath.Join(home, ".vertex-image-mcp")
		} else {
			policy.StateDir = ".vertex-image-mcp"
		}
	}

	// Explicitly note any API keys in the environment; we NEVER use them or fall
	// back to Gemini Developer API (BackendGeminiAPI).
	for _, key := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			policy.IgnoredAPIKeys = append(policy.IgnoredAPIKeys, key)
			log.Printf("Security notice: %s is present in environment and will be IGNORED (Vertex AI ADC only; no paid API-key fallback).", key)
		}
	}

	// Resolve ProjectID with strict lock awareness.
	projectID := strings.TrimSpace(os.Getenv("NANOBANANA_PROJECT_ID"))
	if projectID == "" {
		projectID = strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT"))
	}
	if projectID == "" {
		projectID = strings.TrimSpace(os.Getenv("PROJECT_ID"))
	}
	if projectID == "" && policy.LockedProjectID != "" {
		projectID = policy.LockedProjectID
	}
	policy.ProjectID = projectID

	// Resolve Location (Nano Banana 3 requires "global").
	location := strings.TrimSpace(os.Getenv("NANOBANANA_LOCATION"))
	if location == "" {
		location = strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_LOCATION"))
	}
	if location == "" {
		location = strings.TrimSpace(os.Getenv("LOCATION"))
	}
	if location == "" {
		location = "global"
	}
	policy.Location = location

	genmediaBucket := strings.TrimPrefix(strings.TrimSpace(os.Getenv("GENMEDIA_BUCKET")), "gs://")
	allowUnsafe := strings.EqualFold(strings.TrimSpace(os.Getenv("ALLOW_UNSAFE_MODELS")), "true")
	enableCapture := strings.EqualFold(strings.TrimSpace(os.Getenv("ENABLE_OPTIONAL_HEADER_CAPTURE")), "true")

	cfg := &common.Config{
		ProjectID:                   projectID,
		Location:                    location,
		GenmediaBucket:              genmediaBucket,
		ApiEndpoint:                 strings.TrimSpace(os.Getenv("VERTEX_API_ENDPOINT")),
		AllowUnsafeModels:           allowUnsafe,
		EnableOptionalHeaderCapture: enableCapture,
	}
	return policy, cfg
}

// ValidateProjectLock ensures a Vertex AI project is configured and matches
// VERTEX_LOCKED_PROJECT_ID when a lock is set.
func (p *PolicyConfig) ValidateProjectLock() error {
	if p == nil {
		return fmt.Errorf("server policy not initialized")
	}
	if p.ProjectID == "" {
		return fmt.Errorf(
			"no Google Cloud project configured. Set VERTEX_LOCKED_PROJECT_ID (and/or GOOGLE_CLOUD_PROJECT) " +
				"to your Google Cloud project ID and authenticate with Application Default Credentials " +
				"(gcloud auth application-default login). Refusing to fall back to any API key or other account.",
		)
	}
	if p.LockedProjectID != "" && p.ProjectID != p.LockedProjectID {
		return fmt.Errorf(
			"project lock violation: active project %q does not match VERTEX_LOCKED_PROJECT_ID %q. "+
				"Automatic switching to another project or billing account is prohibited.",
			p.ProjectID, p.LockedProjectID,
		)
	}
	return nil
}

// ValidateExecutionGuard enforces project lock, batch count cap, per-task cost
// limit, and optional local credit budget before any billable API call runs.
func (p *PolicyConfig) ValidateExecutionGuard(estimatedCostUSD float64, itemCount int, confirmOverLimit bool) error {
	if err := p.ValidateProjectLock(); err != nil {
		return err
	}

	if itemCount > p.MaxBatchCount && !confirmOverLimit {
		return fmt.Errorf(
			"batch size %d exceeds max_batch_count limit (%d). "+
				"Estimated cost: $%.4f. Please confirm with the user and re-run with confirm_over_limit=true if intended.",
			itemCount, p.MaxBatchCount, estimatedCostUSD,
		)
	}

	if p.MaxCostUSD > 0 && estimatedCostUSD > p.MaxCostUSD && !confirmOverLimit {
		return fmt.Errorf(
			"estimated cost $%.4f exceeds max_cost_usd limit ($%.2f) for project %q. "+
				"Execution stopped to protect your credits. Ask the user to confirm, then re-run with confirm_over_limit=true.",
			estimatedCostUSD, p.MaxCostUSD, p.ProjectID,
		)
	}

	if p.CreditBudgetUSD > 0 {
		spent := loadSpendLedger(p.StateDir, p.ProjectID).TotalEstimatedUSD
		if spent+estimatedCostUSD > p.CreditBudgetUSD {
			return fmt.Errorf(
				"local credit budget protection triggered for project %q: tracked spend ($%.4f) + this request ($%.4f) "+
					"exceeds VERTEX_CREDIT_BUDGET_USD ($%.2f). Stopping execution.",
				p.ProjectID, spent, estimatedCostUSD, p.CreditBudgetUSD,
			)
		}
	}

	return nil
}

func parseFloatEnv(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		log.Printf("Warning: invalid %s=%q, using default %.2f", key, raw, fallback)
		return fallback
	}
	return v
}

func parseIntEnv(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		log.Printf("Warning: invalid %s=%q, using default %d", key, raw, fallback)
		return fallback
	}
	return v
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}
