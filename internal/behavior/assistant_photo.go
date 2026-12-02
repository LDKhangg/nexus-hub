package behavior

import (
	"context"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

const (
	assistantAlbumWindow = 2 * time.Second
	assistantPhotoMax    = 4
	assistantPhotoBytes  = 5 * 1024 * 1024
	assistantPhotoFetch  = 20 * time.Second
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

func (w *InboxWorker) fetchAssistantPhotos(ctx context.Context, to ChatRef, refs []PhotoRef) []domain.ImagePart {
	fetcher, ok := w.d.Messenger.(PhotoFetcher)
	if !ok {
		return nil
	}
	images := make([]domain.ImagePart, 0, len(refs))
	for _, ref := range refs {
		if ref.FileID == "" {
			continue
		}
		fetchCtx, cancel := context.WithTimeout(ctx, assistantPhotoFetch)
		data, mediaType, err := fetcher.FetchPhoto(fetchCtx, to, ref.FileID, assistantPhotoBytes)
		cancel()
		if err == nil && len(data) > 0 && mediaType != "" {
			images = append(images, domain.ImagePart{MediaType: mediaType, Data: data})
		}
	}
	return images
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
	// Resolve reply context before consuming the staged photos, so storage
	// retries leave the album available.
	link, linked, err := lookupReplyComment(ctx, w.d.CommentLinks, u.WorkspaceID, u.IntegrationID, u.ChatID, u.ReplyToMessageID)
	if err != nil {
		if u.Attempts < w.settings.MaxAttempts {
			return outcome{code: "storage", retry: true}
		}
		a.Inbox.takePhoto(ctx, u.WorkspaceID, key, w.now())
		return w.reply(ctx, to, msgFailed, "comment_link_unreadable")
	}
	replyContext := ""
	workflowID := int64(0)
	if linked {
		replyContext = linkedCommentContext(link)
	} else {
		taskID, taskReply, taskErr := messageTaskID(ctx, w.d.Conversations, u.WorkspaceID, u.IntegrationID, u.ChatID, u.ReplyToMessageID)
		if taskErr != nil {
			if u.Attempts < w.settings.MaxAttempts {
				return outcome{code: "storage", retry: true}
			}
			a.Inbox.takePhoto(ctx, u.WorkspaceID, key, w.now())
			return w.reply(ctx, to, msgFailed, "reply_task_unreadable")
		}
		if taskReply {
			replyContext = replyTaskContext(taskID)
			if id, resolved := w.resolveWorkflowTarget(ctx, u, 0); resolved && w.workflowTerminal(ctx, u.WorkspaceID, id) {
				workflowID = id
			}
		}
	}
	// Same topic rules as a text question: a photo is never stored as a
	// workflow instruction.
	topicContext := ""
	if replyContext == "" && workflowID == 0 {
		if t := w.topicTarget(ctx, u); t.has() {
			if id, single := t.single(); single {
				workflowID = id
			} else {
				topicContext = t.contextLine()
			}
		}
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
	fetcher, canFetch := w.d.Messenger.(PhotoFetcher)
	images := make([]domain.ImagePart, 0, len(photo.photos))
	unreadable := 0
	for _, ref := range photo.photos {
		if !canFetch || ref.FileID == "" {
			lines = append(lines, "[ảnh không đọc được]")
			unreadable++
			continue
		}
		fetchCtx, cancel := context.WithTimeout(ctx, assistantPhotoFetch)
		data, mediaType, fetchErr := fetcher.FetchPhoto(fetchCtx, to, ref.FileID, assistantPhotoBytes)
		cancel()
		if fetchErr != nil || len(data) == 0 || mediaType == "" {
			lines = append(lines, "[ảnh không đọc được]")
			unreadable++
			continue
		}
		images = append(images, domain.ImagePart{MediaType: mediaType, Data: data})
		lines = append(lines, "[ảnh]")
	}
	job := assistantJob{
		u: u, to: to, actor: actor, corr: corr, text: strings.Join(lines, "\n"), tier: assistantTierWork,
		workflowID: workflowID, replyContext: replyContext, topicContext: topicContext, images: images, photos: photo.photos,
	}
	var suffix []string
	if photo.dropped > 0 {
		suffix = append(suffix, "Em chỉ đọc 4 ảnh đầu.")
	}
	if unreadable > 0 {
		suffix = append(suffix, "Có ảnh em không đọc được.")
	}
	job.replySuffix = strings.Join(suffix, " ")
	return w.queueAssistantJob(ctx, job)
}
