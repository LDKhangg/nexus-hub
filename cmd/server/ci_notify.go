package main

import (
	"context"
	"errors"

	"github.com/LDKhangg/nexus-hub/internal/adapters/storage"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

// ciTargets resolves where CI notices go: the owner chat of the Telegram
// integration named by the github webhook integration's target_integration_id.
type ciTargets struct {
	integrations *storage.IntegrationRepository
	ownerChatID  int64
}

func (t ciTargets) CIChat(ctx context.Context, workspaceID, sourceIntegrationID string) (behavior.ChatRef, error) {
	src, err := t.integrations.Get(ctx, workspaceID, sourceIntegrationID)
	if err != nil {
		return behavior.ChatRef{}, err
	}
	cfg, err := tenant.ParseGitHubWebhookConfig(src.Config)
	if err != nil {
		return behavior.ChatRef{}, err
	}
	target, err := t.integrations.Get(ctx, workspaceID, cfg.TargetIntegrationID)
	if err != nil {
		return behavior.ChatRef{}, err
	}
	if !telegramControl(target) {
		return behavior.ChatRef{}, errors.New("CI target is not an enabled Telegram control integration")
	}
	chat := tenant.TelegramOwnerChatID(target.Config)
	if chat == 0 {
		chat = t.ownerChatID
	}
	if chat == 0 {
		return behavior.ChatRef{}, errors.New("owner chat is not set")
	}
	return behavior.ChatRef{WorkspaceID: workspaceID, IntegrationID: target.ID, ChatID: chat}, nil
}
