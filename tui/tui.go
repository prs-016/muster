package tui

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"muster/engine"
	"muster/web"
)

type tick time.Time
type gotState struct {
	s   engine.State
	err error
}
type gotText struct{ page, text string }
type flash struct {
	text string
	bad  bool
}

type input struct {
	kind   string // send, new, deny, search, task, answer
	label  string
	target string
	ask    string
	dir    string
	q      int
	got    map[string]string
}

var pages = []string{"Agents", "Usage", "Queue", "Automations", "Jobs", "Money", "Machine", "Activity"}
var views = []string{"Timeline", "Changes", "Screen", "Checklist"}

type model struct {
	c       *web.Client
	s       engine.State
	err     error
	w, h    int
	page    int
	sel     string // selected agent
	open    bool   // looking inside one agent
	view    int
	opt     int // highlighted choice of a question
	vp      viewport.Model
	text    string
	in      *input
	theme   string // auto, light or dark
	dark    bool   // what this terminal really is
	ti      textinput.Model
	confirm string // agent id waiting for a second x
	flash   flash
	flashAt time.Time
	n       int
	help    bool
	pending *input // answers so far to a question with several parts
	search  bool
}

func Run(c *web.Client) error {
	ti := textinput.New()
	ti.CharLimit = 8000
	m := &model{c: c, ti: ti, vp: viewport.New(80, 20), dark: lipgloss.HasDarkBackground()}
	var cf engine.Config
	if c.Do(context.Background(), "GET", "/api/config", nil, &cf) == nil {
		m.setTheme(cf.Theme)
	}
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}

func (m *model) Init() tea.Cmd { return tea.Batch(m.load(), beat()) }

func beat() tea.Cmd { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tick(t) }) }

func (m *model) load() tea.Cmd {
	return func() tea.Msg {
		var s engine.State
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		err := m.c.Do(ctx, "GET", "/api/state", nil, &s)
		return gotState{s, err}
	}
}

func (m *model) get(path string, out any) error {
	return m.c.Do(context.Background(), "GET", path, nil, out)
}

// post runs an action and says how it went.
func (m *model) post(path string, body any, good string) tea.Cmd {
	return func() tea.Msg {
		var o map[string]any
		if err := m.c.Do(context.Background(), "POST", path, body, &o); err != nil {
			return flash{err.Error(), true}
		}
		if t, _ := o["text"].(string); t != "" {
			good = t
		}
		return flash{good, false}
	}
}

func (m *model) cur() *engine.Agent {
	for _, a := range m.s.Agents {
		if a.ID == m.sel {
			return a
		}
	}
	return nil
}

func (m *model) key() string {
	if m.search {
		return "search"
	}
	if m.page == 0 && m.open {
		return "agent:" + m.sel + ":" + views[m.view]
	}
	return pages[m.page]
}

// fetch loads the text for whichever page is on screen.
func (m *model) fetch() tea.Cmd {
	key, sel, view, page := m.key(), m.sel, m.view, m.page
	if m.search || (page == 0 && !m.open) {
		return nil
	}
	a := m.cur()
	return func() tea.Msg {
		t, err := "", error(nil)
		if page == 0 {
			t, err = m.agentText(sel, view, a)
		} else {
			t, err = m.pageText(page)
		}
		if err != nil {
			t = dim.Render(err.Error())
		}
		return gotText{key, t}
	}
}

