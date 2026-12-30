// Package engine is everything muster knows and does. The terminal screen, the
// website and the command line are all thin views over it.
package engine

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const Version = "0.1.0"

// Home is where muster keeps its own files. It never writes anywhere else
// except the agent settings that `muster install` changes, after a backup.
func Home() string {
	if p := os.Getenv("MUSTER_HOME"); p != "" {
		return p
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".muster")
}

func userHome() string { h, _ := os.UserHomeDir(); return h }

type Config struct {
	Port    int    `json:"port"`
	Bind    string `json:"bind"`     // "local" or "tailnet"
	AskHold bool   `json:"ask_hold"` // let the dashboard answer permission prompts

	Theme string `json:"theme"` // the terminal screen: auto, light or dark

	DailyUSD     float64 `json:"daily_usd"`      // warn when a day passes this API-equivalent cost
	WarnPct      float64 `json:"warn_pct"`       // warn when a plan limit passes this
	BurnPctHour  float64 `json:"burn_pct_hour"`  // warn when one agent uses this much of the 5h limit per hour
	PlanUSDMonth float64 `json:"plan_usd_month"` // what the subscription costs, for comparison only

	Autopilot struct {
		On       bool    `json:"on"`
		Max      int     `json:"max"`
		BelowPct float64 `json:"below_pct"`
	} `json:"autopilot"`

	Notify struct {
		Mac         bool   `json:"mac"`
		SkipFocused bool   `json:"skip_focused"`
		NtfyURL     string `json:"ntfy_url,omitempty"`
		Discord     string `json:"discord_webhook,omitempty"`
		RecapHour   int    `json:"recap_hour"` // -1 turns the daily recap off
	} `json:"notify"`

	Observer struct {
		On    bool     `json:"on"`
		Allow []string `json:"allow"`
	} `json:"observer"`

	Panels []Panel         `json:"panels"`
	Prices map[string]Rate `json:"prices,omitempty"`
}

// Panel is another local dashboard shown as a tab on the website.
type Panel struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

func defaultConfig() Config {
	var c Config
	c.Port, c.Bind, c.AskHold = 7717, "local", true
	c.Theme = "auto"
	c.WarnPct, c.BurnPctHour = 80, 25
	c.Autopilot.Max, c.Autopilot.BelowPct = 2, 70
	c.Notify.Mac, c.Notify.SkipFocused, c.Notify.RecapHour = true, true, 18
	return c
}

