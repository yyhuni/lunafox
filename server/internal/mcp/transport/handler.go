// Package transport exposes LunaFox's stateless Streamable HTTP MCP endpoint.
package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yyhuni/lunafox/server/internal/mcp/admission"
	"github.com/yyhuni/lunafox/server/internal/mcp/audit"
	"github.com/yyhuni/lunafox/server/internal/mcp/principal"
	"github.com/yyhuni/lunafox/server/internal/mcp/tools"
	identityapp "github.com/yyhuni/lunafox/server/internal/modules/identity/application"
	identitydomain "github.com/yyhuni/lunafox/server/internal/modules/identity/domain"
)

const (
	// ProtocolVersion is the newest MCP revision this endpoint serves. It is also the only
	// revision whose per-request header contract this boundary enforces.
	ProtocolVersion = "2026-07-28"

	protocolVersion20251125 = "2025-11-25"
	protocolVersion20250618 = "2025-06-18"
	protocolVersion20250326 = "2025-03-26"
	protocolVersion20241105 = "2024-11-05"

	maxRequestBody = 256 << 10
	toolDeadline   = 25 * time.Second

	// codeUnsupportedProtocolVersion is the SEP-2575 JSON-RPC code for a revision this endpoint
	// cannot serve; the payload carries the supported set so a client can renegotiate.
	codeUnsupportedProtocolVersion = -32022
)

// supportedProtocolVersions mirrors the published revisions served by the pinned official SDK
// (github.com/modelcontextprotocol/go-sdk v1.7.0). It is a deliberate duplicate of an upstream
// fact: TestHandlerServesEveryDeclaredProtocolRevision fails when the SDK stops serving one of
// them, so this list cannot drift silently. A revision outside the set is rejected with -32022
// here because the SDK answers an unknown legacy header with a text/plain 400, which is not a
// JSON-RPC error a client can act on.
var supportedProtocolVersions = []string{
	ProtocolVersion,
	protocolVersion20251125,
	protocolVersion20250618,
	protocolVersion20250326,
	protocolVersion20241105,
}

// KeyAuthenticator resolves a bearer credential without exposing its plaintext
// or digest to transport callers.
type KeyAuthenticator interface {
	Authenticate(context.Context, string) (*identitydomain.MCPKey, error)
}

// Dependencies supplies the explicit MCP boundary dependencies.
type Dependencies struct {
	Authenticator KeyAuthenticator
	Registry      *tools.Registry
	Limiter       *admission.Limiter
	Audit         audit.Emitter
}

// Handler enforces LunaFox admission policy before dispatching to the official SDK.
type Handler struct {
	authenticator KeyAuthenticator
	registry      *tools.Registry
	limiter       *admission.Limiter
	audit         audit.Emitter
	streamable    http.Handler
}

// NewHandler creates the stateless HTTP handler registered at /mcp.
func NewHandler(deps Dependencies) *Handler {
	if deps.Authenticator == nil || deps.Registry == nil || deps.Limiter == nil || deps.Audit == nil {
		panic("MCP transport dependencies are required")
	}
	handler := &Handler{
		authenticator: deps.Authenticator,
		registry:      deps.Registry,
		limiter:       deps.Limiter,
		audit:         deps.Audit,
	}
	handler.streamable = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		server := mcp.NewServer(&mcp.Implementation{
			Name:        "lunafox",
			Title:       "LunaFox",
			Description: "LunaFox investigation and constrained-creation tools.",
			Version:     "1.0.0",
		}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}})
		deps.Registry.Register(server)
		server.AddReceivingMiddleware(toolDeadlineMiddleware)
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		DisableLocalhostProtection:   true,
		MaxRequestBodyBytes:          maxRequestBody,
		PropagateRequestCancellation: true,
	})
	return handler
}

// NewIdentityHandler is the production constructor for identity's key lifecycle service.
func NewIdentityHandler(keyService *identityapp.MCPKeyLifecycleService, registry *tools.Registry) *Handler {
	return NewHandler(Dependencies{
		Authenticator: keyService,
		Registry:      registry,
		Limiter:       admission.NewLimiter(60, 10, 4),
		Audit:         audit.NewLogger(),
	})
}