func (m *model) agentText(id string, view int, a *engine.Agent) (string, error) {
	var b strings.Builder
	base := "/api/agents/" + url.PathEscape(id)
	var o struct{ Text string }
	switch views[view] {
	case "Timeline":
		var st []engine.Step
		if err := m.get(base+"/timeline", &st); err != nil {
			return "", err
		}
		for _, s := range st {
			t := dim.Render(time.UnixMilli(s.TS).Format("15:04:05")) + " "
			sub := ""
			if s.Sub != "" {
				sub = dim.Render("↳ ")
			}
			d := ""
			if s.Secs > 1 {
				d = dim.Render(fmt.Sprintf("  %ds", s.Secs))
			}
			switch s.Kind {
			case "prompt":
				b.WriteString("\n" + t + bold.Render("You: "+s.Text) + "\n")
			case "say":
				b.WriteString(t + sub + s.Text + "\n")
			case "error":
				b.WriteString(t + sub + bad.Render("failed: "+s.Text) + "\n")
			default:
				mark := done.Render("✓ ")
				if !s.OK {
					mark = bad.Render("✗ ")
				}
				b.WriteString(t + sub + mark + dim.Render(s.Text) + d + "\n")
			}
		}
	case "Changes":
		if err := m.get(base+"/diff", &o); err != nil {
			return "", err
		}
		if o.Text == "" {
			return dim.Render("No uncommitted changes."), nil
		}
		for _, l := range strings.Split(o.Text, "\n") {
			switch {
			case strings.HasPrefix(l, "+"):
				l = done.Render(l)
			case strings.HasPrefix(l, "-"):
				l = bad.Render(l)
			case strings.HasPrefix(l, "@@"):
				l = work.Render(l)
			case strings.HasPrefix(l, "diff "):
				l = "\n" + bold.Render(l)
			}
			b.WriteString(l + "\n")
		}
	case "Screen":
		if err := m.get(base+"/pane", &o); err != nil {
			return "", err
		}
		return o.Text, nil
	case "Checklist":
		if a == nil || len(a.Checklist) == 0 {
			return dim.Render("This agent isn't keeping a checklist."), nil
		}
		for _, i := range a.Checklist {
			b.WriteString(map[string]string{"completed": done.Render("✓ "), "in_progress": work.Render("◐ ")}[i.State])
			if i.State == "pending" {
				b.WriteString(faint.Render("○ "))
			}
			b.WriteString(i.Text + "\n")
		}
	}
	return b.String(), nil
}

