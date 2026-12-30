package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Automation is one scheduled job you expect to deliver something. "every" and
// "grace" are durations such as 24h; muster calls it late when neither is met.
type Automation struct {
	Name   string `json:"name"`
	What   string `json:"what"`
	Every  string `json:"every"`
	Grace  string `json:"grace,omitempty"`
	Home   string `json:"home,omitempty"` // where an agent should be opened to fix it
	Probe  string `json:"probe"`          // launchd, log, file, json, github, http, process, systemd, command, beat
	Target string `json:"target"`         // label, path or glob, repo/workflow, url, pattern
	OK     string `json:"ok,omitempty"`   // log: a line matching this is a delivery
	Fail   string `json:"fail,omitempty"` // log: a line matching this is a failure
	Field  string `json:"field,omitempty"`
	Log    string `json:"log,omitempty"` // launchd: read deliveries from this log too
}

type Health struct {
	Automation
	Status  string `json:"status"` // ok, late, failing, down, unknown
	Note    string `json:"note"`
	Last    int64  `json:"last"`
	Checked int64  `json:"checked"`
	Runs    []Run  `json:"runs"`
}
type Run struct {
	TS   int64  `json:"ts"`
	OK   bool   `json:"ok"`
	Note string `json:"note"`
}

func rosterPath() string { return filepath.Join(Home(), "automations.json") }

func Roster() ([]Automation, error) {
	b, err := os.ReadFile(rosterPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r []Automation
	if err = json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("automations.json: %w", err)
	}
	// One bad entry fails the load. Skipping it would leave a job unwatched
	// with nothing on screen to say so.
	var bad []string
	for _, a := range r {
		if a.Name == "" {
			bad = append(bad, "an entry has no name")
		}
		if _, ok := probes[a.Probe]; !ok {
			bad = append(bad, a.Name+": unknown probe "+strconv.Quote(a.Probe))
		}
		for _, d := range []string{a.Every, a.Grace} {
			if _, err := time.ParseDuration(d); d != "" && err != nil {
				bad = append(bad, a.Name+": "+err.Error())
			}
		}
	}
	if bad != nil {
		return nil, errors.New("automations.json: " + strings.Join(bad, "; "))
	}
	return r, nil
}

func SaveRoster(r []Automation) error {
	b, _ := json.MarshalIndent(r, "", "  ")
	return writeFile(rosterPath(), b, 0o600)
}

// verdict is what a probe learned. No runs and no error means "never seen".
type verdict struct {
	runs []Run
	down string // for services: why it isn't up
	up   bool   // for services: it is, and lateness doesn't apply
}

var probes map[string]func(*Engine, Automation) (verdict, error)

func init() {
	probes = map[string]func(*Engine, Automation) (verdict, error){
		"launchd": probeLaunchd, "log": probeLog, "file": probeFile, "json": probeJSON, "github": probeGitHub,
		"http": probeHTTP, "process": probeProcess, "systemd": probeSystemd, "command": probeCommand, "beat": probeBeat,
	}
}

var stamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2})?(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)

func parseStamp(s string) int64 {
	m := stamp.FindString(s)
	for _, f := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05-0700"} {
		if t, err := time.Parse(f, m); err == nil {
			return t.UnixMilli()
		}
	}
	for _, f := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(f, m, time.Local); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

func probeLog(_ *Engine, a Automation) (verdict, error) {
	var v verdict
	path := expand(first(a.Log, a.Target))
	f, err := os.Open(path)
	if err != nil {
		return v, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return v, err
	}
	ok, err := regexp.Compile(first(a.OK, `(?i)\b(done|finished|completed|success)`))
	if err != nil {
		return v, err
	}
	bad, err := regexp.Compile(first(a.Fail, `(?i)\b(error|failed|traceback|fatal)`))
	if err != nil {
		return v, err
	}
	n := min(st.Size(), 512<<10)
	b := make([]byte, n)
	if _, err = f.ReadAt(b, st.Size()-n); err != nil {
		return v, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if g, w := ok.MatchString(l), bad.MatchString(l); g || w {
			ts := parseStamp(l)
			if ts == 0 { // no time on the line: the file's own time is only right for the newest
				ts = st.ModTime().UnixMilli()
			}
			v.runs = append(v.runs, Run{ts, g, clip(l, 160)})
		}
	}
	return v, nil
}

