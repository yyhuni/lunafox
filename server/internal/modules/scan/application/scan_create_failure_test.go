package application

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestClassifyScanCreateFailureProjectsCallerCorrectableFailures(t *testing.T) {
	field := `configuration.steps["subdomain_discovery"].engineConfig.resolve.resolvers`
	tests := []struct {
		name      string
		err       error
		wantClass ScanCreateFailureClass
		wantCode  string
		wantField string
		wantOK    bool
	}{
		{
			name:      "schema violation keeps its field",
			err:       WrapSchemaInvalid(`configuration.steps["subdomain_discovery"]`, "disabled branch only supports enabled", nil),
			wantClass: ScanCreateFailureInvalidArgument, wantCode: TaskExecutionErrorCodeSchemaInvalid,
			wantField: `configuration.steps["subdomain_discovery"]`, wantOK: true,
		},
		{
			name:      "plan configuration failure carries field and safe reason",
			err:       planTaskConfigError(field, "resolve.resolvers: resource name must be canonical", errors.New("internal detail")),
			wantClass: ScanCreateFailureInvalidArgument, wantCode: "ENGINE_CONFIG_INVALID",
			wantField: field, wantOK: true,
		},
		{
			name:      "plan resource-selection failure keeps the input error field",
			err:       planTaskConfigError(field, (&ConfigResourceInputError{Field: field, ResourceKind: "wordlist"}).Error(), &ConfigResourceInputError{Field: field, ResourceKind: "wordlist"}),
			wantClass: ScanCreateFailureInvalidArgument, wantCode: "ENGINE_CONFIG_INVALID",
			wantField: field, wantOK: true,
		},
		{
			name:      "unavailable resource keeps its classification",
			err:       planTaskError(PlanTaskResourceError, NewConfigResourceUnavailableError(field, "wordlist", "wordlists/2", errors.New("missing /srv/private/wordlists"))),
			wantClass: ScanCreateFailureResourceUnavailable, wantCode: "ENGINE_CONFIG_RESOURCE_UNAVAILABLE",
			wantField: field, wantOK: true,
		},
		{
			name:      "transient resource validation keeps its classification",
			err:       planTaskError(PlanTaskResourceError, NewConfigResourceValidationUnavailableError(field, "wordlist", "wordlists/2", errors.New("database unavailable"))),
			wantClass: ScanCreateFailureResourceValidationUnavailable, wantCode: "ENGINE_CONFIG_RESOURCE_VALIDATION_UNAVAILABLE",
			wantField: field, wantOK: true,
		},
		{
			name:      "engine package failure is a dependency failure",
			err:       planTaskError(PlanTaskPackageError, errors.New("open /srv/private/packages/subdomain: no such file")),
			wantClass: ScanCreateFailureDependencyUnavailable, wantCode: "SCAN_ENGINE_PACKAGE_UNAVAILABLE", wantOK: true,
		},
		{
			name:      "standalone input error is invalid argument",
			err:       &ConfigResourceInputError{Field: field, ResourceKind: "wordlist"},
			wantClass: ScanCreateFailureInvalidArgument, wantCode: "ENGINE_CONFIG_INVALID", wantField: field, wantOK: true,
		},
		{
			name:      "standalone unavailable resource",
			err:       NewConfigResourceUnavailableError(field, "wordlist", "wordlists/2", errors.New("missing")),
			wantClass: ScanCreateFailureResourceUnavailable, wantCode: "ENGINE_CONFIG_RESOURCE_UNAVAILABLE", wantField: field, wantOK: true,
		},
		{
			name:      "sentinel-only engine configuration failure",
			err:       fmt.Errorf("%w: legacy detail", ErrScanEngineConfigInvalid),
			wantClass: ScanCreateFailureInvalidArgument, wantCode: "ENGINE_CONFIG_INVALID", wantOK: true,
		},
		{name: "protocol failure stays internal", err: planTaskError(PlanTaskProtocolError, errors.New("plan validation failed"))},
		{name: "unclassified error stays internal", err: errors.New("boom")},
		{name: "nil", err: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			failure, ok := ClassifyScanCreateFailure(test.err)
			if ok != test.wantOK {
				t.Fatalf("ClassifyScanCreateFailure() ok = %v, failure = %+v", ok, failure)
			}
			if !test.wantOK {
				return
			}
			if failure.Class != test.wantClass || failure.Code != test.wantCode || failure.Field != test.wantField {
				t.Fatalf("failure = %+v, want class=%q code=%q field=%q", failure, test.wantClass, test.wantCode, test.wantField)
			}
			if failure.Reason == "" {
				t.Fatalf("failure must carry a safe reason: %+v", failure)
			}
			for _, secret := range []string{"/srv/private", "internal detail", "database unavailable"} {
				if strings.Contains(failure.Reason, secret) {
					t.Fatalf("reason %q leaked internal detail %q", failure.Reason, secret)
				}
			}
		})
	}
}
