package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ---- queue ----

type Task struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Detail  string `json:"detail"`
	Dir     string `json:"dir"`
	Model   string `json:"model"`
	State   string `json:"state"` // open, claimed, done, dropped
	Auto    bool   `json:"auto"`  // autopilot may start it
	Worker  string `json:"worker"`
	Token   int64  `json:"token"`
	Lease   int64  `json:"lease"`
	Result  string `json:"result"`
	Created int64  `json:"created"`
	Updated int64  `json:"updated"`
}

const taskCols = `id,title,detail,dir,model,state,auto,worker,token,COALESCE(lease,0),result,created,updated`

func scanTask(r interface{ Scan(...any) error }) (t Task, err error) {
	err = r.Scan(&t.ID, &t.Title, &t.Detail, &t.Dir, &t.Model, &t.State, &t.Auto, &t.Worker, &t.Token, &t.Lease, &t.Result, &t.Created, &t.Updated)
	return
}

func (e *Engine) Tasks() ([]Task, error) {
	out := []Task{}
	rows, err := e.db.Query(`SELECT ` + taskCols + ` FROM tasks ORDER BY CASE state WHEN 'claimed' THEN 0 WHEN 'open' THEN 1 ELSE 2 END, CASE WHEN state='open' THEN id ELSE -updated END LIMIT 200`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return out, err
		}
		out = append(out, t)
	}
	return out, nil
}

func (e *Engine) AddTask(t Task) (int64, error) {
	if strings.TrimSpace(t.Title) == "" {
		return 0, errors.New("a task needs a title")
	}
	n := nowMs()
	r, err := e.db.Exec(`INSERT INTO tasks(title,detail,dir,model,state,auto,worker,result,created,updated) VALUES(?,?,?,?,'open',?,'','',?,?)`, t.Title, t.Detail, t.Dir, t.Model, t.Auto, n, n)
	if err != nil {
		return 0, err
	}
	e.Kick()
	return r.LastInsertId()
}

// ClaimTask hands one task to one worker. The whole claim is a single UPDATE,
// so two workers can never both get it. The token goes up on every claim, and
// a worker whose lease ran out can't report a result over its replacement.
func (e *Engine) ClaimTask(id int64, worker string, lease time.Duration) (Task, error) {
	n := nowMs()
	q := `UPDATE tasks SET state='claimed', worker=?, token=token+1, lease=?, updated=? WHERE id=(SELECT id FROM tasks WHERE (state='open' OR (state='claimed' AND lease<?)) AND (?=0 OR id=?) ORDER BY id LIMIT 1) RETURNING ` + taskCols
	t, err := scanTask(e.db.QueryRow(q, worker, n+lease.Milliseconds(), n, n, id, id))
	if err != nil {
		return t, errors.New("nothing to claim")
	}
	e.Event("task", worker, "Claimed: "+t.Title, "")
	e.Kick()
	return t, nil
}

func (e *Engine) FinishTask(id, token int64, result string) error {
	r, err := e.db.Exec(`UPDATE tasks SET state='done', result=?, updated=? WHERE id=? AND token=? AND state='claimed'`, result, nowMs(), id, token)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errors.New("you no longer hold this task: someone else claimed it or it is finished")
	}
	e.Event("task", "", fmt.Sprintf("Finished task %d", id), result)
	e.Kick()
	return nil
}

func (e *Engine) SetTask(id int64, state string) error {
	if state != "open" && state != "dropped" && state != "done" {
		return errors.New("a task can be open, done or dropped")
	}
	_, err := e.db.Exec(`UPDATE tasks SET state=?, token=token+1, worker=CASE WHEN ?='open' THEN '' ELSE worker END, updated=? WHERE id=?`, state, state, nowMs(), id)
	e.Kick()
	return err
}

// StartTask opens an agent on one queued task.
func (e *Engine) StartTask(id int64) (string, error) {
	t, err := e.ClaimTask(id, "starting", 12*time.Hour)
	if err != nil {
		return "", err
	}
	p := t.Title
	if t.Detail != "" {
		p += "\n\n" + t.Detail
	}
	bg, err := e.Start(StartReq{Prompt: p, Dir: t.Dir, Name: t.Title, Model: t.Model})
	if err != nil {
		e.db.Exec(`UPDATE tasks SET state='open', auto=0, worker='', result=?, updated=? WHERE id=? AND token=?`, "Could not start: "+err.Error(), nowMs(), t.ID, t.Token)
		return "", err
	}
	_, err = e.db.Exec(`UPDATE tasks SET worker=? WHERE id=? AND token=?`, bg, t.ID, t.Token)
	return bg, err
}

