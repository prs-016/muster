package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ---- alerts ----

func (e *Engine) raise(a Alert) {
	e.smu.Lock()
	if _, ok := e.alerts[a.Key]; ok {
		e.smu.Unlock()
		return
	}
	a.TS = nowMs()
	e.alerts[a.Key] = a
	b, _ := json.Marshal(e.alerts)
	e.smu.Unlock()
	e.kvSet("alerts", string(b))
	e.notify(a.Kind, "", "muster", a.Text)
	e.Kick()
}
func (e *Engine) clear(key string) {
	e.smu.Lock()
	_, ok := e.alerts[key]
	delete(e.alerts, key)
	b, _ := json.Marshal(e.alerts)
	e.smu.Unlock()
	if ok {
		e.kvSet("alerts", string(b))
		e.Kick()
	}
}
func (e *Engine) Dismiss(key string) {
	e.clear(key)
	e.kvSet("dismissed:"+key, fmt.Sprint(nowMs()))
}
func (e *Engine) dismissed(key string, within int64) bool {
	var t int64
	fmt.Sscan(e.kvGet("dismissed:"+key), &t)
	return nowMs()-t < within
}

func (e *Engine) watchdog() {
	c, st := e.cfg(), e.State()
	if !st.Ready {
		return
	}
	set := func(on bool, a Alert, quiet int64) {
		if !on {
			e.clear(a.Key)
		} else if !e.dismissed(a.Key, quiet) {
			e.raise(a)
		}
	}
	for _, l := range st.Limits {
		name := map[string]string{"5h": "5-hour", "7d": "weekly"}[l.Window]
		who := ""
		if len(st.Accounts) > 1 {
			who = " on " + l.Account
		}
		at := time.UnixMilli(l.Resets).Format("Mon 3:04 PM")
		k := l.Account + ":" + l.Window + ":" + fmt.Sprint(l.Resets/600e3)
		for key := range e.alertKeys("limit:" + l.Account + ":" + l.Window) { // a new window clears the old warning
			if !strings.HasSuffix(key, ":"+fmt.Sprint(l.Resets/600e3)) {
				e.clear(key)
			}
		}
		set(!l.Expired && l.Pct >= c.WarnPct, Alert{Key: "limit:" + k, Kind: "limit", Text: fmt.Sprintf("Your %s limit%s is %.0f%% used. It resets %s.", name, who, l.Pct, at), Go: "usage"}, windows[l.Window])
		if l.Window == "5h" {
			set(!l.Expired && l.Hits > 0 && l.Pct > 40 && l.Pct < 100 && l.Hits < l.Resets-15*60e3,
				Alert{Key: "pace:" + l.Account, Kind: "limit", Text: fmt.Sprintf("At this pace your 5-hour limit%s runs out around %s, before it resets at %s.", who, time.UnixMilli(l.Hits).Format("3:04 PM"), time.UnixMilli(l.Resets).Format("3:04 PM")), Go: "usage"}, 3600e3)
		}
	}
	day := time.Now().Format("2006-01-02")
	set(c.DailyUSD > 0 && st.TodayUSD >= c.DailyUSD, Alert{Key: "budget:" + day, Kind: "budget", Text: fmt.Sprintf("Today's agents passed your budget: $%.2f of $%.2f at API prices.", st.TodayUSD, c.DailyUSD), Go: "usage"}, 24*3600e3)
	have := map[string]bool{}
	for _, a := range st.Agents {
		for _, f := range a.Flags {
			if f.Kind == "stuck" || f.Kind == "burn" || f.Kind == "clash" {
				k := f.Kind + ":" + a.ID
				have[k] = true
				set(true, Alert{Key: k, Kind: f.Kind, Text: a.Name + ": " + f.Text, Go: a.ID}, 3600e3)
			}
		}
	}
	for _, p := range []string{"stuck:", "burn:", "clash:"} {
		for k := range e.alertKeys(p) {
			if !have[k] {
				e.clear(k)
			}
		}
	}
	now := nowMs()
	js, _ := e.Jobs("")
	due := 0
	for _, j := range js {
		if j.Follow > 0 && j.Follow <= now {
			due++
		}
	}
	set(due > 0, Alert{Key: "jobs", Kind: "jobs", Text: fmt.Sprintf("%d job application%s to follow up on.", due, plural(due)), Go: "jobs"}, 12*3600e3)
	sv, _ := e.Services()
	for _, s := range sv {
		set(s.Trial > now && s.Trial < now+3*24*3600e3, Alert{Key: "trial:" + s.ID, Kind: "money", Text: s.Name + "'s free trial ends " + time.UnixMilli(s.Trial).Format("Mon Jan 2") + ".", Go: "money"}, 24*3600e3)
		set(s.Credits != nil && *s.Credits < 5, Alert{Key: "credit:" + s.ID, Kind: "money", Text: s.Name + " is low on credits.", Go: "money"}, 3*24*3600e3)
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (e *Engine) alertKeys(prefix string) map[string]bool {
	e.smu.Lock()
	defer e.smu.Unlock()
	m := map[string]bool{}
	for k := range e.alerts {
		if strings.HasPrefix(k, prefix) {
			m[k] = true
		}
	}
	return m
}

// transitions tells you when an agent starts needing you or finishes.
func (e *Engine) transitions(old, st State) {
	was := map[string]*Agent{}
	for _, a := range old.Agents {
		was[a.ID] = a
	}
	for _, a := range st.Agents {
		o := was[a.ID]
		if o == nil || o.State == a.State {
			continue
		}
		e.Event("state", a.ID, a.Name+" "+map[string]string{"needs": a.Reason, "working": "is working", "done": a.Reason}[a.State], a.Step)
		if a.State == "needs" {
			body := a.Reason
			if a.Ask != nil {
				body += ": " + a.Ask.Title
			} else if a.LastText != "" {
				body += ": " + clip(a.LastText, 160)
			}
			go e.notify("needs", a.ID, a.Name, body)
		} else if a.State == "done" && o.State == "working" && nowMs()-a.Since < 10*60e3 && a.Last-o.Since > 60e3 {
			go e.notify("done", a.ID, a.Name+" finished", clip(a.LastText, 160))
		}
	}
}

func (e *Engine) notify(kind, agent, title, body string) {
	if os.Getenv("MUSTER_DEMO") != "" {
		return
	}
	c := e.cfg().Notify
	var sent []string
	focused := false
	if a := e.Agent(agent); agent != "" && a != nil && c.SkipFocused && isMac {
		focused = e.focused(a)
	}
	if focused {
		e.Event("notify", agent, "Not sent, you were looking at it: "+title, body)
		return
	}
	try := func(name string, err error) {
		if err != nil {
			sent = append(sent, name+" failed: "+err.Error())
		} else {
			sent = append(sent, name)
		}
	}
	if c.Mac && isMac {
		_, err := run(4*time.Second, "", "osascript", "-e", "on run argv\ndisplay notification (item 2 of argv) with title (item 1 of argv)\nend run", title, clip(body, 200))
		try("Mac", err)
	}
	if c.NtfyURL != "" {
		req, err := http.NewRequest("POST", c.NtfyURL, strings.NewReader(clip(body, 300)))
		if err == nil {
			req.Header.Set("Title", strings.Map(func(r rune) rune {
				if r < 32 || r > 126 {
					return -1
				}
				return r
			}, title))
			err = send(req)
		}
		try("phone", err)
	}
	if c.Discord != "" {
		b, _ := json.Marshal(map[string]any{"content": "**" + title + "**\n" + clip(body, 300), "allowed_mentions": map[string]any{"parse": []string{}}})
		req, err := http.NewRequest("POST", c.Discord, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			err = send(req)
		}
		try("Discord", err)
	}
	e.Event("notify", agent, title, body+"\nsent to: "+strings.Join(sent, ", "))
}

func send(r *http.Request) error {
	c := http.Client{Timeout: 8 * time.Second}
	x, err := c.Do(r)
	if err != nil { // the address is a secret, so keep it out of the log
		var u *url.Error
		if errors.As(err, &u) {
			return u.Err
		}
		return err
	}
	x.Body.Close()
	if x.StatusCode >= 300 {
		return errors.New(x.Status)
	}
	return nil
}

// focused is true only when this agent's own tab is in front. If that can't be
// told, the notification goes out.
func (e *Engine) focused(a *Agent) bool {
	out, err := run(3*time.Second, "", "osascript", "-e", `tell application "System Events" to set f to name of first process whose frontmost is true
if f is "Terminal" then
tell application "Terminal" to return tty of selected tab of front window
else if f is "iTerm2" then
tell application "iTerm2" to return tty of current session of current window
end if
return ""`)
	tty := strings.TrimPrefix(strings.TrimSpace(out), "/dev/")
	if err != nil || tty == "" {
		return false
	}
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.ttys[a.PID] == tty
}

// ---- timeline, diff, files ----

func (e *Engine) Timeline(id string) ([]Step, error) {
	a, err := e.need(id)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.sessions[a.ID]; s != nil {
		return append([]Step{}, s.Steps...), nil
	}
	return []Step{}, nil
}

func (e *Engine) Diff(id string) (string, error) {
	a, err := e.need(id)
	if err != nil {
		return "", err
	}
	if _, err := run(4*time.Second, a.Cwd, "git", "rev-parse", "--git-dir"); err != nil {
		return "", errors.New("this folder isn't a git repository")
	}
	// Settings in the folder must not get to run a program from here.
	safe := []string{"-c", "core.fsmonitor=", "-c", "core.pager=cat", "--no-optional-locks"}
	stat, _ := run(8*time.Second, a.Cwd, "git", append(safe, "status", "--short")...)
	d, err := run(12*time.Second, a.Cwd, "git", append(safe, "diff", "--no-ext-diff", "--no-textconv", "HEAD")...)
	if err != nil {
		d, err = run(12*time.Second, a.Cwd, "git", append(safe, "diff", "--no-ext-diff", "--no-textconv")...)
	}
	if len(d) > 600<<10 {
		d = d[:600<<10] + "\n… (cut)"
	}
	if strings.TrimSpace(stat) == "" {
		return "", err
	}
	return stat + "\n" + d, err
}

type File struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
	Size int64  `json:"size"`
}

// inside resolves links on both sides before comparing, so a link in the
// project can't lead anywhere else on the disk.
func inside(root, rel string) (string, error) {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	p, err := filepath.EvalSymlinks(filepath.Join(r, rel))
	if err != nil {
		return "", err
	}
	if !under(r, p) {
		return "", errors.New("that is outside the agent's folder")
	}
	return p, nil
}

func (e *Engine) Files(id, rel string) ([]File, error) {
	a, err := e.need(id)
	if err != nil {
		return nil, err
	}
	p, err := inside(a.Cwd, rel)
	if err != nil {
		return nil, err
	}
	ds, err := os.ReadDir(p)
	out := []File{}
	for _, d := range ds {
		f := File{Name: d.Name(), Dir: d.IsDir()}
		if i, err := d.Info(); err == nil {
			f.Size = i.Size()
		}
		out = append(out, f)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Dir && !out[j].Dir })
	return out, err
}

