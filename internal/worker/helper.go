package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Limits of the nexus helper mailbox.
const (
	helperMaxRequest = 8 << 10
	helperMaxReply   = 4000
	helperConnTime   = 10 * time.Second
	helperMaxConns   = 4
	helperPollEvery  = 200 * time.Millisecond
)

const (
	helperMsgNoClickUp = "Chưa cấu hình ClickUp trên máy worker."
	helperMsgSayOK     = "Đã gửi."
	helperMsgSayLimit  = "Đã gửi đủ 5 tin cho việc này."
	helperMsgHub       = "Không gọi được hub lúc này."
	helperMsgBadReq    = "Lệnh không hợp lệ."
	helperMsgTask      = "Không đọc được task ClickUp."
	helperMsgCILimit   = "Đã kiểm tra CI quá nhiều lần cho việc này."

	helperCICache = 30 * time.Second
	helperCIMax   = 30
)

// helperHandler answers one helper command with the reply text.
type helperHandler interface {
	Handle(ctx context.Context, cmd, arg string) (text string, ok bool)
}

type helperRequest struct {
	Cmd string `json:"cmd"`
	Arg string `json:"arg"`
}

type helperReply struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
}

var helperReqRE = regexp.MustCompile(`^req-([0-9a-f]{16})\.json$`)

// serveMailbox polls dir (mode 0700) for req-<id>.json files and answers
// each with resp-<id>.json until stop is called or ctx ends. stop waits for
// in-flight handlers and removes dir. Request and reply content is never
// logged.
func serveMailbox(ctx context.Context, dir string, h helperHandler) (stop func(), err error) {
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	sem := make(chan struct{}, helperMaxConns)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(helperPollEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				m := helperReqRE.FindStringSubmatch(e.Name())
				if m == nil {
					continue
				}
				select {
				case sem <- struct{}{}:
				default:
					continue // retried on the next tick
				}
				// Claim the request before the next tick can see it again.
				req := filepath.Join(dir, e.Name())
				work := filepath.Join(dir, "req-"+m[1]+".work")
				if info, err := os.Lstat(req); err != nil || !info.Mode().IsRegular() || os.Rename(req, work) != nil {
					if err == nil {
						_ = os.Remove(req) // not a regular file: drop it
					}
					<-sem
					continue
				}
				wg.Add(1)
				go func(id string) {
					defer wg.Done()
					defer func() { <-sem }()
					serveMailboxReq(ctx, dir, id, work, h)
				}(m[1])
			}
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
			wg.Wait()
			_ = os.RemoveAll(dir)
		})
	}
	return stop, nil
}

func serveMailboxReq(ctx context.Context, dir, id, work string, h helperHandler) {
	defer os.Remove(work)
	reply := handleMailboxFile(ctx, work, h)
	r := helperReply{OK: reply.OK, Text: clipBytes(reply.Text, helperMaxReply)}
	raw, err := json.Marshal(r)
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, "resp-"+id+".json.tmp")
	f, err := createNew(tmp)
	if err != nil {
		return // exists (maybe a planted link): no reply
	}
	_, werr := f.Write(append(raw, '\n'))
	if cerr := f.Close(); werr != nil || cerr != nil {
		_ = os.Remove(tmp)
		return
	}
	if os.Rename(tmp, filepath.Join(dir, "resp-"+id+".json")) != nil {
		_ = os.Remove(tmp)
	}
}

func handleMailboxFile(ctx context.Context, path string, h helperHandler) helperReply {
	bad := helperReply{Text: helperMsgBadReq}
	f, err := openNoFollow(path)
	if err != nil {
		return bad
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return bad
	}
	data, err := io.ReadAll(io.LimitReader(f, helperMaxRequest+1))
	if err != nil || len(data) > helperMaxRequest {
		return bad
	}
	var req helperRequest
	if json.Unmarshal(data, &req) != nil {
		return bad
	}
	cctx, cancel := context.WithTimeout(ctx, helperConnTime)
	defer cancel()
	text, ok := h.Handle(cctx, req.Cmd, req.Arg)
	return helperReply{OK: ok, Text: text}
}

