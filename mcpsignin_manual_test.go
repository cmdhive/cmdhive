//go:build manual

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The real CLI gives each connector's sign-in page and reconnects one that is
// signed in. Opens nothing and signs in to nothing.
func TestRealClaudeMcpSignIn(t *testing.T) {
	home, _ := os.UserHomeDir()
	providers(home)
	p := registry["claude"]
	cp, sg := chatOf(p), chatOf(p).(mcpSigner)
	cmd := exec.Command(p.Command()[0], append(p.Command()[1:], cp.ChatArgs(Launch{}, "ask")...)...)
	cmd.Dir = t.TempDir()
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	st := &ChatState{Asks: map[string]json.RawMessage{}, Data: map[string]any{}, Send: func(b []byte) { stdin.Write(b) }}
	for _, b := range cp.ChatStart(st, Launch{}, "ask", cmd.Dir) {
		stdin.Write(b)
	}
	list := make(chan []map[string]any, 4)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			for _, e := range cp.ChatDecode(sc.Bytes(), st) {
				if e["k"] == "mcp" {
					list <- e["servers"].([]map[string]any)
				}
			}
		}
	}()
	time.Sleep(8 * time.Second) // servers connect
	stdin.Write(cp.ChatControl(st, "mcp-status"))
	tried := 0
	for _, s := range <-list {
		name := s["name"].(string)
		if s["status"] != "needs-auth" {
			continue
		}
		tried++
		err := sg.McpReconnect(context.Background(), st, name)
		link, linkErr := sg.McpSignIn(context.Background(), st, name)
		u, _ := url.Parse(link)
		t.Logf("%s: reconnect=%v connected=%v page=%s%s err=%v", name, err, sg.McpConnected(context.Background(), st, name), u.Host, strings.SplitAfter(u.Path, "/mcp/")[0][:4], linkErr)
		if linkErr != nil || u.Scheme != "https" {
			t.Errorf("%s: no sign-in page", name)
		}
		if err == nil && !sg.McpConnected(context.Background(), st, name) {
			t.Errorf("%s: reconnect said yes, the list says no", name)
		}
	}
	if tried == 0 {
		t.Skip("every server is signed in")
	}
}
