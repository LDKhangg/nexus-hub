package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const nexusUsage = "usage: nexus ci | nexus task <ID or URL> | nexus say <text...>"

// runNexusHelper is the `nexus` command a sandboxed Bash runs inside a
// worker session: it sends one request over NEXUS_SOCK and prints the reply.
func runNexusHelper(args []string, stdout, stderr io.Writer, lookup func(string) (string, bool)) int {
	sock, ok := lookup("NEXUS_SOCK")
	if !ok || sock == "" {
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
	conn, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		fmt.Fprintln(stderr, "nexus: không kết nối được worker")
		return 1
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	raw, _ := json.Marshal(map[string]string{"cmd": cmd, "arg": arg})
	if _, err := conn.Write(append(raw, '\n')); err != nil {
		fmt.Fprintln(stderr, "nexus: không kết nối được worker")
		return 1
	}
	line, err := bufio.NewReaderSize(conn, 16<<10).ReadBytes('\n')
	var reply struct {
		OK   bool   `json:"ok"`
		Text string `json:"text"`
	}
	if (err != nil && len(line) == 0) || json.Unmarshal(line, &reply) != nil {
		fmt.Fprintln(stderr, "nexus: không kết nối được worker")
		return 1
	}
	fmt.Fprintln(stdout, reply.Text)
	if !reply.OK {
		return 1
	}
	return 0
}
