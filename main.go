// muster: every coding agent on this machine, in one place.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"muster/engine"
	"muster/tui"
	"muster/web"
)

var ctxBG = context.Background()

const help = `muster: every coding agent on this machine, in one place

  muster                    open the board in this terminal
  muster web                open the board in your browser
  muster url                print the sign-in link (also for your phone)
  muster ls                 print the board once
  muster usage [-days 7]    plan limits, resets and cost by task

Set up
  muster install            connect Claude Code, start at login
  muster uninstall          undo that and put your settings back
  muster check              show which signals reach muster
  muster demo               try it with made-up agents

Act
  muster new [-dir D] [-agent A] [-model M] "task"
  muster say "@name @other message"                 one or more chats, or @all
  muster send ID "message"      muster stop ID      muster resume ID ["message"]
  muster yes ID | muster no ID ["why"]              answer a permission prompt

Work
  muster task add|ls|start|claim|done     the queue
  muster crew [-size S] [-auto] "task"    planner, executor, verifier, reviewer
  muster route [-must REGEX] "question"   cheapest model that passes the check
  muster eval FILE.json                   compare models on your own questions
  muster search WORDS         muster recap [YYYY-MM-DD]      muster suggest
  muster automations [init]   muster beat NAME [-fail] ["note"]
  muster jobs [add COMPANY ROLE | sync gmail|notion]
  muster money [scan]         muster machine      muster log      muster prune [-apply]

Other tools
  muster wrap -- COMMAND      show any command on the board while it runs
  muster event -agent grok -id 1 -state working -step "..." -progress 40
`

func die(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "muster: "+err.Error())
		os.Exit(1)
	}
}

func client() *web.Client {
	c, err := web.NewClient()
	die(err)
	return c
}

func call(method, path string, in, out any) {
	die(client().Do(context.Background(), method, path, in, out))
}