// clipBytes cuts s to at most n bytes on a rune boundary.
func clipBytes(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// jobHelper is the helperHandler of one job run.
type jobHelper struct {
	hub   Hub
	task  TaskFetcher
	jobID string
	token func() string
	logf  func(format string, args ...any)

	mu      sync.Mutex
	ciText  string
	ciAt    time.Time
	ciCalls int
	nowFunc func() time.Time
}

var clickUpURLIDRE = regexp.MustCompile(`/t/(?:[0-9]+/)?([A-Za-z0-9_-]{1,64})/?$`)

// parseClickUpArg accepts a task ID or a ClickUp task URL.
func parseClickUpArg(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	if clickUpTaskIDRE.MatchString(arg) {
		return arg, true
	}
	if strings.HasPrefix(arg, "https://") || strings.HasPrefix(arg, "http://") {
		path := arg
		if i := strings.IndexAny(path, "?#"); i >= 0 {
			path = path[:i]
		}
		if m := clickUpURLIDRE.FindStringSubmatch(path); m != nil {
			return m[1], true
		}
	}
	return "", false
}

// Handle implements helperHandler.
func (j *jobHelper) Handle(ctx context.Context, cmd, arg string) (string, bool) {
	text, ok := j.handle(ctx, cmd, arg)
	if j.logf != nil {
		j.logf("worker: helper cmd=%s job=%s ok=%t", logCmd(cmd), j.jobID, ok)
	}
	return text, ok
}

func logCmd(cmd string) string {
	switch cmd {
	case "ci", "task", "say":
		return cmd
	}
	return "other"
}

func (j *jobHelper) handle(ctx context.Context, cmd, arg string) (string, bool) {
	switch cmd {
	case "ci":
		sh, ok := j.hub.(SessionHelperHub)
		if !ok {
			return helperMsgHub, false
		}
		now := time.Now()
		if j.nowFunc != nil {
			now = j.nowFunc()
		}
		j.mu.Lock()
		if j.ciText != "" && now.Sub(j.ciAt) < helperCICache {
			text := j.ciText
			j.mu.Unlock()
			return text, true
		}
		if j.ciCalls >= helperCIMax {
			j.mu.Unlock()
			return helperMsgCILimit, false
		}
		j.ciCalls++
		j.mu.Unlock()
		text, err := sh.CI(ctx, j.jobID, j.token())
		if err != nil {
			return helperMsgHub, false
		}
		j.mu.Lock()
		j.ciText, j.ciAt = text, now
		j.mu.Unlock()
		return text, true
	case "say":
		sh, ok := j.hub.(SessionHelperHub)
		if !ok {
			return helperMsgHub, false
		}
		err := sh.Say(ctx, j.jobID, j.token(), arg)
		switch {
		case err == nil:
			return helperMsgSayOK, true
		case errors.Is(err, ErrSayLimit):
			return helperMsgSayLimit, false
		}
		return helperMsgHub, false
	case "task":
		if j.task == nil {
			return helperMsgNoClickUp, false
		}
		id, ok := parseClickUpArg(arg)
		if !ok {
			return helperMsgBadReq, false
		}
		t, err := j.task.FetchTask(ctx, id)
		if err != nil {
			return helperMsgTask, false
		}
		return renderHelperTask(t), true
	}
	return helperMsgBadReq, false
}

const (
	helperTaskDescRunes    = 1500
	helperTaskCommentRunes = 300
	helperTaskComments     = 3
)

func renderHelperTask(t ClickUpTask) string {
	var sb strings.Builder
	sb.WriteString("Task: " + t.Name + "\n")
	if t.Status != "" {
		sb.WriteString("Status: " + t.Status + "\n")
	}
	if t.URL != "" {
		sb.WriteString("URL: " + t.URL + "\n")
	}
	if d := strings.TrimSpace(t.Description); d != "" {
		sb.WriteString("\nDescription:\n" + clipRunes(d, helperTaskDescRunes) + "\n")
	}
	cs := t.Comments
	if len(cs) > helperTaskComments {
		cs = cs[len(cs)-helperTaskComments:]
	}
	if len(cs) > 0 {
		sb.WriteString("\nLast comments:\n")
		for _, c := range cs {
			sb.WriteString("- " + clipRunes(c, helperTaskCommentRunes) + "\n")
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}
