package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"muster/engine"
	"muster/tui"
	"muster/web"
)

// demo writes made-up transcripts in the same format Claude Code uses, in a
// throwaway folder, then runs the ordinary program on them. Nothing here
// touches your own agents or settings.
func demo() {
	dir, err := os.MkdirTemp("", "muster-demo-")
	die(err)
	home := filepath.Join(dir, "home")
	os.Setenv("HOME", home)
	os.Setenv("MUSTER_HOME", filepath.Join(dir, "muster"))
	os.Setenv("MUSTER_DEMO", "1")
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	stop := seed(home)
	defer stop()
	c := engine.Config{}
	c, err = engine.LoadConfig()
	die(err)
	c.Port, c.PlanUSDMonth = 7718, 100
	die(engine.SaveConfig(c))
	e, err := engine.Open()
	die(err)
	seedDB(e)
	go func() { die(web.Serve(e)) }()
	time.Sleep(700 * time.Millisecond)
	go demoAsks()
	fmt.Println("Website:", link())
	if len(os.Args) > 2 && os.Args[2] == "-web" {
		fmt.Println("Made-up data in", dir, "- press Ctrl+C to end")
		select {}
	}
	time.Sleep(1500 * time.Millisecond)
	die(tui.Run(client()))
	os.RemoveAll(dir)
}

type say map[string]any