func (e *Engine) File(id, rel string) (string, error) {
	a, err := e.need(id)
	if err != nil {
		return "", err
	}
	p, err := inside(a.Cwd, rel)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("not a file")
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 400<<10))
	if bytes.IndexByte(b, 0) >= 0 {
		return "", errors.New("this isn't a text file")
	}
	return string(b), err
}

// ---- search, activity, recap, suggestions ----

type Hit struct {
	Session string `json:"session"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	TS      int64  `json:"ts"`
}

func (e *Engine) Search(q string) ([]Hit, error) {
	out := []Hit{}
	var terms []string
	for _, w := range strings.Fields(q) { // quoted, so nothing typed is search syntax
		terms = append(terms, `"`+strings.ReplaceAll(w, `"`, `""`)+`"*`)
	}
	if terms == nil {
		return out, nil
	}
	rows, err := e.db.Query(`SELECT session,kind,snippet(docs,0,'[[',']]','…',24),ts FROM docs WHERE docs MATCH ? ORDER BY rank LIMIT 60`, strings.Join(terms, " "))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var h Hit
		rows.Scan(&h.Session, &h.Kind, &h.Text, &h.TS)
		out = append(out, h)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range out {
		if s := e.sessions[out[i].Session]; s != nil {
			out[i].Name = first(s.Title, s.AITitle, clip(s.Prompt, 50), project(s.Cwd))
		}
		if out[i].Name == "" {
			out[i].Name = "session " + out[i].Session[:min(8, len(out[i].Session))]
		}
	}
	return out, nil
}