// autopilot closes tasks whose agent finished and, when you turned it on,
// starts the next one while there is room under your plan limits.
func (e *Engine) autopilot() {
	st := e.State()
	if !st.Ready || os.Getenv("MUSTER_DEMO") != "" {
		return
	}
	ts, _ := e.Tasks()
	busy := 0
	for _, a := range st.Agents {
		if a.State == "working" {
			busy++
		}
	}
	for _, t := range ts {
		if t.State != "claimed" || t.Worker == "" || nowMs()-t.Updated < 20e3 {
			continue
		}
		for _, a := range st.Agents {
			if a.BG == t.Worker && a.State == "done" && a.Last > t.Updated {
				e.FinishTask(t.ID, t.Token, clip(a.LastText, 2000))
			}
		}
	}
	c := e.cfg().Autopilot
	if !c.On || busy >= max(1, c.Max) {
		return
	}
	known := false
	for _, l := range st.Limits {
		if l.Window == "5h" {
			known = true
			if l.Pct >= c.BelowPct {
				return
			}
		}
		if l.Window == "7d" && l.Pct >= 95 {
			return
		}
	}
	if !known { // never spend a plan it can't see
		return
	}
	for _, t := range ts {
		if t.State == "open" && t.Auto {
			if _, err := e.StartTask(t.ID); err != nil {
				e.Event("autopilot", "", "Could not start: "+t.Title, err.Error())
			}
			return
		}
	}
}

// ---- file claims ----

func under(a, b string) bool { return a == b || strings.HasPrefix(b, strings.TrimSuffix(a, "/")+"/") }

func (e *Engine) liveClaims() map[string]string {
	m := map[string]string{}
	rows, err := e.db.Query(`SELECT path, session FROM claims WHERE lease>?`, nowMs())
	if err != nil {
		return m
	}
	defer rows.Close()
	for rows.Next() {
		var p, s string
		rows.Scan(&p, &s)
		m[p] = s
	}
	return m
}

var claimMu = make(chan struct{}, 1)