func (m *model) pageText(page int) (string, error) {
	var b strings.Builder
	day := func(t int64) string {
		if t == 0 {
			return ""
		}
		return time.UnixMilli(t).Format("Jan 2")
	}
	switch pages[page] {
	case "Usage":
		var u engine.Usage
		err := m.get("/api/usage?days=7", &u)
		return PrintUsage(u), err
	case "Queue":
		var ts []engine.Task
		if err := m.get("/api/tasks", &ts); err != nil {
			return "", err
		}
		b.WriteString(dim.Render("QUEUE") + "\n")
		if len(ts) == 0 {
			b.WriteString(dim.Render("Empty. Press t to add a task, then start it with: muster task start ID") + "\n")
		}
		for _, t := range ts {
			auto := ""
			if t.Auto && t.State == "open" {
				auto = dim.Render("  autopilot may start this")
			}
			b.WriteString(fmt.Sprintf("%4d  %-8s %s%s\n", t.ID, t.State, t.Title, auto))
		}
		var cs []engine.Crew
		m.get("/api/crews", &cs)
		b.WriteString("\n" + dim.Render("CREWS") + "\n")
		if len(cs) == 0 {
			b.WriteString(dim.Render(`None. Start one with: muster crew "task"`) + "\n")
		}
		for _, c := range cs {
			b.WriteString(bold.Render(ansi.Truncate(c.Task, 90, "…")) + dim.Render("  "+c.Size+", "+c.Why) + "\n")
			for _, r := range c.Roles {
				st := map[string]lipgloss.Style{"done": done, "running": work, "ready": need}[r.State]
				b.WriteString("   " + fit(r.Name, 10) + st.Render(r.State) + "\n")
			}
		}
		var cl []engine.Claim
		m.get("/api/claims", &cl)
		if len(cl) > 0 {
			b.WriteString("\n" + dim.Render("CLAIMED FILES") + "\n")
			for _, c := range cl {
				b.WriteString(fit(c.Name, 26) + c.Path + "\n")
			}
		}
	case "Automations":
		var hs []engine.Health
		if err := m.get("/api/automations", &hs); err != nil {
			return "", err
		}
		if len(hs) == 0 {
			return dim.Render("No automations declared. Run: muster automations init"), nil
		}
		for _, h := range hs {
			st, g := done, "✓"
			if h.Status == "failing" || h.Status == "down" {
				st, g = bad, "✗"
			} else if h.Status != "ok" {
				st, g = need, "●"
			}
			runs := ""
			for i := min(20, len(h.Runs)) - 1; i >= 0; i-- { // oldest first, so a fix reads left to right
				if h.Runs[i].OK {
					runs += done.Render("▪")
				} else {
					runs += bad.Render("✗")
				}
			}
			b.WriteString(st.Render(g+" "+fit(h.Status, 8)) + bold.Render(fit(h.Name, 28)) + fit(runs, 22) + dim.Render(h.Note) + "\n")
		}
	case "Jobs":
		var js []engine.Job
		if err := m.get("/api/jobs", &js); err != nil {
			return "", err
		}
		if len(js) == 0 {
			return dim.Render("No applications yet. Add one with: muster jobs add COMPANY ROLE\nOr read them from your mail: muster jobs sync gmail"), nil
		}
		for _, j := range js {
			f := ""
			if j.Follow > 0 {
				f = "follow up " + day(j.Follow)
				if j.Follow < time.Now().UnixMilli() {
					f = need.Render(f)
				}
			}
			b.WriteString(fit(day(j.Applied), 8) + fit(j.Status, 12) + bold.Render(fit(j.Company, 24)) + " " + fit(j.Role, 38) + " " + f + "\n")
		}
	case "Money":
		var ss []engine.Service
		if err := m.get("/api/services", &ss); err != nil {
			return "", err
		}
		mo := 0.0
		for _, s := range ss {
			switch s.Cycle {
			case "month":
				mo += s.USD
			case "year":
				mo += s.USD / 12
			}
			x := ""
			if s.Trial > 0 {
				x += "trial ends " + day(s.Trial) + "  "
			}
			if s.Credits != nil {
				x += fmt.Sprintf("$%.2f credit left  ", *s.Credits)
			}
			if s.Renews > 0 {
				x += "renews " + day(s.Renews)
			}
			b.WriteString(bold.Render(fit(s.Name, 28)) + fit(fmt.Sprintf("$%.2f / %s", s.USD, s.Cycle), 18) + dim.Render(x) + "\n")
		}
		if len(ss) == 0 {
			b.WriteString(dim.Render("No subscriptions yet. Add them on the website, or read your receipts: muster money scan") + "\n")
		}
		b.WriteString(fmt.Sprintf("\n$%.2f a month in subscriptions\n", mo))
	case "Machine":
		var x engine.Machine
		if err := m.get("/api/machine", &x); err != nil {
			return "", err
		}
		g := func(n string, used, total float64, unit string) {
			p := 0.0
			if total > 0 {
				p = 100 * used / total
			}
			b.WriteString(fit(n, 9) + bar(p, 30, limitStyle(p)) + fmt.Sprintf(" %.1f of %.0f %s\n", used, total, unit))
		}
		g("Memory", x.MemUsed, x.MemTotal, "GB")
		g("Swap", x.SwapUsed, x.SwapTotal, "GB")
		g("Disk", x.DiskTotal-x.DiskFree, x.DiskTotal, "GB")
		g("Load", x.Load, float64(x.CPUs), "cores")
		for _, a := range x.Advice {
			b.WriteString(need.Render(a) + "\n")
		}
		for _, l := range []struct {
			t string
			p []engine.Proc
		}{{"AGENTS", x.Agents}, {"LARGEST PROCESSES", x.Procs}} {
			b.WriteString("\n" + dim.Render(l.t) + "\n")
			for _, p := range l.p {
				b.WriteString(fit(p.Name, 34) + fmt.Sprintf("%8.0f MB %6.1f%% cpu\n", p.MB, p.CPU))
			}
		}
	case "Activity":
		var r engine.Recap
		m.get("/api/recap", &r)
		b.WriteString(bold.Render("Today: ") + r.Text + "\n")
		for _, c := range r.Commits {
			b.WriteString(dim.Render("  commit "+c) + "\n")
		}
		var ev []engine.Ev
		if err := m.get("/api/events?limit=200", &ev); err != nil {
			return "", err
		}
		b.WriteString("\n")
		for _, e := range ev {
			b.WriteString(dim.Render(time.UnixMilli(e.TS).Format("Jan 2 15:04")) + "  " + e.Title + "\n")
		}
	}
	return b.String(), nil
}

