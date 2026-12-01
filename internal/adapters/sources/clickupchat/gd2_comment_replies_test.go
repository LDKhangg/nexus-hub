package clickupchat

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TC-24 (REQ-8): comment replies use the v2 read endpoint, decode flexible
// IDs, reject path injection before HTTP, and map failures to safe codes.
func TestGD2CommentReplies(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/comment/Ab12/reply" || r.Header.Get("Authorization") != "pk_test" {
			t.Errorf("request %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Write([]byte(`{"comments":[{"id":7,"comment_text":"hello","date":"1700000000000","user":{"id":"9","username":"A"}}]}`))
	}))
	defer srv.Close()
	c := NewAt(srv.URL, srv.Client())
	items, err := c.CommentReplies(context.Background(), "pk_test", "Ab12")
	if err != nil || len(items) != 1 || items[0].ID != "7" || items[0].UserID != "9" || items[0].DateMS != 1700000000000 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	for _, bad := range []string{"", "../7", "7/reply", strings.Repeat("a", 65), "xyz"} {
		_, err := c.CommentReplies(context.Background(), "pk_test", bad)
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeInvalidInput {
			t.Fatalf("bad=%q err=%v", bad, err)
		}
	}
	if requests != 1 {
		t.Fatalf("requests=%d", requests)
	}

	t.Run("not found safe mapping", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404); w.Write([]byte("SECRET")) }))
		defer srv.Close()
		_, err := NewAt(srv.URL, srv.Client()).CommentReplies(context.Background(), "pk_test", "12")
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != CodeCommentNotFound || strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("err=%v", err)
		}
	})
}
