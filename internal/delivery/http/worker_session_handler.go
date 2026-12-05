package http

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/labstack/echo/v4"
)

// maxSayRunes is the longest note `nexus say` may post.
const maxSayRunes = 500

type sessionCIRequest struct {
	LeaseToken string `json:"lease_token"`
}

type sessionSayRequest struct {
	LeaseToken string `json:"lease_token"`
	Text       string `json:"text"`
}

// WithSessionHelper enables the ci and say endpoints of the session helper.
func (h *WorkerHandler) WithSessionHelper(helper behavior.WorkerSessionHelper) *WorkerHandler {
	h.sessionHelper = helper
	return h
}

// sessionJob checks the lease of the job the same way Heartbeat does. A
// wrong, expired or foreign lease, or a finished job, is 409 and posts
// nothing. It returns ok=false after writing the response.
func (h *WorkerHandler) sessionJob(c echo.Context, leaseToken string) (behavior.WorkerJob, bool, error) {
	device, ok := WorkerDeviceFrom(c)
	if !ok || h.leases == nil || h.sessionHelper == nil {
		return behavior.WorkerJob{}, false, workerError(c, http.StatusNotFound, "not found")
	}
	job, err := h.leases.Heartbeat(c.Request().Context(), device, c.Param("id"), leaseToken)
	if err != nil {
		if errors.Is(err, behavior.ErrNotFound) || errors.Is(err, behavior.ErrConflict) {
			return behavior.WorkerJob{}, false, workerError(c, http.StatusConflict, "conflict")
		}
		return behavior.WorkerJob{}, false, workerStoreError(c, err)
	}
	return job, true, nil
}

// helperLog records ids, the kind and the status code only, never the text.
func helperLog(kind, jobID string, status int) {
	log.Printf("worker: session helper kind=%s job=%s status=%d", kind, jobID, status)
}

// CI answers the helper's `nexus ci` with the CI text of the session branch.
func (h *WorkerHandler) CI(c echo.Context) error {
	var req sessionCIRequest
	if err := decodeWorkerBody(c, &req); err != nil {
		return workerBodyError(c, err)
	}
	if req.LeaseToken == "" {
		return workerError(c, http.StatusBadRequest, "invalid request")
	}
	job, ok, err := h.sessionJob(c, req.LeaseToken)
	if !ok {
		return err
	}
	text, err := h.sessionHelper.SessionCI(c.Request().Context(), job)
	switch {
	case err == nil:
		helperLog("ci", job.ID, http.StatusOK)
		return c.JSON(http.StatusOK, map[string]string{"text": text})
	case errors.Is(err, behavior.ErrNotSessionJob), errors.Is(err, behavior.ErrConflict):
		helperLog("ci", job.ID, http.StatusConflict)
		return workerError(c, http.StatusConflict, "conflict")
	case errors.Is(err, behavior.ErrNotAvailable):
		helperLog("ci", job.ID, http.StatusNotFound)
		return workerError(c, http.StatusNotFound, "not found")
	}
	helperLog("ci", job.ID, http.StatusInternalServerError)
	return workerError(c, http.StatusInternalServerError, "internal error")
}

// Say posts the helper's `nexus say` text in the session topic.
func (h *WorkerHandler) Say(c echo.Context) error {
	var req sessionSayRequest
	if err := decodeWorkerBody(c, &req); err != nil {
		return workerBodyError(c, err)
	}
	// encoding/json turns invalid UTF-8 into U+FFFD, so reject that rune.
	text := strings.TrimSpace(req.Text)
	if req.LeaseToken == "" || strings.ContainsRune(text, utf8.RuneError) || text == "" || utf8.RuneCountInString(text) > maxSayRunes {
		return workerError(c, http.StatusBadRequest, "invalid request")
	}
	job, ok, err := h.sessionJob(c, req.LeaseToken)
	if !ok {
		return err
	}
	err = h.sessionHelper.SessionSay(c.Request().Context(), job, text)
	switch {
	case err == nil:
		helperLog("say", job.ID, http.StatusOK)
		return c.JSON(http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, behavior.ErrSessionSayLimit):
		helperLog("say", job.ID, http.StatusTooManyRequests)
		return workerError(c, http.StatusTooManyRequests, "say limit reached")
	case errors.Is(err, behavior.ErrNotSessionJob), errors.Is(err, behavior.ErrConflict):
		helperLog("say", job.ID, http.StatusConflict)
		return workerError(c, http.StatusConflict, "conflict")
	}
	helperLog("say", job.ID, http.StatusInternalServerError)
	return workerError(c, http.StatusInternalServerError, "internal error")
}
