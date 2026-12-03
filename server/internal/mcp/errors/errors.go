package errors

import (
	"context"
	"errors"
	"strings"

	catalogdomain "github.com/yyhuni/lunafox/server/internal/modules/catalog/domain"
	identitydomain "github.com/yyhuni/lunafox/server/internal/modules/identity/domain"
)

var (
	// ErrInvalidInput is a stable tool input category.
	ErrInvalidInput = errors.New("invalid input")
	// ErrNotFound is a stable missing-resource category.
	ErrNotFound = errors.New("resource not found")
	// ErrAlreadyExists is a stable active-name conflict category.
	ErrAlreadyExists = errors.New("resource already exists")
	// ErrDeadlineExceeded is the public deadline category.
	ErrDeadlineExceeded = errors.New("deadline exceeded")
	// ErrResultTooLarge protects the structured result budget.
	ErrResultTooLarge = errors.New("result exceeds MCP size budget")
	// ErrCommandFailed is an expected business-command failure whose cause must
	// remain private while tools/call still receives recovery guidance.
	ErrCommandFailed = errors.New("command could not be completed")
	// ErrDependencyUnavailable marks a Server dependency (for example an
	// installed Engine package) that is missing or incompatible. It is kept
	// distinct from ErrCommandFailed so the caller does not retry a request
	// that cannot succeed by changing configuration.
	ErrDependencyUnavailable = errors.New("server dependency unavailable")
	// ErrInternal is intentionally generic; callers must not expose wrapped
	// database, SQL, stack, or filesystem details to an MCP client.
	ErrInternal = errors.New("internal MCP failure")
)

// Category is the bounded public category vocabulary for tool failures.
type Category string

const (
	CategoryInvalidInput   Category = "INVALID_ARGUMENT"
	CategoryNotFound       Category = "NOT_FOUND"
	CategoryAlreadyExists  Category = "ALREADY_EXISTS"
	CategoryDeadline       Category = "DEADLINE_EXCEEDED"
	CategoryResultTooLarge Category = "RESULT_TOO_LARGE"
	CategoryInternal       Category = "INTERNAL"
)

// ToolFailure is an expected domain failure safe for tools/call isError=true.
// Code, Field, and Reason are optional, boundary-safe location facts: they are
// never populated from wrapped causes, host paths, SQL, or file contents.
type ToolFailure struct {
	Category Category
	Message  string
	Recovery string
	Code     string
	Field    string
	Reason   string
}

// InputViolationError is a caller-correctable request failure that can name one
// exact field. The public message stays generic; Field and Reason carry the
// safe location contract so a client can fix the request instead of treating
// the failure as an engine outage.
type InputViolationError struct {
	Code   string
	Field  string
	Reason string
}

// NewInputViolation builds one boundary-safe field violation.
func NewInputViolation(code, field, reason string) error {
	return &InputViolationError{
		Code:   strings.TrimSpace(code),
		Field:  strings.TrimSpace(field),
		Reason: strings.TrimSpace(reason),
	}
}

func (err *InputViolationError) Error() string {
	if err == nil {
		return string(CategoryInvalidInput)
	}
	if err.Reason == "" {
		return string(CategoryInvalidInput)
	}
	return string(CategoryInvalidInput) + ": " + err.Reason
}

// Is keeps errors.Is(err, ErrInvalidInput) true so adapters treat a violation
// as an expected tool failure rather than a protocol error.
func (err *InputViolationError) Is(target error) bool { return target == ErrInvalidInput }

func (failure ToolFailure) Error() string { return string(failure.Category) + ": " + failure.Message }

// From maps internal errors to stable, non-sensitive public tool diagnostics.
func From(err error) ToolFailure {
	if err == nil {
		return ToolFailure{}
	}
	var violation *InputViolationError
	if errors.As(err, &violation) && violation != nil {
		return ToolFailure{
			Category: CategoryInvalidInput,
			Message:  "The request parameters are not supported.",
			Recovery: "Correct the reported field and retry.",
			Code:     violation.Code,
			Field:    violation.Field,
			Reason:   violation.Reason,
		}
	}
	switch {
	case errors.Is(err, ErrAlreadyExists):
		return ToolFailure{Category: CategoryAlreadyExists, Message: "The requested resource already exists.", Recovery: "Choose a different name and retry."}
	case errors.Is(err, ErrInvalidInput):
		return ToolFailure{Category: CategoryInvalidInput, Message: "The request parameters are not supported.", Recovery: "Adjust the allowed filters, page size, or page token and retry."}
	case errors.Is(err, ErrNotFound):
		return ToolFailure{Category: CategoryNotFound, Message: "The requested resource was not found.", Recovery: "Verify the resource ID and try again."}
	case errors.Is(err, ErrDeadlineExceeded):
		return ToolFailure{Category: CategoryDeadline, Message: "The operation exceeded the execution deadline.", Recovery: "Narrow the request and retry."}
	case errors.Is(err, ErrResultTooLarge):
		return ToolFailure{Category: CategoryResultTooLarge, Message: "The result is too large to return.", Recovery: "Narrow the filter or reduce page_size and retry."}
	case errors.Is(err, ErrCommandFailed):
		return ToolFailure{Category: CategoryInternal, Message: "The requested operation could not be completed.", Recovery: "Retry later or verify the referenced resource."}
	case errors.Is(err, ErrDependencyUnavailable):
		return ToolFailure{Category: CategoryInternal, Message: "A required Server dependency is unavailable.", Recovery: "Retry later or ask an operator to verify the installed Engine package."}
	default:
		return ToolFailure{Category: CategoryInternal, Message: "The query could not be completed.", Recovery: "Retry later or narrow the request."}
	}
}

// IsExpected reports whether an error can be represented as a normal
// tools/call result with isError=true. Unknown errors stay protocol errors.
func IsExpected(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, ErrInvalidInput) ||
		errors.Is(err, ErrDependencyUnavailable) ||
		errors.Is(err, ErrAlreadyExists) ||
		errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrDeadlineExceeded) ||
		errors.Is(err, ErrResultTooLarge) ||
		errors.Is(err, ErrCommandFailed)
}

// MapDomainError converts approved shared command sentinels to safe MCP
// categories. It intentionally drops wrapped storage and validation details.
func MapDomainError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch {
	case errors.Is(err, identitydomain.ErrOrganizationExists):
		return ErrAlreadyExists
	case errors.Is(err, identitydomain.ErrOrganizationNotFound), errors.Is(err, catalogdomain.ErrTargetOrgNotFound), errors.Is(err, catalogdomain.ErrTargetNotFound):
		return ErrNotFound
	case errors.Is(err, catalogdomain.ErrInvalidTarget):
		return ErrInvalidInput
	case errors.Is(err, catalogdomain.ErrTargetOrgBindingFail):
		return ErrCommandFailed
	default:
		return err
	}
}
