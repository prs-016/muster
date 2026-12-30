package engine

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Progress struct {
	Pct    float64 `json:"pct"`
	Source string  `json:"source"` // reported, checklist, estimate, none
	Done   int     `json:"done,omitempty"`
	Total  int     `json:"total,omitempty"`
}

type Flag struct {
	Kind string `json:"kind"` // stuck, clash, burn, context
	Text string `json:"text"`
}

type Option struct {
	Label string `json:"label"`
	Desc  string `json:"desc,omitempty"`
}
type Question struct {
	Q       string   `json:"q"`
	Header  string   `json:"header,omitempty"`
	Multi   bool     `json:"multi,omitempty"`
	Options []Option `json:"options"`
}

// Ask is a permission prompt or question that an agent is waiting on. It came
// from Claude Code as data, so the buttons mean exactly what they say.
type Ask struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"` // permission, question, plan
	Tool      string     `json:"tool"`
	Title     string     `json:"title"`
	Detail    string     `json:"detail"`
	Questions []Question `json:"questions,omitempty"`
	Always    []string   `json:"always,omitempty"` // labels of the standing rules on offer
	Since     int64      `json:"since"`
	session   string
	input     map[string]any
	suggest   []any
	reply     chan map[string]any
}

type Agent struct {
	ID         string   `json:"id"`
	Provider   string   `json:"provider"`
	Account    string   `json:"account,omitempty"`
	Name       string   `json:"name"`
	Handle     string   `json:"handle"` // what to type after @
	Title      string   `json:"title"`
	Prompt     string   `json:"prompt"`
	Cwd        string   `json:"cwd"`
	Project    string   `json:"project"`
	Branch     string   `json:"branch,omitempty"`
	Model      string   `json:"model,omitempty"`
	Kind       string   `json:"kind"` // terminal, background, app, wrapped
	PID        int      `json:"pid,omitempty"`
	BG         string   `json:"bg,omitempty"`
	Live       bool     `json:"live"`
	State      string   `json:"state"` // needs, working, done
	Reason     string   `json:"reason,omitempty"`
	Step       string   `json:"step,omitempty"`
	StepSince  int64    `json:"step_since,omitempty"`
	Since      int64    `json:"since"`
	Started    int64    `json:"started"`
	Last       int64    `json:"last"`
	Progress   Progress `json:"progress"`
	Checklist  []Item   `json:"checklist,omitempty"`
	Subs       []Sub    `json:"subs,omitempty"`
	CtxPct     float64  `json:"ctx_pct,omitempty"`
	Tokens     int64    `json:"tokens"`
	USD        float64  `json:"usd"`
	Unpriced   bool     `json:"unpriced,omitempty"`
	Share5     float64  `json:"share_5h"`
	Share7     float64  `json:"share_7d"`
	BurnPct    float64  `json:"burn_pct_hour"`
	Flags      []Flag   `json:"flags,omitempty"`
	Ask        *Ask     `json:"ask,omitempty"`
	Files      []string `json:"files,omitempty"`
	LastText   string   `json:"last_text,omitempty"`
	Reach      string   `json:"reach"` // how a message can be typed into it: tmux, attach, Terminal, iTerm, resume, none
	reachArg   string
	transcript string
}

type Limit struct {
	Account string  `json:"account"`
	Window  string  `json:"window"` // 5h or 7d
	Pct     float64 `json:"pct"`
	Resets  int64   `json:"resets"`
	Seen    int64   `json:"seen"`
	Here    float64 `json:"here"`               // the part explained by agents on this Mac
	Hits    int64   `json:"hits,omitempty"`     // when it runs out at the current pace, if before the reset
	Expired bool    `json:"expired,omitempty"`  // the window reset after the last reading
	PerHour float64 `json:"per_hour,omitempty"` // recent pace
}

type Alert struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
	Text string `json:"text"`
	Go   string `json:"go,omitempty"` // agent id or page to open
	TS   int64  `json:"ts"`
}

