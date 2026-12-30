package engine

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Hook handles one signal from an agent. For a permission prompt it returns a
// channel that yields the answer; the prompt also stays usable in the agent's
// own terminal, and whichever answers first wins.
func (e *Engine) Hook(m map[string]any, pane string) (reply map[string]any, wait chan map[string]any, cancel func()) {
	id, ev := jstr(m, "session_id"), jstr(m, "hook_event_name")
	if id == "" {
		return
	}
	now := nowMs()
	e.smu.Lock()
	e.lastHook = now
	if pane != "" {
		e.panes[id] = pane
	}
	hold := e.conf.AskHold
	e.smu.Unlock()
	tool := jstr(m, "tool_name")
	in := jmap(m["tool_input"])
	switch ev {
	case "PermissionRequest":
		k := newAsk(id, tool, in, m)
		title := k.Title
		e.Event("ask", id, title, k.Detail)
		if !hold {
			break
		}
		e.smu.Lock()
		e.asks[k.ID] = k
		e.smu.Unlock()
		wait, cancel = k.reply, func() { e.dropAsk(k.ID) }
	case "PreToolUse":
		if f := jstr(in, "file_path", "notebook_path"); f != "" {
			if who, ok := e.heldByOther(f, id); ok {
				reply = map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny",
					"permissionDecisionReason": "Another agent (" + who + ") has claimed " + short(f) + " in muster. Work on something else, or wait and try again later."}}
			}
		}
	case "PostToolUse", "PostToolUseFailure", "UserPromptSubmit", "Stop", "StopFailure", "SessionEnd":
		// The agent moved on, so anything it was asking has been answered in
		// its own window. A subagent's ask can still be open while others run.
		e.smu.Lock()
		for _, k := range e.asks {
			if k.session != id {
				continue
			}
			same := k.Tool == tool && fmt.Sprint(k.input["command"], k.input["file_path"]) == fmt.Sprint(in["command"], in["file_path"])
			if strings.HasPrefix(ev, "PostToolUse") && !same {
				continue
			}
			delete(e.asks, k.ID)
			close(k.reply)
		}
		e.smu.Unlock()
		if ev == "SessionEnd" {
			e.ReleaseAll(id)
		}
		if ev == "UserPromptSubmit" {
			e.Event("prompt", id, clip(jstr(m, "prompt"), 200), "")
		}
		if ev == "StopFailure" {
			e.Event("failure", id, first(jstr(m, "error"), "The turn failed"), jstr(m, "error_details", "last_assistant_message"))
		}
	case "SessionStart":
		reply = map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "SessionStart", "additionalContext": agentBrief}}
	}
	e.Kick()
	return
}

const agentBrief = `This computer runs muster, a board where the user watches all of their agents. For work with more than about three steps, tell it how far along you are: call the muster report_progress tool with done, total and a short step (your session id is filled in for you) when you start and after each step. Count the real steps left and change the total if the plan changes. If the tool isn't available, skip this.`

func newAsk(session, tool string, in, m map[string]any) *Ask {
	k := &Ask{ID: fmt.Sprintf("%x", time.Now().UnixNano()), Kind: "permission", Tool: tool, Since: nowMs(), session: session, input: in, reply: make(chan map[string]any, 1)}
	k.Title, _ = describe(tool, in)
	switch tool {
	case "Bash", "PowerShell":
		k.Detail = jstr(in, "command")
	case "AskUserQuestion":
		k.Kind = "question"
		qs, _ := in["questions"].([]any)
		for _, x := range qs {
			q := jmap(x)
			multi, _ := q["multiSelect"].(bool)
			out := Question{Q: jstr(q, "question"), Header: jstr(q, "header"), Multi: multi}
			opts, _ := q["options"].([]any)
			for _, o := range opts {
				out.Options = append(out.Options, Option{jstr(jmap(o), "label"), jstr(jmap(o), "description")})
			}
			k.Questions = append(k.Questions, out)
		}
	case "ExitPlanMode":
		k.Kind, k.Detail = "plan", jstr(in, "plan")
	case "Edit":
		k.Detail = jstr(in, "file_path") + "\n\n- " + strings.ReplaceAll(jstr(in, "old_string"), "\n", "\n- ") + "\n+ " + strings.ReplaceAll(jstr(in, "new_string"), "\n", "\n+ ")
	case "Write":
		k.Detail = jstr(in, "file_path") + "\n\n" + jstr(in, "content")
	default:
		b, _ := json.MarshalIndent(in, "", "  ")
		k.Detail = string(b)
	}
	if len(k.Detail) > 12000 {
		k.Detail = k.Detail[:12000] + "\n… (cut: open the agent to see the rest)"
	}
	k.suggest, _ = m["permission_suggestions"].([]any)
	for _, s := range k.suggest {
		k.Always = append(k.Always, ruleLabel(jmap(s)))
	}
	return k
}