func (m *model) ask(kind, label string) tea.Cmd {
	m.in = &input{kind: kind, label: label, target: m.sel, got: map[string]string{}}
	m.ti.SetValue("")
	return m.ti.Focus()
}

func (m *model) answer(a *engine.Agent, x engine.Answer, good string) tea.Cmd {
	x.Ask = a.Ask.ID
	return m.post("/api/agents/"+a.ID+"/answer", x, good)
}

func (m *model) move(d int) {
	i := 0
	for k, a := range m.s.Agents {
		if a.ID == m.sel {
			i = k
		}
	}
	if n := len(m.s.Agents); n > 0 {
		m.sel = m.s.Agents[max(0, min(n-1, i+d))].ID
		m.opt = 0
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch x := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = x.Width, x.Height
	case tick:
		m.n++
		cmds := []tea.Cmd{beat(), m.load()}
		if m.n%3 == 0 {
			cmds = append(cmds, m.fetch())
		}
		return m, tea.Batch(cmds...)
	case gotState:
		m.err = x.err
		if x.err == nil {
			m.s = x.s
			if m.cur() == nil && len(m.s.Agents) > 0 {
				m.sel = m.s.Agents[0].ID
			}
		}
	case gotText:
		if x.page == m.key() && x.text != m.text {
			end := m.text == "" || m.vp.AtBottom()
			m.text = x.text
			m.vp.SetContent(ansi.Hardwrap(ansi.Wordwrap(x.text, max(20, m.w-2), " "), max(20, m.w-2), true))
			if m.page == 0 && m.view == 0 && end {
				m.vp.GotoBottom()
			}
		}
	case flash:
		m.flash, m.flashAt = x, time.Now()
		return m, tea.Batch(m.load(), m.fetch())
	case tea.MouseMsg:
		var c tea.Cmd
		m.vp, c = m.vp.Update(x)
		return m, c
	case tea.KeyMsg:
		if m.in != nil {
			return m, m.typed(x)
		}
		return m, m.pressed(x)
	}
	return m, nil
}

func (m *model) typed(x tea.KeyMsg) tea.Cmd {
	in := m.in
	switch x.String() {
	case "esc", "ctrl+c":
		m.in = nil
		return nil
	case "tab":
		if in.kind == "say" {
			m.complete()
			return nil
		}
	case "enter":
		v := strings.TrimSpace(m.ti.Value())
		if v == "" && in.kind != "deny" {
			m.in = nil
			return nil
		}
		m.in = nil
		switch in.kind {
		case "send":
			m.flash, m.flashAt = flash{"Sending…", false}, time.Now()
			return m.post("/api/agents/"+in.target+"/send", map[string]string{"text": v}, "Sent")
		case "say":
			m.flash, m.flashAt = flash{"Sending…", false}, time.Now()
			return m.say(v)
		case "deny":
			return m.post("/api/agents/"+in.target+"/answer", engine.Answer{Ask: in.ask, Message: v}, "Denied")
		case "answer":
			return m.choose(in, v)
		case "newdir":
			c := m.ask("new", "What should it do? It will work in "+v)
			m.in.dir = v
			return c
		case "new":
			m.flash, m.flashAt = flash{"Starting…", false}, time.Now()
			return m.post("/api/start", engine.StartReq{Prompt: v, Dir: in.dir}, "Started")
		case "task":
			return m.post("/api/tasks", engine.Task{Title: v}, "Added to the queue")
		case "search":
			m.text, m.search = "", true
			m.vp.SetContent("")
			m.vp.GotoTop()
			return func() tea.Msg {
				var h []engine.Hit
				if err := m.get("/api/search?q="+url.QueryEscape(v), &h); err != nil {
					return flash{err.Error(), true}
				}
				var b strings.Builder
				fmt.Fprintf(&b, "%d results for %q\n\n", len(h), v)
				for _, r := range h {
					b.WriteString(bold.Render(r.Name) + dim.Render("  "+r.Kind+"  "+time.UnixMilli(r.TS).Format("Jan 2 15:04")) + "\n  " + strings.NewReplacer("[[", "\x1b[1m", "]]", "\x1b[22m", "\n", " ").Replace(r.Text) + "\n")
				}
				return gotText{"search", b.String()}
			}
		}
		return nil
	}
	var c tea.Cmd
	m.ti, c = m.ti.Update(x)
	return c
}