func probeLaunchd(e *Engine, a Automation) (verdict, error) {
	var v verdict
	out, err := run(5*time.Second, "", "launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), a.Target))
	if err != nil {
		return v, errors.New("launchd doesn't have " + a.Target + " loaded")
	}
	get := func(k string) string {
		for _, l := range strings.Split(out, "\n") {
			if x, ok := strings.CutPrefix(strings.TrimSpace(l), k+" = "); ok {
				return x
			}
		}
		return ""
	}
	if a.Log != "" {
		if v, err = probeLog(e, a); err != nil {
			return v, err
		}
	}
	// launchd counts runs and keeps the last exit code, but no times. A run is
	// dated by when muster first saw the count go up.
	key := "launchd:" + a.Name
	n, code := get("runs"), get("last exit code")
	if old := e.kvGet(key); n != "" && old != n {
		e.kvSet(key, n)
		if old != "" {
			v.runs = append(v.runs, Run{nowMs(), strings.HasPrefix(code, "0") || code == "(never exited)", "exit code " + code})
		}
	}
	if a.Every == "" {
		v.up = get("state") == "running"
		if !v.up {
			v.down = "not running, last exit code " + code
		}
	}
	return v, nil
}

func probeFile(_ *Engine, a Automation) (verdict, error) {
	files, err := filepath.Glob(expand(a.Target))
	if err != nil {
		return verdict{}, err
	}
	var v verdict
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			v.runs = append(v.runs, Run{st.ModTime().UnixMilli(), true, filepath.Base(f)})
		}
	}
	return v, nil
}

