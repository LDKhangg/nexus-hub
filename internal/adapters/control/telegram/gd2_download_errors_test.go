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

// TC-12 (REQ-4): every failure of the photo download carries only a fixed
// code, with no token and no Telegram file path, and the retry flag is right.
func TestGD2DownloadFileFailuresExposeNoTokenOrPath(t *testing.T) {
	const token, path = "token-SECRET", "private/dir/a.jpg"
	for _, tc := range []struct {
		name     string
		getFile  string
		download func(w http.ResponseWriter)
		code     string
		retry    bool
	}{
		{"empty file path", `{"ok":true,"result":{"file_path":""}}`, nil, "file_unavailable", false},
		{"download not found", `{"ok":true,"result":{"file_path":"` + path + `"}}`, func(w http.ResponseWriter) { w.WriteHeader(404) }, "file_unavailable", false},
		{"download server error", `{"ok":true,"result":{"file_path":"` + path + `"}}`, func(w http.ResponseWriter) { w.WriteHeader(502) }, "server", true},
		{"download forbidden", `{"ok":true,"result":{"file_path":"` + path + `"}}`, func(w http.ResponseWriter) { w.WriteHeader(403) }, "file_unavailable", false},
		{"oversized stream", `{"ok":true,"result":{"file_path":"` + path + `"}}`, func(w http.ResponseWriter) { w.Write([]byte(strings.Repeat("x", 64))) }, "file_too_large", false},
		{"not an image", `{"ok":true,"result":{"file_path":"private/dir/a.pdf"}}`, func(w http.ResponseWriter) { w.Write([]byte("%PDF-1.4")) }, "unsupported_file_type", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/getFile") {
					w.Write([]byte(tc.getFile))
					return
				}
				if tc.download != nil {
					tc.download(w)
				}
			}))
			defer srv.Close()
			c := NewClient(srv.Client(), &fakeResolver{value: token})
			c.baseURL = srv.URL
			max := int64(32)
			_, _, err := c.DownloadFile(context.Background(), "ws", "telegram", "file", max)
			var de *relay.DeliveryError
			if !errors.As(err, &de) || de.Code != tc.code || de.Retryable != tc.retry {
				t.Fatalf("err=%#v", err)
			}
			for _, leak := range []string{token, "private/dir", "a.jpg", "a.pdf"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error leaks %q: %v", leak, err)
				}
			}
		})
	}

	t.Run("transport failure while downloading", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/getFile") {
				w.Write([]byte(`{"ok":true,"result":{"file_path":"` + path + `"}}`))
				return
			}
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close()
		}))
		defer srv.Close()
		c := NewClient(srv.Client(), &fakeResolver{value: token})
		c.baseURL = srv.URL
		_, _, err := c.DownloadFile(context.Background(), "ws", "telegram", "file", 32)
		var de *relay.DeliveryError
		if !errors.As(err, &de) || de.Code != "transport" || !de.Retryable || strings.Contains(err.Error(), token) {
			t.Fatalf("err=%#v", err)
		}
	})

	t.Run("invalid arguments never reach the network", func(t *testing.T) {
		called := false
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		defer srv.Close()
		c := NewClient(srv.Client(), &fakeResolver{value: token})
		c.baseURL = srv.URL
		for _, tc := range []struct {
			id  string
			max int64
		}{{"", 10}, {"file", 0}, {"file", -1}} {
			_, _, err := c.DownloadFile(context.Background(), "ws", "telegram", tc.id, tc.max)
			var de *relay.DeliveryError
			if !errors.As(err, &de) || de.Code != "invalid_file" || called {
				t.Fatalf("id=%q max=%d err=%v called=%v", tc.id, tc.max, err, called)
			}
		}
	})
}
