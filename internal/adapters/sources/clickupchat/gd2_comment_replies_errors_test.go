package clickupchat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TC-24 (REQ-8): mixed reply field encodings map correctly, and ClickUp
// failure codes and retry flags survive without leaking the response body.
func TestGD2CommentRepliesMixedFieldsAndErrorCodes(t *testing.T) {
	t.Run("mixed id and date encodings", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"comments":[
				{"id":"c1","comment_text":"one","date":1700000000001,"user":{"id":5,"username":"B"}},
				{"id":2,"comment_text":"two","date":"1700000000002","user":{"id":"6"}},
				{"id":"c3","comment_text":"three"}]}`))
		}))
		defer srv.Close()
		items, err := NewAt(srv.URL, srv.Client()).CommentReplies(context.Background(), "pk_test", "ab12")
		if err != nil || len(items) != 3 {
			t.Fatalf("items=%+v err=%v", items, err)
		}
		if items[0].ID != "c1" || items[0].UserID != "5" || items[0].Username != "B" || items[0].DateMS != 1700000000001 || items[0].Text != "one" {
			t.Fatalf("first=%+v", items[0])
		}
		if items[1].ID != "2" || items[1].UserID != "6" || items[1].DateMS != 1700000000002 {
			t.Fatalf("second=%+v", items[1])
		}
		if items[2].ID != "c3" || items[2].UserID != "" || items[2].DateMS != 0 {
			t.Fatalf("third=%+v", items[2])
		}
	})

	t.Run("missing token never reaches network", func(t *testing.T) {
		called := false
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		defer srv.Close()
		_, err := NewAt(srv.URL, srv.Client()).CommentReplies(context.Background(), "", "12")
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeMissingCredentials || called {
			t.Fatalf("err=%v called=%v", err, called)
		}
	})

	for _, tc := range []struct {
		name      string
		status    int
		retryHdr  string
		code      string
		retryable bool
		after     time.Duration
	}{
		{"unauthorized", 401, "", CodeUnauthorized, false, 0},
		{"forbidden", 403, "", CodeUnauthorized, false, 0},
		{"rate limited", 429, "7", CodeRateLimited, true, 7 * time.Second},
		{"server error", 503, "", CodeUnavailable, true, 0},
		{"bad request", 400, "", CodeBadRequest, false, 0},
		{"not found", 404, "", CodeCommentNotFound, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.retryHdr != "" {
					w.Header().Set("Retry-After", tc.retryHdr)
				}
				w.WriteHeader(tc.status)
				w.Write([]byte("BODY-SECRET"))
			}))
			defer srv.Close()
			_, err := NewAt(srv.URL, srv.Client()).CommentReplies(context.Background(), "pk_test", "ab12")
			var ce *Error
			if !errors.As(err, &ce) || ce.Code != tc.code || ce.Retryable != tc.retryable || ce.RetryAfter != tc.after || strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("err=%#v", err)
			}
		})
	}
}