func dig(v any, path string) any {
	for _, k := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

func anyTime(v any) int64 {
	if f, ok := v.(float64); ok {
		if f < 1e11 {
			f *= 1000
		}
		return int64(f)
	}
	return parseStamp(fmt.Sprint(v))
}

func probeJSON(_ *Engine, a Automation) (verdict, error) {
	b, err := os.ReadFile(expand(a.Target))
	if err != nil {
		return verdict{}, err
	}
	var x any
	if err = json.Unmarshal(b, &x); err != nil {
		return verdict{}, err
	}
	ts := anyTime(dig(x, a.Field))
	if ts == 0 {
		return verdict{}, errors.New("no time found at " + a.Field)
	}
	return verdict{runs: []Run{{ts, true, ""}}}, nil
}

func probeHTTP(_ *Engine, a Automation) (verdict, error) {
	c := http.Client{Timeout: 8 * time.Second}
	r, err := c.Get(a.Target)
	if err != nil {
		return verdict{down: "no answer"}, nil
	}
	defer r.Body.Close()
	if r.StatusCode >= 400 {
		return verdict{down: r.Status}, nil
	}
	if a.Field == "" {
		return verdict{up: true}, nil
	}
	var x any
	if err = json.NewDecoder(r.Body).Decode(&x); err != nil {
		return verdict{}, err
	}
	ts := anyTime(dig(x, a.Field))
	if ts == 0 {
		return verdict{}, errors.New("no time found at " + a.Field)
	}
	return verdict{runs: []Run{{ts, true, ""}}}, nil
}

func probeGitHub(_ *Engine, a Automation) (verdict, error) {
	i := strings.LastIndex(a.Target, "/")
	if strings.Count(a.Target, "/") != 2 {
		return verdict{}, errors.New("target must look like owner/repo/workflow.yml")
	}
	out, err := run(15*time.Second, "", "gh", "api", "repos/"+a.Target[:i]+"/actions/workflows/"+a.Target[i+1:]+"/runs?per_page=20")
	if err != nil {
		return verdict{}, err
	}
	var x struct {
		R []struct {
			Conclusion string    `json:"conclusion"`
			Updated    time.Time `json:"updated_at"`
			Title      string    `json:"display_title"`
		} `json:"workflow_runs"`
	}
	if err = json.Unmarshal([]byte(out), &x); err != nil {
		return verdict{}, err
	}
	var v verdict
	for _, r := range x.R {
		if r.Conclusion != "" && r.Conclusion != "skipped" && r.Conclusion != "cancelled" {
			v.runs = append(v.runs, Run{r.Updated.UnixMilli(), r.Conclusion == "success", first(r.Title, r.Conclusion)})
		}
	}
	return v, nil
}

func probeProcess(_ *Engine, a Automation) (verdict, error) {
	out, err := run(4*time.Second, "", "ps", "-axo", "command=")
	if err != nil {
		return verdict{}, err
	}
	re, err := regexp.Compile(a.Target)
	if err != nil {
		return verdict{}, err
	}
	for _, l := range strings.Split(out, "\n") {
		if re.MatchString(l) {
			return verdict{up: true}, nil
		}
	}
	return verdict{down: "not running"}, nil
}

func probeSystemd(_ *Engine, a Automation) (verdict, error) {
	out, err := run(5*time.Second, "", "systemctl", "--user", "show", a.Target, "-p", "Result,ExecMainExitTimestamp,ActiveState")
	if err != nil {
		return verdict{}, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", m["ExecMainExitTimestamp"])
	if err != nil {
		return verdict{up: m["ActiveState"] == "active"}, nil
	}
	return verdict{runs: []Run{{t.UnixMilli(), m["Result"] == "success", m["Result"]}}}, nil
}

// probeCommand runs your own check. It comes from a file only you write.
func probeCommand(_ *Engine, a Automation) (verdict, error) {
	out, err := run(30*time.Second, expand(a.Home), "/bin/sh", "-c", a.Target)
	if a.Every == "" {
		if err != nil {
			return verdict{down: err.Error()}, nil
		}
		return verdict{up: true}, nil
	}
	ts := parseStamp(out)
	if ts == 0 {
		ts = nowMs()
	}
	return verdict{runs: []Run{{ts, err == nil, clip(out, 160)}}}, nil
}

func probeBeat(e *Engine, a Automation) (verdict, error) {
	var r Run
	if e.db.QueryRow(`SELECT ts,ok,note FROM beats WHERE name=?`, a.Name).Scan(&r.TS, &r.OK, &r.Note) != nil {
		return verdict{}, nil
	}
	return verdict{runs: []Run{r}}, nil
}

// Beat lets a job muster can't see report that it ran.
func (e *Engine) Beat(name string, ok bool, note string) error {
	n := nowMs()
	_, err := e.db.Exec(`INSERT INTO beats VALUES(?,?,?,?) ON CONFLICT(name) DO UPDATE SET ts=excluded.ts, ok=excluded.ok, note=excluded.note`, name, n, ok, clip(note, 300))
	if err == nil {
		_, err = e.db.Exec(`INSERT OR IGNORE INTO runs VALUES(?,?,?,?)`, name, n, ok, clip(note, 300))
	}
	return err
}

func judge(a Automation, v verdict, err error, last Run, now int64) (string, string) {
	if err != nil { // a failed check is never good news
		return "unknown", err.Error()
	}
	if v.down != "" {
		return "down", v.down
	}
	if v.up {
		return "ok", "running"
	}
	if last.TS == 0 {
		return "unknown", "no run seen yet"
	}
	if !last.OK {
		return "failing", last.Note
	}
	every, _ := time.ParseDuration(a.Every)
	grace, _ := time.ParseDuration(a.Grace)
	if every > 0 && now-last.TS > (every+grace).Milliseconds() {
		return "late", "expected every " + a.Every + ", last delivered " + ago(now-last.TS)
	}
	return "ok", last.Note
}

func ago(d int64) string {
	switch m := d / 60e3; {
	case m < 1:
		return "just now"
	case m < 60:
		return fmt.Sprintf("%dm ago", m)
	case m < 48*60:
		return fmt.Sprintf("%dh ago", m/60)
	default:
		return fmt.Sprintf("%dd ago", m/1440)
	}
}

func (e *Engine) sweep() {
	e.crewTick()
	r, err := Roster()
	e.note("automations", err)
	now := nowMs()
	for _, a := range r {
		v, err := probes[a.Probe](e, a)
		for _, x := range v.runs {
			e.db.Exec(`INSERT OR IGNORE INTO runs VALUES(?,?,?,?)`, a.Name, x.TS, x.OK, x.Note)
		}
		var last Run
		e.db.QueryRow(`SELECT ts,ok,note FROM runs WHERE name=? ORDER BY ts DESC LIMIT 1`, a.Name).Scan(&last.TS, &last.OK, &last.Note)
		st, note := judge(a, v, err, last, now)
		var old string
		e.db.QueryRow(`SELECT status FROM health WHERE name=?`, a.Name).Scan(&old)
		e.db.Exec(`INSERT INTO health VALUES(?,?,?,?,?,?) ON CONFLICT(name) DO UPDATE SET status=excluded.status, note=excluded.note, last=excluded.last, checked=excluded.checked, changed=CASE WHEN health.status=excluded.status THEN health.changed ELSE excluded.changed END`,
			a.Name, st, note, last.TS, now, now)
		// Any change to a bad state is news, including late to failing.
		if key := "auto:" + a.Name; st == "ok" || st == "unknown" {
			e.clear(key)
		} else if old != st {
			e.clear(key)
			e.raise(Alert{Key: key, Kind: "automation", Text: a.Name + " is " + st + ": " + note, Go: "automations"})
		}
		if old != "" && old != st {
			e.Event("automation", "", a.Name+" went from "+old+" to "+st, note)
		}
	}
}

func (e *Engine) Automations() ([]Health, error) {
	r, err := Roster()
	out := []Health{}
	for _, a := range r {
		h := Health{Automation: a, Status: "unknown", Note: "not checked yet", Runs: []Run{}}
		e.db.QueryRow(`SELECT status,note,last,checked FROM health WHERE name=?`, a.Name).Scan(&h.Status, &h.Note, &h.Last, &h.Checked)
		if rows, err := e.db.Query(`SELECT ts,ok,note FROM runs WHERE name=? ORDER BY ts DESC LIMIT 40`, a.Name); err == nil {
			for rows.Next() {
				var x Run
				rows.Scan(&x.TS, &x.OK, &x.Note)
				h.Runs = append(h.Runs, x)
			}
			rows.Close()
		}
		out = append(out, h)
	}
	rank := map[string]int{"failing": 0, "down": 0, "late": 1, "unknown": 2, "ok": 3}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Status] < rank[out[j].Status] })
	return out, err
}

