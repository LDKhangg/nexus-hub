package http

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/obs"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
	"github.com/labstack/echo/v4"
)

// githubRequestParser is a verified parser that needs the request headers
// (event name and delivery id) to normalize a delivery.
type githubRequestParser interface {
	VerifiedEventParser
	ParseRequest(header http.Header, rawBody []byte) ([]domain.NormalizedEvent, error)
}

// HandleGitHub serves the fixed route /webhook/github/:integrationID.
func (h *WebhookHandler) HandleGitHub(c echo.Context) error {
	id := c.Param("integrationID")
	if !tenant.ValidUUID(id) {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid integration"})
	}
	return h.handleGitHub(c, id)
}

// handleGitHub serves POST /webhook/github/:integrationID. The signature is
// checked before the body is parsed; logs carry ids and codes only.
func (h *WebhookHandler) handleGitHub(c echo.Context, id string) error {
	respond := func(code int, message string) error { return c.JSON(code, map[string]string{"error": message}) }
	ctx := c.Request().Context()
	integration, err := h.integrations.LookupWebhookIntegration(ctx, id)
	if errors.Is(err, tenant.ErrIntegrationNotFound) {
		return respond(http.StatusNotFound, "unknown integration")
	}
	if err != nil {
		return respond(http.StatusServiceUnavailable, "service unavailable")
	}
	if tenant.ValidateGitHubSource(integration) != nil {
		return respond(http.StatusNotFound, "unknown integration")
	}
	if _, err := tenant.ParseGitHubWebhookConfig(integration.Config); err != nil {
		return respond(http.StatusServiceUnavailable, "service unavailable")
	}
	if h.github == nil {
		return respond(http.StatusServiceUnavailable, "service unavailable")
	}
	verified, err := h.parsers.ForIntegration(integration)
	if err != nil {
		return respond(http.StatusServiceUnavailable, "service unavailable")
	}
	parser, ok := verified.(githubRequestParser)
	if !ok {
		return respond(http.StatusServiceUnavailable, "service unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request().Body, maxBodyBytes+1))
	if err != nil {
		if errors.Is(err, echo.ErrStatusRequestEntityTooLarge) {
			return respond(http.StatusRequestEntityTooLarge, "body too large")
		}
		return respond(http.StatusBadRequest, "invalid body")
	}
	if len(raw) > maxBodyBytes {
		return respond(http.StatusRequestEntityTooLarge, "body too large")
	}
	header := c.Request().Header
	if parser.Verify(header, raw) != nil {
		return respond(http.StatusUnauthorized, "invalid signature")
	}
	events, err := parser.ParseRequest(header, raw)
	if errors.Is(err, domain.ErrIgnoredEvent) {
		return c.JSON(http.StatusOK, map[string]string{"status": "ignored"})
	}
	if err != nil {
		return respond(http.StatusBadRequest, "invalid event")
	}
	for i := range events {
		events[i].WorkspaceID = integration.WorkspaceID
		events[i].IntegrationID = integration.ID
		events[i].CorrelationID = obs.Correlation(ctx)
	}
	started := time.Now()
	result, err := h.github.Accept(ctx, events)
	if err != nil {
		obs.Logger(ctx).Warn("github webhook event store failed", "integration_id", integration.ID, "delivery_id", events[0].EventKey, "repo", events[0].Metadata["repo"], "run_id", events[0].Metadata["run_id"], "duration_ms", time.Since(started).Milliseconds(), "error_code", "store_failed")
		return respond(http.StatusServiceUnavailable, "service unavailable")
	}
	status := "queued"
	if result.Accepted == 0 {
		status = "ignored"
		if result.Duplicates > 0 {
			status = "duplicate"
		}
	}
	obs.Logger(ctx).Info("github webhook event stored", "integration_id", integration.ID, "delivery_id", events[0].EventKey, "repo", events[0].Metadata["repo"], "run_id", events[0].Metadata["run_id"], "accepted", result.Accepted, "duplicates", result.Duplicates, "duration_ms", time.Since(started).Milliseconds())
	return c.JSON(http.StatusOK, map[string]any{"status": status, "accepted": result.Accepted, "duplicates": result.Duplicates, "ignored": result.Ignored})
}
