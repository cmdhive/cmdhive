package main

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Fixing an MCP server that does not work. An AI repairs it out of sight,
// on the tab's own AI and account; the MCP list shows only its progress
// (mcpfix:step), any sign-in page it needs (mcpfix:open, opened in the
// browser) and the outcome (mcpfix:done). Nothing of it shows in the chat.

const connectorsURL = "https://claude.ai/settings/connectors"

var (
	fixOpenLine   = regexp.MustCompile(`(?m)^\s*OPEN:\s*(https?://\S+)`)
	fixResultLine = regexp.MustCompile(`(?im)^\s*RESULT:\s*(fixed|not fixed)\s*$`)
)

// FixMcp starts fixing one of the tab's MCP servers. status, errText and
// where (its URL or command line) are as the MCP list shows them.
func (a *App) FixMcp(id int, name, status, errText, where string) error {
	t := a.tab(id)
	if t == nil {
		return errors.New("no chat")
	}
	t.mu.Lock()
	p, acctID, cwd, closed := t.agent, t.acct, t.cwd, t.closed
	proc, st, reading, gen := t.chat, t.chatState, t.reading, t.gen.Load()
	t.mu.Unlock()
	acct, ok := a.store.Account(acctID)
	if closed || p == nil || !ok {
		return errors.New("the chat is not running")
	}
	if !t.fixing.CompareAndSwap(false, true) {
		return errors.New("a fix is already running in this chat")
	}
	// A claude.ai connector lives in the claude.ai account: there is nothing
	// on this PC to repair, only a sign-in on the website.
	connector := strings.HasPrefix(name, "claude.ai ")
	if sg, ok := chatOf(p).(mcpSigner); ok && (connector || status == "needs-auth") && proc != nil && st != nil && !reading {
		email := ""
		if connector {
			email = p.Email(accountHome(p, acct))
		}
		ctx, cancel := context.WithTimeout(context.Background(), mcpSignInWait)
		t.mu.Lock()
		t.signCancel = cancel
		t.mu.Unlock()
		go func() {
			defer t.fixing.Store(false)
			defer cancel()
			a.signInMcp(ctx, t, sg, st, gen, name, email)
		}()
		return nil
	}
	if connector {
		t.fixing.Store(false)
		return errors.New("the chat is not ready yet: try again in a moment")
	}
	go a.fixMcp(t, p, acct, cwd, name, mcpFixPrompt(p, cwd, name, status, errText, where))
	return nil
}

// How long a sign-in may take, and how often to look whether it is done.
var (
	mcpSignInWait = 10 * time.Minute
	mcpSignInPoll = 3 * time.Second
)

// signInMcp signs in to an MCP server: it opens the server's own sign-in page
// and waits until the running chat is connected. email is the claude.ai
// account a connector belongs to ("" = not a connector).
func (a *App) signInMcp(ctx context.Context, t *Tab, sg mcpSigner, st *ChatState, gen int64, name, email string) {
	short := strings.TrimPrefix(name, "claude.ai ")
	connector := short != name
	done := func(ok bool, summary string) { a.emit("mcpfix:done", t.id, name, ok, summary) }
	a.emit("mcpfix:signin", t.id, name)
	a.emit("mcpfix:step", t.id, name, "Checking the connection…")
	// Claude remembers "needs sign-in" for a while: the user may have signed
	// in since, on the website or in another chat.
	if sg.McpReconnect(ctx, st, name) == nil {
		done(true, short+" was already signed in. It works in this chat now.")
		return
	}
	url, err := sg.McpSignIn(ctx, st, name)
	if err == nil && !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		err = errors.New("no sign-in page")
	}
	if err != nil {
		if ctx.Err() != nil {
			done(false, "Sign-in cancelled.")
			return
		}
		if !connector {
			done(false, "The sign-in could not start: "+err.Error())
			return
		}
		url = connectorsURL // connect it there by hand; the wait below still notices
	}
	hint := ""
	if email != "" {
		hint = "Your browser must be signed in to claude.ai as " + email + "."
	}
	a.emit("mcpfix:open", t.id, name, url, hint)
	a.emit("mcpfix:step", t.id, name, "Waiting for you to sign in…")
	tick := time.NewTicker(mcpSignInPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				done(false, "No sign-in came through. Try again when you are ready.")
			} else {
				done(false, "Sign-in cancelled.")
			}
			return
		case <-tick.C:
		}
		if t.gen.Load() != gen {
			done(false, "The chat restarted meanwhile. If you finished signing in, open this list again.")
			return
		}
		// A connector signs in on the website, so only a new connection shows
		// it. For any other server Claude itself waits for the browser and
		// connects: just look, or that wait would be cut off.
		if connector && sg.McpReconnect(ctx, st, name) == nil || !connector && sg.McpConnected(ctx, st, name) {
			done(true, "You are signed in to "+short+". It works in this chat now.")
			return
		}
	}
}

