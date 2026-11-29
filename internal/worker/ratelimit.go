package worker

import (
	"encoding/json"
	"math"
	"time"
)

// RateLimitSnapshot is the latest Claude subscription quota observation.
type RateLimitSnapshot struct {
	Session    *WindowQuota
	Weekly     *WindowQuota
	ObservedAt time.Time
}

// WindowQuota is the known state of one Claude subscription window.
type WindowQuota struct {
	LeftPct  int64
	ResetAt  *time.Time
	Rejected bool
}

// parseRateLimitEvent parses one Claude stream-json rate_limit_event line.
// A present window without utilization remains unknown unless it is rejected.
func parseRateLimitEvent(line []byte, observedAt time.Time) *RateLimitSnapshot {
	var event struct {
		Type          string `json:"type"`
		RateLimitInfo struct {
			Status        string `json:"status"`
			RateLimitType string `json:"rateLimitType"`
			ResetsAt      *int64 `json:"resetsAt"`
			Unified       *struct {
				Session *rateLimitWindow `json:"five_hour"`
				Weekly  *rateLimitWindow `json:"seven_day"`
			} `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &event) != nil || event.Type != "rate_limit_event" {
		return nil
	}

	snapshot := &RateLimitSnapshot{ObservedAt: observedAt}
	if event.RateLimitInfo.Unified != nil {
		snapshot.Session = windowQuota(event.RateLimitInfo.Unified.Session)
		snapshot.Weekly = windowQuota(event.RateLimitInfo.Unified.Weekly)
		return snapshot
	}

	fallback := &rateLimitWindow{
		Status:      event.RateLimitInfo.Status,
		ResetsAt:    event.RateLimitInfo.ResetsAt,
		Utilization: nil,
	}
	switch event.RateLimitInfo.RateLimitType {
	case "five_hour":
		snapshot.Session = windowQuota(fallback)
	case "seven_day":
		snapshot.Weekly = windowQuota(fallback)
	default:
		return nil
	}
	return snapshot
}

type rateLimitWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *int64   `json:"resetsAt"`
	Status      string   `json:"status"`
}

func windowQuota(window *rateLimitWindow) *WindowQuota {
	if window == nil || (window.Utilization == nil && window.Status != "rejected") {
		return nil
	}
	quota := &WindowQuota{Rejected: window.Status == "rejected", ResetAt: unixReset(window.ResetsAt)}
	if quota.Rejected {
		return quota
	}
	left := math.Round(100 - *window.Utilization*100)
	left = min(max(left, 0), 100)
	quota.LeftPct = int64(left)
	return quota
}

func unixReset(seconds *int64) *time.Time {
	if seconds == nil {
		return nil
	}
	reset := time.Unix(*seconds, 0).UTC()
	if reset.Year() < 2000 || reset.Year() > 3000 {
		return nil
	}
	return &reset
}

func mergeRateLimit(previous, latest *RateLimitSnapshot) *RateLimitSnapshot {
	if latest == nil {
		return previous
	}
	merged := *latest
	if previous != nil {
		if merged.Session == nil {
			merged.Session = previous.Session
		}
		if merged.Weekly == nil {
			merged.Weekly = previous.Weekly
		}
	}
	return &merged
}

func (s *RateLimitSnapshot) rejected() bool {
	return s != nil && ((s.Session != nil && s.Session.Rejected) || (s.Weekly != nil && s.Weekly.Rejected))
}
