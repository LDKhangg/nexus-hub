package behavior

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

const (
	defaultQuotaRefreshAfter = 10 * time.Minute
	quotaRequestLifetime     = 2 * time.Minute
	quotaFollowUpInterval    = 5 * time.Second
)

// QuotaUsageReader reads API-key spend estimates.
type QuotaUsageReader interface {
	LLMCostForDay(ctx context.Context, workspaceID string, day time.Time) (float64, error)
	LLMUsageForRange(ctx context.Context, workspaceID string, fromDay, toDay time.Time) ([]domain.LLMUsageSummary, error)
}

func (w *InboxWorker) quotaCommand(ctx context.Context, workspaceID string, chat ChatRef) (string, error) {
	if w.d.Workers == nil || w.d.WorkerTelemetry == nil || w.d.Profiles == nil || w.d.QuotaUsage == nil {
		return "", ErrNotAvailable
	}
	now := w.now()
	profile, err := w.d.Profiles.GetProfile(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	devices, err := w.d.Workers.ListDevices(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	records, err := w.d.WorkerTelemetry.ListTelemetry(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	day := now.UTC()
	today, err := w.d.QuotaUsage.LLMCostForDay(ctx, workspaceID, day)
	if err != nil {
		return "", err
	}
	monthStart := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	usage, err := w.d.QuotaUsage.LLMUsageForRange(ctx, workspaceID, monthStart, day)
	if err != nil {
		return "", err
	}

	loc := profileLocation(profile)
	localNow := now.In(loc)
	lines := []string{fmt.Sprintf("📊 Quota — %s (%s)", localNow.Format("02/01 15:04"), loc.String()), "Subscription"}
	infos := BuildWorkerDeviceInfos(devices, records, now)
	refreshAfter := w.settings.QuotaRefreshAfter
	if refreshAfter <= 0 {
		refreshAfter = defaultQuotaRefreshAfter
	}
	for _, info := range infos {
		if info.Telemetry == nil || info.Telemetry.Executor != "claude" {
			continue
		}
		lines = append(lines, quotaDeviceBlock(info, loc, now))
		seen := info.Telemetry.ClaudeSeenAt
		if seen != nil && now.Sub(*seen) <= refreshAfter {
			continue
		}
		switch {
		case info.State == "online" && info.Telemetry.State != "busy" && w.d.QuotaRequests != nil:
			if _, err := w.d.QuotaRequests.OpenQuotaRequest(ctx, workspaceID, info.ID, chat); err != nil {
				return "", err
			}
			lines = append(lines, "Đang lấy số mới từ "+info.Name+"…")
		case info.State == "busy" || info.Telemetry.State == "busy":
			lines = append(lines, info.Name+" đang chạy việc, số sẽ cập nhật sau việc này.")
		default:
			lines = append(lines, info.Name+" đang offline, đây là số cũ.")
		}
	}
	lines = append(lines, "API key (ước tính theo bảng giá)")
	if w.settings.LLMDailyBudgetUSD <= 0 {
		lines = append(lines, fmt.Sprintf("  Hôm nay (UTC): $%.2f (không đặt ngân sách)", today))
	} else {
		lines = append(lines, fmt.Sprintf("  Hôm nay (UTC): $%.2f / $%.2f", today, w.settings.LLMDailyBudgetUSD))
	}
	lines = append(lines, quotaMonthLine(day, usage))
	return strings.Join(lines, "\n"), nil
}

func quotaDeviceBlock(info WorkerDeviceInfo, loc *time.Location, now time.Time) string {
	age := "chưa có số liệu"
	if info.Telemetry != nil && info.Telemetry.ClaudeSeenAt != nil {
		age = quotaAge(now.Sub(*info.Telemetry.ClaudeSeenAt))
	}
	lines := []string{fmt.Sprintf("  %s (cập nhật %s)", info.Name, age)}
	if info.Telemetry == nil {
		return strings.Join(append(lines, "    5 giờ: chưa rõ", "    7 ngày: chưa rõ"), "\n")
	}
	lines = append(lines, quotaWindow("5 giờ", info.Telemetry.ClaudeSessionLeftPct, info.Telemetry.ClaudeSessionResetAt, loc, "15:04"))
	lines = append(lines, quotaWindow("7 ngày", info.Telemetry.ClaudeWeeklyLeftPct, info.Telemetry.ClaudeWeeklyResetAt, loc, "02/01 15:04"))
	return strings.Join(lines, "\n")
}

func quotaAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "vừa xong"
	case d < time.Hour:
		return fmt.Sprintf("%d phút trước", int(d/time.Minute))
	default:
		return fmt.Sprintf("%d giờ trước", int(d/time.Hour))
	}
}

func quotaWindow(label string, left *int64, reset *time.Time, loc *time.Location, layout string) string {
	if left == nil {
		return "    " + label + ": chưa rõ"
	}
	if reset == nil {
		return fmt.Sprintf("    %s: dùng %d%%   reset chưa rõ", label, 100-*left)
	}
	return fmt.Sprintf("    %s: dùng %d%%   reset %s", label, 100-*left, reset.In(loc).Format(layout))
}

func quotaMonthLine(now time.Time, usage []domain.LLMUsageSummary) string {
	sort.Slice(usage, func(i, j int) bool { return usage[i].CostUSD > usage[j].CostUSD })
	var total float64
	parts := make([]string, 0, len(usage))
	for _, item := range usage {
		total += item.CostUSD
		parts = append(parts, fmt.Sprintf("%s $%.2f", item.Model, item.CostUSD))
	}
	line := fmt.Sprintf("  Tháng %d (UTC): $%.2f", int(now.Month()), total)
	if len(parts) > 0 {
		line += " — " + strings.Join(parts, " · ")
	}
	return line
}

// QuotaFollowUp sends a fresh device block after a requested worker snapshot arrives.
type QuotaFollowUp struct {
	Requests    QuotaRequests
	Workers     WorkerAdmin
	Telemetry   WorkerTelemetryReader
	Profiles    ProfileStore
	Messenger   Messenger
	SendTimeout time.Duration
	Now         func() time.Time
}

func (q *QuotaFollowUp) Run(ctx context.Context) error {
	ticker := time.NewTicker(quotaFollowUpInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			q.check(ctx)
		}
	}
}

