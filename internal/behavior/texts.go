package behavior

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// texts holds the short messages the action library sends to the owner.
// Vietnamese is the default; a profile or behavior language starting with
// "en" switches to English. No text carries a secret or a provider error:
// failures are named by engine codes only.
type texts struct{ en bool }

func textsFor(language string) texts { return texts{en: strings.HasPrefix(language, "en")} }

func (t texts) pick(vi, en string) string {
	if t.en {
		return en
	}
	return vi
}

// Buttons.
func (t texts) btnPost() string    { return t.pick("Đăng", "Post") }
func (t texts) btnSkip() string    { return t.pick("Bỏ qua", "Skip") }
func (t texts) btnAgree() string   { return t.pick("Đồng ý với gợi ý", "Accept suggestion") }
func (t texts) btnOther() string   { return t.pick("Trả lời khác", "Other answer") }
func (t texts) btnConfirm() string { return t.pick("Xác nhận", "Confirm") }
func (t texts) btnCancel() string  { return t.pick("Huỷ", "Cancel") }
func (t texts) btnUp() string      { return "👍" }
func (t texts) btnDown() string    { return t.pick("👎 + lý do", "👎 + reason") }
func (t texts) runRef(name string, runID int64) string {
	return fmt.Sprintf("%s · run %d", name, runID)
}

// Headings and labels.
func (t texts) draftHead() string { return t.pick("📝 Nháp", "📝 Draft") }
func (t texts) askHead() string {
	return t.pick("❓ Cần bạn trả lời", "❓ Needs your answer")
}
func (t texts) digestHead() string { return t.pick("ℹ️ Thông tin", "ℹ️ For your information") }
func (t texts) fyiHead() string    { return t.pick("✅ Đã tự xử lý", "✅ Done on its own") }
func (t texts) batchHead(n int) string {
	return t.pick(fmt.Sprintf("🗂 Tổng hợp (%d mục)", n), fmt.Sprintf("🗂 Summary (%d items)", n))
}
func (t texts) confirmHead() string {
	return t.pick("⚠️ Cần xác nhận thay đổi", "⚠️ Confirm this change")
}
func (t texts) proposalLabel() string { return t.pick("Đề xuất", "Proposal") }
func (t texts) suggestLabel() string  { return t.pick("Gợi ý", "Suggestion") }
func (t texts) sourcesLabel() string  { return t.pick("Nguồn", "Sources") }

func (t texts) statusWord(s ItemStatus) string {
	switch s {
	case ItemDone:
		return t.pick("xong", "done")
	case ItemConflict:
		return t.pick("xung đột, không ghi", "conflict, not written")
	case ItemFailed:
		return t.pick("lỗi", "failed")
	case ItemSkipped:
		return t.pick("bỏ qua", "skipped")
	}
	return string(s)
}

func (t texts) changeStatus(task, from, to string) string {
	return t.pick(fmt.Sprintf("Đổi status task %s: %s → %s?", task, from, to), fmt.Sprintf("Change task %s status: %s → %s?", task, from, to))
}
func (t texts) changeUnassign(task, user string) string {
	return t.pick(fmt.Sprintf("Bỏ giao user %s khỏi task %s?", user, task), fmt.Sprintf("Unassign user %s from task %s?", user, task))
}