// up makes sure the background part is running.
func up() {
	c := client()
	var s engine.State
	if c.Do(context.Background(), "GET", "/api/state", nil, &s) == nil {
		return
	}
	self, err := os.Executable()
	die(err)
	os.MkdirAll(engine.Home(), 0o700)
	log, err := os.OpenFile(filepath.Join(engine.Home(), "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	die(err)
	p := exec.Command(self, "daemon")
	p.Stdout, p.Stderr = log, log
	p.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	die(p.Start())
	for i := 0; i < 60; i++ {
		time.Sleep(150 * time.Millisecond)
		if c.Do(context.Background(), "GET", "/api/state", nil, &s) == nil {
			return
		}
	}
	die(errors.New("could not start. See " + filepath.Join(engine.Home(), "daemon.log")))
}

func link() string {
	c, err := engine.LoadConfig()
	die(err)
	t, err := engine.Token()
	die(err)
	return fmt.Sprintf("http://127.0.0.1:%d/in/%s", c.Port, t)
}

func openURL(u string) {
	o := "xdg-open"
	if runtime.GOOS == "darwin" {
		o = "open"
	}
	if exec.Command(o, u).Run() != nil {
		fmt.Println(u)
	}
}

func parse(name string, a []string, def func(*flag.FlagSet)) []string {
	f := flag.NewFlagSet(name, flag.ExitOnError)
	def(f)
	f.Parse(a)
	return f.Args()
}

func need(a []string, n int, usage string) {
	if len(a) < n {
		die(errors.New("usage: muster " + usage))
	}
}

func when(ms int64) string {
	if ms == 0 {
		return "never"
	}
	return time.UnixMilli(ms).Format("Mon Jan 2 3:04 PM")
}

func main() {
	a := os.Args[1:]
	cmd := ""
	if len(a) > 0 {
		cmd, a = a[0], a[1:]
	}
	switch cmd {
	case "":
		up()
		die(tui.Run(client()))
	case "daemon":
		engine.FixPath()
		e, err := engine.Open()
		die(err)
		die(web.Serve(e))
	case "start":
		up()
		fmt.Println("muster is running")
	case "web":
		up()
		openURL(link())
	case "url":
		up()
		fmt.Println(link())
		if ip, err := web.Tailnet(); err == nil {
			c, _ := engine.LoadConfig()
			if c.Bind == "tailnet" {
				t, _ := engine.Token()
				fmt.Printf("On your phone: http://%s:%d/in/%s\n", ip, c.Port, t)
			} else {
				fmt.Println(`For your phone, turn on "Reach it from my phone" in Settings, then run this again.`)
			}
		}
		fmt.Println("Anyone with this link can control your agents, so keep it to yourself.")
	case "install":
		engine.FixPath()
		os.MkdirAll(engine.Home(), 0o700)
		l, err := engine.Install(true)
		for _, x := range l {
			fmt.Println(x)
		}
		die(err)
		s, err := engine.LoginItem(true)
		die(err)
		fmt.Println(s)
		fmt.Println("\nAgents that are already open connect the next time you start or resume them.\nNow run: muster")
	case "uninstall":
		engine.FixPath()
		l, err := engine.Install(false)
		for _, x := range l {
			fmt.Println(x)
		}
		die(err)
		s, err := engine.LoginItem(false)
		die(err)
		fmt.Println(s + "\nYour history is still in " + engine.Home() + ". Delete that folder to remove everything.")
	case "check":
		up()
		var w []engine.Wire
		call("GET", "/api/wires", nil, &w)
		for _, x := range w {
			fmt.Println(x.Account)
			fmt.Println("  signals from agents:", map[bool]string{true: "connected", false: "missing " + strings.Join(x.Missing, ", ") + " (run: muster install)"}[x.Hooks])
			fmt.Println("  plan usage:", map[bool]string{true: "connected", false: "not connected (run: muster install)"}[x.Limits]+", last reading "+when(x.Seen))
		}
		var s engine.State
		call("GET", "/api/state", nil, &s)
		for _, p := range s.Problems {
			fmt.Println("problem:", p)
		}
	case "demo":
		demo()
	case "hook":
		hook()
	case "statusline":
		statusline()
	case "mcp":
		mcp()
	case "ls":
		up()
		var s engine.State
		for i := 0; i < 40; i++ {
			if call("GET", "/api/state", nil, &s); s.Ready {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		fmt.Println(tui.Print(s))
	case "usage":
		up()
		d := 7
		parse("usage", a, func(f *flag.FlagSet) { f.IntVar(&d, "days", 7, "days") })
		var u engine.Usage
		call("GET", "/api/usage?days="+strconv.Itoa(d), nil, &u)
		fmt.Println(tui.PrintUsage(u))
	case "new":
		up()
		r := engine.StartReq{}
		r.Dir, _ = os.Getwd()
		rest := parse("new", a, func(f *flag.FlagSet) {
			f.StringVar(&r.Dir, "dir", r.Dir, "folder")
			f.StringVar(&r.Agent, "agent", "claude", "tool")
			f.StringVar(&r.Model, "model", "", "model")
			f.StringVar(&r.Mode, "mode", "", "permission mode")
			f.StringVar(&r.Name, "name", "", "name")
		})
		need(rest, 1, `new [-dir D] "task"`)
		r.Prompt = strings.Join(rest, " ")
		var o struct{ ID string }
		call("POST", "/api/start", r, &o)
		fmt.Println("started", o.ID)
	case "send", "resume":
		up()
		need(a, map[string]int{"send": 2, "resume": 1}[cmd], cmd+` ID "message"`)
		var o struct{ Text string }
		call("POST", "/api/agents/"+a[0]+"/"+cmd, map[string]string{"text": strings.Join(a[1:], " ")}, &o)
		fmt.Println(o.Text)
	case "say":
		up()
		need(a, 1, `say "@name message"`)
		var o []engine.Said
		call("POST", "/api/say", map[string]string{"text": strings.Join(a, " ")}, &o)
		for _, x := range o {
			fmt.Println(x.Name + ": " + x.Text)
		}
	case "stop":
		up()
		need(a, 1, "stop ID")
		call("POST", "/api/agents/"+a[0]+"/stop", nil, nil)
		fmt.Println("stopped")
	case "yes", "no":
		up()
		need(a, 1, cmd+" ID")
		var s engine.State
		call("GET", "/api/state", nil, &s)
		for _, x := range s.Agents {
			if x.Ask != nil && (strings.HasPrefix(x.ID, a[0]) || x.Name == a[0]) {
				if x.Ask.Kind == "question" && cmd == "yes" {
					die(errors.New("it asked a question with choices. Answer it on the board"))
				}
				fmt.Println(x.Name+":", x.Ask.Title+"\n"+x.Ask.Detail)
				call("POST", "/api/agents/"+x.ID+"/answer", engine.Answer{Ask: x.Ask.ID, Allow: cmd == "yes", Message: strings.Join(a[1:], " ")}, nil)
				fmt.Println(map[string]string{"yes": "approved", "no": "denied"}[cmd])
				return
			}
		}
		die(errors.New("nothing is waiting there"))
	case "task":
		up()
		tasks(a)
	case "crew":
		up()
		dir, _ := os.Getwd()
		size, auto, plan := "", false, false
		rest := parse("crew", a, func(f *flag.FlagSet) {
			f.StringVar(&dir, "dir", dir, "folder")
			f.StringVar(&size, "size", "", "solo, pair or team")
			f.BoolVar(&auto, "auto", false, "open each role when the last one is done")
			f.BoolVar(&plan, "plan", false, "only show the crew")
		})
		if len(rest) == 0 {
			var cs []engine.Crew
			call("GET", "/api/crews", nil, &cs)
			for _, c := range cs {
				printCrew(c)
			}
			return
		}
		var c engine.Crew
		if plan {
			s, why := engine.Grade(strings.Join(rest, " "))
			fmt.Println(s + ": " + why)
			return
		}
		call("POST", "/api/crews", map[string]any{"task": strings.Join(rest, " "), "dir": dir, "size": size, "auto": auto}, &c)
		call("POST", "/api/crews/"+c.Slug+"/next", nil, nil)
		var cs []engine.Crew
		call("GET", "/api/crews", nil, &cs)
		for _, x := range cs {
			if x.Slug == c.Slug {
				printCrew(x)
			}
		}
	case "route":
		up()
		must := ""
		rest := parse("route", a, func(f *flag.FlagSet) { f.StringVar(&must, "must", "", "regular expression the answer must match") })
		need(rest, 1, `route [-must REGEX] "question"`)
		var r engine.RouteResult
		call("POST", "/api/route", map[string]string{"prompt": strings.Join(rest, " "), "must": must}, &r)
		fmt.Printf("%s\n\nanswered by %s, tried %s\n", r.Answer, r.Model, strings.Join(r.Tried, ", "))
	case "eval":
		need(a, 1, "eval FILE.json")
		engine.FixPath()
		e, err := engine.Open()
		die(err)
		e.UseClaude()
		rows, err := e.Eval(a[0], []string{"haiku", "sonnet", "opus"})
		die(err)
		for _, r := range rows {
			fmt.Printf("%-8s %d of %d passed  %d errors  %ds\n", r.Model, r.Passed, r.Total, r.Errors, r.Secs)
		}
		fmt.Println("A few questions can't separate close scores. Trust only large gaps.")
	case "search":
		up()
		need(a, 1, "search WORDS")
		var h []engine.Hit
		call("GET", "/api/search?q="+strings.ReplaceAll(urlq(strings.Join(a, " ")), "+", "%20"), nil, &h)
		for _, x := range h {
			fmt.Printf("%s  %s (%s)\n  %s\n", when(x.TS), x.Name, x.Kind, strings.NewReplacer("[[", "\x1b[1m", "]]", "\x1b[0m", "\n", " ").Replace(x.Text))
		}
	case "recap":
		up()
		d := time.Now().Format("2006-01-02")
		if len(a) > 0 {
			d = a[0]
		}
		var r engine.Recap
		call("GET", "/api/recap?day="+urlq(d), nil, &r)
		fmt.Println(r.Text)
		for _, x := range r.Agents {
			fmt.Printf("  $%-8.2f %s\n", x.USD, x.Name)
		}
		for _, x := range r.Commits {
			fmt.Println("  commit ", x)
		}
	case "suggest":
		up()
		var s []engine.Suggestion
		call("GET", "/api/suggest", nil, &s)
		if len(s) == 0 {
			fmt.Println("Nothing yet. muster needs a few weeks of history to spot habits.")
		}
		for _, x := range s {
			fmt.Printf("%s\n  %s\n  %s\n", x.Title, x.Why, x.How)
		}
	case "automations":
		if len(a) > 0 && a[0] == "init" {
			r, err := engine.Roster()
			die(err)
			if len(r) > 0 {
				die(errors.New("automations.json already exists, so muster left it alone"))
			}
			r = engine.FindAutomations()
			die(engine.SaveRoster(r))
			fmt.Printf("Found %d scheduled job%s. Edit %s to add more.\n", len(r), map[bool]string{true: "", false: "s"}[len(r) == 1], filepath.Join(engine.Home(), "automations.json"))
			return
		}
		up()
		var h []engine.Health
		call("GET", "/api/automations", nil, &h)
		if len(h) == 0 {
			fmt.Println("None yet. Run: muster automations init")
		}
		for _, x := range h {
			fmt.Printf("%-8s %-28s %s\n", x.Status, x.Name, x.Note)
		}
	case "beat":
		up()
		need(a, 1, `beat NAME [-fail] ["note"]`)
		fail := false
		rest := parse("beat", a[1:], func(f *flag.FlagSet) { f.BoolVar(&fail, "fail", false, "report a failure") })
		call("POST", "/api/beat/"+urlq(a[0]), map[string]any{"fail": fail, "note": strings.Join(rest, " ")}, nil)
	case "jobs":
		up()
		if len(a) >= 2 && a[0] == "sync" {
			fmt.Println("Asking Claude Code to read " + a[1] + ". This can take a few minutes.")
			var o struct{ Count int }
			call("POST", "/api/jobs/sync", map[string]string{"source": a[1]}, &o)
			fmt.Println("read", o.Count, "applications")
			return
		}
		if len(a) >= 3 && a[0] == "add" {
			call("POST", "/api/jobs", engine.Job{Company: a[1], Role: strings.Join(a[2:], " ")}, nil)
		}
		var js []engine.Job
		call("GET", "/api/jobs", nil, &js)
		for _, j := range js {
			fmt.Printf("%-11s %-24s %-36s %s\n", j.Status, j.Company, j.Role, time.UnixMilli(j.Applied).Format("Jan 2"))
		}
	case "money":
		up()
		if len(a) > 0 && a[0] == "scan" {
			fmt.Println("Asking Claude Code to read your receipts in Gmail. This can take a few minutes.")
			var o struct{ Count int }
			call("POST", "/api/services/scan", nil, &o)
			fmt.Println("found", o.Count)
		}
		var ss []engine.Service
		call("GET", "/api/services", nil, &ss)
		for _, s := range ss {
			fmt.Printf("%-28s $%.2f / %s  %s\n", s.Name, s.USD, s.Cycle, s.Note)
		}
	case "machine":
		up()
		var m engine.Machine
		call("GET", "/api/machine", nil, &m)
		fmt.Printf("memory %.1f of %.0f GB   swap %.1f of %.1f GB   disk %.0f GB free   load %.1f on %d cores\n", m.MemUsed, m.MemTotal, m.SwapUsed, m.SwapTotal, m.DiskFree, m.Load, m.CPUs)
		for _, p := range m.Procs {
			fmt.Printf("  %7.0f MB  %5.1f%%  %s\n", p.MB, p.CPU, p.Name)
		}
		for _, x := range m.Advice {
			fmt.Println(x)
		}
	case "log":
		up()
		n := 30
		parse("log", a, func(f *flag.FlagSet) { f.IntVar(&n, "n", 30, "lines") })
		var ev []engine.Ev
		call("GET", "/api/events?limit="+strconv.Itoa(n), nil, &ev)
		for i := len(ev) - 1; i >= 0; i-- {
			fmt.Printf("%s  %-10s %s\n", when(ev[i].TS), ev[i].Kind, ev[i].Title)
		}
	case "prune":
		days, apply := 30, false
		parse("prune", a, func(f *flag.FlagSet) {
			f.IntVar(&days, "days", 30, "keep full text for this many days")
			f.BoolVar(&apply, "apply", false, "do it")
		})
		e, err := engine.Open()
		die(err)
		n, err := e.Prune(days, apply)
		die(err)
		fmt.Println(n, map[bool]string{true: "old notifications shortened", false: "old notifications would be shortened. Add -apply to do it"}[apply])
	case "event":
		up()
		f := engine.Foreign{}
		parse("event", a, func(s *flag.FlagSet) {
			s.StringVar(&f.Agent, "agent", "", "tool")
			s.StringVar(&f.ID, "id", "", "id")
			s.StringVar(&f.Name, "name", "", "name")
			s.StringVar(&f.State, "state", "working", "working, needs or done")
			s.StringVar(&f.Reason, "reason", "", "why it needs you")
			s.StringVar(&f.Step, "step", "", "what it is doing")
			s.StringVar(&f.Dir, "dir", "", "folder")
			s.Float64Var(&f.Progress, "progress", 0, "percent")
		})
		call("POST", "/api/foreign", f, nil)
	case "wrap":
		wrap(a)
	case "version", "--version":
		fmt.Println("muster", engine.Version)
	default:
		fmt.Print(help)
		if cmd != "help" && cmd != "-h" && cmd != "--help" {
			os.Exit(2)
		}
	}
}

func urlq(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func printCrew(c engine.Crew) {
	fmt.Printf("%s  %s (%s)\n", c.Slug, c.Size, c.Why)
	for i, r := range c.Roles {
		fmt.Printf("  %d. %-9s %-8s %s\n", i+1, r.Name, r.State, r.BG)
	}
}

func tasks(a []string) {
	need(a, 1, "task add|ls|start|claim|done")
	id := func() string { need(a, 2, "task "+a[0]+" ID"); return a[1] }
	switch a[0] {
	case "add":
		t := engine.Task{}
		t.Dir, _ = os.Getwd()
		rest := parse("task add", a[1:], func(f *flag.FlagSet) {
			f.StringVar(&t.Dir, "dir", t.Dir, "folder")
			f.StringVar(&t.Model, "model", "", "model")
			f.BoolVar(&t.Auto, "auto", false, "let autopilot start it")
		})
		need(rest, 1, `task add "title"`)
		t.Title = strings.Join(rest, " ")
		var o struct{ ID int64 }
		call("POST", "/api/tasks", t, &o)
		fmt.Println("task", o.ID)
	case "ls":
		var ts []engine.Task
		call("GET", "/api/tasks", nil, &ts)
		for _, t := range ts {
			fmt.Printf("%4d  %-8s %s\n", t.ID, t.State, t.Title)
		}
	case "start":
		var o struct{ ID string }
		call("POST", "/api/tasks/"+id()+"/start", nil, &o)
		fmt.Println("started", o.ID)
	case "claim":
		n := 0
		if len(a) > 1 {
			n, _ = strconv.Atoi(a[1])
		}
		var t engine.Task
		call("POST", "/api/tasks/claim", map[string]any{"id": n, "worker": os.Getenv("USER")}, &t)
		fmt.Printf("task %d: %s\n%s\nfinish with: muster task done -token %d %d\n", t.ID, t.Title, t.Detail, t.Token, t.ID)
	case "done":
		var tok int64
		rest := parse("task done", a[1:], func(f *flag.FlagSet) { f.Int64Var(&tok, "token", 0, "from the claim") })
		need(rest, 1, "task done -token N ID")
		call("POST", "/api/tasks/"+rest[0]+"/finish", map[string]any{"token": tok, "result": strings.Join(rest[1:], " ")}, nil)
	default:
		die(errors.New("task add, ls, start, claim or done"))
	}
}

// hook passes one signal on. It must never slow an agent down or fail its
// work, so every problem ends in silence and exit 0.
func hook() {
	in, err := io.ReadAll(io.LimitReader(os.Stdin, 32<<20))
	if err != nil {
		return
	}
	c, err := web.NewClient()
	if err != nil {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	asks := bytes.Contains(in, []byte(`"hook_event_name":"PermissionRequest"`))
	if asks {
		stop()
		ctx, stop = signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	}
	defer stop()
	for {
		var out []byte
		if c.Do(ctx, "POST", "/api/hook", in, &out, "X-Pane", os.Getenv("TMUX_PANE")) == nil {
			os.Stdout.Write(out)
			return
		}
		if !asks {
			return
		}
		select { // the prompt is still open, so ask again once muster is back
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// statusline hands Claude Code's own numbers to muster, then shows whatever
// status line you had before.
func statusline() {
	in, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if c, err := web.NewClient(); err == nil {
		ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		if c.Do(ctx, "POST", "/api/status", in, nil) != nil && bytes.Contains(in, []byte(`"rate_limits"`)) {
			p := filepath.Join(engine.Home(), "spool.jsonl")
			if st, err := os.Stat(p); err != nil || st.Size() < 4<<20 {
				var one bytes.Buffer
				if json.Compact(&one, in) == nil {
					if f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
						f.Write(append(one.Bytes(), '\n'))
						f.Close()
					}
				}
			}
		}
		stop()
	}
	dir := "claude"
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		dir = strings.TrimPrefix(filepath.Base(d), ".")
	}
	var old struct{ Command string }
	if b, err := os.ReadFile(filepath.Join(engine.Home(), "statusline-"+dir+".json")); err == nil {
		json.Unmarshal(b, &old)
	}
	if old.Command != "" {
		p := exec.Command("/bin/sh", "-c", old.Command)
		p.Stdin, p.Stdout, p.Stderr = bytes.NewReader(in), os.Stdout, os.Stderr
		p.Run()
		return
	}
	fmt.Println(tui.StatusLine(in))
}

func wrap(a []string) {
	if len(a) > 0 && a[0] == "--" {
		a = a[1:]
	}
	need(a, 1, "wrap -- COMMAND")
	up()
	c := client()
	p := exec.Command(a[0], a[1:]...)
	p.Stdin, p.Stdout, p.Stderr = os.Stdin, os.Stdout, os.Stderr
	die(p.Start())
	dir, _ := os.Getwd()
	name := filepath.Base(a[0])
	f := engine.Foreign{ID: fmt.Sprintf("%s-%d", name, p.Process.Pid), Agent: name, Name: strings.Join(append([]string{name}, a[1:]...), " "), State: "working", Dir: dir, PID: p.Process.Pid, Pane: os.Getenv("TMUX_PANE")}
	c.Do(context.Background(), "POST", "/api/foreign", f, nil)
	signal.Ignore(syscall.SIGINT)
	err := p.Wait()
	f.State, f.Reason = "done", "finished"
	if err != nil {
		f.Reason = "ended with " + err.Error()
	}
	c.Do(context.Background(), "POST", "/api/foreign", f, nil)
	if x, ok := err.(*exec.ExitError); ok {
		os.Exit(x.ExitCode())
	}
}

// ---- tools for agents ----

type tool struct {
	Name   string         `json:"name"`
	Desc   string         `json:"description"`
	Schema map[string]any `json:"inputSchema"`
}

func props(req []string, kv ...string) map[string]any {
	p := map[string]any{}
	for i := 0; i+2 < len(kv); i += 3 {
		x := map[string]any{"type": kv[i+1], "description": kv[i+2]}
		if kv[i+1] == "array" {
			x["items"] = map[string]any{"type": "string"}
		}
		p[kv[i]] = x
	}
	if req == nil {
		req = []string{}
	}
	return map[string]any{"type": "object", "properties": p, "required": req}
}

// No tool here can approve a prompt, stop an agent or send one a message. An
// agent answering another agent's permission prompt would defeat the prompt.
var toolList = []tool{
	{"report_progress", "Tell the user's board how far along you are. Call it when you start work with more than about three steps, and again after each step.", props([]string{"done", "total"}, "done", "integer", "Steps finished", "total", "integer", "Steps in all, as you see it now", "step", "string", "What you are doing next, in a few words")},
	{"working_here", "See which other agents are active in a folder before you edit it.", props(nil, "dir", "string", "Folder, the current one if left out")},
	{"claim_files", "Reserve files or folders before your first edit so no other agent changes them. You get all of them or none.", props([]string{"paths"}, "paths", "array", "Files or folders")},
	{"release_files", "Give back files you claimed.", props([]string{"token"}, "token", "integer", "From claim_files")},
	{"automation_health", "Check that the scheduled jobs whose output you are about to rely on really delivered.", props(nil)},
	{"queue", "See what other work is waiting or taken before you start something large.", props(nil)},
	{"agent_spend", "See how much of the user's plan is left and which models have used the most. Useful before work that runs many times.", props(nil)},
	{"file_task", "Write down work you found but won't do now, so it isn't lost.", props([]string{"title"}, "title", "string", "The task", "detail", "string", "What the next person needs to know", "dir", "string", "Folder")},
	{"report_done", "Record that a scheduled job ran, so the user hears about it if it ever stops.", props([]string{"name"}, "name", "string", "Job name", "failed", "boolean", "True if it failed", "note", "string", "One line")},
}

// session finds which agent is calling: Claude Code says so in the
// environment, and otherwise the parent process does.
func session(c *web.Client) string {
	if s := os.Getenv("CLAUDE_CODE_SESSION_ID"); s != "" {
		return s
	}
	var st engine.State
	c.Do(context.Background(), "GET", "/api/state", nil, &st)
	for pid, i := os.Getppid(), 0; pid > 1 && i < 6; i++ {
		for _, a := range st.Agents {
			if a.PID == pid {
				return a.ID
			}
		}
		out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			break
		}
		pid, _ = strconv.Atoi(strings.TrimSpace(string(out)))
	}
	return ""
}

func mcp() {
	c, err := web.NewClient()
	die(err)
	cwd, _ := os.Getwd()
	bg := context.Background()
	do := func(name string, a map[string]any) (any, error) {
		s := func(k string) string { v, _ := a[k].(string); return v }
		switch name {
		case "report_progress":
			return "noted", c.Do(bg, "POST", "/api/report", map[string]any{"session": session(c), "done": a["done"], "total": a["total"], "step": s("step")}, nil)
		case "working_here":
			var st engine.State
			dir := s("dir")
			if dir == "" {
				dir = cwd
			}
			me := session(c)
			out := []string{}
			err := c.Do(bg, "GET", "/api/state", nil, &st)
			for _, x := range st.Agents {
				if x.Live && x.ID != me && (x.Cwd == dir || strings.HasPrefix(x.Cwd, dir+"/") || strings.HasPrefix(dir, x.Cwd+"/")) {
					out = append(out, x.Name+" is "+x.State+" in "+x.Cwd+": "+x.Step)
				}
			}
			if len(out) == 0 {
				return "Nobody else is active there.", err
			}
			return strings.Join(out, "\n"), err
		case "claim_files":
			var o any
			err := c.Do(bg, "POST", "/api/claims", map[string]any{"session": session(c), "cwd": cwd, "paths": a["paths"]}, &o)
			return o, err
		case "release_files":
			return "released", c.Do(bg, "POST", "/api/claims/release", map[string]any{"session": session(c), "token": a["token"]}, nil)
		case "automation_health":
			var h []engine.Health
			err := c.Do(bg, "GET", "/api/automations", nil, &h)
			for i := range h {
				h[i].Runs = h[i].Runs[:min(3, len(h[i].Runs))]
			}
			return h, err
		case "queue":
			var t any
			return &t, c.Do(bg, "GET", "/api/tasks", nil, &t)
		case "agent_spend":
			var u engine.Usage
			err := c.Do(bg, "GET", "/api/usage?days=7", nil, &u)
			return map[string]any{"limits": u.Limits, "models_7_days": u.Models}, err
		case "file_task":
			dir := s("dir")
			if dir == "" {
				dir = cwd
			}
			var o any
			return &o, c.Do(bg, "POST", "/api/tasks", engine.Task{Title: s("title"), Detail: s("detail"), Dir: dir}, &o)
		case "report_done":
			f, _ := a["failed"].(bool)
			return "noted", c.Do(bg, "POST", "/api/beat/"+urlq(s("name")), map[string]any{"fail": f, "note": s("note")}, nil)
		}
		return nil, errors.New("unknown tool")
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 16<<20)
	enc := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var r struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name  string         `json:"name"`
				Args  map[string]any `json:"arguments"`
				Proto string         `json:"protocolVersion"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &r) != nil || r.ID == nil {
			continue
		}
		out := map[string]any{"jsonrpc": "2.0", "id": r.ID}
		switch r.Method {
		case "initialize":
			out["result"] = map[string]any{"protocolVersion": r.Params.Proto, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "muster", "version": engine.Version}}
		case "ping":
			out["result"] = map[string]any{}
		case "tools/list":
			out["result"] = map[string]any{"tools": toolList}
		case "tools/call":
			v, err := do(r.Params.Name, r.Params.Args)
			txt := ""
			if err != nil {
				txt = err.Error()
			} else if s, ok := v.(string); ok {
				txt = s
			} else {
				b, _ := json.Marshal(v)
				txt = string(b)
			}
			out["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": txt}}, "isError": err != nil}
		default:
			out["error"] = map[string]any{"code": -32601, "message": "not supported"}
		}
		enc.Encode(out)
	}
}
