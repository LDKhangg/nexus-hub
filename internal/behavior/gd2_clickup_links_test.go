package behavior

import "testing"

// TC-27 (REQ-8): only canonical ClickUp hosts, paths, task IDs and
// hexadecimal comment IDs are accepted; URL text extraction strips prose.
func TestGD2ClickUpCommentURLMatrix(t *testing.T) {
	for _, tc := range []struct{ in, task, comment string }{
		{"https://app.clickup.com/t/86abc?comment=Af12", "86abc", "Af12"},
		{"https://app.clickup.com/t/123/FC-6583?comment=9", "FC-6583", "9"},
	} {
		task, comment, ok := parseClickUpCommentURL(tc.in)
		if !ok || task != tc.task || comment != tc.comment {
			t.Errorf("in=%q got=%q/%q/%v", tc.in, task, comment, ok)
		}
	}
	for _, bad := range []string{
		"http://app.clickup.com/t/86abc?comment=1", "https://evil.test/t/86abc?comment=1",
		"https://app.clickup.com:443/t/86abc?comment=1", "https://u@app.clickup.com/t/86abc?comment=1",
		"https://app.clickup.com/t/86abc", "https://app.clickup.com/t/86abc?comment=xyz",
		"https://app.clickup.com/t/../x?comment=1", "https://app.clickup.com/t/a/b/c?comment=1",
	} {
		if task, comment, ok := parseClickUpCommentURL(bad); ok || task != "" || comment != "" {
			t.Errorf("accepted %q", bad)
		}
	}
	if task, comment, ok := clickUpCommentURLInText("xem (<https://app.clickup.com/t/86abc?comment=12>), nhé"); !ok || task != "86abc" || comment != "12" {
		t.Fatalf("extracted=%q/%q/%v", task, comment, ok)
	}
}