// Replies and toasts.
func (t texts) posted() string   { return t.pick("Đã đăng.", "Posted.") }
func (t texts) answered() string { return t.pick("Đã ghi câu trả lời.", "Answer recorded.") }
func (t texts) skipped() string  { return t.pick("Đã bỏ qua.", "Skipped.") }
func (t texts) canceled() string { return t.pick("Đã huỷ.", "Canceled.") }
func (t texts) decisionRecorded() string {
	return t.pick("Đã ghi nhận quyết định; Nexus sẽ thực hiện.", "Decision recorded; Nexus will apply it.")
}
func (t texts) thanks() string        { return t.pick("Đã ghi nhận.", "Noted.") }
func (t texts) notApplicable() string { return t.pick("Không áp dụng.", "Not applicable.") }
func (t texts) replyPrompt() string {
	return t.pick("Hãy trả lời tin nhắn này bằng câu trả lời của bạn.", "Reply to this message with your answer.")
}
func (t texts) replyPromptToast() string {
	return t.pick("Hãy trả lời tin nhắn vừa gửi.", "Reply to the message just sent.")
}
func (t texts) reasonPrompt() string {
	return t.pick("Lý do 👎? Trả lời tin nhắn này (không bắt buộc).", "Why 👎? Reply to this message (optional).")
}
func (t texts) reasonSaved() string { return t.pick("Đã ghi lý do.", "Reason recorded.") }
func (t texts) conflict(runID int64) string {
	return t.pick(fmt.Sprintf("Task đã thay đổi từ lúc chạy, không ghi. Xem /trace %d", runID),
		fmt.Sprintf("The task changed since the run read it; nothing written. See /trace %d", runID))
}
func (t texts) writeFailed(code string, runID int64) string {
	return t.pick(fmt.Sprintf("Không ghi được (%s). Xem /trace %d", code, runID), fmt.Sprintf("Write failed (%s). See /trace %d", code, runID))
}
func (t texts) statusDone(from, to string) string {
	return t.pick(fmt.Sprintf("Đã đổi status: %s → %s.", from, to), fmt.Sprintf("Status changed: %s → %s.", from, to))
}
func (t texts) statusAlready(to string) string {
	return t.pick(fmt.Sprintf("Status đã là %s, không làm gì.", to), fmt.Sprintf("Status is already %s; nothing done.", to))
}
func (t texts) statusMoved(cur string) string {
	return t.pick(fmt.Sprintf("Status đã đổi thành %s, không làm gì.", cur), fmt.Sprintf("Status is now %s; nothing done.", cur))
}
func (t texts) unassignDone(user string) string {
	return t.pick(fmt.Sprintf("Đã bỏ giao user %s.", user), fmt.Sprintf("User %s unassigned.", user))
}
func (t texts) unassignAlready(user string) string {
	return t.pick(fmt.Sprintf("User %s đã không còn được giao, không làm gì.", user), fmt.Sprintf("User %s is not assigned; nothing done.", user))
}
func (t texts) runFailed(name string, runID int64, code string) string {
	return t.pick(fmt.Sprintf("⚠️ Run %d (%s) lỗi: %s. Xem /trace %d", runID, name, code, runID),
		fmt.Sprintf("⚠️ Run %d (%s) failed: %s. See /trace %d", runID, name, code, runID))
}
func (t texts) undone(runID int64) string {
	return t.pick(fmt.Sprintf("Đã hoàn tác run %d.", runID), fmt.Sprintf("Run %d undone.", runID))
}
func (t texts) undoAlready() string {
	return t.pick("Run này đã được hoàn tác.", "This run was already undone.")
}
func (t texts) undoNothing() string {
	return t.pick("Run này chưa ghi mô tả nào để hoàn tác.", "This run wrote no description to undo.")
}
func (t texts) undoRunNothing() string {
	return t.pick("Run này không có gì để Nexus tự hoàn tác.", "This run has nothing Nexus can undo.")
}

// undoApprovalsByHand tells the owner that Nexus never dismisses a GitHub
// approval and lists the pull requests to dismiss by hand.
func (t texts) undoApprovalsByHand(links []string) string {
	return t.pick("Nexus không gỡ approval trên GitHub; hãy tự dismiss từng approval:\n",
		"Nexus does not dismiss GitHub approvals; dismiss each one by hand:\n") + strings.Join(links, "\n")
}
func (t texts) undoChanged() string {
	return t.pick("Mô tả đã thay đổi sau lần ghi của Nexus, không hoàn tác.", "The description changed after Nexus wrote it; not undone.")
}
func (t texts) undoFailed(code string) string {
	return t.pick(fmt.Sprintf("Không hoàn tác được (%s).", code), fmt.Sprintf("Undo failed (%s).", code))
}