func ruleLabel(s map[string]any) string {
	where := map[string]string{"session": "for this session", "localSettings": "in this project", "projectSettings": "in this project, for everyone", "userSettings": "everywhere"}[jstr(s, "destination")]
	switch jstr(s, "type") {
	case "addRules":
		var r []string
		rules, _ := s["rules"].([]any)
		for _, x := range rules {
			m := jmap(x)
			t := jstr(m, "toolName")
			if c := jstr(m, "ruleContent"); c != "" {
				t += "(" + c + ")"
			}
			r = append(r, t)
		}
		return strings.TrimSpace("Always allow " + strings.Join(r, ", ") + " " + where)
	case "addDirectories":
		var d []string
		dirs, _ := s["directories"].([]any)
		for _, x := range dirs {
			d = append(d, fmt.Sprint(x))
		}
		return strings.TrimSpace("Always allow access to " + strings.Join(d, ", ") + " " + where)
	case "setMode":
		return strings.TrimSpace("Switch to " + jstr(s, "mode") + " mode " + where)
	}
	return "Apply rule: " + jstr(s, "type")
}

func (e *Engine) dropAsk(id string) {
	e.smu.Lock()
	delete(e.asks, id)
	e.smu.Unlock()
	e.Kick()
}

type Answer struct {
	Ask     string            `json:"ask"`
	Allow   bool              `json:"allow"`
	Always  int               `json:"always"` // 1-based index into Always, 0 for just this once
	Message string            `json:"message"`
	Answers map[string]string `json:"answers"`
}

// Answer settles one ask. The id must match, so a slow phone can never approve
// a newer prompt than the one it was showing.
func (e *Engine) Answer(session string, a Answer) error {
	e.smu.Lock()
	k := e.asks[a.Ask]
	if k == nil || k.session != session {
		e.smu.Unlock()
		return errors.New("that request has already been answered")
	}
	d := map[string]any{"behavior": "deny", "message": first(a.Message, "The user said no.")}
	what := "denied"
	if a.Allow {
		d = map[string]any{"behavior": "allow"}
		what = "approved"
		if k.Kind == "question" {
			in := map[string]any{}
			for x, v := range k.input {
				in[x] = v
			}
			for _, q := range k.Questions {
				if strings.TrimSpace(a.Answers[q.Q]) == "" {
					e.smu.Unlock()
					return errors.New("answer every question first")
				}
			}
			in["answers"] = a.Answers
			d["updatedInput"] = in
			b, _ := json.Marshal(a.Answers)
			what = "answered " + string(b)
		}
		if a.Always > 0 && a.Always <= len(k.suggest) {
			d["updatedPermissions"] = []any{k.suggest[a.Always-1]}
			what += ", " + k.Always[a.Always-1]
		}
	}
	delete(e.asks, a.Ask)
	e.settled[session] = nowMs()
	k.reply <- map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": d}}
	e.smu.Unlock()
	e.Event("answer", session, what+": "+k.Title, k.Tool+"\n"+clip(k.Detail, 1000))
	e.Kick()
	return nil
}

