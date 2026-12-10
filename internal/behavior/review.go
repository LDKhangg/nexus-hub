package behavior

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"unicode"
)

// Limits of the review block of a behavior.
const (
	// DefaultReviewMaxDiffBytes is the diff size the AI comment may read
	// when review.max_diff_bytes is not set.
	DefaultReviewMaxDiffBytes = 60000
	minReviewMaxDiffBytes     = 1000
	maxReviewMaxDiffBytes     = 200000
	maxReviewComments         = 50
	maxReviewCommentChars     = 280
	// MaxReviewCommentRunes caps a cleaned review comment.
	MaxReviewCommentRunes = 400
)

// Sources of a review comment, in RunPROutcome.CommentSource.
const (
	CommentSourceAI   = "ai"
	CommentSourcePool = "pool"
)

// ReviewDoc is the review block of a behavior: the text a github.pr_approve
// action posts with its approval. Comments is the owner's pool of lines;
// AI asks the model for a comment per pull request, with the pool as the
// fallback.
type ReviewDoc struct {
	AI           bool     `json:"ai,omitempty" yaml:"ai,omitempty"`
	MaxDiffBytes *int     `json:"max_diff_bytes,omitempty" yaml:"max_diff_bytes,omitempty"`
	Comments     []string `json:"comments,omitempty" yaml:"comments,omitempty"`
}

// ReviewSpec is a resolved review block with defaults applied.
type ReviewSpec struct {
	AI           bool
	MaxDiffBytes int
	Comments     []string
}

func resolveReview(r *ReviewDoc) *ReviewSpec {
	if r == nil {
		return nil
	}
	out := &ReviewSpec{AI: r.AI, MaxDiffBytes: DefaultReviewMaxDiffBytes, Comments: append([]string(nil), r.Comments...)}
	if r.MaxDiffBytes != nil {
		out.MaxDiffBytes = *r.MaxDiffBytes
	}
	return out
}

func hasPRApprove(actions map[string][]ActionDoc) bool {
	for _, list := range actions {
		for _, a := range list {
			if a.Type == ActionPRApprove {
				return true
			}
		}
	}
	return false
}

// checkReview checks the review block.
func (c *checker) checkReview(doc Doc) {
	r := doc.Review
	if r == nil {
		return
	}
	if !hasPRApprove(doc.Actions) {
		c.add("review", "needs a %s action", ActionPRApprove)
	}
	if v := r.MaxDiffBytes; v != nil && (*v < minReviewMaxDiffBytes || *v > maxReviewMaxDiffBytes) {
		c.add("review.max_diff_bytes", "must be between %d and %d", minReviewMaxDiffBytes, maxReviewMaxDiffBytes)
	}
	if !r.AI && len(r.Comments) == 0 {
		c.add("review.comments", "is required when review.ai is not true")
	}
	if len(r.Comments) > maxReviewComments {
		c.add("review.comments", "must have at most %d comments", maxReviewComments)
	}
	for i, s := range r.Comments {
		p := fmt.Sprintf("review.comments[%d]", i)
		low := strings.ToLower(s)
		switch n := chars(strings.TrimSpace(s)); {
		case n < 1 || n > maxReviewCommentChars:
			c.add(p, "must be 1-%d characters", maxReviewCommentChars)
		case strings.Contains(s, "@"):
			c.add(p, "must not contain @")
		case strings.Contains(low, "http://") || strings.Contains(low, "https://") || strings.Contains(low, "www."):
			c.add(p, "must not contain a link")
		}
	}
}

var (
	reviewFenceRe = regexp.MustCompile("(?s)```.*?(?:```|$)")
	reviewImageRe = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	reviewURLRe   = regexp.MustCompile(`(?i)(?:https?://|www\.)\S*`)
)

// CleanReviewComment makes a review comment safe to post: no @ (no
// mentions), no links, no fenced code or image markdown, one paragraph, at
// most MaxReviewCommentRunes characters (cut at a word boundary when it can).
func CleanReviewComment(s string) string {
	s = reviewFenceRe.ReplaceAllString(s, " ")
	s = reviewImageRe.ReplaceAllString(s, " ")
	s = reviewURLRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "@", "")
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= MaxReviewCommentRunes {
		return s
	}
	cut := r[:MaxReviewCommentRunes]
	if !unicode.IsSpace(r[MaxReviewCommentRunes]) {
		for i := len(cut) - 1; i > 0; i-- {
			if unicode.IsSpace(cut[i]) {
				cut = cut[:i]
				break
			}
		}
	}
	return strings.TrimSpace(string(cut))
}

// poolComment picks one line of the pool for a pull request. The pick is
// stable: the same run, repository and number give the same line, so a
// retry posts the same text.
func poolComment(comments []string, runID int64, repo string, number int) string {
	if len(comments) == 0 {
		return ""
	}
	h := fnv.New64a()
	fmt.Fprintf(h, "%d|%s|%d", runID, repo, number)
	return CleanReviewComment(comments[h.Sum64()%uint64(len(comments))])
}

// reviewComment returns the review text for one pull request and its
// source (CommentSourceAI or CommentSourcePool). It returns "" when the
// behavior has no review block or nothing usable.
func reviewComment(rc RunContext, pr PRRef) (text, source string) {
	spec := rc.Doc.Review
	if spec == nil {
		return "", ""
	}
	for _, c := range DecodeRunActions(rc.Run.RunActions).Comments {
		if c.Repo == pr.Repo && c.Number == pr.Number && c.Text != "" {
			return c.Text, c.Source
		}
	}
	if t := poolComment(spec.Comments, rc.Run.ID, pr.Repo, pr.Number); t != "" {
		return t, CommentSourcePool
	}
	return "", ""
}