func (q *QuotaFollowUp) check(ctx context.Context) {
	if q.Requests == nil || q.Workers == nil || q.Telemetry == nil || q.Profiles == nil || q.Messenger == nil {
		return
	}
	now := time.Now()
	if q.Now != nil {
		now = q.Now()
	}
	timeout := q.SendTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	requests, err := q.Requests.PendingQuotaRequests(readCtx, now)
	cancel()
	if err != nil {
		return
	}
	for _, request := range requests {
		if now.Sub(request.RequestedAt) >= quotaRequestLifetime {
			_ = q.Requests.CloseQuotaRequest(ctx, request.ID, false)
			continue
		}
		requestCtx, cancel := context.WithTimeout(ctx, timeout)
		q.answer(requestCtx, request, now)
		cancel()
	}
}

func (q *QuotaFollowUp) answer(ctx context.Context, request QuotaRequest, now time.Time) {
	devices, err := q.Workers.ListDevices(ctx, request.WorkspaceID)
	if err != nil {
		return
	}
	records, err := q.Telemetry.ListTelemetry(ctx, request.WorkspaceID)
	if err != nil {
		return
	}
	profile, err := q.Profiles.GetProfile(ctx, request.WorkspaceID)
	if err != nil {
		return
	}
	for _, info := range BuildWorkerDeviceInfos(devices, records, now) {
		if info.ID != request.DeviceID || info.Telemetry == nil || info.Telemetry.ClaudeSeenAt == nil || !info.Telemetry.ClaudeSeenAt.After(request.RequestedAt) {
			continue
		}
		if err := q.Requests.CloseQuotaRequest(ctx, request.ID, true); err != nil {
			return
		}
		timeout := q.SendTimeout
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		sendCtx, cancel := context.WithTimeout(ctx, timeout)
		_, _ = q.Messenger.SendMessage(sendCtx, request.Chat, OutMessage{Text: "Số mới:\n" + quotaDeviceBlock(info, profileLocation(profile), now)})
		cancel()
		return
	}
}