// ClaimFiles takes all of the paths or none of them. A folder conflicts with
// anything inside it, both ways.
func (e *Engine) ClaimFiles(session, cwd string, paths []string, lease time.Duration) (int64, error) {
	if session == "" || len(paths) == 0 {
		return 0, errors.New("a session and at least one path are required")
	}
	claimMu <- struct{}{}
	defer func() { <-claimMu }()
	held := e.liveClaims()
	var clean, taken []string
	for _, p := range paths {
		p = expand(p)
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		p = filepath.Clean(p)
		clean = append(clean, p)
		for h, who := range held {
			if who != session && (under(h, p) || under(p, h)) {
				taken = append(taken, short(h)+" is held by "+e.nameOf(who))
			}
		}
	}
	if len(taken) > 0 {
		return 0, errors.New(strings.Join(taken, "; "))
	}
	tx, err := e.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int64
	if err = tx.QueryRow(`INSERT INTO counters VALUES('claim',1) ON CONFLICT(name) DO UPDATE SET n=n+1 RETURNING n`).Scan(&n); err != nil {
		return 0, err
	}
	for _, p := range clean {
		if _, err = tx.Exec(`INSERT INTO claims VALUES(?,?,?,?) ON CONFLICT(path) DO UPDATE SET session=excluded.session, token=excluded.token, lease=excluded.lease`, p, session, n, nowMs()+lease.Milliseconds()); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

func (e *Engine) ReleaseFiles(session string, token int64) error {
	r, err := e.db.Exec(`DELETE FROM claims WHERE session=? AND token=?`, session, token)
	if err == nil {
		if n, _ := r.RowsAffected(); n == 0 {
			err = errors.New("you no longer hold those files")
		}
	}
	return err
}
func (e *Engine) ReleaseAll(session string) { e.db.Exec(`DELETE FROM claims WHERE session=?`, session) }

func (e *Engine) heldByOther(path, session string) (string, bool) {
	for p, who := range e.liveClaims() {
		if who != session && under(p, path) {
			return e.nameOf(who), true
		}
	}
	return "", false
}

func (e *Engine) nameOf(session string) string {
	if a := e.Agent(session); a != nil {
		return a.Name
	}
	return "session " + session[:min(8, len(session))]
}

type Claim struct {
	Path    string `json:"path"`
	Session string `json:"session"`
	Name    string `json:"name"`
}

func (e *Engine) Claims() []Claim {
	out := []Claim{}
	for p, s := range e.liveClaims() {
		out = append(out, Claim{short(p), s, e.nameOf(s)})
	}
	return out
}

// ---- crew ----

type Role struct {
	Name  string `json:"name"`
	State string `json:"state"` // done, ready, running, waiting
	BG    string `json:"bg,omitempty"`
	Brief string `json:"brief"`
}
type Crew struct {
	Slug    string            `json:"slug"`
	Task    string            `json:"task"`
	Dir     string            `json:"dir"`
	Size    string            `json:"size"`
	Why     string            `json:"why"`
	Auto    bool              `json:"auto"` // open each role when the one before it is done
	Started map[string]string `json:"started"`
	Created int64             `json:"created"`
	Roles   []Role            `json:"roles"`
}

var org = map[string][]string{"solo": {"executor"}, "pair": {"executor", "reviewer"}, "team": {"planner", "executor", "verifier", "reviewer"}}
var briefs = map[string]string{
	"planner":  "Plan the task. Read the code it touches, then write the steps, the files each one changes, the risks and how to check the result. Change no code.",
	"executor": "Do the task. If there is a plan, follow it, and say where you had to leave it.",
	"verifier": "Check the work by running it. Run the tests and try the change yourself. Report what you ran and what happened. Don't fix anything.",
	"reviewer": "Review the diff with fresh eyes. Look for bugs, missing cases and anything the task asked for that isn't there. List what must change and what is only a suggestion.",
}

var bigWords = regexp.MustCompile(`(?i)\b(migrat|refactor|redesign|architect|rewrite|auth|payment|security|database|schema|across|entire|end.to.end|integrat)`)
var smallWords = regexp.MustCompile(`(?i)\b(typo|rename|comment|readme|bump|format|lint|wording|color|colour)`)

// Grade picks how many agents a task deserves. Most deserve one.
func Grade(task string) (size, why string) {
	n, big := len(strings.Fields(task)), len(bigWords.FindAllString(task, -1))
	switch {
	case smallWords.MatchString(task) && big == 0:
		return "solo", "small, contained change"
	case big >= 2 || n > 120:
		return "team", "touches several parts or is risky to get wrong"
	case big == 1 || n > 35:
		return "pair", "worth a second look"
	}
	return "solo", "one agent can hold all of it"
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

func runsDir() string { return filepath.Join(Home(), "runs") }

func (e *Engine) PlanCrew(task, dir, size string, auto bool) (Crew, error) {
	task = strings.TrimSpace(task)
	if task == "" {
		return Crew{}, errors.New("describe the task")
	}
	g, why := Grade(task)
	if size == "" {
		size = g
	} else {
		why = "you chose this size"
	}
	if org[size] == nil {
		return Crew{}, errors.New("size must be solo, pair or team")
	}
	slug := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(clip(task, 40)), "-"), "-") + time.Now().Format("-0102-150405")
	c := Crew{Slug: slug, Task: task, Dir: expand(dir), Size: size, Why: why, Auto: auto, Started: map[string]string{}, Created: nowMs()}
	return c, e.saveCrew(c)
}

func (e *Engine) saveCrew(c Crew) error {
	c.Roles = nil
	b, _ := json.MarshalIndent(c, "", "  ")
	return writeFile(filepath.Join(runsDir(), c.Slug, "crew.json"), b, 0o600)
}

func (e *Engine) loadCrew(slug string) (Crew, error) {
	var c Crew
	if notSlug.MatchString(strings.ReplaceAll(slug, "-", "")) || slug == "" {
		return c, errors.New("no such crew")
	}
	b, err := os.ReadFile(filepath.Join(runsDir(), slug, "crew.json"))
	if err != nil {
		return c, errors.New("no such crew")
	}
	if err = json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	prev := true
	for _, r := range org[c.Size] {
		x := Role{Name: r, Brief: briefs[r], BG: c.Started[r], State: "waiting"}
		st, err := os.Stat(filepath.Join(runsDir(), slug, r+".md"))
		done := err == nil && st.Size() > 0
		switch {
		case done:
			x.State = "done"
		case x.BG != "":
			x.State = "running"
		case prev:
			x.State = "ready"
		}
		prev = done
		c.Roles = append(c.Roles, x)
	}
	return c, nil
}

func (e *Engine) Crews() []Crew {
	out := []Crew{}
	files, _ := filepath.Glob(filepath.Join(runsDir(), "*", "crew.json"))
	for i := len(files) - 1; i >= 0; i-- {
		if c, err := e.loadCrew(filepath.Base(filepath.Dir(files[i]))); err == nil {
			out = append(out, c)
		}
	}
	return out
}

// Artifact is what one role handed to the next. You can read or edit it before
// opening the next role.
func (e *Engine) Artifact(slug, role string) (string, error) {
	if _, err := e.loadCrew(slug); err != nil || briefs[role] == "" {
		return "", errors.New("no such crew or role")
	}
	b, err := os.ReadFile(filepath.Join(runsDir(), slug, role+".md"))
	return string(b), err
}

func (e *Engine) NextRole(slug string) (string, error) {
	c, err := e.loadCrew(slug)
	if err != nil {
		return "", err
	}
	var in []string
	for _, r := range c.Roles {
		f := filepath.Join(runsDir(), slug, r.Name+".md")
		if r.State == "done" {
			in = append(in, f)
			continue
		}
		if r.State != "ready" {
			return "", errors.New("the " + r.Name + " hasn't handed over yet")
		}
		p := "You are the " + r.Name + " on this task:\n\n" + c.Task + "\n\n" + r.Brief
		if len(in) > 0 {
			p += "\n\nRead first, in order: " + strings.Join(in, ", ")
		}
		p += "\n\nWhen you finish, write your handover to " + f + ". The next person starts from that file alone."
		bg, err := e.Start(StartReq{Prompt: p, Dir: c.Dir, Name: r.Name + ": " + clip(c.Task, 40)})
		if err != nil {
			return "", err
		}
		c.Started[r.Name] = bg
		return bg, e.saveCrew(c)
	}
	return "", errors.New("every role is done")
}

func (e *Engine) crewTick() {
	for _, c := range e.Crews() {
		if !c.Auto || nowMs()-c.Created > 48*3600e3 {
			continue
		}
		for _, r := range c.Roles {
			if r.State == "ready" {
				if _, err := e.NextRole(c.Slug); err != nil {
					e.note("crew "+c.Slug, err)
				}
				break
			}
		}
	}
}

// ---- asking Claude for one answer, on your plan ----

// AskClaude runs one headless prompt through the signed-in Claude Code. extra
// flags come only from muster's own code.
func (e *Engine) AskClaude(limit time.Duration, model, prompt string, extra ...string) (string, error) {
	args := []string{"-p", "--output-format", "json", "--permission-prompts", "none"}
	if model != "" {
		args = append(args, "--model", model)
	}
	args = append(append(args, extra...), "--", prompt)
	out, err := run(limit, userHome(), e.claude, args...)
	var r struct {
		Result string `json:"result"`
		Err    bool   `json:"is_error"`
	}
	if json.Unmarshal([]byte(out), &r) == nil {
		if r.Err {
			return "", errors.New(clip(r.Result, 300))
		}
		return r.Result, nil
	}
	if err == nil {
		err = errors.New("Claude Code gave no answer")
	}
	return "", err
}

type RouteResult struct {
	Answer string   `json:"answer"`
	Model  string   `json:"model"`
	Tried  []string `json:"tried"`
}

// Route asks the cheapest model first and moves up only when the answer fails
// the check. The check is all it knows, so it can't tell a wrong answer that
// has the right shape.
func (e *Engine) Route(prompt, must string) (RouteResult, error) {
	var re *regexp.Regexp
	if must != "" {
		var err error
		if re, err = regexp.Compile(must); err != nil {
			return RouteResult{}, err
		}
	}
	var res RouteResult
	var last error
	for _, m := range []string{"haiku", "sonnet", "opus"} {
		res.Tried = append(res.Tried, m)
		a, err := e.AskClaude(5*time.Minute, m, prompt)
		if err != nil {
			last = err
			continue
		}
		res.Answer, res.Model, last = a, m, nil
		if strings.TrimSpace(a) != "" && (re == nil || re.MatchString(a)) {
			return res, nil
		}
		last = errors.New("no model passed the check")
	}
	return res, last
}

type EvalTask struct {
	Prompt string `json:"prompt"`
	Expect string `json:"expect"` // regular expression the answer must match
}
type EvalRow struct {
	Model  string `json:"model"`
	Passed int    `json:"passed"`
	Total  int    `json:"total"`
	Errors int    `json:"errors"`
	Secs   int64  `json:"secs"`
}

func (e *Engine) Eval(file string, models []string) ([]EvalRow, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var ts []EvalTask
	if err = json.Unmarshal(b, &ts); err != nil {
		return nil, err
	}
	var out []EvalRow
	for _, m := range models {
		r := EvalRow{Model: m, Total: len(ts)}
		t0 := time.Now()
		for _, t := range ts {
			re, err := regexp.Compile(t.Expect)
			if err != nil {
				return nil, err
			}
			a, err := e.AskClaude(5*time.Minute, m, t.Prompt)
			if err != nil {
				r.Errors++
			} else if re.MatchString(a) {
				r.Passed++
			}
		}
		r.Secs = int64(time.Since(t0).Seconds())
		out = append(out, r)
	}
	return out, nil
}
