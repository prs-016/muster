package engine

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// locate learns which terminal each running agent lives in.
func (e *Engine) locate(lv map[string]live) {
	e.smu.Lock()
	var missing []string
	for _, l := range lv {
		if _, ok := e.ttys[l.PID]; !ok && l.PID > 0 {
			missing = append(missing, fmt.Sprint(l.PID))
		}
	}
	e.smu.Unlock()
	if len(missing) > 0 {
		out, _ := run(3*time.Second, "", "ps", "-o", "pid=,tty=", "-p", strings.Join(missing, ","))
		e.smu.Lock()
		for _, ln := range strings.Split(out, "\n") {
			var pid int
			var tty string
			if n, _ := fmt.Sscan(ln, &pid, &tty); n == 2 {
				e.ttys[pid] = tty
			}
		}
		e.smu.Unlock()
	}
	if nowMs()-e.panesAt > 4000 {
		e.panesAt = nowMs()
		m := map[string]string{}
		out, _ := run(3*time.Second, "", "tmux", "list-panes", "-a", "-F", "#{pane_tty} #{pane_id}")
		for _, ln := range strings.Split(out, "\n") {
			if f := strings.Fields(ln); len(f) == 2 {
				m[strings.TrimPrefix(f[0], "/dev/")] = f[1]
			}
		}
		app := map[string]string{}
		if isMac {
			app = macTabs()
		}
		e.smu.Lock()
		e.ttyPane, e.ttyApp = m, app
		e.smu.Unlock()
	}
}

// macTabs lists Terminal and iTerm2 tabs by tty. It asks only apps that are
// already open, so it never launches one.
func macTabs() map[string]string {
	m := map[string]string{}
	ps, _ := run(3*time.Second, "", "ps", "-axo", "comm=")
	ask := func(app, script string) {
		out, err := run(4*time.Second, "", "osascript", "-e", script)
		if err != nil {
			return
		}
		for _, t := range strings.FieldsFunc(out, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
			if t = strings.TrimPrefix(t, "/dev/"); strings.HasPrefix(t, "tty") {
				m[t] = app
			}
		}
	}
	if strings.Contains(ps, "Terminal.app/") {
		ask("Terminal", `tell application "Terminal" to get tty of tabs of windows`)
	}
	if strings.Contains(ps, "iTerm.app/") || strings.Contains(ps, "iTerm2") {
		ask("iTerm", `tell application "iTerm2" to get tty of sessions of tabs of windows`)
	}
	return m
}

func (e *Engine) reach(a *Agent) (string, string) {
	if a.Provider != "claude" && a.Provider != "codex" {
		return "none", ""
	}
	if !a.Live {
		if a.Provider == "claude" {
			return "resume", ""
		}
		return "none", ""
	}
	if a.BG != "" {
		return "attach", a.BG
	}
	tty := e.ttys[a.PID]
	if tty == "" || strings.HasPrefix(tty, "?") {
		return "none", ""
	}
	if p := e.ttyPane[tty]; p != "" {
		return "tmux", p
	}
	if app := e.ttyApp[tty]; app != "" {
		return app, "/dev/" + tty
	}
	return "none", ""
}

func (e *Engine) need(id string) (*Agent, error) {
	a := e.Agent(id)
	if a == nil {
		return nil, errors.New("no such agent: " + id)
	}
	return a, nil
}

const typeTerminal = `on run argv
tell application "Terminal"
repeat with w in windows
repeat with t in tabs of w
if tty of t is item 1 of argv then
do script (item 2 of argv) in t
return "ok"
end if
end repeat
end repeat
end tell
error "that Terminal tab is gone"
end run`

const typeITerm = `on run argv
tell application "iTerm2"
repeat with w in windows
repeat with t in tabs of w
repeat with s in sessions of t
if tty of s is item 1 of argv then
tell s to write text (item 2 of argv)
return "ok"
end if
end repeat
end repeat
end repeat
end tell
error "that iTerm tab is gone"
end run`

