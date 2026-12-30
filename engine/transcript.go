package engine

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Step is one thing an agent did, for the live line, loop detection and replay.
type Step struct {
	TS    int64  `json:"ts"`
	Kind  string `json:"kind"` // prompt, say, tool, error
	Tool  string `json:"tool,omitempty"`
	Text  string `json:"text"`
	File  string `json:"file,omitempty"`
	Sub   string `json:"sub,omitempty"`
	Secs  int64  `json:"secs,omitempty"`
	OK    bool   `json:"ok"`
	id    string
	input string
	open  bool
}

type Item struct {
	Text  string `json:"text"`
	State string `json:"state"` // pending, in_progress, completed
}

type Sub struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Model string  `json:"model"`
	Live  bool    `json:"live"`
	USD   float64 `json:"usd"`
	Last  int64   `json:"last"`
}

// Session is what a transcript says about one session. It is only evidence of
// the past; whether the session is alive comes from the process side.
type Session struct {
	ID, Provider, Account  string
	Path, Cwd, Branch      string
	Title, AITitle, Prompt string
	Model                  string
	Started, Last          int64
	TurnStart              int64
	TurnCalls              int
	Turns                  int
	Ended                  bool // the last turn finished
	Steps                  []Step
	Todos                  []Item
	todoIdx                map[string]int
	LastText               string
	CtxTokens, CtxSize     int64
	Files                  map[string]int64
	Subs                   map[string]*Sub
	State                  string // only for providers whose transcript carries state
}

const keepSteps = 600

type tail struct {
	off      int64
	saved    int64 // offset already in the database: rows before it are not re-added
	sess     *Session
	sub      string
	provider string
}

func project(cwd string) string {
	if cwd == "" {
		return "unknown"
	}
	// Worktrees belong to the project they were cut from.
	if i := strings.Index(cwd, "/.claude/worktrees/"); i > 0 {
		cwd = cwd[:i]
	}
	return filepath.Base(cwd)
}