// ServeHTTP validates the fixed HTTP contract before letting the SDK parse MCP.
func (handler *Handler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	startedAt := time.Now()
	observed := &responseObserver{ResponseWriter: response, ctx: request.Context()}
	requestID := request.Header.Get("Request-Id")
	inspection := inspectRequest(nil)

	if request.Method != http.MethodPost {
		observed.Header().Set("Allow", http.MethodPost)
		observed.WriteHeader(http.StatusMethodNotAllowed)
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, "METHOD_NOT_ALLOWED", "", observed.bytes)
		return
	}
	if request.ContentLength > maxRequestBody {
		observed.WriteHeader(http.StatusRequestEntityTooLarge)
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, "BODY_TOO_LARGE", "", observed.bytes)
		return
	}
	body, err := readRequestBody(observed, request)
	if err != nil {
		status := http.StatusBadRequest
		category := "BAD_REQUEST"
		if errors.As(err, new(*http.MaxBytesError)) {
			status = http.StatusRequestEntityTooLarge
			category = "BODY_TOO_LARGE"
		}
		observed.WriteHeader(status)
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, category, "", observed.bytes)
		return
	}
	mediaType, _, mediaErr := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if mediaErr != nil || !strings.EqualFold(mediaType, "application/json") {
		observed.WriteHeader(http.StatusBadRequest)
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, "BAD_REQUEST", "", observed.bytes)
		return
	}
	inspection = inspectRequest(body)
	// Negotiation is delegated to the SDK: this boundary only decides whether the requested
	// revision is one the SDK can serve at all. It must not require 2026-07-28 here, because
	// every released client opens with initialize under an earlier revision.
	requestedVersion, declaresVersion := declaredProtocolVersion(request.Header)
	if declaresVersion && !isSupportedProtocolVersion(requestedVersion) {
		writeUnsupportedProtocolVersion(observed, body, requestedVersion)
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, "UNSUPPORTED_PROTOCOL", "-32022", observed.bytes)
		return
	}
	if !validateStandardHeaders(body, request.Header, requestedVersion) {
		writeInvalidRequest(observed, body, "invalid MCP request headers")
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, "BAD_REQUEST", "-32602", observed.bytes)
		return
	}

	secret, ok := bearerSecret(request.Header.Get("Authorization"))
	if !ok {
		writeUnauthorized(observed)
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, "AUTHENTICATION_FAILED", "", observed.bytes)
		return
	}
	key, err := handler.authenticator.Authenticate(request.Context(), secret)
	if err != nil || key == nil || key.ID <= 0 || key.UserID <= 0 {
		writeUnauthorized(observed)
		handler.emitAudit(startedAt, requestID, principal.Principal{}, inspection, "AUTHENTICATION_FAILED", "", observed.bytes)
		return
	}
	actor := principal.Principal{UserID: key.UserID, KeyRecordID: key.ID}
	if allowed, retryAfter := handler.limiter.Allow(key.ID); !allowed {
		writeRateLimited(observed, retryAfter)
		handler.emitAudit(startedAt, requestID, actor, inspection, "RATE_LIMITED", "", observed.bytes)
		return
	}

	release := func() {}
	if inspection.Method == "tools/call" {
		var acquired bool
		release, acquired = handler.limiter.Acquire(key.ID)
		if !acquired {
			writeRateLimited(observed, time.Second)
			handler.emitAudit(startedAt, requestID, actor, inspection, "CONCURRENCY_LIMITED", "", observed.bytes)
			return
		}
		defer release()
	}

	state := &tools.CallState{Tool: inspection.Tool}
	request.Body = io.NopCloser(bytes.NewReader(body))
	request = request.WithContext(tools.WithCallState(principal.With(request.Context(), actor), state))
	handler.streamable.ServeHTTP(observed, request)
	if request.Context().Err() != nil {
		state.Mark("CANCELLED", "")
	}

	tool, category, errorCode := state.Snapshot()
	if tool == "" {
		tool = inspection.Tool
	}
	if category == "" {
		category = "SUCCESS"
		if observed.status >= 400 {
			category = "PROTOCOL_ERROR"
		}
	}
	if errorCode == "" && observed.status == http.StatusNotFound {
		errorCode = "-32601"
	}
	if errorCode == "" && inspection.Method == "tools/call" && inspection.Tool != "" && !handler.registry.HasTool(inspection.Tool) {
		errorCode = "-32602"
	}
	handler.emitAudit(startedAt, requestID, actor, requestInspection{Method: inspection.Method, Tool: tool}, category, errorCode, observed.bytes)
}

func toolDeadlineMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, request)
		}
		deadlineCtx, cancel := context.WithTimeout(ctx, toolDeadline)
		defer cancel()
		return next(deadlineCtx, method, request)
	}
}

func readRequestBody(response http.ResponseWriter, request *http.Request) ([]byte, error) {
	request.Body = http.MaxBytesReader(response, request.Body, maxRequestBody)
	body, err := io.ReadAll(request.Body)
	if closeErr := request.Body.Close(); err == nil {
		err = closeErr
	}
	return body, err
}