// Send types a message to an agent exactly as if you had typed it there, then
// checks the transcript to see that it arrived.
func (e *Engine) Send(id, text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("write a message first")
	}
	a, err := e.need(id)
	if err != nil {
		return "", err
	}
	if a.State == "needs" && (a.Ask != nil || (a.Live && a.Reason != "ended with a question")) {
		return "", errors.New("it has a prompt open: answer that first, or the message would land in the wrong box")
	}
	if os.Getenv("MUSTER_DEMO") != "" {
		return "Delivered (made-up agent)", nil
	}
	before := e.prompts(a.ID)
	switch a.Reach {
	case "tmux":
		err = tmuxType(a.reachArg, text)
	case "attach":
		err = e.attachType(a, text, true)
	case "Terminal":
		_, err = run(6*time.Second, "", "osascript", "-e", typeTerminal, a.reachArg, oneLine(text))
	case "iTerm":
		_, err = run(6*time.Second, "", "osascript", "-e", typeITerm, a.reachArg, oneLine(text))
	case "resume":
		return e.Resume(id, text)
	default:
		return "", errors.New("muster can't type into this one. It can reach tmux, Terminal, iTerm2 and background agents. Open it yourself, or stop it and resume it here")
	}
	if err != nil {
		return "", err
	}
	e.Event("send", a.ID, "You: "+clip(text, 200), text)
	if strings.HasPrefix(text, "/") { // commands never show up as a prompt
		return "Command typed in", nil
	}
	for i := 0; i < 24; i++ {
		time.Sleep(250 * time.Millisecond)
		e.scan()
		if e.prompts(a.ID) != before {
			e.Kick()
			return "Delivered", nil
		}
	}
	if a.State == "working" {
		return "Typed in. It will read this when it reaches a stopping point", nil
	}
	return "Typed in, but it hasn't shown up in the conversation yet. Check the agent's window", nil
}