type Clash struct {
	File   string   `json:"file"`
	Agents []string `json:"agents"`
}

type State struct {
	Version  string    `json:"version"`
	TS       int64     `json:"ts"`
	Ready    bool      `json:"ready"`
	Host     string    `json:"host"`
	Agents   []*Agent  `json:"agents"`
	Limits   []Limit   `json:"limits"`
	Alerts   []Alert   `json:"alerts"`
	Clashes  []Clash   `json:"clashes"`
	TodayUSD float64   `json:"today_usd"`
	WeekUSD  float64   `json:"week_usd"`
	Accounts []Account `json:"accounts"`
	Queue    int       `json:"queue"`
	Hooks    bool      `json:"hooks"`
	Problems []string  `json:"problems,omitempty"`
	Panels   []Panel   `json:"panels,omitempty"`
}

type live struct {
	PID        int    `json:"pid"`
	SessionID  string `json:"sessionId"`
	Cwd        string `json:"cwd"`
	Kind       string `json:"kind"`
	Entry      string `json:"entrypoint"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	WaitingFor string `json:"waitingFor"`
	StatusAt   int64  `json:"statusUpdatedAt"`
	Started    int64  `json:"startedAt"`
	BG         string `json:"id"`
	BGState    string `json:"state"`
	alive      bool
}

type status struct { // what the status line last said about a session
	Ctx, CtxSize float64
	Model        string
	TS           int64
}

type report struct {
	Pct         float64
	Done, Total int
	Step        string
	TS          int64
}

type Engine struct {
	db       *sql.DB
	mu       sync.Mutex // sessions, tails
	sessions map[string]*Session
	tails    map[string]*tail
	accts    []Account

	smu      sync.Mutex // everything below
	conf     Config
	asks     map[string]*Ask
	reports  map[string]report
	status   map[string]status
	bg       []live
	panes    map[string]string // session -> tmux pane from its hooks
	ttys     map[int]string
	ttyPane  map[string]string
	ttyApp   map[string]string
	panesAt  int64
	acked    map[string]int64
	settled  map[string]int64  // when you last answered each session
	foreign  map[string]*Agent // agents reported by other tools
	shares   map[string][3]float64
	limits   []Limit
	alerts   map[string]Alert
	notes    map[string]string
	state    State
	subs     map[chan struct{}]bool
	kick     chan struct{}
	claude   string
	lastHook int64
}

func Open() (*Engine, error) {
	db, err := openDB()
	if err != nil {
		return nil, err
	}
	c, err := LoadConfig()
	if err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	e := &Engine{db: db, conf: c, accts: accounts(), sessions: map[string]*Session{}, tails: map[string]*tail{}, asks: map[string]*Ask{},
		reports: map[string]report{}, status: map[string]status{}, panes: map[string]string{}, ttys: map[int]string{}, acked: map[string]int64{}, settled: map[string]int64{},
		foreign: map[string]*Agent{}, shares: map[string][3]float64{}, alerts: map[string]Alert{}, notes: map[string]string{},
		subs: map[chan struct{}]bool{}, kick: make(chan struct{}, 1)}
	json.Unmarshal([]byte(e.kvGet("acked")), &e.acked)
	json.Unmarshal([]byte(e.kvGet("alerts")), &e.alerts)
	json.Unmarshal([]byte(e.kvGet("reports")), &e.reports)
	return e, nil
}

func (e *Engine) DB() *sql.DB    { return e.db }
func (e *Engine) cfg() Config    { e.smu.Lock(); defer e.smu.Unlock(); return e.conf }
func (e *Engine) Config() Config { return e.cfg() }
func (e *Engine) SetConfig(c Config) error {
	if err := SaveConfig(c); err != nil {
		return err
	}
	e.smu.Lock()
	e.conf = c
	e.smu.Unlock()
	e.Kick()
	return nil
}

func (e *Engine) note(what string, err error) {
	e.smu.Lock()
	defer e.smu.Unlock()
	if err == nil {
		delete(e.notes, what)
	} else {
		e.notes[what] = what + ": " + err.Error()
	}
}

// Event adds a line to the activity log.
func (e *Engine) Event(kind, session, title, body string) {
	e.db.Exec(`INSERT INTO events(ts,kind,session,title,body) VALUES(?,?,?,?,?)`, nowMs(), kind, session, title, body)
}

// Kick asks for a refresh soon.
func (e *Engine) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

func (e *Engine) Watch() (chan struct{}, func()) {
	c := make(chan struct{}, 1)
	e.smu.Lock()
	e.subs[c] = true
	e.smu.Unlock()
	return c, func() { e.smu.Lock(); delete(e.subs, c); e.smu.Unlock() }
}

func (e *Engine) State() State { e.smu.Lock(); defer e.smu.Unlock(); return e.state }

func (e *Engine) Agent(id string) *Agent {
	var hit *Agent
	for _, a := range e.State().Agents {
		if a.ID == id || a.BG == id || a.Name == id {
			return a
		}
		if len(id) >= 4 && strings.HasPrefix(a.ID, id) {
			hit = a
		}
	}
	return hit
}

// Run keeps everything current until the process ends.
func (e *Engine) Run() {
	e.claude = first(os.Getenv("MUSTER_CLAUDE"), "claude")
	e.spool()
	go e.loop(10*time.Second, e.pollClaude)
	go e.loop(20*time.Second, func() { e.computeShares(); e.watchdog(); e.Kick() })
	go e.loop(time.Minute, e.sweep)
	go e.loop(15*time.Second, e.autopilot)
	go e.loop(time.Minute, e.recapTick)
	go e.loop(5*time.Second, e.observe)
	e.scan()
	e.computeShares()
	e.refresh(true)
	t := time.NewTicker(1500 * time.Millisecond)
	for {
		select {
		case <-t.C:
		case <-e.kick:
			time.Sleep(40 * time.Millisecond)
		}
		e.scan()
		e.refresh(true)
	}
}

func (e *Engine) loop(every time.Duration, f func()) {
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					e.note("internal", fmt.Errorf("%v", r))
				}
			}()
			f()
		}()
		time.Sleep(every)
	}
}

func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// readLive reads the small file each running Claude Code keeps about itself.
func (e *Engine) readLive() []live {
	var out []live
	for _, a := range e.accts {
		if a.Provider != "claude" {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(a.Dir, "sessions", "*.json"))
		for _, f := range files {
			var l live
			if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &l) == nil && l.SessionID != "" && alive(l.PID) {
				l.alive = true
				out = append(out, l)
			}
		}
	}
	return out
}

// pollClaude asks Claude Code itself which sessions exist. This is the
// supported answer; the files above are only the faster one.
func (e *Engine) pollClaude() {
	if os.Getenv("MUSTER_DEMO") != "" {
		return
	}
	var all []live
	for _, a := range e.accts {
		if a.Provider != "claude" {
			continue
		}
		args := []string{"agents", "--json", "--all"}
		name := e.claude
		if a.Dir != filepath.Join(userHome(), ".claude") {
			args = append([]string{"CLAUDE_CONFIG_DIR=" + a.Dir, e.claude}, args...)
			name = "env"
		}
		out, err := run(20*time.Second, userHome(), name, args...)
		e.note("claude agents", err)
		var l []live
		if err == nil {
			e.note("claude agents output", json.Unmarshal([]byte(out), &l))
		}
		all = append(all, l...)
	}
	e.smu.Lock()
	e.bg = all
	e.smu.Unlock()
	e.Kick()
}

func (e *Engine) merged() map[string]live {
	m := map[string]live{}
	e.smu.Lock()
	for _, l := range e.bg {
		l.alive = l.PID > 0 && alive(l.PID)
		m[l.SessionID] = l
	}
	e.smu.Unlock()
	for _, l := range e.readLive() {
		if o, ok := m[l.SessionID]; ok {
			l.BG, l.BGState = o.BG, o.BGState
			if l.WaitingFor == "" && l.Status == "waiting" {
				l.WaitingFor = o.WaitingFor
			}
			l.Name = first(l.Name, o.Name)
		}
		if l.Kind == "bg" {
			l.Kind = "background"
			if l.BG == "" && len(l.SessionID) > 8 {
				l.BG = l.SessionID[:8]
			}
		}
		m[l.SessionID] = l
	}
	return m
}

func (e *Engine) refresh(notify bool) {
	lv := e.merged()
	e.locate(lv)
	now := nowMs()
	usd := map[string]float64{}
	unpriced := map[string]bool{}
	tok := map[string]int64{}
	subUSD := map[string]float64{}
	if rows, err := e.db.Query(`SELECT session, sub, SUM(usd), SUM(inp+out+cr+cw5+cw1), MIN(priced) FROM usage WHERE session IN (SELECT DISTINCT session FROM usage WHERE ts>?) GROUP BY session, sub`, now-48*3600e3); err == nil {
		for rows.Next() {
			var s, sub string
			var u float64
			var t int64
			var p int
			rows.Scan(&s, &sub, &u, &t, &p)
			usd[s] += u
			tok[s] += t
			subUSD[s+"/"+sub] = u
			unpriced[s] = unpriced[s] || p == 0
		}
		rows.Close()
	}

	var list []*Agent
	e.mu.Lock()
	for id, l := range lv {
		if e.sessions[id] == nil {
			e.sessions[id] = &Session{ID: id, Provider: "claude", Cwd: l.Cwd, Started: l.Started, Files: map[string]int64{}, Subs: map[string]*Sub{}, Ended: true}
		}
	}
	e.smu.Lock()
	for id, s := range e.sessions {
		l, known := lv[id]
		if !known && now-s.Last > 24*3600e3 {
			continue
		}
		if s.Path == "" && !known {
			continue
		}
		a := e.build(s, l, known, now)
		a.USD, a.Tokens, a.Unpriced = usd[id], tok[id], unpriced[id]
		for i := range a.Subs {
			a.Subs[i].USD = subUSD[id+"/"+a.Subs[i].ID]
		}
		list = append(list, a)
	}
	for _, f := range e.foreign {
		c := *f
		if c.PID > 0 && !alive(c.PID) && c.State != "done" {
			c.State, c.Live, c.Reason = "done", false, "exited"
		}
		if now-c.Last < 24*3600e3 {
			list = append(list, &c)
		}
	}
	e.smu.Unlock()
	e.mu.Unlock()

	clashes := e.clashes(list, now)
	rank := map[string]int{"needs": 0, "working": 1, "done": 2}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.State != b.State {
			return rank[a.State] < rank[b.State]
		}
		if a.State == "needs" { // longest wait first
			return a.Since < b.Since
		}
		if a.State == "done" && a.Live != b.Live {
			return a.Live
		}
		if a.State == "done" {
			return a.Last > b.Last
		}
		return a.Started < b.Started
	})
	handles(list)
	st := State{Version: Version, TS: now, Ready: true, Agents: list, Clashes: clashes, Accounts: e.accts}
	st.Host, _ = os.Hostname()
	st.Host = strings.TrimSuffix(st.Host, ".local")
	day := time.Now()
	midnight := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
	e.db.QueryRow(`SELECT COALESCE(SUM(usd),0) FROM usage WHERE ts>=?`, midnight.UnixMilli()).Scan(&st.TodayUSD)
	e.db.QueryRow(`SELECT COALESCE(SUM(usd),0) FROM usage WHERE ts>=?`, midnight.AddDate(0, 0, -6).UnixMilli()).Scan(&st.WeekUSD)
	e.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE state='open'`).Scan(&st.Queue)

	e.smu.Lock()
	old := e.state
	st.Limits = e.limits
	st.Panels = e.conf.Panels
	st.Hooks = e.lastHook > 0 || os.Getenv("MUSTER_DEMO") != ""
	for _, a := range e.alerts {
		st.Alerts = append(st.Alerts, a)
	}
	sort.Slice(st.Alerts, func(i, j int) bool { return st.Alerts[i].TS > st.Alerts[j].TS })
	for _, n := range e.notes {
		st.Problems = append(st.Problems, n)
	}
	sort.Strings(st.Problems)
	e.state = st
	for c := range e.subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	e.smu.Unlock()
	if notify && old.Ready {
		e.transitions(old, st)
	}
}