// CancelMcpSignIn stops waiting for an MCP sign-in.
func (a *App) CancelMcpSignIn(id int) {
	if t := a.tab(id); t != nil {
		t.mu.Lock()
		cancel := t.signCancel
		t.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}

func (a *App) fixMcp(t *Tab, p Provider, acct Account, cwd, name, prompt string) {
	defer t.fixing.Store(false)
	var extra []string
	if p.ID() == "claude" {
		extra = []string{"--strict-mcp-config"} // the fixer itself starts no MCP servers
	}
	opened := map[string]bool{}
	result, err := a.runHelper(p, acct, cwd, "never", extra, 10*time.Minute, prompt,
		func(s string) { a.emit("mcpfix:step", t.id, name, s) },
		func(block string) {
			for _, m := range fixOpenLine.FindAllStringSubmatch(block, -1) {
				if !opened[m[1]] {
					opened[m[1]] = true
					a.emit("mcpfix:open", t.id, name, m[1])
				}
			}
		})
	if err != nil {
		a.emit("mcpfix:done", t.id, name, false, "The fix did not finish: "+err.Error())
		return
	}
	fixed := false
	if m := fixResultLine.FindStringSubmatch(result); m != nil {
		fixed = strings.EqualFold(m[1], "fixed")
	}
	summary := strings.TrimSpace(fixOpenLine.ReplaceAllString(fixResultLine.ReplaceAllString(result, ""), ""))
	if fixed {
		// The chat reads MCP settings when it starts: restart it on the same
		// conversation (carrying on if it was working).
		t.mu.Lock()
		if !t.closed && !t.reading && t.native {
			prompt := ""
			if t.working.Load() {
				prompt = "continue"
			}
			if err := a.relaunch(t, acct, prompt); err != nil {
				summary += "\n\nRestart the chat to use it: " + err.Error()
			}
		}
		t.mu.Unlock()
	}
	a.emit("mcpfix:done", t.id, name, fixed, summary)
}

// declineQuestion answers a question that nobody is there to answer.
func declineQuestion(cp ChatProvider, proc *chatProc, st *ChatState, req string) {
	if q, ok := cp.(questioner); ok {
		proc.send(q.ChatAnswers(st, req, nil, true, st.Asks[req]))
	} else {
		proc.send(cp.ChatReply(st, req, "deny", st.Asks[req]))
	}
	delete(st.Asks, req)
}

// accountHome is the folder an account's AI keeps its settings in.
func accountHome(p Provider, acct Account) string {
	if acct.Dir != "" {
		return acct.Dir
	}
	return p.DefaultHome()
}

func mcpFixPrompt(p Provider, cwd, name, status, errText, where string) string {
	settings := ""
	switch p.ID() {
	case "claude":
		main := filepath.Join(filepath.Dir(p.DefaultHome()), ".claude.json")
		settings = "Claude Code keeps MCP servers in " + main + ": \"mcpServers\" (every folder) and \"projects\" → the folder → \"mcpServers\" (one folder), " +
			"and in .mcp.json files in project folders. Cmdhive copies " + main + " to its other Claude accounts whenever a chat starts, so change it there " +
			"(edit the file, or run `claude mcp` with CLAUDE_CONFIG_DIR unset), never in an account copy. `claude mcp get " + name + "` checks the server."
	case "codex":
		main := filepath.Join(p.DefaultHome(), "config.toml")
		settings = "Codex keeps MCP servers in " + main + " as [mcp_servers.NAME] tables. Cmdhive copies that file to its other ChatGPT accounts whenever a chat starts, " +
			"so change it there, never in an account copy."
	}
	if errText == "" {
		errText = "(none reported)"
	}
	if where == "" {
		where = "(see the settings)"
	}
	return "You are fixing one MCP server for the user of Cmdhive, out of sight: the user sees only a small progress screen and your final message.\n\n" +
		"Server: " + name + "\nStatus: " + status + "\nError: " + errText + "\nRuns: " + where + "\nChat folder: " + cwd + "\n\n" + settings + "\n\n" +
		"Find out why it does not work and fix it: a missing or moved program, a package to install or build, a wrong path, argument or URL, " +
		"a dead local service. Keep its name; change nothing unrelated, never remove or switch off a server, never touch other servers. " +
		"Check that it starts before you say it is fixed.\n" +
		"If the user must sign in or approve something in a browser, write the address on its own line as `OPEN: <url>` as soon as you have it " +
		"(Cmdhive opens it for them), then wait for it to work if you can.\n" +
		"If only the user can fix it (for example an app on this PC that must be running, like Roblox Studio), say exactly what to do.\n" +
		"End with a short message for the user: at most two plain sentences on what was wrong and what you did. " +
		"Its last line is exactly `RESULT: fixed` or `RESULT: not fixed`."
}