// Run-level action report (actions.run telegram.message).
func (t texts) runActionsHead() string {
	return t.pick("🤖 Đã xử lý tin nhắn", "🤖 Message handled")
}
func (t texts) runActionsDryHead() string {
	return t.pick("🧪 Chạy thử (dry run), không ghi gì", "🧪 Dry run, nothing written")
}
func (t texts) chatFrom(user string) string {
	return t.pick(fmt.Sprintf("Tin nhắn ClickUp từ user %s", user), fmt.Sprintf("ClickUp message from user %s", user))
}
func (t texts) prLine(ref, word string) string  { return ref + ": " + word }
func (t texts) prActionLine(word string) string { return "Approve PR: " + word }

// prWord describes one pull request's approval outcome.
func (t texts) prWord(po RunPROutcome) string {
	switch {
	case po.Status == OutcomeOK && po.Result == resultAlreadyApproved:
		return t.pick("đã approve từ trước", "already approved")
	case po.Status == OutcomeOK:
		return t.pick("đã approve", "approved")
	case po.Status == OutcomeDryRun:
		return t.pick("sẽ approve", "would approve")
	}
	return t.outcomeWord(po.Status, po.Code)
}

// commentLine reports the review text of an approval and where it came from.
func (t texts) commentLine(comment, source string, dry bool) string {
	label := t.pick("bộ câu", "pool")
	if source == CommentSourceAI {
		label = "AI"
	}
	if dry {
		return t.pick("💬 sẽ approve với: ", "💬 would approve with: ") + comment + " (" + label + ")"
	}
	return "💬 " + comment + " (" + label + ")"
}

// outcomeWord describes a run-level status that is not a success.
func (t texts) outcomeWord(status, code string) string {
	if !codeRe.MatchString(code) {
		code = ""
	}
	switch status {
	case OutcomeOK:
		return t.pick("xong", "done")
	case OutcomeDryRun:
		return t.pick("chạy thử, không ghi", "dry run, not written")
	case OutcomePolicyDryRun:
		return t.pick("policy đang ở chế độ chạy thử, không ghi", "the policy is in dry-run mode; not written")
	case OutcomeSkippedPrevious:
		return t.pick("bỏ qua vì bước trước chưa thành công", "skipped: the previous step did not succeed")
	case OutcomeSkippedVerdict:
		return t.pick("bỏ qua theo đánh giá của AI", "skipped by the AI verdict")
	case OutcomeUnknown:
		return t.pick("không rõ kết quả, hãy kiểm tra tay", "outcome unknown; check by hand")
	}
	if code == "" {
		return t.pick("lỗi", "failed")
	}
	return t.pick(fmt.Sprintf("lỗi (%s)", code), fmt.Sprintf("failed (%s)", code))
}

// reactionLine describes the chat reaction's outcome.
func (t texts) reactionLine(o RunActionOutcome) string {
	name := o.Reaction
	switch {
	case o.Status == OutcomeOK && o.Result == resultAlreadyReacted:
		return t.pick(fmt.Sprintf("✅ Reaction %s đã có từ trước", name), fmt.Sprintf("✅ Reaction %s was already there", name))
	case o.Status == OutcomeOK:
		return t.pick(fmt.Sprintf("✅ Đã thả reaction %s", name), fmt.Sprintf("✅ Reaction %s added", name))
	case o.Status == OutcomeDryRun:
		return t.pick(fmt.Sprintf("Sẽ thả reaction %s", name), fmt.Sprintf("Would add reaction %s", name))
	}
	return t.pick(fmt.Sprintf("Không thả reaction %s: %s", name, t.outcomeWord(o.Status, o.Code)),
		fmt.Sprintf("Reaction %s not added: %s", name, t.outcomeWord(o.Status, o.Code)))
}

// verdictLine reports the run's model verdict. summary is model output,
// already cleaned (secrets redacted, mentions neutralised).
func (t texts) verdictLine(label string, confidence float64, summary string) string {
	line := fmt.Sprintf("AI: %s (%.2f)", label, confidence)
	if summary != "" {
		line += " – " + summary
	}
	return line
}

// verdictUnavailableLine reports a run whose model step gave no verdict.
func (t texts) verdictUnavailableLine(code string) string {
	return t.pick(fmt.Sprintf("AI: không đưa ra được đánh giá (%s)", code), fmt.Sprintf("AI: no verdict (%s)", code))
}