// build decides what one session is doing. Called with both locks held.
func (e *Engine) build(s *Session, l live, known bool, now int64) *Agent {
	a := &Agent{ID: s.ID, Provider: s.Provider, Account: s.Account, Cwd: first(s.Cwd, l.Cwd), Branch: s.Branch, Model: s.Model, Prompt: clip(s.Prompt, 300),
		Started: s.Started, Last: s.Last, Live: l.alive, PID: l.PID, BG: l.BG, transcript: s.Path, LastText: s.LastText, Kind: "terminal"}
	a.Project = project(a.Cwd)
	a.Name = first(s.Title, l.Name)
	a.Title = first(s.Title, s.AITitle, clip(s.Prompt, 60), l.Name, a.Project)
	if a.Name == "" {
		a.Name = a.Title
	}
	if l.Kind == "background" {
		a.Kind = "background"
	} else if l.Entry != "" && l.Entry != "cli" {
		a.Kind = "app"
	}
	if len(a.LastText) > 6000 {
		a.LastText = a.LastText[:6000]
	}
	// The step in progress, or the last thing it said.
	errs, open := 0, (*Step)(nil)
	same := map[string]int{}
	for i := len(s.Steps) - 1; i >= 0 && s.Steps[i].Kind != "prompt"; i-- {
		st := &s.Steps[i]
		if st.Sub != "" || st.Kind != "tool" {
			continue
		}
		if open == nil && st.open {
			open = st
		}
		if i > len(s.Steps)-40 {
			same[st.Tool+st.input]++
		}
	}
	for i := len(s.Steps) - 1; i >= 0; i-- {
		if k := s.Steps[i]; k.Kind == "tool" && k.Sub == "" {
			if k.OK {
				break
			}
			errs++
		}
	}
	for i := len(s.Steps) - 1; i >= 0; i-- {
		if k := s.Steps[i]; k.Sub == "" && k.Kind != "error" {
			a.Step, a.StepSince = clip(k.Text, 140), k.TS
			break
		}
	}
	if open != nil {
		a.Step, a.StepSince = open.Text, open.TS
	}
	for _, sb := range s.Subs {
		c := *sb
		c.Live = l.alive && now-c.Last < 45e3
		a.Subs = append(a.Subs, c)
	}
	sort.Slice(a.Subs, func(i, j int) bool { return a.Subs[i].Last > a.Subs[j].Last })

	for _, k := range e.asks {
		if k.session == s.ID && (a.Ask == nil || k.Since < a.Ask.Since) {
			a.Ask = k
		}
	}
	a.Since = max(l.StatusAt, s.Last)
	busy := l.Status == "busy"
	if s.Provider == "codex" {
		busy = s.State == "working" && now-s.Last < 10*60e3
		a.Live = now-s.Last < 10*60e3
	} else if !known { // no process on record: trust only very recent writing
		busy = !s.Ended && now-s.Last < 90e3
		a.Live = busy
	}
	switch {
	case a.Ask != nil:
		a.State, a.Reason, a.Since = "needs", askReason(a.Ask), a.Ask.Since
	case s.Provider == "codex" && s.State == "needs":
		a.State, a.Reason = "needs", "asks for approval"
	case l.Status == "waiting" && l.alive && now-e.settled[s.ID] < 6e3 && l.StatusAt <= e.settled[s.ID]:
		a.State = "working" // you just answered; Claude Code hasn't said so yet
		a.Since = max(s.TurnStart, a.Started)
	case l.Status == "waiting" && l.alive:
		a.State, a.Reason = "needs", first(waiting[l.WaitingFor], "waiting on you")
	case busy:
		a.State = "working"
		a.Since = max(s.TurnStart, a.Started)
	case l.BGState == "blocked":
		a.State, a.Reason = "needs", "waiting on you"
	case l.BGState == "failed":
		a.State, a.Reason = "needs", "stopped with an error"
	case l.alive && len(a.Subs) > 0 && a.Subs[0].Live:
		a.State, a.Reason = "working", "waiting on its subagents"
		a.Step = "Waiting on " + first(a.Subs[0].Name, "a subagent")
	case strings.HasSuffix(strings.TrimRight(s.LastText, " \n*_)"), "?") && s.Ended && l.alive:
		a.State, a.Reason = "needs", "ended with a question"
	default:
		a.State = "done"
		a.Reason = "finished"
		if !a.Live && !s.Ended {
			a.Reason = "stopped partway"
		} else if s.Turns == 0 {
			a.Reason = "nothing asked yet"
		}
	}
	if a.State == "needs" && a.Ask == nil && e.acked[s.ID] >= a.Since {
		a.State, a.Reason = "done", "you marked it read"
	}

	a.Checklist = s.Todos
	if s.Provider == "claude" {
		for _, ac := range e.accts {
			if ac.Label == s.Account {
				if t := taskFiles(ac.Dir, s.ID); len(t) > 0 {
					a.Checklist = t
				}
			}
		}
	}
	a.Progress = e.progress(s, a)

	size := float64(s.CtxSize)
	if x, ok := e.status[s.ID]; ok {
		if x.CtxSize > 0 {
			size = x.CtxSize
		}
	}
	if size == 0 {
		size = 200000
		if s.CtxTokens > 190000 || strings.HasPrefix(s.Model, "claude-opus-5") || strings.HasPrefix(s.Model, "claude-sonnet-5") || strings.HasPrefix(s.Model, "claude-fable-5") || strings.HasPrefix(s.Model, "claude-mythos-5") {
			size = 1000000
		}
	}
	a.CtxPct = min(100, float64(s.CtxTokens)/size*100)
	sh := e.shares[s.ID]
	a.Share5, a.Share7, a.BurnPct = sh[0], sh[1], sh[2]

	if a.State == "working" {
		for k, n := range same {
			if n >= 4 && !strings.HasPrefix(k, "TaskUpdate") && !strings.HasPrefix(k, "TodoWrite") {
				a.Flags = append(a.Flags, Flag{"stuck", fmt.Sprintf("Looping: the same step ran %d times", n)})
				break
			}
		}
		if errs >= 4 {
			a.Flags = append(a.Flags, Flag{"stuck", fmt.Sprintf("Its last %d steps all failed", errs)})
		}
		if q := now - s.Last; q > 12*60e3 && !(len(a.Subs) > 0 && a.Subs[0].Live) {
			a.Flags = append(a.Flags, Flag{"stuck", fmt.Sprintf("Silent for %d minutes", q/60e3)})
		}
		if e.conf.BurnPctHour > 0 && a.BurnPct >= e.conf.BurnPctHour {
			a.Flags = append(a.Flags, Flag{"burn", fmt.Sprintf("Using about %.0f%% of your 5-hour limit per hour", a.BurnPct)})
		}
	}
	if a.CtxPct > 85 && a.Live {
		a.Flags = append(a.Flags, Flag{"context", fmt.Sprintf("Its memory is %.0f%% full", a.CtxPct)})
	}
	type ft struct {
		f string
		t int64
	}
	var fs []ft
	for f, t := range s.Files {
		fs = append(fs, ft{f, t})
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].t > fs[j].t })
	for i, f := range fs {
		if i < 40 {
			a.Files = append(a.Files, f.f)
		}
	}
	a.Reach, a.reachArg = e.reach(a)
	return a
}

