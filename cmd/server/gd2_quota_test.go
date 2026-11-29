package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/llm"
	"github.com/LDKhangg/nexus-hub/internal/adapters/storage"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

type gd2ServerProfiles struct{}

func (gd2ServerProfiles) GetProfile(context.Context, string) (behavior.Profile, error) {
	return behavior.Profile{Timezone: "Asia/Ho_Chi_Minh"}, nil
}

func (gd2ServerProfiles) SaveProfile(_ context.Context, _ string, p behavior.Profile) (behavior.Profile, error) {
	return p, nil
}

type gd2ServerMessenger struct {
	sent chan behavior.OutMessage
}

func (m *gd2ServerMessenger) SendMessage(_ context.Context, _ behavior.ChatRef, out behavior.OutMessage) (int64, error) {
	m.sent <- out
	return 1, nil
}

func (*gd2ServerMessenger) RemoveButtons(context.Context, behavior.ChatRef, int64) error {
	return nil
}

func (*gd2ServerMessenger) AnswerCallback(context.Context, behavior.ChatRef, string, string) error {
	return nil
}

// TC-21 (REQ-6): simultaneous budget refusals make one persistent claim and
// therefore send one owner notice, not one notice per refused request.
func TestGD2ConcurrentBudgetRefusalsSendOneNotice(t *testing.T) {
	ctx, integrations, pool := ownerChatRepo(t)
	const (
		workspaceID   = "019a6690-abcd-7000-8000-000000000101"
		integrationID = "019a6690-abcd-7000-8000-000000000102"
	)
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces(id,display_name) VALUES($1,'GD2')`, workspaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := integrations.Create(ctx, storage.CreateIntegrationInput{
		ID: integrationID, WorkspaceID: workspaceID, Platform: "telegram",
		Role: tenant.IntegrationRoleControl, Config: map[string]any{"owner_chat_id": float64(77101)}, IsEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	notices, err := storage.NewOpsStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	messenger := &gd2ServerMessenger{sent: make(chan behavior.OutMessage, 8)}
	meter := &llm.Meter{}
	configureBudgetNotice(meter, notices, gd2ServerProfiles{}, ownerChats{integrations: integrations}, messenger, 5, time.Second)
	if meter.OnBudgetRefused == nil {
		t.Fatal("budget refusal callback was not configured")
	}

	var calls sync.WaitGroup
	for range 16 {
		calls.Add(1)
		go func() {
			defer calls.Done()
			meter.OnBudgetRefused(context.Background(), workspaceID)
		}()
	}
	calls.Wait()
	select {
	case <-messenger.sent:
	case <-time.After(2 * time.Second):
		t.Fatal("owner did not receive budget notice")
	}
	select {
	case extra := <-messenger.sent:
		t.Fatalf("duplicate budget notice: %q", extra.Text)
	case <-time.After(100 * time.Millisecond):
	}
}

// TC-22 (REQ-6): a fresh store instance cannot claim the same workspace and
// UTC day again, while the following UTC day is independently claimable.
func TestGD2BudgetNoticeClaimSurvivesRestartAndResetsNextUTCDay(t *testing.T) {
	ctx, _, pool := ownerChatRepo(t)
	const workspaceID = "019a6690-abcd-7000-8000-000000000111"
	if _, err := pool.Exec(ctx, `INSERT INTO workspaces(id,display_name) VALUES($1,'GD2 restart')`, workspaceID); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 29, 23, 59, 0, 0, time.UTC)
	first, err := storage.NewOpsStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := first.ClaimBudgetNotice(ctx, workspaceID, day)
	if err != nil || !claimed {
		t.Fatalf("first claim: claimed=%v err=%v", claimed, err)
	}
	restarted, err := storage.NewOpsStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err = restarted.ClaimBudgetNotice(ctx, workspaceID, day.Add(-22*time.Hour))
	if err != nil || claimed {
		t.Fatalf("same UTC day after restart: claimed=%v err=%v", claimed, err)
	}
	claimed, err = restarted.ClaimBudgetNotice(ctx, workspaceID, day.Add(2*time.Minute))
	if err != nil || !claimed {
		t.Fatalf("next UTC day: claimed=%v err=%v", claimed, err)
	}
}