// choose records one answer and moves to the next question, if any.
func (m *model) choose(in *input, v string) tea.Cmd {
	a := m.cur()
	if a == nil || a.Ask == nil || a.Ask.ID != in.ask {
		return func() tea.Msg { return flash{"That question has already been answered", true} }
	}
	qs := a.Ask.Questions
	in.got[qs[in.q].Q] = v
	if in.q+1 < len(qs) {
		m.opt = 0
		m.pending = &input{ask: in.ask, target: in.target, q: in.q + 1, got: in.got}
		return nil
	}
	m.pending = nil
	return m.answer(a, engine.Answer{Allow: true, Answers: in.got}, "Answered")
}

func (m *model) question(a *engine.Agent) *input {
	if m.pending == nil || m.pending.ask != a.Ask.ID {
		m.pending = &input{ask: a.Ask.ID, target: a.ID, got: map[string]string{}}
	}
	return m.pending
}

func (m *model) pressed(x tea.KeyMsg) tea.Cmd {
	k := x.String()
	a := m.cur()
	if k != "x" {
		m.confirm = ""
	}
	if m.help {
		m.help = false
		return nil
	}
	switch k {
	case "q", "ctrl+c":
		return tea.Quit
	case "?":
		m.help = true
		return nil
	case "@", ":":
		c := m.ask("say", "")
		m.ti.SetValue("@")
		m.ti.CursorEnd()
		return c
	case "L":
		return m.nextTheme()
	case "/":
		return m.ask("search", "Search everything your agents did")
	case "n":
		if a != nil {
			c := m.ask("newdir", "Folder for the new agent")
			m.ti.SetValue(a.Cwd)
			m.ti.CursorEnd()
			return c
		}
		c := m.ask("newdir", "Folder for the new agent")
		m.ti.SetValue("~")
		return c
	case "t":
		return m.ask("task", "Task for the queue")
	case "1", "2", "3", "4", "5", "6", "7", "8":
		m.page, m.open, m.search, m.text = int(k[0]-'1'), false, false, ""
		m.vp.SetContent("")
		m.vp.GotoTop()
		return m.fetch()
	}
	asking := a != nil && a.Ask != nil && m.page == 0
	if m.page == 0 && !m.search && a != nil {
		if asking && a.Ask.Kind == "question" {
			q := m.question(a)
			if q.q < len(a.Ask.Questions) {
				o := a.Ask.Questions[q.q].Options
				switch k {
				case "left", "h":
					m.opt = max(0, m.opt-1)
					return nil
				case "right", "l":
					m.opt = min(len(o)-1, m.opt+1)
					return nil
				case "a":
					if m.opt < len(o) {
						return m.choose(q, o[m.opt].Label)
					}
				case "r":
					c := m.ask("answer", a.Ask.Questions[q.q].Q)
					m.in.ask, m.in.q, m.in.got = q.ask, q.q, q.got
					return c
				}
			}
		} else if asking && k == "a" {
			return m.answer(a, engine.Answer{Allow: true}, "Approved")
		} else if asking && k == "A" && len(a.Ask.Always) > 0 {
			return m.answer(a, engine.Answer{Allow: true, Always: 1}, "Approved. "+a.Ask.Always[0])
		}
		if asking && k == "d" {
			c := m.ask("deny", "Say no to: "+a.Ask.Title+". Tell it why, or just press Enter")
			m.in.ask = a.Ask.ID
			return c
		}
		p := "/api/agents/" + a.ID
		switch k {
		case "r":
			return m.ask("send", "Message to "+a.Name)
		case "i":
			return m.post(p+"/interrupt", nil, "Interrupted. It keeps its place")
		case "x":
			if m.confirm == a.ID {
				m.confirm = ""
				return m.post(p+"/stop", nil, "Stopped. You can resume it later")
			}
			m.confirm = a.ID
			m.flash, m.flashAt = flash{"Press x again to stop " + a.Name, true}, time.Now()
			return nil
		case "m":
			return m.post(p+"/ack", nil, "Marked as read")
		case "o":
			return m.post(p+"/open", nil, "Opened")
		case "c":
			return m.inside(a)
		case "w":
			return m.post(p+"/resume", nil, "Resumed")
		}
	}
	if m.page == 0 && !m.open && !m.search {
		switch k {
		case "up", "k":
			m.move(-1)
		case "down", "j":
			m.move(1)
		case "g", "home":
			m.move(-1e6)
		case "G", "end":
			m.move(1e6)
		case "enter":
			if a != nil {
				m.open, m.view, m.text = true, 0, ""
				m.vp.SetContent("")
				return m.fetch()
			}
		}
		return nil
	}
	switch k {
	case "esc", "backspace":
		m.open, m.search, m.page, m.text = false, false, 0, ""
		return nil
	case "tab", "shift+tab":
		if m.open {
			d := 1
			if k == "shift+tab" {
				d = len(views) - 1
			}
			m.view, m.text = (m.view+d)%len(views), ""
			m.vp.SetContent("")
			m.vp.GotoTop()
			return m.fetch()
		}
	case "g", "home":
		m.vp.GotoTop()
	case "G", "end":
		m.vp.GotoBottom()
	}
	var c tea.Cmd
	m.vp, c = m.vp.Update(x)
	return c
}

