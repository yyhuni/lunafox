package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/yyhuni/lunafox/server/internal/modules/httpdto"
	service "github.com/yyhuni/lunafox/server/internal/modules/scan/application"
)

// writeScanCreateFailure maps the shared Scan create classification onto the
// HTTP contract. It returns false for errors that stay Server-internal so the
// caller keeps its existing fallback, and it must run after the typed
// config-resource writer so confirmed resource states keep their established
// codes. Only boundary-safe classification text is emitted here; the wrapped
// cause remains Server-local.
func writeScanCreateFailure(c *gin.Context, err error) bool {
	failure, ok := service.ClassifyScanCreateFailure(err)
	if !ok {
		return false
	}
	switch failure.Class {
	case service.ScanCreateFailureInvalidArgument:
		// Keep the established wording so callers that only match on the code
		// and message see no change; the field detail is additive.
		const message = "complete Engine configuration is invalid; reload the workflow Profile and review the configuration"
		if failure.Field == "" {
			httpdto.Error(c, http.StatusBadRequest, failure.Code, message)
			return true
		}
		httpdto.WriteFieldViolationError(c, http.StatusBadRequest, failure.Code, message, httpdto.WorkflowFieldViolation{
			Field:       failure.Field,
			Description: failure.Reason,
			Reason:      failure.Code,
		})
	case service.ScanCreateFailureDependencyUnavailable:
		httpdto.ErrorWithStatusAndTypedDetails(c, http.StatusServiceUnavailable, failure.Code, "UNAVAILABLE", "A required Server dependency is not available", nil)
	default:
		return false
	}
	return true
}