// Status takes what Claude Code hands its status line: the only place it says
// how much of your plan is used and when that resets.
func (e *Engine) Status(raw []byte) {
	var m struct {
		Session    string `json:"session_id"`
		Transcript string `json:"transcript_path"`
		Model      struct{ ID string }
		Ctx        struct {
			Size float64 `json:"context_window_size"`
			Used float64 `json:"used_percentage"`
		} `json:"context_window"`
		Limits map[string]struct {
			Pct    *float64 `json:"used_percentage"`
			Resets int64    `json:"resets_at"`
		} `json:"rate_limits"`
	}
	if json.Unmarshal(raw, &m) != nil || m.Session == "" {
		return
	}
	label := ""
	for _, a := range e.accts {
		if a.Provider == "claude" && (label == "" || strings.HasPrefix(m.Transcript, a.Dir+"/")) {
			label = a.Label
		}
	}
	e.smu.Lock()
	e.status[m.Session] = status{m.Ctx.Used, m.Ctx.Size, m.Model.ID, nowMs()}
	e.smu.Unlock()
	for k, w := range map[string]string{"five_hour": "5h", "seven_day": "7d"} {
		if l, ok := m.Limits[k]; ok && l.Pct != nil {
			putLimit(e.db, label, w, nowMs(), *l.Pct, l.Resets*1000)
		}
	}
	e.computeShares()
	e.Kick()
}

// Report is an agent saying how far along it is.
func (e *Engine) Report(session string, done, total int, pct float64, step string) error {
	if total > 0 {
		done = max(0, min(done, total))
		pct = 100 * float64(done) / float64(total)
	}
	if session == "" {
		return errors.New("no session id")
	}
	e.smu.Lock()
	e.reports[session] = report{max(0, min(100, pct)), done, total, clip(step, 140), nowMs()}
	for k, r := range e.reports {
		if nowMs()-r.TS > 3*24*3600e3 {
			delete(e.reports, k)
		}
	}
	b, _ := json.Marshal(e.reports)
	e.smu.Unlock()
	e.kvSet("reports", string(b))
	e.Kick()
	return nil
}

// Foreign takes a state update from any other tool: Cursor, Grok, a script.
type Foreign struct {
	ID       string  `json:"id"`
	Agent    string  `json:"agent"`
	Name     string  `json:"name"`
	State    string  `json:"state"` // working, needs, done
	Reason   string  `json:"reason"`
	Step     string  `json:"step"`
	Dir      string  `json:"dir"`
	PID      int     `json:"pid"`
	Progress float64 `json:"progress"`
	Pane     string  `json:"pane"`
}

func (e *Engine) Foreign(f Foreign) error {
	if f.ID == "" || f.Agent == "" {
		return errors.New("id and agent are required")
	}
	st := first(f.State, "working")
	if st != "working" && st != "needs" && st != "done" {
		return errors.New("state must be working, needs or done")
	}
	now := nowMs()
	e.smu.Lock()
	defer func() { e.smu.Unlock(); e.Kick() }()
	a := e.foreign[f.ID]
	if a == nil {
		a = &Agent{ID: f.ID, Provider: f.Agent, Started: now, Since: now, Kind: "wrapped", Reach: "none"}
		e.foreign[f.ID] = a
	}
	if a.State != st {
		a.Since = now
	}
	a.State, a.Last, a.Live = st, now, st != "done"
	a.Reason = f.Reason
	if f.PID > 0 {
		a.PID = f.PID
	}
	a.Name = first(f.Name, a.Name, f.Agent)
	a.Title = a.Name
	a.Cwd = first(f.Dir, a.Cwd)
	a.Project = project(a.Cwd)
	if f.Step != "" {
		a.Step, a.StepSince = clip(f.Step, 140), now
	}
	if f.Progress > 0 {
		a.Progress = Progress{Pct: min(100, f.Progress), Source: "reported"}
	} else if a.Progress.Source == "" {
		a.Progress.Source = "none"
	}
	if st == "done" {
		a.Progress = Progress{Pct: 100, Source: "finished"}
	}
	if f.Pane != "" {
		a.Reach, a.reachArg = "tmux", f.Pane
	}
	return nil
}

// spool reads signals that arrived while muster was not running.
func (e *Engine) spool() {
	p := filepath.Join(Home(), "spool.jsonl")
	tmp := p + ".reading"
	if os.Rename(p, tmp) != nil {
		return
	}
	f, err := os.Open(tmp)
	if err != nil {
		return
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 32<<20)
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"rate_limits"`) {
			e.Status(sc.Bytes())
		}
	}
	f.Close()
	os.Remove(tmp)
}

// Ack marks a soft "needs you" as read.
func (e *Engine) Ack(id string) {
	e.smu.Lock()
	e.acked[id] = nowMs()
	b, _ := json.Marshal(e.acked)
	e.smu.Unlock()
	e.kvSet("acked", string(b))
	e.Kick()
}
