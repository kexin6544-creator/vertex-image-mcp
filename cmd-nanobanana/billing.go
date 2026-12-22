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
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"golang.org/x/oauth2/google"
)

type spendLedger struct {
	ProjectID         string  `json:"project_id"`
	TotalEstimatedUSD float64 `json:"total_estimated_usd"`
	TotalImages       int     `json:"total_images"`
	LastUpdated       string  `json:"last_updated"`
}

var ledgerMu sync.Mutex

func spendLedgerPath(stateDir, projectID string) string {
	safeProj := projectID
	if safeProj == "" {
		safeProj = "default"
	}
	return filepath.Join(stateDir, fmt.Sprintf("spend_ledger_%s.json", safeProj))
}

func loadSpendLedger(stateDir, projectID string) spendLedger {
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	p := spendLedgerPath(stateDir, projectID)
	data, err := os.ReadFile(p)
	if err != nil {
		return spendLedger{ProjectID: projectID}
	}
	var l spendLedger
	if err := json.Unmarshal(data, &l); err != nil {
		return spendLedger{ProjectID: projectID}
	}
	return l
}

func recordEstimatedSpend(stateDir, projectID string, costUSD float64, images int) {
	if costUSD <= 0 && images <= 0 {
		return
	}
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	_ = os.MkdirAll(stateDir, 0755)
	p := spendLedgerPath(stateDir, projectID)
	var l spendLedger
	if data, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(data, &l)
	}
	l.ProjectID = projectID
	l.TotalEstimatedUSD = roundUSD(l.TotalEstimatedUSD + costUSD)
	l.TotalImages += images
	l.LastUpdated = time.Now().UTC().Format(time.RFC3339)
	if out, err := json.MarshalIndent(l, "", "  "); err == nil {
		_ = os.WriteFile(p, out, 0600)
	}
}

func getCreditBalanceTool() mcp.Tool {
	return mcp.NewTool(
		"get_credit_balance",
		mcp.WithDescription("Check billing account linkage, project lock status, local tracked estimated spend, and credit balance visibility for the locked Google Cloud project."),
	)
}

func getCreditBalanceHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	consoleURL := "https://console.cloud.google.com/billing"
	if policyConfig.ExpectedBillingAccount != "" {
		consoleURL = fmt.Sprintf("https://console.cloud.google.com/billing/%s/credits", policyConfig.ExpectedBillingAccount)
	}
	result := map[string]any{
		"locked_project_id":        policyConfig.LockedProjectID,
		"active_project_id":        policyConfig.ProjectID,
		"expected_billing_account": policyConfig.ExpectedBillingAccount,
		"location":                 policyConfig.Location,
		"max_cost_usd_limit":       policyConfig.MaxCostUSD,
		"max_batch_count":          policyConfig.MaxBatchCount,
		"api_key_fallback":         "disabled (Vertex AI ADC only)",
		"billing_console_url":      consoleURL,
	}

	if err := policyConfig.ValidateProjectLock(); err != nil {
		result["status"] = "not_configured"
		result["error"] = err.Error()
		b, _ := json.MarshalIndent(result, "", "  ")
		return mcp.NewToolResultText(string(b)), nil
	}

	ledger := loadSpendLedger(policyConfig.StateDir, policyConfig.ProjectID)
	localBudget := map[string]any{
		"tracked_estimated_spend_usd": ledger.TotalEstimatedUSD,
		"tracked_images_generated":    ledger.TotalImages,
		"last_updated":                ledger.LastUpdated,
	}
	if policyConfig.CreditBudgetUSD > 0 {
		rem := roundUSD(policyConfig.CreditBudgetUSD - ledger.TotalEstimatedUSD)
		if rem < 0 {
			rem = 0
		}
		localBudget["configured_budget_usd"] = policyConfig.CreditBudgetUSD
		localBudget["estimated_remaining_usd"] = rem
	}
	result["local_spend_tracker"] = localBudget

	// Attempt to query Cloud Billing API using ADC.
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	client, err := google.DefaultClient(reqCtx, "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		result["adc_status"] = "missing_or_invalid"
		result["adc_error"] = err.Error()
		result["note"] = "Run 'gcloud auth application-default login' (or set GOOGLE_APPLICATION_CREDENTIALS) to authenticate with your Vertex AI project."
		b, _ := json.MarshalIndent(result, "", "  ")
		return mcp.NewToolResultText(string(b)), nil
	}
	result["adc_status"] = "authenticated"

	billingURL := fmt.Sprintf("https://cloudbilling.googleapis.com/v1/projects/%s/billingInfo", policyConfig.ProjectID)
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, billingURL, nil)
	resp, err := client.Do(req)
	if err != nil {
		result["billing_api_status"] = "request_failed"
		result["billing_api_error"] = err.Error()
	} else {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		if resp.StatusCode == http.StatusOK {
			var info map[string]any
			if err := json.Unmarshal(body, &info); err == nil {
				result["billing_api_status"] = "ok"
				result["billing_info"] = info
				if policyConfig.ExpectedBillingAccount != "" {
					actualName, _ := info["billingAccountName"].(string)
					expectedName := "billingAccounts/" + policyConfig.ExpectedBillingAccount
					result["billing_account_matches"] = (actualName == expectedName)
				}
			}
		} else {
			result["billing_api_status"] = fmt.Sprintf("http_%d", resp.StatusCode)
			result["billing_api_detail"] = string(body)
			result["permission_hint"] = "Checking billingInfo requires 'billing.resourceAssociations.list' (e.g. roles/billing.viewer) and Cloud Billing API enabled."
		}
	}

	result["credit_balance_note"] = "Google Cloud's public Cloud Billing API returns billing account linkage, not real-time promotional credit balances. Check exact remaining credits in Cloud Console (https://console.cloud.google.com/billing) or set VERTEX_CREDIT_BUDGET_USD to enforce a hard local cap."
	b, _ := json.MarshalIndent(result, "", "  ")
	return mcp.NewToolResultText(string(b)), nil
}