func (e *Engine) prompts(id string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.sessions[id]; s != nil {
		return s.Turns
	}
	return 0
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func tmuxType(pane, text string) error {
	// A bracketed paste keeps line breaks in one message, and -l stops tmux
	// from reading words like "Enter" as key names.
	buf := "muster" + strings.TrimPrefix(pane, "%") // one each, so several can be typed at once
	c := exec.Command("tmux", "load-buffer", "-b", buf, "-")
	c.Stdin = strings.NewReader(text)
	if err := c.Run(); err != nil {
		return err
	}
	if _, err := run(3*time.Second, "", "tmux", "paste-buffer", "-d", "-p", "-b", buf, "-t", pane); err != nil {
		return err
	}
	time.Sleep(250 * time.Millisecond)
	_, err := run(3*time.Second, "", "tmux", "send-keys", "-t", pane, "Enter")
	return err
}

// attachType opens a background agent the way `claude attach` does, types, and
// leaves again. The agent keeps running.
func (e *Engine) attachType(a *Agent, text string, enter bool) error {
	c := exec.Command(e.claude, "attach", a.BG)
	c.Dir = a.Cwd
	c.Env = append(e.claudeEnv(a.Account), "TERM=xterm-256color")
	f, err := pty.StartWithSize(c, &pty.Winsize{Rows: 40, Cols: 120})
	if err != nil {
		return err
	}
	seen := make(chan int, 256)
	go func() {
		b := make([]byte, 32<<10)
		for {
			n, err := f.Read(b)
			if err != nil {
				close(seen)
				return
			}
			select {
			case seen <- n:
			default:
			}
		}
	}()
	defer func() {
		c.Process.Signal(syscall.SIGHUP)
		time.Sleep(200 * time.Millisecond)
		f.Close()
		c.Process.Kill()
		c.Wait()
	}()
	// Wait for the screen to draw and settle.
	quiet, total, end := time.Now(), 0, time.Now().Add(10*time.Second)
	for time.Now().Before(end) && (total < 400 || time.Since(quiet) < 600*time.Millisecond) {
		select {
		case n, ok := <-seen:
			if !ok {
				return errors.New("could not open that background agent")
			}
			total, quiet = total+n, time.Now()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if total < 400 {
		return errors.New("that background agent did not open in time")
	}
	if enter {
		text = "\x1b[200~" + strings.ReplaceAll(text, "\x1b", "") + "\x1b[201~"
	}
	if _, err = f.Write([]byte(text)); err != nil {
		return err
	}
	if enter {
		time.Sleep(400 * time.Millisecond)
		_, err = f.Write([]byte("\r"))
	}
	time.Sleep(1200 * time.Millisecond)
	return err
}

func (e *Engine) claudeEnv(account string) []string {
	env := os.Environ()
	for _, a := range e.accts {
		if a.Label == account && a.Provider == "claude" && a.Dir != filepath.Join(userHome(), ".claude") {
			env = append(env, "CLAUDE_CONFIG_DIR="+a.Dir)
		}
	}
	return env
}

var keys = map[string][2]string{ // name: tmux key, raw bytes
	"enter": {"Enter", "\r"}, "escape": {"Escape", "\x1b"}, "up": {"Up", "\x1b[A"}, "down": {"Down", "\x1b[B"}, "left": {"Left", "\x1b[D"}, "right": {"Right", "\x1b[C"},
	"tab": {"Tab", "\t"}, "shift-tab": {"BTab", "\x1b[Z"}, "space": {"Space", " "}, "1": {"1", "1"}, "2": {"2", "2"}, "3": {"3", "3"}, "4": {"4", "4"}, "5": {"5", "5"},
}

// Key presses one named key, for prompts muster only mirrors.
func (e *Engine) Key(id, key string) error {
	a, err := e.need(id)
	if err != nil {
		return err
	}
	k, ok := keys[strings.ToLower(key)]
	if !ok {
		return errors.New("that key isn't on the list")
	}
	e.Event("key", a.ID, "You pressed "+key, "")
	switch a.Reach {
	case "tmux":
		_, err = run(3*time.Second, "", "tmux", "send-keys", "-t", a.reachArg, k[0])
	case "attach":
		err = e.attachType(a, k[1], false)
	default:
		err = errors.New("muster can press keys only in tmux and background agents")
	}
	e.Kick()
	return err
}

// Pane mirrors the agent's screen without interpreting it.
func (e *Engine) Pane(id string) (string, error) {
	a, err := e.need(id)
	if err != nil {
		return "", err
	}
	switch a.Reach {
	case "tmux":
		return run(3*time.Second, "", "tmux", "capture-pane", "-p", "-J", "-t", a.reachArg)
	case "attach":
		out, err := run(8*time.Second, a.Cwd, e.claude, "logs", a.BG)
		return ansi.ReplaceAllString(out, ""), err
	}
	return "", errors.New("there is no screen to mirror for this one. The Timeline shows the same work")
}

// Interrupt presses Escape, which stops the current turn and keeps the session.
func (e *Engine) Interrupt(id string) error { return e.Key(id, "escape") }

// Stop ends the process. The conversation is kept and can be resumed.
func (e *Engine) Stop(id string) error {
	a, err := e.need(id)
	if err != nil {
		return err
	}
	if !a.Live && a.BG == "" {
		return errors.New("it isn't running")
	}
	e.Event("stop", a.ID, "You stopped "+a.Name, "")
	defer func() { go e.pollClaude() }()
	if a.BG != "" {
		_, err = run(15*time.Second, "", "env", append(e.cfgArg(a.Account), e.claude, "stop", a.BG)...)
		return err
	}
	if a.PID <= 1 {
		return errors.New("muster doesn't know its process")
	}
	// Process ids get reused, so look before signalling.
	cmd, _ := run(3*time.Second, "", "ps", "-o", "command=", "-p", fmt.Sprint(a.PID))
	if a.Kind != "wrapped" && !strings.Contains(strings.ToLower(cmd), a.Provider) {
		return errors.New("process " + fmt.Sprint(a.PID) + " is no longer that agent")
	}
	return syscall.Kill(a.PID, syscall.SIGTERM)
}

func (e *Engine) cfgArg(account string) []string {
	for _, a := range e.accts {
		if a.Label == account && a.Provider == "claude" && a.Dir != filepath.Join(userHome(), ".claude") {
			return []string{"CLAUDE_CONFIG_DIR=" + a.Dir}
		}
	}
	return nil
}

type StartReq struct {
	Prompt  string `json:"prompt"`
	Dir     string `json:"dir"`
	Name    string `json:"name"`
	Agent   string `json:"agent"`
	Model   string `json:"model"`
	Mode    string `json:"mode"`
	Account string `json:"account"`
}

var bgID = regexp.MustCompile(`backgrounded\s+·\s+([0-9a-f]{6,})`)
var safeWord = regexp.MustCompile(`^[A-Za-z0-9._\[\]-]*$`)

// Start launches a new agent. Claude Code runs it as one of its own background
// sessions under your normal sign-in, so it needs no API key.
func (e *Engine) Start(r StartReq) (string, error) {
	r.Prompt = strings.TrimSpace(r.Prompt)
	if r.Prompt == "" {
		return "", errors.New("say what it should do")
	}
	dir := expand(first(r.Dir, "~"))
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", errors.New("no such folder: " + dir)
	}
	if !safeWord.MatchString(r.Model) || !safeWord.MatchString(r.Mode) || strings.HasPrefix(r.Model, "-") || strings.HasPrefix(r.Mode, "-") {
		return "", errors.New("that model or mode name isn't valid")
	}
	if r.Agent != "" && r.Agent != "claude" {
		return e.startOther(r, dir)
	}
	args := append(e.cfgArg(r.Account), e.claude, "--bg", "--name", first(clip(r.Name, 60), clip(r.Prompt, 40)))
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Mode != "" {
		args = append(args, "--permission-mode", r.Mode)
	}
	args = append(args, "--", r.Prompt)
	out, err := run(30*time.Second, dir, "env", args...)
	if err != nil {
		if strings.Contains(err.Error(), "not trusted") {
			return "", errors.New("Claude Code hasn't been trusted in " + short(dir) + " yet. Run claude there once and accept, then try again")
		}
		return "", err
	}
	m := bgID.FindStringSubmatch(ansi.ReplaceAllString(out, ""))
	if m == nil {
		return "", errors.New("Claude Code answered in a way muster doesn't know: " + clip(out, 200))
	}
	e.Event("start", m[1], "You started "+clip(r.Prompt, 160), r.Prompt)
	go e.pollClaude()
	return m[1], nil
}

// Resume carries on a finished session in the background.
func (e *Engine) Resume(id, text string) (string, error) {
	a, err := e.need(id)
	if err != nil {
		return "", err
	}
	if a.Provider != "claude" {
		return "", errors.New("only Claude Code sessions can be resumed from here")
	}
	if a.Live {
		return "", errors.New("it is still running")
	}
	args := append(e.cfgArg(a.Account), e.claude, "--bg", "--resume", a.ID)
	if text = strings.TrimSpace(text); text != "" {
		args = append(args, "--", text)
	}
	if _, err = run(30*time.Second, a.Cwd, "env", args...); err != nil {
		return "", err
	}
	e.Event("resume", a.ID, "You resumed "+a.Name, text)
	go e.pollClaude()
	return "Resumed in the background", nil
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// OpenCommand is what you would type to be inside this session.
func (e *Engine) OpenCommand(a *Agent) string {
	pre := "cd " + shq(a.Cwd) + " && "
	for _, c := range e.cfgArg(a.Account) {
		pre += shq(c) + " "
	}
	switch {
	case a.Reach == "tmux":
		return "tmux attach -t " + shq(a.reachArg)
	case a.BG != "" && a.Live:
		return pre + "claude attach " + a.BG
	case a.Provider == "codex":
		return pre + "codex resume " + shq(a.ID)
	}
	return pre + "claude --resume " + shq(a.ID)
}

// Open brings the agent up on the Mac: its own tab if it has one, else a new one.
func (e *Engine) Open(id string) (string, error) {
	a, err := e.need(id)
	if err != nil {
		return "", err
	}
	cmd := e.OpenCommand(a)
	if !isMac {
		return "Run: " + cmd, nil
	}
	if a.Reach == "Terminal" || a.Reach == "iTerm" {
		return "Opened", focusTab(a.Reach, a.reachArg)
	}
	if a.Live && a.Reach == "none" {
		return "", errors.New("it is running somewhere muster can't bring forward, such as an editor or the desktop app")
	}
	_, err = run(8*time.Second, "", "osascript", "-e", `on run argv
tell application "Terminal"
activate
do script (item 1 of argv)
end tell
end run`, cmd)
	return "Opened in Terminal", err
}

func focusTab(app, tty string) error {
	s := `on run argv
tell application "Terminal"
activate
repeat with w in windows
repeat with t in tabs of w
if tty of t is item 1 of argv then
set selected of t to true
set index of w to 1
end if
end repeat
end repeat
end tell
end run`
	if app == "iTerm" {
		s = `on run argv
tell application "iTerm2"
activate
repeat with w in windows
repeat with t in tabs of w
repeat with s in sessions of t
if tty of s is item 1 of argv then
select w
select t
select s
end if
end repeat
end repeat
end repeat
end tell
end run`
	}
	_, err := run(6*time.Second, "", "osascript", "-e", s, tty)
	return err
}

// OpenShell opens a plain terminal in a folder.
func (e *Engine) OpenShell(dir string) error {
	if !isMac {
		return errors.New("this opens Terminal on a Mac only")
	}
	_, err := run(6*time.Second, "", "open", "-a", "Terminal", expand(dir))
	return err
}
