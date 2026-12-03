package application

import (
	"errors"
	"strings"
)

// ScanCreateFailureClass is the closed public classification of a Scan create
// failure. HTTP and MCP boundaries must consume this classification instead of
// re-deriving categories from wrapped errors: otherwise the two surfaces drift
// and a caller-correctable configuration problem is reported as INTERNAL.
type ScanCreateFailureClass string

const (
	// ScanCreateFailureInvalidArgument marks caller-correctable request state:
	// Step envelope, engineConfig, parameter, or resource-selection shape.
	ScanCreateFailureInvalidArgument ScanCreateFailureClass = "invalidArgument"
	// ScanCreateFailureResourceUnavailable marks a confirmed deployment-state
	// failure of the selected resource (missing row, missing file, drift).
	ScanCreateFailureResourceUnavailable ScanCreateFailureClass = "resourceUnavailable"
	// ScanCreateFailureResourceValidationUnavailable marks a transient
	// dependency failure that prevents deciding resource availability.
	ScanCreateFailureResourceValidationUnavailable ScanCreateFailureClass = "resourceValidationUnavailable"
	// ScanCreateFailureDependencyUnavailable marks a Server dependency that is
	// not installed or not compatible with the pinned plan (Engine Package).
	ScanCreateFailureDependencyUnavailable ScanCreateFailureClass = "dependencyUnavailable"
)

// ScanCreateFailure is the boundary-safe projection of one Scan create
// failure. Code is the stable public reason, Field is the canonical
// configuration path when the caller can act on a specific field, and Reason
// is a boundary-safe description. No Server-internal cause is carried here.
type ScanCreateFailure struct {
	Class  ScanCreateFailureClass
	Code   string
	Field  string
	Reason string
}

const (
	scanCreateCodeEngineConfigInvalid         = "ENGINE_CONFIG_INVALID"
	scanCreateCodeSchemaInvalid               = "SCHEMA_INVALID"
	scanCreateCodeResourceUnavailable         = "ENGINE_CONFIG_RESOURCE_UNAVAILABLE"
	scanCreateCodeResourceValidationUnavail   = "ENGINE_CONFIG_RESOURCE_VALIDATION_UNAVAILABLE"
	scanCreateCodeEnginePackageUnavailable    = "SCAN_ENGINE_PACKAGE_UNAVAILABLE"
	scanCreateReasonEngineConfigInvalid       = "Engine configuration is invalid"
	scanCreateReasonResourceUnavailable       = "Selected Engine configuration resource is unavailable"
	scanCreateReasonResourceValidationBlocked = "Engine configuration resource validation could not complete"
	scanCreateReasonEnginePackageUnavailable  = "The required Engine package is not available"
)

// ClassifyScanCreateFailure projects a Scan create error onto the shared public
// classification. It reports false for errors that stay Server-internal so
// adapters keep their existing generic INTERNAL handling.
func ClassifyScanCreateFailure(err error) (ScanCreateFailure, bool) {
	if err == nil {
		return ScanCreateFailure{}, false
	}
	var planErr *PlanTaskError
	if errors.As(err, &planErr) && planErr != nil {
		switch planErr.Kind {
		case PlanTaskConfigError:
			return ScanCreateFailure{
				Class:  ScanCreateFailureInvalidArgument,
				Code:   scanCreateCodeEngineConfigInvalid,
				Field:  strings.TrimSpace(planErr.Field),
				Reason: firstNonEmpty(strings.TrimSpace(planErr.PublicMessage), scanCreateReasonEngineConfigInvalid),
			}, true
		case PlanTaskResourceError:
			var resourceErr *ConfigResourceValidationError
			if errors.As(planErr.Err, &resourceErr) && resourceErr != nil {
				return classifyConfigResourceFailure(resourceErr)
			}
			// A resource failure without a typed resource view is Server
			// assembly, not caller input.
			return ScanCreateFailure{}, false
		case PlanTaskPackageError:
			return ScanCreateFailure{
				Class:  ScanCreateFailureDependencyUnavailable,
				Code:   scanCreateCodeEnginePackageUnavailable,
				Reason: scanCreateReasonEnginePackageUnavailable,
			}, true
		default:
			return ScanCreateFailure{}, false
		}
	}
	var resourceErr *ConfigResourceValidationError
	if errors.As(err, &resourceErr) && resourceErr != nil {
		return classifyConfigResourceFailure(resourceErr)
	}
	var inputErr *ConfigResourceInputError
	if errors.As(err, &inputErr) && inputErr != nil {
		return ScanCreateFailure{
			Class:  ScanCreateFailureInvalidArgument,
			Code:   scanCreateCodeEngineConfigInvalid,
			Field:  strings.TrimSpace(inputErr.Field),
			Reason: inputErr.Error(),
		}, true
	}
	var taskErr *TaskExecutionError
	if errors.As(err, &taskErr) && taskErr != nil {
		return ScanCreateFailure{
			Class:  ScanCreateFailureInvalidArgument,
			Code:   firstNonEmpty(strings.TrimSpace(taskErr.Code), scanCreateCodeSchemaInvalid),
			Field:  strings.TrimSpace(taskErr.Field),
			Reason: firstNonEmpty(strings.TrimSpace(taskErr.Message), "The submitted configuration is invalid"),
		}, true
	}
	if errors.Is(err, ErrScanEngineConfigInvalid) {
		return ScanCreateFailure{
			Class:  ScanCreateFailureInvalidArgument,
			Code:   scanCreateCodeEngineConfigInvalid,
			Reason: scanCreateReasonEngineConfigInvalid,
		}, true
	}
	return ScanCreateFailure{}, false
}

func classifyConfigResourceFailure(resourceErr *ConfigResourceValidationError) (ScanCreateFailure, bool) {
	field := strings.TrimSpace(resourceErr.ConfigResourceValidationField())
	switch ConfigResourceValidationCause(resourceErr.ConfigResourceValidationCause()) {
	case ConfigResourceUnavailable:
		return ScanCreateFailure{
			Class:  ScanCreateFailureResourceUnavailable,
			Code:   scanCreateCodeResourceUnavailable,
			Field:  field,
			Reason: scanCreateReasonResourceUnavailable,
		}, true
	case ConfigResourceValidationUnavailable:
		return ScanCreateFailure{
			Class:  ScanCreateFailureResourceValidationUnavailable,
			Code:   scanCreateCodeResourceValidationUnavail,
			Field:  field,
			Reason: scanCreateReasonResourceValidationBlocked,
		}, true
	default:
		return ScanCreateFailure{}, false
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