// inside steps into the agent's own session in this terminal, then comes back.
func (m *model) inside(a *engine.Agent) tea.Cmd {
	if a.Live && a.Reach != "tmux" && a.Reach != "attach" {
		return m.post("/api/agents/"+a.ID+"/open", nil, "Opened")
	}
	var o struct{ Text string }
	if err := m.get("/api/agents/"+a.ID+"/command", &o); err != nil {
		return func() tea.Msg { return flash{err.Error(), true} }
	}
	c := exec.Command("/bin/sh", "-c", o.Text)
	return tea.ExecProcess(c, func(err error) tea.Msg {
		if err != nil {
			return flash{"That session closed: " + err.Error(), true}
		}
		return flash{"Back on the board", false}
	})
}

func pad(s string, w int) string { return " " + fit(s, w-1) }

func (m *model) View() string { return paint(m.view_(), m.theme, m.w, m.h) }

func (m *model) view_() string {
	if m.w == 0 {
		return ""
	}
	if m.help {
		return helpText
	}
	w := m.w
	var top []string
	tabs := ""
	for i, p := range pages {
		s := fmt.Sprintf(" %d %s ", i+1, p)
		if i == m.page {
			tabs += lipgloss.NewStyle().Bold(true).Background(cSel).Render(s)
		} else {
			tabs += dim.Render(s)
		}
	}
	top = append(top, pad(title(m.s), w), pad(limitLine(m.s.Limits, w-2), w), "", fit(tabs, w), "")
	if m.err != nil {
		top = append(top, pad(bad.Render(m.err.Error()), w), "")
	} else if m.page == 0 && !m.open {
		for i, a := range m.s.Alerts {
			if i < 3 && a.Kind != "stuck" && a.Kind != "burn" && a.Kind != "clash" {
				top = append(top, pad(need.Render("! "+a.Text), w))
			}
		}
		if len(top) > 5 {
			top = append(top, "")
		}
		if !m.s.Hooks && m.s.Ready {
			top = append(top, pad(need.Render("Not connected to Claude Code yet, so you can only watch. Run: muster install"), w))
		}
	}

	var foot string
	switch {
	case m.in != nil:
		m.ti.Width = w - 6
		if m.in.kind == "say" {
			m.in.label = m.sayLabel()
		}
		foot = pad(bold.Render(m.in.label), w) + "\n" + pad(m.ti.View(), w)
	case time.Since(m.flashAt) < 6*time.Second && m.flash.text != "":
		st := done
		if m.flash.bad {
			st = bad
		}
		foot = "\n" + pad(st.Render(m.flash.text), w)
	default:
		foot = "\n" + pad(dim.Render(m.hint()), w)
	}
	room := m.h - len(top) - 2
	var body []string
	switch {
	case m.page == 0 && !m.open && !m.search:
		body = m.list(w, room)
	case m.page == 0 && !m.search:
		body = m.inner(w, room)
	default:
		m.vp.Width, m.vp.Height = w-1, max(1, room)
		body = strings.Split(m.vp.View(), "\n")
		for i := range body {
			body[i] = " " + body[i]
		}
	}
	for len(body) < room {
		body = append(body, "")
	}
	return strings.Join(top, "\n") + "\n" + strings.Join(body[:max(0, room)], "\n") + "\n" + foot
}

