// Package webhook verifies and normalizes GitHub webhook deliveries. Only
// completed workflow runs produce an event, and the event keeps a fixed small
// set of fields, never the rest of the payload.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

const (
	signatureHeader = "X-Hub-Signature-256"
	eventHeader     = "X-GitHub-Event"
	deliveryHeader  = "X-GitHub-Delivery"
	signaturePrefix = "sha256="

	maxDeliveryLen = 128
	maxFieldLen    = 256
	maxURLLen      = 512
)

var (
	ErrInvalidSignature = errors.New("github: invalid webhook signature")
	errNeedsHeaders     = errors.New("github: parsing needs request headers")
)

// Parser verifies X-Hub-Signature-256 and normalizes workflow_run events.
type Parser struct{ secret string }

func NewParser(secret string) *Parser { return &Parser{secret: secret} }

// Verify authenticates the exact request bytes; an absent secret, a missing
// or a malformed signature always fails.
func (p *Parser) Verify(header http.Header, raw []byte) error {
	if p.secret == "" {
		return ErrInvalidSignature
	}
	value := header.Get(signatureHeader)
	if !strings.HasPrefix(value, signaturePrefix) {
		return ErrInvalidSignature
	}
	got, err := hex.DecodeString(strings.TrimPrefix(value, signaturePrefix))
	if err != nil || len(got) != sha256.Size {
		return ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(p.secret))
	_, _ = mac.Write(raw)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrInvalidSignature
	}
	return nil
}

// Parser satisfies the body-only parser interface. A GitHub delivery needs its
// headers (event name, delivery id), so callers use ParseRequest.
func (p *Parser) Parser([]byte) ([]domain.NormalizedEvent, error) { return nil, errNeedsHeaders }

type payload struct {
	Action      string `json:"action"`
	WorkflowRun struct {
		ID             int64  `json:"id"`
		RunAttempt     int64  `json:"run_attempt"`
		Name           string `json:"name"`
		HeadBranch     string `json:"head_branch"`
		HeadSHA        string `json:"head_sha"`
		Conclusion     string `json:"conclusion"`
		HTMLURL        string `json:"html_url"`
		Event          string `json:"event"`
		HeadRepository struct {
			FullName string `json:"full_name"`
		} `json:"head_repository"`
	} `json:"workflow_run"`
	Repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
}

// ParseRequest normalizes one verified delivery. Events other than a
// completed workflow_run (ping included) return domain.ErrIgnoredEvent.
func (p *Parser) ParseRequest(header http.Header, raw []byte) ([]domain.NormalizedEvent, error) {
	if header.Get(eventHeader) != "workflow_run" {
		return nil, domain.ErrIgnoredEvent
	}
	var body payload
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, errors.New("github: malformed JSON")
	}
	if body.Action != "completed" {
		return nil, domain.ErrIgnoredEvent
	}
	delivery := strings.TrimSpace(header.Get(deliveryHeader))
	if delivery == "" || len(delivery) > maxDeliveryLen {
		return nil, errors.New("github: missing delivery identity")
	}
	run := body.WorkflowRun
	repo := clip(body.Repository.FullName, maxFieldLen)
	if repo == "" || run.ID <= 0 {
		return nil, errors.New("github: missing run identity")
	}
	attempt := run.RunAttempt
	if attempt <= 0 {
		attempt = 1
	}
	metadata := map[string]string{
		"repo":           repo,
		"default_branch": clip(body.Repository.DefaultBranch, maxFieldLen),
		"head_repo":      clip(run.HeadRepository.FullName, maxFieldLen),
		"head_branch":    clip(run.HeadBranch, maxFieldLen),
		"head_sha":       clip(run.HeadSHA, 64),
		"workflow":       clip(run.Name, maxFieldLen),
		"run_id":         strconv.FormatInt(run.ID, 10),
		"run_attempt":    strconv.FormatInt(attempt, 10),
		"conclusion":     clip(run.Conclusion, 64),
		"html_url":       clip(run.HTMLURL, maxURLLen),
		"event":          clip(run.Event, 64),
	}
	return []domain.NormalizedEvent{{
		Source:            domain.SourceGithub,
		EventType:         domain.EventWorkflowRun,
		EventKey:          delivery,
		ExternalMessageID: delivery,
		ExternalID:        delivery,
		OccurredAt:        time.Now().UTC(),
		Metadata:          metadata,
	}}, nil
}

func clip(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}
