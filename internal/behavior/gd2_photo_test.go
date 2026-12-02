package behavior

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TC-5..TC-7 (REQ-2): album staging is bounded, isolated by owner context,
// late siblings start a new turn, and cancellation does not consume a turn.
func TestGD2PhotoAlbumStaging(t *testing.T) {
	now := time.Unix(100, 0)
	inbox := NewAssistantInbox()
	key, joined, err := inbox.StageAssistantPhoto("ws", 1, 2, "album", "first", PhotoRef{FileID: "1"}, now)
	if err != nil || joined {
		t.Fatalf("key=%q joined=%v err=%v", key, joined, err)
	}
	for i := 2; i <= 6; i++ {
		got, didJoin, stageErr := inbox.StageAssistantPhoto("ws", 1, 2, "album", "", PhotoRef{FileID: string(rune('0' + i))}, now.Add(time.Duration(i)*time.Millisecond))
		if stageErr != nil || !didJoin || got != key {
			t.Fatalf("photo %d key=%q joined=%v err=%v", i, got, didJoin, stageErr)
		}
	}
	photo, found, err := inbox.takePhoto(context.Background(), "ws", key, now.Add(assistantAlbumWindow))
	if err != nil || !found || len(photo.photos) != 4 || photo.dropped != 2 || photo.caption != "first" {
		t.Fatalf("photo=%+v found=%v err=%v", photo, found, err)
	}

	t.Run("workspace chat thread and late sibling isolate", func(t *testing.T) {
		inbox := NewAssistantInbox()
		base, _, _ := inbox.StageAssistantPhoto("ws", 1, 2, "g", "", PhotoRef{FileID: "a"}, now)
		for _, tc := range []struct {
			ws           string
			chat, thread int64
			at           time.Time
		}{
			{"other", 1, 2, now}, {"ws", 9, 2, now}, {"ws", 1, 9, now}, {"ws", 1, 2, now.Add(assistantAlbumWindow)},
		} {
			got, joined, _ := inbox.StageAssistantPhoto(tc.ws, tc.chat, tc.thread, "g", "", PhotoRef{FileID: "b"}, tc.at)
			if joined || got == base {
				t.Fatalf("joined isolated photo: %+v", tc)
			}
		}
	})

	t.Run("cancellation preserves staged album", func(t *testing.T) {
		inbox := NewAssistantInbox()
		key, _, _ := inbox.StageAssistantPhoto("ws", 1, 2, "g", "", PhotoRef{FileID: "a"}, now)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, found, err := inbox.takePhoto(ctx, "ws", key, now); found || !errors.Is(err, context.Canceled) {
			t.Fatalf("found=%v err=%v", found, err)
		}
		if photo, found, err := inbox.takePhoto(context.Background(), "ws", key, now.Add(assistantAlbumWindow)); err != nil || !found || len(photo.photos) != 1 {
			t.Fatalf("photo=%+v found=%v err=%v", photo, found, err)
		}
	})
}