type Ev struct {
	ID      int64  `json:"id"`
	TS      int64  `json:"ts"`
	Kind    string `json:"kind"`
	Session string `json:"session"`
	Title   string `json:"title"`
	Body    string `json:"body"`
}

func (e *Engine) Events(limit int, since int64) ([]Ev, error) {
	out := []Ev{}
	rows, err := e.db.Query(`SELECT id,ts,kind,session,title,body FROM events WHERE ts>? ORDER BY id DESC LIMIT ?`, since, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Ev
		rows.Scan(&x.ID, &x.TS, &x.Kind, &x.Session, &x.Title, &x.Body)
		out = append(out, x)
	}
	return out, nil
}

type Recap struct {
	Day      string   `json:"day"`
	Agents   []Slice  `json:"agents"`
	Commits  []string `json:"commits"`
	USD      float64  `json:"usd"`
	Tokens   int64    `json:"tokens"`
	Prompts  int      `json:"prompts"`
	Answers  int      `json:"answers"`
	WaitMins int64    `json:"wait_mins"`
	Peak5    float64  `json:"peak_5h"`
	Bad      []string `json:"bad"`
	Text     string   `json:"text"`
}

func (e *Engine) Recap(day string) (Recap, error) {
	t, err := time.ParseInLocation("2006-01-02", day, time.Local)
	if err != nil {
		return Recap{}, errors.New("give the day as YYYY-MM-DD")
	}
	from, to := t.UnixMilli(), t.AddDate(0, 0, 1).UnixMilli()
	r := Recap{Day: day, Agents: []Slice{}, Commits: []string{}, Bad: []string{}}
	rows, err := e.db.Query(`SELECT session, MAX(project), SUM(usd), SUM(inp+out+cr+cw5+cw1), COUNT(*), MIN(priced) FROM usage WHERE ts>=? AND ts<? GROUP BY session ORDER BY 3 DESC`, from, to)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var s Slice
		rows.Scan(&s.Name, &s.Extra, &s.USD, &s.Tokens, &s.Msgs, &s.Priced)
		r.USD += s.USD
		r.Tokens += s.Tokens
		r.Agents = append(r.Agents, s)
	}
	rows.Close()
	dirs := map[string]bool{}
	e.mu.Lock()
	for i := range r.Agents {
		if s := e.sessions[r.Agents[i].Name]; s != nil {
			r.Agents[i].Name = first(s.Title, s.AITitle, clip(s.Prompt, 60), "untitled")
			dirs[s.Cwd] = true
		} else {
			r.Agents[i].Name = "session " + r.Agents[i].Name[:min(8, len(r.Agents[i].Name))]
		}
	}
	e.mu.Unlock()
	seen := map[string]bool{}
	for d := range dirs {
		if d == "" {
			continue
		}
		out, err := run(6*time.Second, d, "git", "log", "--all", "--no-merges", "--since="+t.Format(time.RFC3339), "--until="+t.AddDate(0, 0, 1).Format(time.RFC3339), "--format=%h %s")
		if err != nil {
			continue
		}
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			if l != "" && !seen[l] {
				seen[l] = true
				r.Commits = append(r.Commits, project(d)+": "+l)
			}
		}
	}
	e.db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='prompt' AND ts>=? AND ts<?`, from, to).Scan(&r.Prompts)
	e.db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='answer' AND ts>=? AND ts<?`, from, to).Scan(&r.Answers)
	e.db.QueryRow(`SELECT COALESCE(MAX(pct),0) FROM limits WHERE win='5h' AND ts>=? AND ts<?`, from, to).Scan(&r.Peak5)
	// How long agents sat waiting: from each ask to the next answer or prompt.
	e.db.QueryRow(`SELECT COALESCE(SUM(MIN(w,7200000)),0)/60000 FROM (SELECT (SELECT MIN(b.ts) FROM events b WHERE b.session=a.session AND b.id>a.id AND b.kind IN ('answer','prompt','state')) - a.ts AS w FROM events a WHERE a.kind='ask' AND a.ts>=? AND a.ts<?) WHERE w IS NOT NULL`, from, to).Scan(&r.WaitMins)
	if rows, err := e.db.Query(`SELECT name, COUNT(*) FROM runs WHERE ok=0 AND ts>=? AND ts<? GROUP BY name`, from, to); err == nil {
		for rows.Next() {
			var n string
			var c int
			rows.Scan(&n, &c)
			r.Bad = append(r.Bad, fmt.Sprintf("%s failed %d time%s", n, c, plural(c)))
		}
		rows.Close()
	}
	r.Text = fmt.Sprintf("%d agent%s, %d commit%s, $%.2f at API prices", len(r.Agents), plural(len(r.Agents)), len(r.Commits), plural(len(r.Commits)), r.USD)
	if r.Peak5 > 0 {
		r.Text += fmt.Sprintf(", 5-hour limit peaked at %.0f%%", r.Peak5)
	}
	if len(r.Bad) > 0 {
		r.Text += ". " + strings.Join(r.Bad, ", ")
	}
	return r, nil
}

