package adapters

import (
	"errors"
	"strings"
	"testing"
	"time"

	mcpErrors "github.com/yyhuni/lunafox/server/internal/mcp/errors"
	scanapp "github.com/yyhuni/lunafox/server/internal/modules/scan/application"
)

func TestOperationRecordProjectsTerminalResponseOrErrorExclusively(t *testing.T) {
	now := time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)
	base := scanapp.MCPScanOperation{
		ID: "11111111-1111-1111-1111-111111111111", ScanID: 4, TargetID: 2,
		Progress: 44, CreatedAt: now, UpdatedAt: now,
	}
	for _, test := range []struct {
		status       string
		progress     int
		wantResponse bool
		wantError    string
	}{
		{status: "pending", progress: 0},
		{status: "running", progress: 44},
		{status: "succeeded", progress: 100, wantResponse: true},
		{status: "failed", progress: 44, wantError: "SCAN_FAILED"},
		{status: "cancelled", progress: 44, wantError: "SCAN_CANCELLED"},
	} {
		t.Run(test.status, func(t *testing.T) {
			operation := base
			operation.Status = test.status
			operation.Progress = test.progress
			record := operationRecord(operation)
			if record.Name != "operations/"+operation.ID || record.Scan != "scans/4" || record.Target != "targets/2" || record.Status != stringUpper(test.status) || record.Progress != test.progress {
				t.Fatalf("operation record = %+v", record)
			}
			if (record.Response != nil) != test.wantResponse || (record.Error != nil) != (test.wantError != "") {
				t.Fatalf("terminal branch = %+v", record)
			}
			if test.wantError != "" && record.Error["code"] != test.wantError {
				t.Fatalf("terminal error = %+v", record.Error)
			}
		})
	}
}

func stringUpper(value string) string {
	if value == "pending" {
		return "PENDING"
	}
	if value == "running" {
		return "RUNNING"
	}
	if value == "succeeded" {
		return "SUCCEEDED"
	}
	if value == "failed" {
		return "FAILED"
	}
	return "CANCELLED"
}

func TestScanStartFailureErrorUsesSharedScanCreateClassification(t *testing.T) {
	field := `configuration.steps["subdomain_discovery"].engineConfig.resolve.resolvers`
	for _, test := range []struct {
		name       string
		err        error
		wantTarget error
		wantCat    mcpErrors.Category
		wantCode   string
		wantField  string
	}{
		{
			name:       "schema violation",
			err:        scanapp.WrapSchemaInvalid(`configuration.steps["subdomain_discovery"]`, "disabled branch only supports enabled", nil),
			wantTarget: mcpErrors.ErrInvalidInput, wantCat: mcpErrors.CategoryInvalidInput,
			wantCode: "SCHEMA_INVALID", wantField: `configuration.steps["subdomain_discovery"]`,
		},
		{
			name: "plan configuration failure",
			err: &scanapp.PlanTaskError{
				Kind: scanapp.PlanTaskConfigError, Field: field,
				PublicMessage: "resolve.resolvers: resource name must be canonical",
				Err:           errors.New("internal detail"),
			},
			wantTarget: mcpErrors.ErrInvalidInput, wantCat: mcpErrors.CategoryInvalidInput,
			wantCode: "ENGINE_CONFIG_INVALID", wantField: field,
		},
		{
			name: "unavailable resource",
			err: &scanapp.PlanTaskError{Kind: scanapp.PlanTaskResourceError, Err: scanapp.NewConfigResourceUnavailableError(
				field, "wordlist", "wordlists/2", errors.New("missing /srv/private/wordlists"),
			)},
			wantTarget: mcpErrors.ErrInvalidInput, wantCat: mcpErrors.CategoryInvalidInput,
			wantCode: "ENGINE_CONFIG_RESOURCE_UNAVAILABLE", wantField: field,
		},
		{
			name:       "engine package dependency",
			err:        &scanapp.PlanTaskError{Kind: scanapp.PlanTaskPackageError, Err: errors.New("open /srv/private/packages/subdomain: no such file")},
			wantTarget: mcpErrors.ErrDependencyUnavailable, wantCat: mcpErrors.CategoryInternal,
		},
		{
			name:       "unclassified failure keeps generic command failure",
			err:        &scanapp.PlanTaskError{Kind: scanapp.PlanTaskProtocolError, Err: errors.New("plan validation failed")},
			wantTarget: mcpErrors.ErrCommandFailed, wantCat: mcpErrors.CategoryInternal,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			mapped := scanStartFailureError(test.err)
			if !errors.Is(mapped, test.wantTarget) {
				t.Fatalf("mapped error = %v, want %v", mapped, test.wantTarget)
			}
			failure := mcpErrors.From(mapped)
			if failure.Category != test.wantCat || failure.Code != test.wantCode || failure.Field != test.wantField {
				t.Fatalf("failure = %+v, want category=%q code=%q field=%q", failure, test.wantCat, test.wantCode, test.wantField)
			}
			if test.wantTarget == mcpErrors.ErrInvalidInput && failure.Reason == "" {
				t.Fatalf("invalid-argument failure must carry a safe reason: %+v", failure)
			}
			for _, secret := range []string{"/srv/private", "internal detail"} {
				if strings.Contains(failure.Reason+failure.Message+failure.Recovery, secret) {
					t.Fatalf("failure leaked internal detail %q: %+v", secret, failure)
				}
			}
		})
	}
}