func bearerSecret(value string) (string, bool) {
	parts := strings.Fields(value)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

func writeUnauthorized(response http.ResponseWriter) {
	response.Header().Set("WWW-Authenticate", `Bearer realm="lunafox-mcp"`)
	response.WriteHeader(http.StatusUnauthorized)
}

func writeRateLimited(response http.ResponseWriter, retryAfter time.Duration) {
	response.Header().Set("Retry-After", strconv.Itoa(admission.RetryAfterSeconds(retryAfter)))
	response.WriteHeader(http.StatusTooManyRequests)
}

func (handler *Handler) emitAudit(startedAt time.Time, requestID string, actor principal.Principal, inspection requestInspection, category, errorCode string, responseBytes int) {
	handler.audit.Emit(audit.Event{
		RequestID: requestID, UserID: actor.UserID, KeyRecordID: actor.KeyRecordID,
		Method: inspection.Method, Tool: inspection.Tool, ResultCategory: category, ErrorCode: errorCode,
		Duration: time.Since(startedAt), ResponseBytes: responseBytes,
	})
}

type requestInspection struct {
	Method string
	Tool   string
}

func inspectRequest(body []byte) requestInspection {
	var envelope struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return requestInspection{}
	}
	return requestInspection{Method: envelope.Method, Tool: envelope.Params.Name}
}

// validateStandardHeaders keeps the SDK's transport-specific -32020 header code from escaping
// this boundary. The mirror checks themselves are the 2026-07-28 per-request contract: Mcp-Method,
// Mcp-Name and _meta agreement did not exist before that revision, and released clients on earlier
// revisions never send them. Enforcing them unconditionally is what made every standard client
// fail, so they apply only when the request declares 2026-07-28.
func validateStandardHeaders(body []byte, headers http.Header, version string) bool {
	if version != ProtocolVersion {
		return true
	}
	var envelope struct {
		Method string `json:"method"`
		Params struct {
			Name string         `json:"name"`
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Method == "" {
		return true
	}
	if method := headers.Get("Mcp-Method"); method == "" || method != envelope.Method {
		return false
	}
	if envelope.Method == "tools/call" && (headers.Get("Mcp-Name") == "" || headers.Get("Mcp-Name") != envelope.Params.Name) {
		return false
	}
	if metaVersion, ok := envelope.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string); ok && metaVersion != headers.Get("MCP-Protocol-Version") {
		return false
	}
	return true
}

func writeInvalidRequest(response http.ResponseWriter, body []byte, message string) {
	response.Header().Set("Content-Type", "application/json")
	response.WriteHeader(http.StatusBadRequest)
	_, _ = response.Write([]byte(`{"jsonrpc":"2.0","id":` + string(requestEnvelopeID(body)) + `,"error":{"code":-32602,"message":"` + message + `"}}`))
}

// writeUnsupportedProtocolVersion answers a revision this endpoint cannot serve with the MCP
// UnsupportedProtocolVersionError so the client can retry with a revision it supports. The empty
// body this replaces left clients and operators unable to tell a version mismatch from a server
// fault.
func writeUnsupportedProtocolVersion(response http.ResponseWriter, body []byte, requested string) {
	payload := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				Supported []string `json:"supported"`
				Requested string   `json:"requested"`
			} `json:"data"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      requestEnvelopeID(body),
	}
	payload.Error.Code = codeUnsupportedProtocolVersion
	payload.Error.Message = "unsupported protocol version"
	payload.Error.Data.Supported = supportedProtocolVersions
	payload.Error.Data.Requested = requested

	response.Header().Set("Content-Type", "application/json")
	response.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(response).Encode(payload)
}

// declaredProtocolVersion reports the revision a negotiated request claims through the header.
// The header is the only authority here on purpose: an initialize body names the revision the
// client offers, and the specification requires the server to answer with a revision it supports
// instead of rejecting the offer. Those bodies are left to the SDK's negotiation; only a request
// that claims a revision it was not granted is stopped before it reaches the SDK.
func declaredProtocolVersion(headers http.Header) (string, bool) {
	version := headers.Get("MCP-Protocol-Version")
	if version == "" {
		return "", false
	}
	return version, true
}

func isSupportedProtocolVersion(version string) bool {
	for _, supported := range supportedProtocolVersions {
		if supported == version {
			return true
		}
	}
	return false
}

func requestEnvelopeID(body []byte) json.RawMessage {
	var envelope struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(body, &envelope)
	if len(envelope.ID) == 0 {
		return json.RawMessage("null")
	}
	return envelope.ID
}
