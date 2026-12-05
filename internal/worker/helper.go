package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Limits of the nexus helper socket.
const (
	helperMaxRequest = 8 << 10
	helperMaxReply   = 4000
	helperConnTime   = 10 * time.Second
	helperMaxConns   = 4
)

const (
	helperMsgNoClickUp = "Chưa cấu hình ClickUp trên máy worker."
	helperMsgSayOK     = "Đã gửi."
	helperMsgSayLimit  = "Đã gửi đủ 5 tin cho việc này."
	helperMsgHub       = "Không gọi được hub lúc này."
	helperMsgBadReq    = "Lệnh không hợp lệ."
	helperMsgTask      = "Không đọc được task ClickUp."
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

// serveHelper listens on the unix socket sock (mode 0600) and answers one
// JSON line per connection until stop is called or ctx ends. stop also
// removes the socket file. Request and reply content is never logged.
func serveHelper(ctx context.Context, sock string, h helperHandler) (stop func(), err error) {
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sock)
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	sem := make(chan struct{}, helperMaxConns)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				_ = c.Close()
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				serveHelperConn(ctx, c, h)
			}()
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			_ = ln.Close()
			wg.Wait()
			_ = os.Remove(sock)
		})
	}
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	return stop, nil
}

func serveHelperConn(ctx context.Context, c net.Conn, h helperHandler) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(helperConnTime))
	cctx, cancel := context.WithTimeout(ctx, helperConnTime)
	defer cancel()
	line, err := bufio.NewReaderSize(c, helperMaxRequest+1).ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		writeHelperReply(c, helperReply{Text: helperMsgBadReq})
		return
	}
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		return
	}
	var req helperRequest
	if json.Unmarshal(line, &req) != nil {
		writeHelperReply(c, helperReply{Text: helperMsgBadReq})
		return
	}
	text, ok := h.Handle(cctx, req.Cmd, req.Arg)
	writeHelperReply(c, helperReply{OK: ok, Text: text})
}

func writeHelperReply(c net.Conn, r helperReply) {
	r.Text = clipBytes(r.Text, helperMaxReply)
	raw, err := json.Marshal(r)
	if err != nil {
		return
	}
	_, _ = c.Write(append(raw, '\n'))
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
		text, err := sh.CI(ctx, j.jobID, j.token())
		if err != nil {
			return helperMsgHub, false
		}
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