func (m *model) hint() string {
	a := m.cur()
	if m.search {
		return "↑↓ scroll   / search again   esc back"
	}
	if m.page != 0 {
		return "↑↓ scroll   1 agents   / search   ? all keys   q quit"
	}
	if a != nil && a.Ask != nil {
		if a.Ask.Kind == "question" {
			return "←→ choose   a answer   r type your own   d decline   enter look inside   ? all keys"
		}
		h := "a approve   d deny   "
		if len(a.Ask.Always) > 0 {
			h += "A " + strings.ToLower(a.Ask.Always[0][:1]) + a.Ask.Always[0][1:] + "   "
		}
		return h + "enter look inside   ? all keys"
	}
	if m.open {
		return "tab next view   r message   i interrupt   x stop   c step in   esc back"
	}
	return "@ message any chat   r message this one   enter look inside   n new agent   / search   ? all keys   q quit"
}

// asked draws what the selected agent wants, with its choices.
func (m *model) asked(a *engine.Agent, w, most int) []string {
	var out []string
	if a.Ask.Kind == "question" {
		q := m.question(a)
		if q.q >= len(a.Ask.Questions) {
			return nil
		}
		x := a.Ask.Questions[q.q]
		out = append(out, bold.Render(x.Q))
		if len(a.Ask.Questions) > 1 {
			out[0] += dim.Render(fmt.Sprintf("  (%d of %d)", q.q+1, len(a.Ask.Questions)))
		}
		for i, o := range x.Options {
			p, st := "  ", lipgloss.NewStyle()
			if i == m.opt {
				p, st = need.Render("▸ "), bold
			}
			out = append(out, p+st.Render(o.Label)+dim.Render("  "+o.Desc))
		}
	} else {
		for _, l := range strings.Split(a.Ask.Detail, "\n") {
			out = append(out, l)
		}
	}
	if len(out) > most {
		n := len(out) - most + 1
		out = append(out[:most-1], need.Render(fmt.Sprintf("… %d more lines. Press enter to read them before you approve", n)))
	}
	return out
}