func LoadConfig() (Config, error) {
	c := defaultConfig()
	b, err := os.ReadFile(filepath.Join(Home(), "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	return c, err
}

func SaveConfig(c Config) error {
	b, _ := json.MarshalIndent(c, "", "  ")
	return writeFile(filepath.Join(Home(), "config.json"), b, 0o600)
}

// writeFile replaces a file in one step so a crash never leaves half of it.
func writeFile(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Follow a symlink so a settings file kept in a dotfiles repo stays linked.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	tmp := path + ".muster-tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Token guards the local server. Anything that can read this file can act as you.
func Token() (string, error) {
	p := filepath.Join(Home(), "token")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	t := hex.EncodeToString(raw)
	return t, writeFile(p, []byte(t+"\n"), 0o600)
}

const schema = `
CREATE TABLE IF NOT EXISTS files(path TEXT PRIMARY KEY, off INTEGER);
CREATE TABLE IF NOT EXISTS usage(msg TEXT PRIMARY KEY, provider TEXT, account TEXT, session TEXT, sub TEXT, project TEXT, model TEXT, ts INTEGER,
  inp INTEGER, out INTEGER, cr INTEGER, cw5 INTEGER, cw1 INTEGER, usd REAL, priced INTEGER);
CREATE INDEX IF NOT EXISTS usage_ts ON usage(ts);
CREATE INDEX IF NOT EXISTS usage_session ON usage(session);
CREATE TABLE IF NOT EXISTS turns(session TEXT, project TEXT, ts INTEGER, calls INTEGER, secs INTEGER, PRIMARY KEY(session, ts));
CREATE TABLE IF NOT EXISTS limits(account TEXT, win TEXT, ts INTEGER, pct REAL, resets INTEGER);
CREATE INDEX IF NOT EXISTS limits_ts ON limits(ts);
CREATE TABLE IF NOT EXISTS events(id INTEGER PRIMARY KEY, ts INTEGER, kind TEXT, session TEXT, title TEXT, body TEXT);
CREATE INDEX IF NOT EXISTS events_kind ON events(kind, ts);
CREATE TABLE IF NOT EXISTS tasks(id INTEGER PRIMARY KEY, title TEXT, detail TEXT, dir TEXT, model TEXT, state TEXT, auto INTEGER, worker TEXT, token INTEGER DEFAULT 0, lease INTEGER, result TEXT, created INTEGER, updated INTEGER);
CREATE TABLE IF NOT EXISTS claims(path TEXT PRIMARY KEY, session TEXT, token INTEGER, lease INTEGER);
CREATE TABLE IF NOT EXISTS counters(name TEXT PRIMARY KEY, n INTEGER);
CREATE TABLE IF NOT EXISTS runs(name TEXT, ts INTEGER, ok INTEGER, note TEXT, PRIMARY KEY(name, ts));
CREATE TABLE IF NOT EXISTS health(name TEXT PRIMARY KEY, status TEXT, note TEXT, last INTEGER, checked INTEGER, changed INTEGER);
CREATE TABLE IF NOT EXISTS beats(name TEXT PRIMARY KEY, ts INTEGER, ok INTEGER, note TEXT);
CREATE TABLE IF NOT EXISTS jobs(key TEXT PRIMARY KEY, company TEXT, role TEXT, url TEXT, status TEXT, source TEXT, location TEXT, tier TEXT, notes TEXT, applied INTEGER, follow INTEGER, updated INTEGER);
CREATE TABLE IF NOT EXISTS services(id TEXT PRIMARY KEY, name TEXT, usd REAL, cycle TEXT, renews INTEGER, trial_ends INTEGER, credits REAL, note TEXT, source TEXT, updated INTEGER);
CREATE TABLE IF NOT EXISTS kv(k TEXT PRIMARY KEY, v TEXT);
CREATE VIRTUAL TABLE IF NOT EXISTS docs USING fts5(text, session UNINDEXED, kind UNINDEXED, ts UNINDEXED);
`

func openDB() (*sql.DB, error) {
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return nil, err
	}
	// Pragmas live in the DSN so every pooled connection gets them.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(Home(), "muster.db")+"?_pragma=busy_timeout(8000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (e *Engine) kvGet(k string) string {
	var v string
	e.db.QueryRow(`SELECT v FROM kv WHERE k=?`, k).Scan(&v)
	return v
}
func (e *Engine) kvSet(k, v string) {
	e.db.Exec(`INSERT INTO kv VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
}

// ---- small helpers ----

func nowMs() int64 { return time.Now().UnixMilli() }

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func short(path string) string {
	h := userHome()
	if h != "" && (path == h || strings.HasPrefix(path, h+"/")) {
		return "~" + path[len(h):]
	}
	return path
}

func expand(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		return filepath.Join(userHome(), path[1:])
	}
	return path
}

var pathOnce sync.Once

// FixPath gives a login-item process the PATH your own shell has. launchd
// starts things with almost none, and then `claude` and `tmux` go missing.
func FixPath() {
	pathOnce.Do(func() {
		h := userHome()
		p := os.Getenv("PATH")
		if runtime.GOOS == "darwin" {
			sh := os.Getenv("SHELL")
			if sh == "" {
				sh = "/bin/zsh"
			}
			if out, err := run(4*time.Second, "", sh, "-lic", `printf 'MPATH=%s\n' "$PATH"`); err == nil {
				for _, l := range strings.Split(out, "\n") {
					if v, ok := strings.CutPrefix(l, "MPATH="); ok {
						p = v + ":" + p
					}
				}
			}
		}
		p += ":" + filepath.Join(h, ".local/bin") + ":" + filepath.Join(h, ".claude/local") + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
		os.Setenv("PATH", p)
	})
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*(\x07|\x1b\\)`)

// run executes a command with a time limit and returns what it printed. It
// never goes through a shell, so no argument can turn into a command.
func run(limit time.Duration, dir, name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8")
	var out, errb strings.Builder
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			msg := strings.TrimSpace(ansi.ReplaceAllString(errb.String(), ""))
			if msg == "" {
				msg = strings.TrimSpace(ansi.ReplaceAllString(out.String(), ""))
			}
			if msg == "" {
				msg = err.Error()
			}
			return out.String(), errors.New(clip(msg, 400))
		}
		return out.String(), nil
	case <-time.After(limit):
		c.Process.Kill()
		return out.String(), errors.New(filepath.Base(name) + " did not answer in time")
	}
}

func jstr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}
func jnum(v any) float64 { f, _ := v.(float64); return f }
func jmap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