func seed(home string) func() {
	now := time.Now()
	root := filepath.Join(home, ".claude")
	os.MkdirAll(filepath.Join(root, "sessions"), 0o755)
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"you@example.com","organizationType":"claude_max"}}`), 0o600)
	var procs []*exec.Cmd
	n := 0
	mk := func(id, title, proj, branch, model, prompt string, ago time.Duration, status string, steps [][3]string, last string, todos []string, doneN int, heavy int64) {
		cwd := filepath.Join(home, "code", proj)
		if _, err := os.Stat(filepath.Join(cwd, ".git")); err != nil {
			os.MkdirAll(cwd, 0o755)
			sh := exec.Command("sh", "-c", `git init -q && echo "package main" > app.go && git add . && git -c user.name=You -c user.email=you@example.com commit -qm "Start `+proj+`" && printf 'package main\n\nfunc main() {\n\tprintln("hello")\n}\n' > app.go`)
			sh.Dir = cwd
			sh.Run()
		}
		pdir := filepath.Join(root, "projects", strings.ReplaceAll(cwd, "/", "-"))
		os.MkdirAll(pdir, 0o755)
		f, err := os.Create(filepath.Join(pdir, id+".jsonl"))
		die(err)
		defer f.Close()
		t := now.Add(-ago)
		w := func(v say) {
			v["timestamp"], v["sessionId"], v["cwd"], v["gitBranch"] = t.UTC().Format(time.RFC3339Nano), id, cwd, branch
			b, _ := json.Marshal(v)
			f.Write(append(b, '\n'))
		}
		w(say{"type": "custom-title", "customTitle": title})
		w(say{"type": "user", "message": say{"role": "user", "content": prompt}})
		gap := time.Duration(float64(ago) / (1.3*float64(len(steps)) + 1))
		if status == "gone" {
			gap = min(gap, 4*time.Minute)
		}
		reply := func(content []any, stop string) {
			n++
			w(say{"type": "assistant", "message": say{"id": fmt.Sprint("demo", n), "role": "assistant", "model": model, "content": content, "stop_reason": stop,
				"usage": say{"input_tokens": 40, "output_tokens": 900 + heavy/40, "cache_read_input_tokens": 60000 + heavy, "cache_creation_input_tokens": 4000 + heavy/12}}})
		}
		for i, s := range steps {
			t = t.Add(gap)
			in := say{"description": s[1]}
			if s[2] != "" {
				in = say{"file_path": filepath.Join(home, "code", s[2])}
			}
			tid := fmt.Sprint("t", n)
			reply([]any{say{"type": "tool_use", "id": tid, "name": s[0], "input": in}}, "tool_use")
			if i < len(steps)-1 || status != "busy" {
				t = t.Add(gap / 4)
				w(say{"type": "user", "message": say{"role": "user", "content": []any{say{"type": "tool_result", "tool_use_id": tid, "content": "ok"}}}})
			}
		}
		if last != "" {
			t = t.Add(gap / 2)
			reply([]any{say{"type": "text", "text": last}}, map[bool]string{true: "end_turn", false: "tool_use"}[status != "busy"])
		}
		for i, x := range todos {
			st := "pending"
			if i < doneN {
				st = "completed"
			} else if i == doneN {
				st = "in_progress"
			}
			d := filepath.Join(root, "tasks", id)
			os.MkdirAll(d, 0o755)
			b, _ := json.Marshal(say{"id": fmt.Sprint(i + 1), "subject": x, "status": st})
			os.WriteFile(filepath.Join(d, fmt.Sprint(i+1, ".json")), b, 0o644)
		}
		if status != "gone" {
			p := exec.Command("sleep", "86400")
			p.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // so it never looks like it owns this terminal
			p.Start()
			procs = append(procs, p)
			b, _ := json.Marshal(say{"pid": p.Process.Pid, "sessionId": id, "cwd": cwd, "kind": "interactive", "entrypoint": "cli", "name": title, "status": status, "startedAt": now.Add(-ago).UnixMilli(), "statusUpdatedAt": t.UnixMilli()})
			os.WriteFile(filepath.Join(root, "sessions", fmt.Sprint(p.Process.Pid, ".json")), b, 0o644)
		}
	}
	S := func(x ...string) (o [][3]string) {
		for _, s := range x {
			p := append(strings.Split(s, "|"), "", "")
			o = append(o, [3]string{p[0], p[1], p[2]})
		}
		return
	}
	mk("a1f3c0de-0000-4000-8000-000000000001", "fix-login", "shop", "fix/login", "claude-opus-5-6", "Users get signed out after a minute. Find out why and fix it.", 14*time.Minute, "busy", S("Read||shop/auth/session.go", "Bash|Reproduce the sign-out", "Edit||shop/auth/session.go", "Bash|Reset the test database"), "", nil, 0, 180000)
	mk("b2f3c0de-0000-4000-8000-000000000002", "resume-site", "portfolio", "main", "claude-sonnet-5-6", "Build a one-page site from my resume.", 26*time.Minute, "busy", S("Write||portfolio/index.html", "Write||portfolio/style.css"), "", nil, 0, 60000)
	mk("c3f3c0de-0000-4000-8000-000000000003", "checkout-tests", "shop", "tests", "claude-opus-5-6", "Add tests for checkout.", 31*time.Minute, "busy", S("Read||shop/checkout/cart.go", "Write||shop/checkout/cart_test.go", "Edit||shop/auth/session.go", "Bash|Run the checkout tests"), "", []string{"Read the checkout code", "Test an empty cart", "Test discounts", "Test failed payments", "Run everything"}, 3, 240000)
	mk("d4f3c0de-0000-4000-8000-000000000004", "data-clean", "notebooks", "main", "claude-haiku-5-5", "Clean the survey export.", 9*time.Minute, "busy", S("Bash|Load the export", "Bash|Drop duplicate rows", "Bash|Check the date column"), "", nil, 0, 20000)
	mk("e5f3c0de-0000-4000-8000-000000000005", "flaky-test", "shop", "main", "claude-sonnet-5-6", "Make TestRefund stop flaking.", 22*time.Minute, "busy", S("Bash|Run TestRefund", "Bash|Run TestRefund", "Bash|Run TestRefund", "Bash|Run TestRefund", "Bash|Run TestRefund"), "", nil, 0, 90000)
	mk("f6f3c0de-0000-4000-8000-000000000006", "readme", "shop", "main", "claude-sonnet-5-6", "Rewrite the README.", 70*time.Minute, "idle", S("Read||shop/README.md", "Write||shop/README.md"), "The README now opens with how to run the shop, then how to test it.", nil, 0, 10000)
	mk("a7f3c0de-0000-4000-8000-000000000007", "icons", "portfolio", "main", "claude-sonnet-5-6", "Pick an icon set.", 3*time.Hour, "gone", S("WebSearch|icon sets"), "I compared three sets and used Lucide.", nil, 0, 8000)
	for i := 0; i < 40; i++ { // a few weeks of history for the charts and estimates
		p := []string{"shop", "portfolio", "notebooks", "scripts"}[i%4]
		var st []string
		for k := 0; k < 3+(i*7)%11; k++ {
			st = append(st, "Bash|Work")
		}
		m := []string{"claude-opus-5-6", "claude-sonnet-5-6", "claude-sonnet-5-6", "claude-haiku-5-5"}[(i*3)%4]
		mk(fmt.Sprintf("%08x-0000-4000-8000-0000000001%02d", 0x10000000+i*7919, i), "", p, "main", m, []string{"Add a refund page", "Resize the project photos", "Chart the survey answers", "Rename the old backups", "Speed up search", "Fix the mobile menu", "Compare two models", "Sync the calendar", "Validate addresses", "Write the about page"}[i%10], time.Duration(25+i*9)*time.Hour, "gone", S(st...), "Done.", nil, 0, int64(i*37%9)*40000)
	}
	return func() {
		for _, p := range procs {
			p.Process.Kill()
			p.Wait()
		}
	}
}

func seedDB(e *engine.Engine) {
	now := time.Now()
	r5, r7 := now.Add(134*time.Minute).UnixMilli(), now.Add(76*time.Hour).UnixMilli()
	for i := 0; i <= 40; i++ {
		t := now.Add(-time.Duration(40-i) * 4 * time.Minute).UnixMilli()
		e.DB().Exec(`INSERT INTO limits VALUES('you@example.com','5h',?,?,?)`, t, 6+float64(i)*1.4, r5)
	}
	for i := 0; i <= 90; i++ {
		t := now.Add(-time.Duration(90-i) * time.Hour).UnixMilli()
		e.DB().Exec(`INSERT INTO limits VALUES('you@example.com','7d',?,?,?)`, t, 3+float64(i)*.42, r7)
	}
	day := int64(86400e3)
	n := now.UnixMilli()
	for i, j := range [][3]string{{"Northwind", "Software Intern", "interview"}, {"Acme", "Backend Engineer", "applied"}, {"Globex", "Data Intern", "rejected"}, {"Initech", "ML Engineer", "assessment"}, {"Umbrella", "Platform Intern", "applied"}, {"Hooli", "Frontend Engineer", "applied"}} {
		f := int64(0)
		if i%3 == 1 {
			f = n + int64(i-2)*day
		}
		e.PutJob(engine.Job{Company: j[0], Role: j[1], Status: j[2], Applied: n - int64(i*i+1)*day, Follow: f, Location: []string{"Remote", "New York"}[i%2]})
	}
	cr := 3.2
	e.PutService(engine.Service{Name: "Claude Max", USD: 100, Cycle: "month", Renews: n + 11*day})
	e.PutService(engine.Service{Name: "Image API", USD: 20, Cycle: "once", Credits: &cr})
	e.PutService(engine.Service{Name: "Design tool", USD: 144, Cycle: "year", Trial: n + 2*day})
	e.AddTask(engine.Task{Title: "Move the shop to the new payment API", Dir: "~/code/shop", Auto: true})
	e.AddTask(engine.Task{Title: "Compress portfolio images", Dir: "~/code/portfolio"})
	log := filepath.Join(engine.Home(), "backup.log")
	b := ""
	for i := 12; i > 0; i-- {
		w := "backup done"
		if i == 5 || i == 6 {
			w = "backup failed: disk full"
		}
		b += now.Add(-time.Duration(i*24-3)*time.Hour).Format("2006-01-02 15:04:05") + " " + w + "\n"
	}
	os.WriteFile(log, []byte(b), 0o600)
	engine.SaveRoster([]engine.Automation{
		{Name: "nightly-backup", What: "Copies the database", Every: "24h", Grace: "6h", Probe: "log", Target: log, Home: "~/code/shop"},
		{Name: "price-feed", What: "Refreshes prices", Every: "1h", Grace: "30m", Probe: "beat"},
		{Name: "weekly-digest", What: "Sends the digest", Every: "168h", Grace: "12h", Probe: "beat"},
	})
	e.Beat("weekly-digest", false, "mail server refused the message")
}

// demoAsks keeps two agents waiting on you, through the same door real ones use.
func demoAsks() {
	c := client()
	for _, m := range []map[string]any{
		{"session_id": "a1f3c0de-0000-4000-8000-000000000001", "tool_name": "Bash", "tool_input": say{"command": "dropdb shop_test && createdb shop_test && make migrate", "description": "Reset the test database"},
			"permission_suggestions": []any{say{"type": "addRules", "destination": "localSettings", "behavior": "allow", "rules": []any{say{"toolName": "Bash", "ruleContent": "make migrate"}}}}},
		{"session_id": "b2f3c0de-0000-4000-8000-000000000002", "tool_name": "AskUserQuestion", "tool_input": say{"questions": []any{say{"question": "Which layout should I build?", "header": "Layout", "options": []any{say{"label": "Single column", "description": "Reads well on a phone"}, say{"label": "Sidebar", "description": "Contact details stay in view"}}}}}},
	} {
		m["hook_event_name"] = "PermissionRequest"
		go c.Do(ctxBG, "POST", "/api/hook", m, nil)
	}
	c.Do(ctxBG, "POST", "/api/report", say{"session": "d4f3c0de-0000-4000-8000-000000000004", "done": 5, "total": 8, "step": "Checking the date column"}, nil)
}
