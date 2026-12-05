package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	nexusUsage       = "usage: nexus ci | nexus task <ID or URL> | nexus say <text...>"
	nexusMaxReplyLen = 16 << 10
)

// Package-level so tests can shorten them.
var (
	nexusReplyWait = 60 * time.Second
	nexusPollEvery = 100 * time.Millisecond
)

// runNexusHelper is the `nexus` command a sandboxed Bash runs inside a
// worker session: it drops one request file into NEXUS_DIR and prints the
// reply file the worker writes back.
func runNexusHelper(args []string, stdout, stderr io.Writer, lookup func(string) (string, bool)) int {
	dir, ok := lookup("NEXUS_DIR")
	if !ok || dir == "" {
		fmt.Fprintln(stderr, "nexus: chỉ dùng được trong phiên worker")
		return 2
	}
	var cmd, arg string
	switch {
	case len(args) == 1 && args[0] == "ci":
		cmd = "ci"
	case len(args) >= 2 && args[0] == "task" && strings.TrimSpace(args[1]) != "":
		cmd, arg = "task", args[1]
	case len(args) >= 2 && args[0] == "say" && strings.TrimSpace(strings.Join(args[1:], " ")) != "":
		cmd, arg = "say", strings.Join(args[1:], " ")
	default:
		fmt.Fprintln(stderr, nexusUsage)
		return 2
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		fmt.Fprintln(stderr, "nexus: không kết nối được worker")
		return 1
	}
	id := hex.EncodeToString(b[:])
	raw, _ := json.Marshal(map[string]string{"cmd": cmd, "arg": arg})
	req := filepath.Join(dir, "req-"+id+".json")
	f, err := createNew(req + ".tmp")
	if err != nil {
		fmt.Fprintln(stderr, "nexus: không kết nối được worker")
		return 1
	}
	_, werr := f.Write(append(raw, '\n'))
	if cerr := f.Close(); werr != nil || cerr != nil {
		_ = os.Remove(req + ".tmp")
		fmt.Fprintln(stderr, "nexus: không kết nối được worker")
		return 1
	}
	if err := os.Rename(req+".tmp", req); err != nil {
		_ = os.Remove(req + ".tmp")
		fmt.Fprintln(stderr, "nexus: không kết nối được worker")
		return 1
	}
	resp := filepath.Join(dir, "resp-"+id+".json")
	deadline := time.Now().Add(nexusReplyWait)
	for {
		if f, err := openNoFollow(resp); err == nil {
			data, _ := io.ReadAll(io.LimitReader(f, nexusMaxReplyLen))
			_ = f.Close()
			_ = os.Remove(resp)
			var reply struct {
				OK   bool   `json:"ok"`
				Text string `json:"text"`
			}
			if json.Unmarshal(data, &reply) != nil {
				fmt.Fprintln(stderr, "nexus: không kết nối được worker")
				return 1
			}
			fmt.Fprintln(stdout, reply.Text)
			if !reply.OK {
				return 1
			}
			return 0
		}
		if time.Now().After(deadline) {
			_ = os.Remove(req)
			fmt.Fprintln(stderr, "nexus: worker không trả lời")
			return 1
		}
		time.Sleep(nexusPollEvery)
	}
}