var waiting = map[string]string{"permission prompt": "asks for permission", "input needed": "asked you a question", "sandbox request": "asks to leave its sandbox",
	"worker request": "a teammate needs you", "dialog open": "has a dialog open"}

func askReason(k *Ask) string {
	switch k.Kind {
	case "question":
		return "asked you a question"
	case "plan":
		return "has a plan for you to approve"
	}
	return "asks for permission"
}

// progress prefers what the agent says, then its checklist, then an estimate.
func (e *Engine) progress(s *Session, a *Agent) Progress {
	if r, ok := e.reports[s.ID]; ok && r.TS >= s.TurnStart {
		p := Progress{Pct: r.Pct, Source: "reported", Done: r.Done, Total: r.Total}
		if a.State == "working" && r.Step != "" && a.StepSince < r.TS {
			a.Step = r.Step
		}
		return p
	}
	if n := len(a.Checklist); n > 0 {
		d := 0
		for _, i := range a.Checklist {
			if i.State == "completed" {
				d++
			}
		}
		return Progress{Pct: 100 * float64(d) / float64(n), Source: "checklist", Done: d, Total: n}
	}
	if s.Turns == 0 {
		return Progress{Source: "none"}
	}
	if s.Ended && a.State == "done" {
		return Progress{Pct: 100, Source: "finished"}
	}
	return Progress{Pct: e.estimate(s), Source: "estimate"}
}

