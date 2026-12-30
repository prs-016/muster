package engine

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Codex writes one "rollout" file per session. It carries tokens and its own
// plan limits, but no price, so its cost shows as unpriced.
func (t *tail) codex(raw []byte, k *sink, e *Engine) {
	var l struct {
		Timestamp string         `json:"timestamp"`
		Type      string         `json:"type"`
		P         map[string]any `json:"payload"`
	}
	if json.Unmarshal(raw, &l) != nil || l.P == nil {
		return
	}
	s, at := t.sess, ms(l.Timestamp)
	if at > s.Last {
		s.Last = at
	}
	if s.Started == 0 {
		s.Started = at
	}
	kind := jstr(l.P, "type")
	switch l.Type {
	case "session_meta", "turn_context":
		if c := jstr(l.P, "cwd"); c != "" {
			s.Cwd = c
		}
		if m := jstr(l.P, "model"); m != "" {
			s.Model = m
		}
		s.Branch = first(jstr(jmap(l.P["git"]), "branch"), s.Branch)
	case "event_msg":
		switch kind {
		case "user_message":
			x := jstr(l.P, "message")
			s.Prompt, s.TurnStart, s.TurnCalls, s.Ended, s.State = x, at, 0, false, "working"
			s.Turns++
			s.add(Step{TS: at, Kind: "prompt", Text: clip(x, 600), OK: true})
			k.doc(s.ID, "you", x, at)
		case "agent_message":
			s.LastText = jstr(l.P, "message")
			s.add(Step{TS: at, Kind: "say", Text: clip(s.LastText, 600), OK: true})
			k.doc(s.ID, "agent", s.LastText, at)
		case "task_started", "turn_started":
			s.Ended, s.State = false, "working"
		case "task_complete", "turn_complete", "turn_aborted":
			s.Ended, s.State = true, "done"
			k.turn(s, at)
		case "exec_approval_request", "apply_patch_approval_request", "request_user_input":
			s.State = "needs"
		case "token_count":
			info := jmap(l.P["info"])
			u := jmap(info["last_token_usage"])
			if u != nil {
				cached := int64(jnum(u["cached_input_tokens"]))
				tk := Tokens{In: int64(jnum(u["input_tokens"])) - cached, Out: int64(jnum(u["output_tokens"])), Read: cached}
				total := jnum(jmap(info["total_token_usage"])["total_tokens"])
				k.usage("codex", s.Account, s.ID, "", project(s.Cwd), s.Model, fmt.Sprintf("%s:%.0f", s.ID, total), at, tk, false)
				s.CtxTokens, s.CtxSize = tk.Prompt()+tk.Out, int64(jnum(info["model_context_window"]))
			}
			rl := jmap(l.P["rate_limits"])
			for _, w := range []string{"primary", "secondary"} {
				m := jmap(rl[w])
				if m == nil {
					continue
				}
				win := "5h"
				if jnum(m["window_minutes"]) > 1440 {
					win = "7d"
				}
				reset := int64(jnum(m["resets_at"])) * 1000
				if reset == 0 {
					reset = at + int64(jnum(m["resets_in_seconds"]))*1000
				}
				putLimit(k.tx, s.Account, win, at, jnum(m["used_percent"]), reset)
			}
		}
	case "response_item":
		switch kind {
		case "function_call", "custom_tool_call", "local_shell_call":
			name := first(jstr(l.P, "name"), "shell")
			args := first(jstr(l.P, "arguments"), jstr(l.P, "input"))
			var in map[string]any
			json.Unmarshal([]byte(args), &in)
			text := name
			if c, ok := in["command"].([]any); ok {
				var p []string
				for _, x := range c {
					p = append(p, fmt.Sprint(x))
				}
				text = "Running " + clip(strings.Join(p, " "), 80)
			} else if c := jstr(in, "command", "cmd"); c != "" {
				text = "Running " + clip(c, 80)
			}
			if name == "update_plan" {
				text = "Updating its checklist"
				if list, ok := in["plan"].([]any); ok {
					s.Todos = nil
					for _, x := range list {
						s.Todos = append(s.Todos, Item{jstr(jmap(x), "step"), jstr(jmap(x), "status")})
					}
				}
			}
			st := Step{TS: at, Kind: "tool", Tool: name, Text: text, OK: true, id: jstr(l.P, "call_id"), input: args, open: true}
			for _, ln := range strings.Split(args, "\n") {
				for _, p := range []string{"*** Update File: ", "*** Add File: "} {
					if f, ok := strings.CutPrefix(ln, p); ok {
						if !strings.HasPrefix(f, "/") {
							f = s.Cwd + "/" + f
						}
						s.Files[f], st.File, st.Text = at, f, "Editing "+f[strings.LastIndex(f, "/")+1:]
					}
				}
			}
			s.add(st)
			s.TurnCalls++
		case "function_call_output", "custom_tool_call_output":
			s.finish(jstr(l.P, "call_id"), false, at)
		}
	}
}

func first(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