func (m *model) list(w, room int) []string {
	var out []string
	at := 0
	if !m.s.Ready {
		return []string{pad(dim.Render("Reading your agents' history…"), w)}
	}
	if len(m.s.Agents) == 0 {
		return []string{pad("No agents in the last day.", w), pad(dim.Render("Press n to start one, or run claude in any terminal and it shows up here."), w)}
	}
	for _, g := range groups {
		first := true
		for _, a := range m.s.Agents {
			if a.State != g.state {
				continue
			}
			if first {
				if len(out) > 0 {
					out = append(out, "")
				}
				out = append(out, pad(dim.Render(g.title), w))
				first = false
			}
			r := row(a, w-3, m.n)
			if a.ID != m.sel {
				out = append(out, "  "+r)
				continue
			}
			at = len(out)
			out = append(out, bold.Render("▌ ")+r)
			in := func(s string) { out = append(out, faint.Render("│   ")+ansi.Truncate(s, w-6, "…")) }
			if a.Ask != nil {
				for _, l := range m.asked(a, w-6, 10) {
					in(l)
				}
			} else if a.State != "working" && a.LastText != "" {
				in(strings.Join(strings.Fields(a.LastText), " "))
			}
			for _, f := range a.Flags {
				in(bad.Render("! " + f.Text))
			}
			meta := []string{a.Provider, strings.TrimPrefix(a.Model, "claude-"), a.Project}
			if a.Branch != "" {
				meta = append(meta, a.Branch)
			}
			if a.Progress.Total > 0 {
				meta = append(meta, fmt.Sprintf("%d of %d steps", a.Progress.Done, a.Progress.Total))
			}
			meta = append(meta, fmt.Sprintf("$%.2f", a.USD), fmt.Sprintf("memory %.0f%%", a.CtxPct))
			if a.Share7 >= 0.05 {
				meta = append(meta, fmt.Sprintf("~%.1f%% of week", a.Share7))
			}
			if len(a.Subs) > 0 {
				meta = append(meta, fmt.Sprintf("%d subagents", len(a.Subs)))
			}
			in(dim.Render(strings.Join(meta, " · ")))
		}
	}
	if len(out) > room { // keep the selected agent in view
		s := max(0, min(at-room/3, len(out)-room))
		out = out[s:]
	}
	return out
}

func (m *model) inner(w, room int) []string {
	a := m.cur()
	if a == nil {
		return []string{pad("That agent is gone. Press esc.", w)}
	}
	out := []string{pad(row(a, w-2, m.n), w)}
	if a.Ask != nil {
		for _, l := range m.asked(a, w-4, max(6, room/2)) {
			out = append(out, "  "+ansi.Truncate(l, w-4, "…"))
		}
	}
	t := ""
	for i, v := range views {
		if i == m.view {
			t += bold.Underline(true).Render(v) + "   "
		} else {
			t += dim.Render(v) + "   "
		}
	}
	out = append(out, "", pad(t, w), "")
	m.vp.Width, m.vp.Height = w-1, max(1, room-len(out))
	if m.text == "" {
		return append(out, pad(dim.Render("Loading…"), w))
	}
	for _, l := range strings.Split(m.vp.View(), "\n") {
		out = append(out, " "+l)
	}
	return out
}

const helpText = `
  ANSWER                          LOOK
  a  approve, or pick the choice  enter  look inside an agent
  A  approve and don't ask again  tab    timeline, changes, screen, checklist
  d  deny, with a reason          /      search everything
  ←→ move between choices         1-8    pages
  r  type an answer or a message  esc    back
  @  message any chat, or @all    L      light, dark or automatic
  m  mark as read

  CONTROL                         ADD
  i  interrupt, keep the session  n  start an agent
  x  stop (press twice)           t  add a task to the queue
  w  resume a finished one
  c  step into its session here   ?  this help
  o  open it in its own window    q  quit

  "~" marks an estimate. A plain percentage came from the agent or its checklist.

  Press any key to go back.`