func (e *Engine) recapTick() {
	h := e.cfg().Notify.RecapHour
	n := time.Now()
	day := n.Format("2006-01-02")
	if h < 0 || n.Hour() < h || e.kvGet("recap") == day {
		return
	}
	e.kvSet("recap", day)
	if r, err := e.Recap(day); err == nil && len(r.Agents) > 0 {
		e.notify("recap", "", "Today's agents", r.Text)
	}
}

type Suggestion struct {
	Title string `json:"title"`
	Why   string `json:"why"`
	How   string `json:"how"`
}

// Suggest looks for things you do over and over. It only ever proposes.
func (e *Engine) Suggest() []Suggestion {
	out := []Suggestion{}
	since := nowMs() - 30*24*3600e3
	if rows, err := e.db.Query(`SELECT title, body FROM events WHERE kind='answer' AND ts>?`, since); err == nil {
		yes, no := map[string]int{}, map[string]int{}
		for rows.Next() {
			var t, b string
			rows.Scan(&t, &b)
			tool, cmd, _ := strings.Cut(b, "\n")
			if tool == "AskUserQuestion" || tool == "ExitPlanMode" {
				continue
			}
			k := tool
			if f := strings.Fields(cmd); tool == "Bash" && len(f) > 0 {
				k = "Bash(" + strings.Join(f[:min(2, len(f))], " ") + " *)"
			}
			if strings.HasPrefix(t, "approved") {
				yes[k]++
			} else {
				no[k]++
			}
		}
		rows.Close()
		for k, n := range yes {
			// One refusal means the prompt is doing its job, so leave it alone.
			if n >= 5 && no[k] == 0 {
				out = append(out, Suggestion{"Stop asking about " + k, fmt.Sprintf("You approved it all %d times in the last 30 days.", n), "In Claude Code, run /permissions and allow " + k})
			}
		}
	}
	if rows, err := e.db.Query(`SELECT text, COUNT(DISTINCT session) n FROM docs WHERE kind='you' AND ts>? AND length(text)>25 GROUP BY lower(text) HAVING n>=3 ORDER BY n DESC LIMIT 8`, since); err == nil {
		for rows.Next() {
			var t string
			var n int
			rows.Scan(&t, &n)
			out = append(out, Suggestion{"Make a skill of: " + clip(t, 80), fmt.Sprintf("You typed it in %d different sessions.", n), "Ask Claude Code to turn it into a skill you can call by name"})
		}
		rows.Close()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Title < out[j].Title })
	return out
}

