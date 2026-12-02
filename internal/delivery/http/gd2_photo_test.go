package http

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

type gd2PhotoStager struct {
	calls []struct {
		ws, group, caption string
		chat, thread       int64
		ref                behavior.PhotoRef
	}
	joined bool
}

func (s *gd2PhotoStager) StageAssistantText(string, string, time.Time) (string, error) {
	return "text", nil
}

func (s *gd2PhotoStager) StageAssistantPhoto(ws string, chat, thread int64, group, caption string, ref behavior.PhotoRef, _ time.Time) (string, bool, error) {
	s.calls = append(s.calls, struct {
		ws, group, caption string
		chat, thread       int64
		ref                behavior.PhotoRef
	}{ws, group, caption, chat, thread, ref})
	return "photo-key", s.joined, nil
}

func gd2Normalize(t *testing.T, stager *gd2PhotoStager, message tgMessage) (behavior.InboundUpdate, bool) {
	t.Helper()
	h := &TelegramHandler{assistant: stager, ownerChatID: 77, now: func() time.Time { return time.Unix(1, 0) }}
	u, keep, err := h.normalize(context.Background(), tenant.WebhookIntegration{WorkspaceID: "ws", ID: "bot"}, tgUpdate{Message: &message})
	if err != nil {
		t.Fatal(err)
	}
	return u, keep
}

// TC-1..TC-4 (REQ-1): choose a bounded largest photo, preserve topic/reply
// context, treat captions as text, and ignore non-owner photos.
func TestGD2TelegramPhotoNormalization(t *testing.T) {
	caption := "  /progress WF-9  "
	m := tgMessage{MessageID: 10, MessageThreadID: 22, IsTopicMessage: true, Chat: tgChat{ID: 77}, From: &tgUser{ID: 77}, Caption: caption,
		ReplyTo: &struct {
			MessageID int64 `json:"message_id"`
		}{MessageID: 9},
		Photo: []tgPhotoSize{{FileID: "small", FileSize: 100, Width: 10, Height: 10}, {FileID: "large", FileUniqueID: "u", FileSize: 200, Width: 30, Height: 20}, {FileID: "over", FileSize: 6 << 20, Width: 100, Height: 100}}}
	s := &gd2PhotoStager{}
	u, keep := gd2Normalize(t, s, m)
	if !keep || u.Kind != behavior.UpdateText || u.Command != "" || u.Args != behavior.AssistantPhotoPrefix+"photo-key" || u.ThreadID != 22 || u.ReplyToMessageID != 9 {
		t.Fatalf("update=%+v keep=%v", u, keep)
	}
	if len(s.calls) != 1 || s.calls[0].caption != "/progress WF-9" || s.calls[0].ref.FileID != "large" || s.calls[0].ref.FileUniqueID != "u" {
		t.Fatalf("calls=%+v", s.calls)
	}

	t.Run("no acceptable size still stages unreadable reference", func(t *testing.T) {
		s := &gd2PhotoStager{}
		m.Photo = []tgPhotoSize{{FileID: "too-big", FileSize: 6 << 20, Width: 1, Height: 1}}
		u, _ := gd2Normalize(t, s, m)
		if u.Note != "" || len(s.calls) != 1 || s.calls[0].ref.FileID != "" {
			t.Fatalf("update=%+v calls=%+v", u, s.calls)
		}
	})

	t.Run("caption boundary", func(t *testing.T) {
		for n, want := range map[int]string{4000: "", 4001: behavior.NoteTextTooLong} {
			s := &gd2PhotoStager{}
			m.Caption = strings.Repeat("ệ", n)
			u, _ := gd2Normalize(t, s, m)
			if u.Note != want || (n == 4000) != (len(s.calls) == 1) {
				t.Fatalf("n=%d update=%+v calls=%d", n, u, len(s.calls))
			}
		}
	})

	t.Run("non owner ignored", func(t *testing.T) {
		s := &gd2PhotoStager{}
		m.From = &tgUser{ID: 78}
		_, keep := gd2Normalize(t, s, m)
		if keep || len(s.calls) != 0 {
			t.Fatalf("keep=%v calls=%d", keep, len(s.calls))
		}
	})
}

// TC-8/TC-9 (REQ-3): every unsupported Telegram media kind becomes the same
// fixed marker. Payload bytes never affect the marker.
func TestGD2UnsupportedMediaNormalization(t *testing.T) {
	raw := json.RawMessage(`{"file_id":"SECRET"}`)
	for _, kind := range []string{"document", "voice", "video", "video_note", "audio", "sticker"} {
		t.Run(kind, func(t *testing.T) {
			m := tgMessage{MessageID: 1, Chat: tgChat{ID: 77}, From: &tgUser{ID: 77}}
			switch kind {
			case "document":
				m.Document = &raw
			case "voice":
				m.Voice = &raw
			case "video":
				m.Video = &raw
			case "video_note":
				m.VideoNote = &raw
			case "audio":
				m.Audio = &raw
			case "sticker":
				m.Sticker = &raw
			}
			u, keep := gd2Normalize(t, &gd2PhotoStager{}, m)
			if !keep || u.Note != behavior.NoteUnsupportedMedia || strings.Contains(u.Note, "SECRET") {
				t.Fatalf("update=%+v keep=%v", u, keep)
			}
		})
	}
}
