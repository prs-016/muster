package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const Label = "dev.muster.daemon"

var hookEvents = []string{"SessionStart", "SessionEnd", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest", "Notification", "Stop", "StopFailure", "SubagentStop"}
var ourTools = []string{"report_progress", "working_here", "claim_files", "release_files", "automation_health", "queue", "agent_spend", "file_task", "report_done"}

func bin() string {
	p, err := os.Executable()
	if err != nil {
		return "muster"
	}
	return p
}

func isOurs(cmd string) bool {
	return (strings.Contains(cmd, "muster") || strings.HasPrefix(cmd, shq(bin()))) && (strings.HasSuffix(cmd, " hook") || strings.HasSuffix(cmd, " statusline"))
}

func readSettings(p string) (map[string]any, []byte, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	m := map[string]any{}
	if err = json.Unmarshal(b, &m); err != nil {
		return nil, nil, fmt.Errorf("%s isn't valid JSON, so muster left it alone: %w", short(p), err)
	}
	return m, b, nil
}

func strip(m map[string]any) {
	hooks := jmap(m["hooks"])
	for ev, v := range hooks {
		groups, _ := v.([]any)
		var keep []any
		for _, g := range groups {
			hs, _ := jmap(g)["hooks"].([]any)
			var left []any
			for _, h := range hs {
				if !isOurs(jstr(jmap(h), "command")) {
					left = append(left, h)
				}
			}
			if len(left) > 0 {
				jmap(g)["hooks"] = left
				keep = append(keep, g)
			}
		}
		if keep == nil {
			delete(hooks, ev)
		} else {
			hooks[ev] = keep
		}
	}
	if hooks != nil && len(hooks) == 0 {
		delete(m, "hooks")
	}
	if p := jmap(m["permissions"]); p != nil {
		al, _ := p["allow"].([]any)
		var left []any
		for _, a := range al {
			if !strings.HasPrefix(fmt.Sprint(a), "mcp__muster__") {
				left = append(left, a)
			}
		}
		if len(left) == 0 {
			delete(p, "allow")
		} else {
			p["allow"] = left
		}
		if len(p) == 0 {
			delete(m, "permissions")
		}
	}
}

// Install connects every Claude Code login on this machine: hooks, the status
// line that carries your plan usage, and the tools agents can call. Your old
// settings are copied first, and your own status line keeps showing.
func Install(on bool) ([]string, error) {
	var log []string
	for _, a := range accounts() {
		if a.Provider != "claude" {
			continue
		}
		p := filepath.Join(a.Dir, "settings.json")
		m, raw, err := readSettings(p)
		if err != nil {
			return log, err
		}
		if raw != nil {
			bak := filepath.Join(Home(), "backups", filepath.Base(a.Dir)+"-settings-"+time.Now().Format("20060102-150405.000")+".json")
			if err := writeFile(bak, raw, 0o600); err != nil {
				return log, err
			}
			log = append(log, "Saved a copy of "+short(p)+" to "+short(bak))
		}
		strip(m)
		line := jmap(m["statusLine"])
		keep := filepath.Join(Home(), "statusline-"+strings.TrimPrefix(filepath.Base(a.Dir), ".")+".json")
		if isOurs(jstr(line, "command")) { // put your own one back before deciding again
			delete(m, "statusLine")
			if b, err := os.ReadFile(keep); err == nil {
				var old map[string]any
				if json.Unmarshal(b, &old) == nil && len(old) > 0 {
					m["statusLine"] = old
				}
			}
		}
		if on {
			hooks := jmap(m["hooks"])
			if hooks == nil {
				hooks = map[string]any{}
				m["hooks"] = hooks
			}
			for _, ev := range hookEvents {
				h := map[string]any{"type": "command", "command": shq(bin()) + " hook", "timeout": 10}
				g := map[string]any{"hooks": []any{h}}
				switch ev {
				case "PermissionRequest": // it waits as long as the prompt is open
					h["timeout"] = 86400
				case "PreToolUse":
					g["matcher"] = "Edit|Write|NotebookEdit"
				}
				old, _ := hooks[ev].([]any)
				hooks[ev] = append(old, g)
			}
			b, _ := json.Marshal(m["statusLine"])
			if err := writeFile(keep, b, 0o600); err != nil {
				return log, err
			}
			m["statusLine"] = map[string]any{"type": "command", "command": shq(bin()) + " statusline", "refreshInterval": 30}
			perm := jmap(m["permissions"])
			if perm == nil {
				perm = map[string]any{}
				m["permissions"] = perm
			}
			al, _ := perm["allow"].([]any)
			for _, t := range ourTools {
				al = append(al, "mcp__muster__"+t)
			}
			perm["allow"] = al
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // keep your own commands readable
		enc.SetIndent("", "  ")
		enc.Encode(m)
		if err := writeFile(p, b.Bytes(), 0o600); err != nil {
			return log, err
		}
		env := []string{}
		if a.Dir != filepath.Join(userHome(), ".claude") {
			env = append(env, "CLAUDE_CONFIG_DIR="+a.Dir)
		}
		run(20*time.Second, userHome(), "env", append(env, "claude", "mcp", "remove", "--scope", "user", "muster")...)
		if on {
			if _, err := run(20*time.Second, userHome(), "env", append(env, "claude", "mcp", "add", "--scope", "user", "muster", "--", bin(), "mcp")...); err != nil {
				log = append(log, "Could not add muster's tools to Claude Code: "+err.Error())
			}
			log = append(log, "Connected "+a.Label+" ("+short(a.Dir)+")")
		} else {
			log = append(log, "Disconnected "+a.Label)
		}
	}
	return log, nil
}

type Wire struct {
	Account string   `json:"account"`
	Hooks   bool     `json:"hooks"`
	Missing []string `json:"missing,omitempty"`
	Limits  bool     `json:"limits"`
	Seen    int64    `json:"seen"`
}

// Wires reports which signals actually reach muster, per login.
func (e *Engine) Wires() []Wire {
	out := []Wire{}
	for _, a := range e.accts {
		w := Wire{Account: a.Label}
		if a.Provider == "codex" {
			w.Account += " (Codex: read from its files)"
			w.Hooks, w.Limits = true, true
			out = append(out, w)
			continue
		}
		m, _, err := readSettings(filepath.Join(a.Dir, "settings.json"))
		if err == nil {
			hooks := jmap(m["hooks"])
			for _, ev := range hookEvents {
				b, _ := json.Marshal(hooks[ev])
				if !strings.Contains(string(b), " hook\"") || !strings.Contains(string(b), "muster") {
					w.Missing = append(w.Missing, ev)
				}
			}
			w.Hooks = len(w.Missing) == 0
			w.Limits = isOurs(jstr(jmap(m["statusLine"]), "command"))
		}
		e.db.QueryRow(`SELECT COALESCE(MAX(ts),0) FROM limits WHERE account=?`, a.Label).Scan(&w.Seen)
		out = append(out, w)
	}
	return out
}

func xmlEsc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func plist() string { return filepath.Join(userHome(), "Library/LaunchAgents", Label+".plist") }

// LoginItem makes muster start when you log in and restart if it dies.
func LoginItem(on bool) (string, error) {
	if runtime.GOOS != "darwin" {
		if !on {
			return "Stop muster yourself if it is still running.", nil
		}
		return "Start it yourself with: muster daemon", nil
	}
	dom := fmt.Sprintf("gui/%d", os.Getuid())
	run(8*time.Second, "", "launchctl", "bootout", dom+"/"+Label)
	if !on {
		err := os.Remove(plist())
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return "muster no longer starts at login", err
	}
	x := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + Label + `</string>
<key>ProgramArguments</key><array><string>` + xmlEsc(bin()) + `</string><string>daemon</string></array>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>ThrottleInterval</key><integer>10</integer>
<key>StandardErrorPath</key><string>` + xmlEsc(filepath.Join(Home(), "daemon.log")) + `</string>
</dict></plist>
`
	if err := writeFile(plist(), []byte(x), 0o644); err != nil {
		return "", err
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := run(8*time.Second, "", "launchctl", "bootstrap", dom, plist()); err != nil {
		return "", err
	}
	return "muster is running and starts at login", nil
}