// gateSkippedLine reports a run-level action skipped by its "when"
// condition: the verdict's label and confidence, and the label it needed.
func (t texts) gateSkippedLine(action, label string, confidence float64, want string) string {
	return t.pick(fmt.Sprintf("Không chạy %s: AI đánh giá %s (%.2f), cần %s", action, label, confidence, want),
		fmt.Sprintf("%s not run: AI judged %s (%.2f), needs %s", action, label, confidence, want))
}

// gateUnavailableLine reports a run-level action skipped because the run
// has no verdict.
func (t texts) gateUnavailableLine(action, code string) string {
	return t.pick(fmt.Sprintf("Không chạy %s: AI không đưa ra được đánh giá (%s)", action, code),
		fmt.Sprintf("%s not run: AI gave no verdict (%s)", action, code))
}

// capRunes clips s to at most n runes, the ellipsis included.
func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// maxTelegramRunes keeps a message under Telegram's 4096-character limit.
const maxTelegramRunes = 3800

// Fixed owner-facing texts of the ClickUp draft entry points (Phase 10 W2).
const (
	btnPostToClickUp = "📤 Đăng lên ClickUp"
	// msgReportHead opens the comment text of an execution report.
	msgReportHead          = "Kết quả"
	msgReportNoResult      = "Chưa có kết quả để đăng."
	msgReportNoTask        = "Việc này không gắn với task ClickUp."
	msgReportFailed        = "Không tạo được bản nháp, hãy bấm lại."
	msgReportDraftOpen     = "Đã có bản nháp đang chờ bạn xem."
	msgReportDraftMade     = "Đã tạo bản nháp, xem bên dưới."
	msgReportPreviewFailed = "Đã tạo bản nháp nhưng chưa gửi được bản xem trước."
	// The outcome line of a report whose execution did not finish well.
	msgReportOutcomeFailed    = "Trạng thái: việc thất bại, đây không phải kết quả hoàn tất."
	msgReportOutcomeCancelled = "Trạng thái: việc đã bị huỷ, đây không phải kết quả hoàn tất."
)

// usageComment answers /comment without text or outside a ClickUp task topic.
const usageComment = "Cú pháp: /comment <nội dung> (gõ trong topic của một task ClickUp)"

// workflowAlert is a stuck or failed workflow alert (Phase 12 REQ-10):
// icon, execution id, behavior name, state, age and error code only. An
// empty name or code is left out.
func (t texts) workflowAlert(state AlertState, executionID int64, name string, age time.Duration, code string) string {
	icon, label := "⚠️", string(state)
	switch state {
	case AlertStuckRunning:
		icon, label = "⏳", t.pick("kẹt khi chạy", "stuck running")
	case AlertStuckQueued:
		icon, label = "⏳", t.pick("kẹt trong hàng đợi", "stuck queued")
	case AlertApprovalOverdue:
		icon, label = "⌛", t.pick("quá hạn duyệt", "approval overdue")
	case AlertFailed:
		icon, label = "❌", t.pick("thất bại", "failed")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s #%d", icon, t.pick("Workflow", "Workflow"), executionID)
	if name != "" {
		fmt.Fprintf(&b, " (%s)", name)
	}
	fmt.Fprintf(&b, ": %s, %s %s", label, t.pick("đã", "for"), alertAge(age, t))
	if code != "" {
		fmt.Fprintf(&b, ", %s %s", t.pick("mã", "code"), code)
	}
	return b.String()
}

// workflowAlertSummary is the one line of alerts merged by the hourly cap.
func (t texts) workflowAlertSummary(n, limit int) string {
	return fmt.Sprintf(t.pick("⚠️ %d cảnh báo bị gộp (giới hạn %d cảnh báo/giờ).", "⚠️ %d alerts merged (limit %d alerts per hour)."), n, limit)
}

// alertAge is a short age: minutes under two hours, then hours, then days.
func alertAge(d time.Duration, t texts) string {
	switch {
	case d < 2*time.Hour:
		return fmt.Sprintf(t.pick("%d phút", "%d min"), int64(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf(t.pick("%d giờ", "%d h"), int64(d/time.Hour))
	default:
		return fmt.Sprintf(t.pick("%d ngày", "%d d"), int64(d/(24*time.Hour)))
	}
}
