package main

import (
	"context"
	"fmt"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/llm"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

const budgetNoticeClaimTimeout = 5 * time.Second

func configureBudgetNotice(meter *llm.Meter, notices behavior.BudgetNotices, profiles behavior.ProfileStore, chats ownerChats, messenger behavior.Messenger, budget float64, sendTimeout time.Duration) {
	if meter == nil || notices == nil || profiles == nil || messenger == nil || budget <= 0 {
		return
	}
	meter.OnBudgetRefused = func(ctx context.Context, workspaceID string) {
		now := time.Now().UTC()
		claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budgetNoticeClaimTimeout)
		claimed, err := notices.ClaimBudgetNotice(claimCtx, workspaceID, now)
		cancel()
		if err != nil || !claimed {
			return
		}
		go sendBudgetNotice(workspaceID, now, profiles, chats, messenger, budget, sendTimeout)
	}
}

func sendBudgetNotice(workspaceID string, now time.Time, profiles behavior.ProfileStore, chats ownerChats, messenger behavior.Messenger, budget float64, sendTimeout time.Duration) {
	if sendTimeout <= 0 {
		sendTimeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	profile, err := profiles.GetProfile(ctx, workspaceID)
	if err != nil {
		return
	}
	loc := time.UTC
	if loaded, err := time.LoadLocation(profile.Timezone); err == nil {
		loc = loaded
	}
	chat, err := chats.OwnerChat(ctx, workspaceID, behavior.TriggerData{})
	if err != nil {
		return
	}
	chat.ThreadID = 0
	reset := now.Truncate(24 * time.Hour).Add(24 * time.Hour).In(loc)
	text := fmt.Sprintf("Đã dùng hết ngân sách API hôm nay ($%.2f). Các lệnh AI dừng tới %s (giờ reset UTC 00:00).", budget, reset.Format("15:04"))
	_, _ = messenger.SendMessage(ctx, chat, behavior.OutMessage{Text: text})
}
