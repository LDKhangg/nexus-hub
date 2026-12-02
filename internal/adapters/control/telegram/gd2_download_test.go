package telegram

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/relay"
)

// TC-12 (REQ-4): photo download never follows redirects, enforces the byte
// cap, accepts only image media, and exposes fixed safe error codes.
func TestGD2DownloadFileBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		fileStatus int
		fileBody   string
		filePath   string
		max        int64
		wantType   string
		wantCode   string
	}{
		{"jpeg by extension", 200, "not-a-real-jpeg", "photos/a.jpg", 100, "image/jpeg", ""},
		{"png sniff", 200, "\x89PNG\r\n\x1a\n" + strings.Repeat("x", 20), "photos/a.bin", 100, "image/png", ""},
		{"too large", 200, "12345", "photos/a.jpg", 4, "", "file_too_large"},
		{"unsupported", 200, "plain", "photos/a.txt", 100, "", "unsupported_file_type"},
		{"server", 503, "SECRET", "photos/a.jpg", 100, "", "server"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/getFile") {
					w.Write([]byte(`{"ok":true,"result":{"file_path":"` + tc.filePath + `"}}`))
					return
				}
				w.WriteHeader(tc.fileStatus)
				w.Write([]byte(tc.fileBody))
			}))
			defer srv.Close()
			c := NewClient(srv.Client(), &fakeResolver{value: "token-SECRET"})
			c.baseURL = srv.URL
			data, mediaType, err := c.DownloadFile(context.Background(), "ws", "telegram", "file", tc.max)
			if tc.wantCode == "" {
				if err != nil || mediaType != tc.wantType || len(data) == 0 {
					t.Fatalf("data=%d type=%q err=%v", len(data), mediaType, err)
				}
				return
			}
			var de *relay.DeliveryError
			if !errors.As(err, &de) || de.Code != tc.wantCode || strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("err=%v", err)
			}
		})
	}

	t.Run("redirect is not followed", func(t *testing.T) {
		followed := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/getFile") {
				w.Write([]byte(`{"ok":true,"result":{"file_path":"a.jpg"}}`))
				return
			}
			if r.URL.Path == "/sink" {
				followed = true
				return
			}
			http.Redirect(w, r, "/sink", http.StatusFound)
		}))
		defer srv.Close()
		c := NewClient(srv.Client(), &fakeResolver{value: "token"})
		c.baseURL = srv.URL
		_, _, err := c.DownloadFile(context.Background(), "ws", "telegram", "file", 100)
		var de *relay.DeliveryError
		if followed || !errors.As(err, &de) || de.Code != "file_unavailable" {
			t.Fatalf("followed=%v err=%v", followed, err)
		}
	})
}