// observe notes which allowed app is in front. It is off until you turn it on,
// records nothing about apps you didn't list, and never looks at the screen.
func (e *Engine) observe() {
	c := e.cfg().Observer
	if !c.On || !isMac {
		return
	}
	if _, err := os.Stat(filepath.Join(Home(), "observer-off")); err == nil {
		return
	}
	app, err := run(3*time.Second, "", "osascript", "-e", `tell application "System Events" to name of first process whose frontmost is true`)
	app = strings.TrimSpace(app)
	if err != nil {
		return
	}
	for _, a := range c.Allow {
		if strings.EqualFold(a, app) {
			key := "focus:" + time.Now().Format("2006-01-02") + ":" + app
			var n int
			fmt.Sscan(e.kvGet(key), &n)
			e.kvSet(key, fmt.Sprint(n+5))
		}
	}
}

func (e *Engine) Focus(day string) []Slice {
	out := []Slice{}
	rows, err := e.db.Query(`SELECT k,v FROM kv WHERE k LIKE 'focus:'||?||':%'`, day)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		rows.Scan(&k, &v)
		p := strings.SplitN(k, ":", 3)
		out = append(out, Slice{Name: p[2], USD: num(v) / 60})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].USD > out[j].USD })
	return out
}

// Prune drops the long text of old notifications and prompts. Answers, stops
// and runs are kept: they are the record of who approved what.
func (e *Engine) Prune(days int, apply bool) (int64, error) {
	cut := time.Now().AddDate(0, 0, -max(1, days)).UnixMilli()
	const w = ` FROM events WHERE ts<? AND kind IN ('notify','state') AND body<>''`
	var n int64
	e.db.QueryRow(`SELECT COUNT(*)`+w, cut).Scan(&n)
	if !apply {
		return n, nil
	}
	_, err := e.db.Exec(`UPDATE events SET body='' WHERE id IN (SELECT id`+w+`)`, cut)
	if err == nil {
		_, err = e.db.Exec(`VACUUM`)
	}
	return n, err
}