// FixAutomation opens an agent where the job lives, with what the check saw
// and no guess about the cause.
func (e *Engine) FixAutomation(name string) (string, error) {
	hs, err := e.Automations()
	if err != nil {
		return "", err
	}
	for _, h := range hs {
		if h.Name != name {
			continue
		}
		if h.Home == "" {
			return "", errors.New(name + " has no home folder in automations.json, so there is nowhere to open an agent")
		}
		p := fmt.Sprintf("The automation %q (%s) is %s.\nWhat the check saw: %s\nIt should run every %s. It is checked by: %s %s\n", h.Name, h.What, h.Status, h.Note, h.Every, h.Probe, h.Target)
		for i, r := range h.Runs {
			if i < 8 {
				p += fmt.Sprintf("- %s ok=%v %s\n", time.UnixMilli(r.TS).Format("Jan 2 15:04"), r.OK, r.Note)
			}
		}
		return e.Start(StartReq{Prompt: p + "\nFind out why and fix it. Read the logs before deciding.", Dir: h.Home, Name: "fix " + name})
	}
	return "", errors.New("no automation called " + name)
}

// FindAutomations suggests a first roster from the scheduled jobs already here.
func FindAutomations() []Automation {
	var out []Automation
	files, _ := filepath.Glob(filepath.Join(userHome(), "Library/LaunchAgents/*.plist"))
	for _, f := range files {
		js, err := run(4*time.Second, "", "plutil", "-convert", "json", "-o", "-", f)
		var p map[string]any
		if err != nil || json.Unmarshal([]byte(js), &p) != nil {
			continue
		}
		l := jstr(p, "Label")
		if l == "" || l == Label || strings.HasPrefix(l, "com.google.") || strings.HasPrefix(l, "com.apple.") {
			continue
		}
		a := Automation{Name: l, What: "launchd job", Probe: "launchd", Target: l, Home: jstr(p, "WorkingDirectory")}
		if s := jnum(p["StartInterval"]); s > 0 {
			a.Every, a.Grace = (time.Duration(s) * time.Second).String(), "4h"
		} else if p["StartCalendarInterval"] != nil {
			a.Every, a.Grace = "24h", "6h"
		}
		out = append(out, a)
	}
	return out
}