// estimate compares this turn with your past turns. Having already taken n
// steps, it averages the past turns that went further than n, which is a
// better guess than a fixed length because long jobs keep being long.
func (e *Engine) estimate(s *Session) float64 {
	past := e.past(project(s.Cwd))
	n, sum, cnt := float64(s.TurnCalls), 0.0, 0.0
	for _, c := range past {
		if c > n {
			sum += c
			cnt++
		}
	}
	total := n * 1.6
	if cnt >= 3 {
		total = sum / cnt
	}
	total = max(total, 6)
	return min(95, max(2, 100*n/total))
}

var (
	pastMu  sync.Mutex
	pastMap = map[string][]float64{}
	pastAt  = map[string]int64{}
)

func (e *Engine) past(proj string) []float64 {
	pastMu.Lock()
	defer pastMu.Unlock()
	if nowMs()-pastAt[proj] < 60e3 {
		return pastMap[proj]
	}
	get := func(q string, args ...any) (out []float64) {
		rows, err := e.db.Query(q, args...)
		if err != nil {
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var c float64
			rows.Scan(&c)
			out = append(out, c)
		}
		return
	}
	v := get(`SELECT calls FROM turns WHERE project=? ORDER BY ts DESC LIMIT 200`, proj)
	if len(v) < 10 {
		v = get(`SELECT calls FROM turns ORDER BY ts DESC LIMIT 400`)
	}
	pastMap[proj], pastAt[proj] = v, nowMs()
	return v
}

// clashes finds files that two live agents have both changed lately.
func (e *Engine) clashes(list []*Agent, now int64) []Clash {
	by := map[string][]*Agent{}
	e.mu.Lock()
	for _, a := range list {
		s := e.sessions[a.ID]
		if s == nil || !a.Live {
			continue
		}
		for f, t := range s.Files {
			if now-t < 2*3600e3 {
				by[f] = append(by[f], a)
			}
		}
	}
	e.mu.Unlock()
	out := []Clash{}
	for f, as := range by {
		if len(as) < 2 {
			continue
		}
		c := Clash{File: short(f)}
		for _, a := range as {
			c.Agents = append(c.Agents, a.ID)
			var others []string
			for _, b := range as {
				if b != a {
					others = append(others, b.Name)
				}
			}
			a.Flags = append(a.Flags, Flag{"clash", filepath.Base(f) + " is also being changed by " + strings.Join(others, ", ")})
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out
}

var isMac = runtime.GOOS == "darwin"

// UseClaude readies the engine for one-off commands that skip Run.
func (e *Engine) UseClaude() { e.claude = first(os.Getenv("MUSTER_CLAUDE"), "claude") }