// ---- other tools ----

// Maker describes a coding agent muster doesn't read natively. Add more by
// dropping a JSON file in ~/.muster/agents.
type Maker struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Start   []string `json:"start"`   // {prompt} is replaced
	Process string   `json:"process"` // command name to look for
	Found   bool     `json:"found"`
}

func Makers() []Maker {
	m := []Maker{
		{Name: "claude", Label: "Claude Code", Start: []string{"claude", "--bg", "{prompt}"}},
		{Name: "codex", Label: "Codex", Start: []string{"codex", "{prompt}"}, Process: "codex"},
		{Name: "cursor", Label: "Cursor", Start: []string{"cursor-agent", "{prompt}"}, Process: "cursor-agent"},
		{Name: "grok", Label: "Grok", Start: []string{"grok", "{prompt}"}, Process: "grok"},
		{Name: "gemini", Label: "Gemini CLI", Start: []string{"gemini", "-i", "{prompt}"}, Process: "gemini"},
		{Name: "opencode", Label: "OpenCode", Start: []string{"opencode", "--prompt", "{prompt}"}, Process: "opencode"},
		{Name: "aider", Label: "Aider", Start: []string{"aider", "--message", "{prompt}"}, Process: "aider"},
	}
	files, _ := filepath.Glob(filepath.Join(Home(), "agents", "*.json"))
	for _, f := range files {
		var x Maker
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &x) == nil && x.Name != "" && len(x.Start) > 0 {
			x.Label = first(x.Label, x.Name)
			out := m[:0]
			for _, y := range m {
				if y.Name != x.Name {
					out = append(out, y)
				}
			}
			m = append(out, x)
		}
	}
	for i := range m {
		_, err := exec.LookPath(m[i].Start[0])
		m[i].Found = err == nil
	}
	return m
}

// startOther runs any other tool inside tmux, so its screen can be mirrored
// and typed into like the rest.
func (e *Engine) startOther(r StartReq, dir string) (string, error) {
	for _, m := range Makers() {
		if m.Name != r.Agent {
			continue
		}
		if !m.Found {
			return "", errors.New(m.Label + " isn't installed (looked for " + m.Start[0] + ")")
		}
		var parts []string
		for _, a := range m.Start {
			parts = append(parts, shq(strings.ReplaceAll(a, "{prompt}", r.Prompt)))
		}
		id := fmt.Sprintf("%s-%x", m.Name, time.Now().UnixMilli())
		out, err := run(6*time.Second, "", "tmux", "new-session", "-d", "-s", id, "-x", "140", "-y", "45", "-c", dir, "-P", "-F", "#{pane_id} #{pane_pid}", strings.Join(parts, " "))
		if err != nil {
			return "", errors.New("could not open tmux, which other tools need: " + err.Error())
		}
		f := Foreign{ID: id, Agent: m.Name, Name: first(r.Name, clip(r.Prompt, 40)), State: "working", Dir: dir}
		fmt.Sscan(out, &f.Pane, &f.PID)
		if m.Name != "codex" { // Codex sessions are read from its own files
			err = e.Foreign(f)
		}
		e.Event("start", id, "You started "+m.Label+": "+clip(r.Prompt, 120), r.Prompt)
		return id, err
	}
	return "", errors.New("muster doesn't know an agent called " + r.Agent)
}

// Wall mirrors every reachable screen at once.
func (e *Engine) Wall() map[string]string {
	out := map[string]string{}
	for _, a := range e.State().Agents {
		if a.Live && (a.Reach == "tmux" || a.Reach == "attach") && len(out) < 12 {
			if p, err := e.Pane(a.ID); err == nil {
				out[a.ID] = p
			}
		}
	}
	return out
}