type line struct {
	Type      string                 `json:"type"`
	Timestamp string                 `json:"timestamp"`
	SessionID string                 `json:"sessionId"`
	Cwd       string                 `json:"cwd"`
	Branch    string                 `json:"gitBranch"`
	Meta      bool                   `json:"isMeta"`
	Compact   bool                   `json:"isCompactSummary"`
	Origin    *struct{ Kind string } `json:"origin"`
	Message   *struct {
		ID         string          `json:"id"`
		Role       string          `json:"role"`
		Model      string          `json:"model"`
		Content    json.RawMessage `json:"content"`
		StopReason string          `json:"stop_reason"`
		Usage      *struct {
			In    int64  `json:"input_tokens"`
			Out   int64  `json:"output_tokens"`
			Read  int64  `json:"cache_read_input_tokens"`
			Write int64  `json:"cache_creation_input_tokens"`
			Speed string `json:"speed"`
			CC    *struct {
				H1 int64 `json:"ephemeral_1h_input_tokens"`
				M5 int64 `json:"ephemeral_5m_input_tokens"`
			} `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
	Result      json.RawMessage `json:"toolUseResult"`
	AITitle     string          `json:"aiTitle"`
	CustomTitle string          `json:"customTitle"`
	Summary     string          `json:"summary"`
}

type block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	UseID   string          `json:"tool_use_id"`
	IsError bool            `json:"is_error"`
	Content json.RawMessage `json:"content"`
}

func blocks(raw json.RawMessage) []block {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var b []block
	json.Unmarshal(raw, &b)
	return b
}

func ms(ts string) int64 {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

// describe turns a tool call into the short line a person reads.
func describe(tool string, input map[string]any) (text, file string) {
	file = jstr(input, "file_path", "notebook_path", "path")
	base := filepath.Base(file)
	switch tool {
	case "Bash", "PowerShell":
		if d := jstr(input, "description"); d != "" {
			return d, ""
		}
		return "Running " + clip(jstr(input, "command"), 80), ""
	case "Edit", "MultiEdit", "NotebookEdit":
		return "Editing " + base, file
	case "Write":
		return "Writing " + base, file
	case "Read":
		return "Reading " + base, ""
	case "Grep", "Glob":
		return "Searching for " + clip(jstr(input, "pattern"), 50), ""
	case "Agent", "Task":
		return "Subagent: " + clip(jstr(input, "description", "prompt"), 70), ""
	case "WebFetch":
		return "Reading " + clip(jstr(input, "url"), 70), ""
	case "WebSearch":
		return "Searching the web for " + clip(jstr(input, "query"), 60), ""
	case "TodoWrite", "TaskCreate", "TaskUpdate":
		return "Updating its checklist", ""
	case "AskUserQuestion":
		if qs, ok := input["questions"].([]any); ok && len(qs) > 0 {
			return clip(jstr(jmap(qs[0]), "question"), 160), ""
		}
	case "ExitPlanMode":
		return "Wants you to approve its plan", ""
	case "Skill":
		return "Using skill " + jstr(input, "skill"), ""
	}
	if strings.HasPrefix(tool, "mcp__") {
		p := strings.SplitN(strings.TrimPrefix(tool, "mcp__"), "__", 2)
		if len(p) == 2 {
			return clip(strings.ReplaceAll(p[1], "_", " ")+" ("+strings.ReplaceAll(p[0], "_", " ")+")", 80), ""
		}
	}
	return tool, ""
}

func (s *Session) add(st Step) {
	s.Steps = append(s.Steps, st)
	if len(s.Steps) > keepSteps+100 {
		s.Steps = append([]Step(nil), s.Steps[len(s.Steps)-keepSteps:]...)
	}
}

func (s *Session) finish(useID string, bad bool, at int64) {
	for i := len(s.Steps) - 1; i >= 0; i-- {
		if s.Steps[i].id == useID {
			s.Steps[i].open, s.Steps[i].OK = false, !bad
			if at > s.Steps[i].TS {
				s.Steps[i].Secs = (at - s.Steps[i].TS) / 1000
			}
			return
		}
	}
}

func (s *Session) todo(id, text, state string) {
	if s.todoIdx == nil {
		s.todoIdx = map[string]int{}
	}
	if i, ok := s.todoIdx[id]; ok {
		if text != "" {
			s.Todos[i].Text = text
		}
		if state != "" {
			s.Todos[i].State = state
		}
		return
	}
	if text == "" {
		return
	}
	s.todoIdx[id] = len(s.Todos)
	s.Todos = append(s.Todos, Item{text, "pending"})
}

type sink struct {
	tx   *sql.Tx
	cfg  map[string]Rate
	late bool // true once past what the database already has
}

func (k *sink) usage(provider, account, session, sub, proj, model, id string, ts int64, t Tokens, fast bool) {
	usd, ok := price(k.cfg, model, t, fast)
	p := 0
	if ok {
		p = 1
	}
	// One reply is written as several lines carrying the same running total,
	// and a resumed session copies old lines. The reply id keeps each one once.
	k.tx.Exec(`INSERT INTO usage VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(msg) DO UPDATE SET out=excluded.out, usd=excluded.usd WHERE excluded.out>usage.out`,
		id, provider, account, session, sub, proj, model, ts, t.In, t.Out, t.Read, t.W5, t.W1, usd, p)
}
func (k *sink) doc(session, kind, text string, ts int64) {
	if k.late && len(text) > 2 {
		if len(text) > 4000 {
			text = text[:4000]
		}
		k.tx.Exec(`INSERT INTO docs VALUES(?,?,?,?)`, strings.ToValidUTF8(text, ""), session, kind, ts)
	}
}
func (k *sink) turn(s *Session, end int64) {
	if s.TurnCalls > 0 && end > s.TurnStart {
		k.tx.Exec(`INSERT OR REPLACE INTO turns VALUES(?,?,?,?,?)`, s.ID, project(s.Cwd), s.TurnStart, s.TurnCalls, (end-s.TurnStart)/1000)
	}
}

func (t *tail) claude(raw []byte, k *sink) {
	var l line
	if json.Unmarshal(raw, &l) != nil {
		return
	}
	s := t.sess
	switch l.Type {
	case "ai-title":
		s.AITitle = l.AITitle
		return
	case "custom-title":
		s.Title = l.CustomTitle
		return
	case "summary":
		if s.AITitle == "" {
			s.AITitle = l.Summary
		}
		return
	case "user", "assistant":
	default:
		return
	}
	if l.Message == nil {
		return
	}
	at := ms(l.Timestamp)
	if at > s.Last {
		s.Last = at
	}
	if s.Started == 0 {
		s.Started = at
	}
	if l.Cwd != "" && t.sub == "" {
		s.Cwd, s.Branch = l.Cwd, l.Branch
	}
	if t.sub != "" {
		if s.Cwd == "" {
			s.Cwd = l.Cwd
		}
		sb := s.Subs[t.sub]
		if sb == nil {
			sb = &Sub{ID: t.sub}
			s.Subs[t.sub] = sb
		}
		sb.Last = at
		if l.Message.Model != "" {
			sb.Model = l.Message.Model
		}
	}
	if l.Type == "assistant" {
		if u := l.Message.Usage; u != nil && l.Message.Model != "<synthetic>" && l.Message.ID != "" {
			tk := Tokens{In: u.In, Out: u.Out, Read: u.Read, W5: u.Write}
			if u.CC != nil && u.CC.H1+u.CC.M5 > 0 {
				tk.W5, tk.W1 = u.CC.M5, u.CC.H1
			}
			k.usage("claude", s.Account, s.ID, t.sub, project(s.Cwd), l.Message.Model, l.Message.ID, at, tk, u.Speed == "fast")
			if t.sub == "" {
				s.CtxTokens, s.Model = tk.Prompt()+tk.Out, l.Message.Model
			}
		}
		for _, b := range blocks(l.Message.Content) {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) == "" {
					continue
				}
				s.add(Step{TS: at, Kind: "say", Text: clip(b.Text, 600), Sub: t.sub, OK: true})
				if t.sub == "" {
					s.LastText = b.Text
				}
				k.doc(s.ID, "agent", b.Text, at)
			case "tool_use":
				var in map[string]any
				json.Unmarshal(b.Input, &in)
				text, file := describe(b.Name, in)
				s.add(Step{TS: at, Kind: "tool", Tool: b.Name, Text: text, File: file, Sub: t.sub, OK: true, id: b.ID, input: string(b.Input), open: true})
				if t.sub == "" {
					s.TurnCalls++
					s.Ended = false
				}
				if file != "" {
					s.Files[file] = at
				}
				if c := jstr(in, "command"); c != "" {
					k.doc(s.ID, "command", c, at)
				}
				switch b.Name {
				case "TodoWrite":
					if list, ok := in["todos"].([]any); ok && t.sub == "" {
						s.Todos, s.todoIdx = nil, nil
						for _, x := range list {
							m := jmap(x)
							s.Todos = append(s.Todos, Item{jstr(m, "content"), jstr(m, "status")})
						}
					}
				case "TaskUpdate":
					if t.sub == "" {
						s.todo(jstr(in, "taskId"), jstr(in, "subject"), jstr(in, "status"))
					}
				}
			}
		}
		if l.Message.StopReason == "end_turn" && t.sub == "" {
			s.Ended = true
			k.turn(s, at)
		}
		return
	}
	// A user line: something you typed, or a tool reporting back.
	for _, b := range blocks(l.Message.Content) {
		switch b.Type {
		case "tool_result":
			s.finish(b.UseID, b.IsError, at)
			if b.IsError {
				txt := ""
				for _, c := range blocks(b.Content) {
					txt += c.Text
				}
				s.add(Step{TS: at, Kind: "error", Text: clip(txt, 300), Sub: t.sub})
			}
			var r struct {
				Task *struct{ ID, Subject string } `json:"task"`
			}
			if t.sub == "" && json.Unmarshal(l.Result, &r) == nil && r.Task != nil {
				s.todo(r.Task.ID, r.Task.Subject, "")
			}
		case "text":
			x := strings.TrimSpace(b.Text)
			if t.sub != "" || l.Meta || l.Compact || x == "" || strings.HasPrefix(x, "<") || (l.Origin != nil && l.Origin.Kind == "task-notification") {
				continue
			}
			if strings.HasPrefix(x, "[Request interrupted") {
				s.Ended = true
				continue
			}
			s.Prompt, s.TurnStart, s.TurnCalls, s.Ended = x, at, 0, false
			s.Turns++
			allDone := true
			for _, i := range s.Todos {
				allDone = allDone && i.State == "completed"
			}
			if allDone { // a finished checklist belongs to the last request, not this one
				s.Todos, s.todoIdx = nil, nil
			}
			s.add(Step{TS: at, Kind: "prompt", Text: clip(x, 600), OK: true})
			k.doc(s.ID, "you", x, at)
		}
	}
}

// ingest reads whatever has been appended to one file since last time.
func (e *Engine) ingest(path string, t *tail) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	if st.Size() < t.off { // rewritten from scratch
		t.off, t.saved = 0, 0
	}
	if st.Size() == t.off {
		return false, nil
	}
	if _, err = f.Seek(t.off, io.SeekStart); err != nil {
		return false, err
	}
	tx, err := e.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	k := &sink{tx: tx, cfg: e.cfg().Prices}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		b, err := r.ReadBytes('\n')
		if err != nil { // an unfinished last line is read again next time
			break
		}
		k.late = t.off >= t.saved
		t.off += int64(len(b))
		if b = bytes.TrimSpace(b); len(b) == 0 {
			continue
		}
		if t.provider == "codex" {
			t.codex(b, k, e)
		} else {
			t.claude(b, k)
		}
	}
	if t.off > t.saved {
		t.saved = t.off
		if _, err := tx.Exec(`INSERT INTO files VALUES(?,?) ON CONFLICT(path) DO UPDATE SET off=excluded.off`, path, t.off); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// Account is one login: a config folder and who it belongs to.
type Account struct {
	Provider string `json:"provider"`
	Dir      string `json:"dir"`
	Label    string `json:"label"`
	Plan     string `json:"plan,omitempty"`
}

func accounts() []Account {
	h := userHome()
	var out []Account
	claude := []string{filepath.Join(h, ".claude")}
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" && d != claude[0] {
		claude = append(claude, d)
	}
	more, _ := filepath.Glob(filepath.Join(h, ".claude-*"))
	for _, d := range append(claude, more...) {
		if st, err := os.Stat(filepath.Join(d, "projects")); err != nil || !st.IsDir() {
			if d != claude[0] {
				continue
			}
		}
		a := Account{Provider: "claude", Dir: d, Label: filepath.Base(d)}
		id := filepath.Join(d, ".claude.json")
		if d == claude[0] {
			a.Label = "claude"
			id = filepath.Join(h, ".claude.json")
		}
		var c struct {
			O struct {
				Email string `json:"emailAddress"`
				Org   string `json:"organizationType"`
			} `json:"oauthAccount"`
		}
		if b, err := os.ReadFile(id); err == nil && json.Unmarshal(b, &c) == nil && c.O.Email != "" {
			a.Label, a.Plan = c.O.Email, strings.ReplaceAll(strings.TrimPrefix(c.O.Org, "claude_"), "_", " ")
		}
		out = append(out, a)
	}
	codex, _ := filepath.Glob(filepath.Join(h, ".codex*"))
	for _, d := range codex {
		if st, err := os.Stat(filepath.Join(d, "sessions")); err == nil && st.IsDir() {
			out = append(out, Account{Provider: "codex", Dir: d, Label: strings.TrimPrefix(filepath.Base(d), ".")})
		}
	}
	return out
}

// scan finds every transcript and reads what is new. Old files are read once
// for their cost; recent ones are kept in memory so the board can show them.
func (e *Engine) scan() (changed bool) {
	cut := time.Now().Add(-48 * time.Hour)
	oldest := time.Now().AddDate(0, 0, -90)
	type cand struct {
		path string
		acc  Account
		mod  time.Time
	}
	var list []cand
	for _, a := range e.accts {
		root := filepath.Join(a.Dir, "projects")
		if a.Provider == "codex" {
			root = filepath.Join(a.Dir, "sessions")
		}
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".jsonl") {
				return nil
			}
			if st, err := d.Info(); err == nil && st.ModTime().After(oldest) {
				list = append(list, cand{p, a, st.ModTime()})
			}
			return nil
		})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mod.After(list[j].mod) })
	for _, c := range list {
		e.mu.Lock()
		t := e.tails[c.path]
		if t == nil {
			t = e.newTail(c.path, c.acc)
			e.db.QueryRow(`SELECT off FROM files WHERE path=?`, c.path).Scan(&t.saved)
			if c.mod.Before(cut) {
				t.off = t.saved
			}
			e.tails[c.path] = t
		}
		ch, err := e.ingest(c.path, t)
		e.mu.Unlock()
		if err != nil {
			e.note("cannot read "+short(c.path), err)
		}
		changed = changed || ch
	}
	return
}

func (e *Engine) newTail(path string, a Account) *tail {
	t := &tail{provider: a.Provider}
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if i := strings.Index(path, "/subagents/"); i > 0 {
		t.sub = strings.TrimPrefix(id, "agent-")
		id = filepath.Base(path[:i])
	}
	if a.Provider == "codex" && len(id) > 36 {
		id = id[len(id)-36:]
	}
	s := e.sessions[id]
	if s == nil {
		s = &Session{ID: id, Provider: a.Provider, Account: a.Label, Files: map[string]int64{}, Subs: map[string]*Sub{}}
		e.sessions[id] = s
	}
	s.Provider, s.Account = a.Provider, a.Label // a session seen running first has no login yet
	if t.sub == "" {
		s.Path = path
	} else {
		var m struct{ Description string }
		if b, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json"); err == nil {
			json.Unmarshal(b, &m)
		}
		s.Subs[t.sub] = &Sub{ID: t.sub, Name: m.Description}
	}
	t.sess = s
	return t
}

// taskFiles reads Claude Code's own checklist folder, which is ahead of the
// transcript while a turn is running.
func taskFiles(dir, id string) []Item {
	files, _ := filepath.Glob(filepath.Join(dir, "tasks", id, "*.json"))
	type row struct {
		n int
		Item
	}
	var rows []row
	for _, f := range files {
		var x struct{ ID, Subject, Status string }
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &x) == nil && x.Subject != "" && x.Status != "deleted" {
			r := row{Item: Item{x.Subject, x.Status}}
			fmt.Sscan(x.ID, &r.n)
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].n < rows[j].n })
	var out []Item
	for _, r := range rows {
		out = append(out, r.Item)
	}
	return out
}
