package behavior

import (
	"context"
	"strings"
	"time"
)

const (
	assistantAlbumWindow = 2 * time.Second
	assistantPhotoMax    = 4
)

// PhotoRef is the bounded Telegram reference retained for one assistant turn.
// It never contains downloaded bytes or a Telegram file path.
type PhotoRef struct {
	FileID       string
	FileUniqueID string
	Size         int64
}

type assistantPhotoEntry struct {
	chatID       int64
	threadID     int64
	mediaGroupID string
	caption      string
	photos       []PhotoRef
	dropped      int
	closes       time.Time
}

type stagedAssistantPhoto struct {
	caption string
	photos  []PhotoRef
	dropped int
}

// StageAssistantPhoto keeps one photo or joins it to an album staged during
// the two-second window that starts with the album's first photo.
func (b *AssistantInbox) StageAssistantPhoto(workspaceID string, chatID, threadID int64, mediaGroupID, caption string, ref PhotoRef, now time.Time) (key string, joined bool, err error) {
	key, err = NewNonce()
	if err != nil {
		return "", false, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneAssistantEntries(now)
	if mediaGroupID != "" {
		for existingKey, entry := range b.entries {
			photo := entry.photo
			if entry.workspaceID != workspaceID || photo == nil || photo.chatID != chatID || photo.threadID != threadID ||
				photo.mediaGroupID != mediaGroupID || !now.Before(photo.closes) {
				continue
			}
			if photo.caption == "" && caption != "" {
				photo.caption = caption
			}
			if len(photo.photos) < assistantPhotoMax {
				photo.photos = append(photo.photos, ref)
			} else {
				photo.dropped++
			}
			return existingKey, true, nil
		}
	}
	if len(b.entries) >= assistantInboxMax {
		b.dropOldestAssistantEntry()
	}
	closes := now
	if mediaGroupID != "" {
		closes = now.Add(assistantAlbumWindow)
	}
	b.entries[key] = assistantEntry{
		workspaceID: workspaceID,
		expires:     now.Add(assistantInboxTTL),
		photo: &assistantPhotoEntry{
			chatID: chatID, threadID: threadID, mediaGroupID: mediaGroupID,
			caption: caption, photos: []PhotoRef{ref}, closes: closes,
		},
	}
	return key, false, nil
}

func (b *AssistantInbox) pruneAssistantEntries(now time.Time) {
	for key, entry := range b.entries {
		if !now.Before(entry.expires) {
			delete(b.entries, key)
		}
	}
}

func (b *AssistantInbox) dropOldestAssistantEntry() {
	var oldest string
	for key, entry := range b.entries {
		if oldest == "" || entry.expires.Before(b.entries[oldest].expires) {
			oldest = key
		}
	}
	delete(b.entries, oldest)
}

// takePhoto waits for album siblings, then consumes the staged photo entry.
// Cancellation leaves the entry available for a retry.
func (b *AssistantInbox) takePhoto(ctx context.Context, workspaceID, key string, now time.Time) (stagedAssistantPhoto, bool, error) {
	if b == nil {
		return stagedAssistantPhoto{}, false, nil
	}
	b.mu.Lock()
	entry, ok := b.entries[key]
	if !ok || entry.workspaceID != workspaceID || entry.photo == nil || !now.Before(entry.expires) {
		if ok && (!now.Before(entry.expires) || entry.workspaceID != workspaceID) {
			delete(b.entries, key)
		}
		b.mu.Unlock()
		return stagedAssistantPhoto{}, false, nil
	}
	closes := entry.photo.closes
	b.mu.Unlock()

	if wait := closes.Sub(now); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return stagedAssistantPhoto{}, false, ctx.Err()
		case <-timer.C:
		}
		now = closes
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok = b.entries[key]
	if !ok || entry.workspaceID != workspaceID || entry.photo == nil || !now.Before(entry.expires) {
		if ok && (!now.Before(entry.expires) || entry.workspaceID != workspaceID) {
			delete(b.entries, key)
		}
		return stagedAssistantPhoto{}, false, nil
	}
	delete(b.entries, key)
	return stagedAssistantPhoto{
		caption: entry.photo.caption,
		photos:  append([]PhotoRef(nil), entry.photo.photos...),
		dropped: entry.photo.dropped,
	}, true, nil
}

func (w *InboxWorker) assistantPhoto(ctx context.Context, u InboundUpdate, to ChatRef, actor, corr string) outcome {
	a := w.d.Assistant
	if a == nil || a.Models == nil || a.Inbox == nil {
		return w.reply(ctx, to, msgHint, "")
	}
	key, ok := strings.CutPrefix(strings.TrimSpace(u.Args), AssistantPhotoPrefix)
	if !ok {
		return w.reply(ctx, to, msgAssistantGone, "assistant_photo_gone")
	}
	photo, found, err := a.Inbox.takePhoto(ctx, u.WorkspaceID, key, w.now())
	if err != nil {
		return outcome{code: "assistant_photo_wait", retry: true}
	}
	if !found {
		return w.reply(ctx, to, msgAssistantGone, "assistant_photo_gone")
	}
	lines := make([]string, 0, len(photo.photos)+1)
	if photo.caption != "" {
		lines = append(lines, photo.caption)
	}
	for _, ref := range photo.photos {
		marker := "[ảnh]"
		if ref.FileID == "" {
			marker = "[ảnh không đọc được]"
		}
		lines = append(lines, marker)
	}
	job := assistantJob{u: u, to: to, actor: actor, corr: corr, text: strings.Join(lines, "\n"), tier: assistantTierWork}
	if photo.dropped > 0 {
		job.replySuffix = "Em chỉ đọc 4 ảnh đầu."
	}
	return w.queueAssistantJob(ctx, job)
}
