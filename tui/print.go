// Package tui is the terminal screen.
package tui

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"muster/engine"
)

func ad(l, d string) lipgloss.AdaptiveColor { return lipgloss.AdaptiveColor{Light: l, Dark: d} }

var (
	cNeed  = ad("#b45309", "#fbb315")
	cWork  = ad("#1b64be", "#6aabf1")
	cDone  = ad("#006c10", "#3fc254")
	cBad   = ad("#b91c1c", "#f07172")
	cDim   = ad("#6b6b6b", "#8b8b8b")
	cFaint = ad("#c4c4c4", "#4a4a4a")
	cSel   = ad("#d0d0d0", "#303030")

	bold  = lipgloss.NewStyle().Bold(true)
	dim   = lipgloss.NewStyle().Foreground(cDim)
	faint = lipgloss.NewStyle().Foreground(cFaint)
	need  = lipgloss.NewStyle().Foreground(cNeed)
	work  = lipgloss.NewStyle().Foreground(cWork)
	done  = lipgloss.NewStyle().Foreground(cDone)
	bad   = lipgloss.NewStyle().Foreground(cBad)
)

func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}

func dur(ms int64) string {
	s := max(0, ms/1000)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s < 86400:
		return fmt.Sprintf("%dh%02d", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%dd", s/86400)
}

func since(t int64) string {
	if t == 0 {
		return ""
	}
	return dur(time.Now().UnixMilli() - t)
}

func bar(pct float64, w int, st lipgloss.Style) string {
	n := int(math.Round(pct / 100 * float64(w)))
	n = max(0, min(w, n))
	return st.Render(strings.Repeat("━", n)) + faint.Render(strings.Repeat("─", w-n))
}

func pctText(p engine.Progress) string {
	switch p.Source {
	case "none", "":
		return "    "
	case "estimate":
		return fmt.Sprintf("%4s", fmt.Sprintf("~%d%%", int(p.Pct+.5)))
	}
	return fmt.Sprintf("%4s", fmt.Sprintf("%d%%", int(p.Pct+.5)))
}

func limitStyle(p float64) lipgloss.Style {
	if p >= 90 {
		return bad
	} else if p >= 70 {
		return need
	}
	return work
}

func resets(l engine.Limit) string {
	if l.Expired {
		return "reset, no new reading yet"
	}
	t := time.UnixMilli(l.Resets)
	f := "3:04 PM"
	if time.Until(t) > 20*time.Hour {
		f = "Mon 3 PM"
	}
	return "resets " + t.Format(f) + " (" + dur(time.Until(t).Milliseconds()) + ")"
}

func limitLine(ls []engine.Limit, w int) string {
	if len(ls) == 0 {
		return dim.Render("Plan usage shows here after your next Claude Code reply (needs: muster install)")
	}
	var p []string
	multi := map[string]bool{}
	for _, l := range ls {
		multi[l.Account] = true
	}
	for _, l := range ls {
		n := map[string]string{"5h": "5-hour", "7d": "week"}[l.Window]
		if len(multi) > 1 {
			n = ansi.Truncate(l.Account, 14, "…") + " " + n
		}
		p = append(p, n+" "+bar(l.Pct, 12, limitStyle(l.Pct))+" "+limitStyle(l.Pct).Render(fmt.Sprintf("%.0f%%", l.Pct))+" "+dim.Render(resets(l)))
	}
	return ansi.Truncate(strings.Join(p, "   "), w, "…")
}

var groups = []struct{ state, title string }{{"needs", "NEEDS YOU"}, {"working", "WORKING"}, {"done", "FINISHED"}}

func glyph(a *engine.Agent, tick int) string {
	switch a.State {
	case "needs":
		return need.Render("●")
	case "working":
		return work.Render(string([]rune("◐◓◑◒")[tick%4]))
	}
	if a.Live {
		return done.Render("✓")
	}
	return faint.Render("✓")
}

func headline(a *engine.Agent) string {
	switch {
	case a.State == "needs" && a.Ask != nil:
		return a.Reason + ": " + a.Ask.Title
	case a.State == "needs":
		return a.Reason
	case a.State == "working":
		return a.Step
	}
	return a.Reason
}

func row(a *engine.Agent, w, tick int) string {
	nameW := min(28, max(14, w/5))
	tail := fmt.Sprintf(" %6s", since(a.Since))
	if a.State == "done" {
		tail = fmt.Sprintf(" %6s", since(a.Last))
	}
	share := "        "
	if a.Share5 >= 0.05 {
		share = fmt.Sprintf(" %7s", fmt.Sprintf("~%.1f%%", a.Share5))
	}
	prog := strings.Repeat(" ", 13)
	if a.State != "done" && a.Progress.Source != "none" {
		st := work
		if a.State == "needs" {
			st = need
		}
		prog = bar(a.Progress.Pct, 8, st) + " " + pctText(a.Progress)
	}
	if w < 80 {
		share = ""
	}
	mid := w - nameW - 3 - 14 - len(share) - len(tail) - 2
	proj := ""
	if w >= 100 {
		proj = dim.Render(fit(a.Project, 14)) + " "
		mid -= 15
	}
	h := headline(a)
	if len(a.Flags) > 0 && a.State == "working" {
		h += bad.Render("  ! " + a.Flags[0].Text)
	} else if a.State == "done" {
		h = dim.Render(h)
	}
	return glyph(a, tick) + " " + fit(bold.Render(a.Name), nameW) + " " + proj + fit(h, mid) + " " + prog + dim.Render(share+tail)
}

func counts(s engine.State) (n [3]int) {
	for _, a := range s.Agents {
		for i, g := range groups {
			if a.State == g.state {
				n[i]++
			}
		}
	}
	return
}

func title(s engine.State) string {
	n := counts(s)
	need1 := fmt.Sprintf("%d need you", n[0])
	if n[0] == 1 {
		need1 = "1 needs you"
	}
	if n[0] > 0 {
		need1 = need.Bold(true).Render(need1)
	}
	return bold.Render("muster") + "  " + need1 + dim.Render(" · ") + fmt.Sprintf("%d working", n[1]) + dim.Render(" · ") + fmt.Sprintf("%d finished", n[2]) + dim.Render(fmt.Sprintf("   $%.2f today at API prices", s.TodayUSD))
}

// Print draws the board once, for `muster ls`.
func Print(s engine.State) string {
	w := 120
	var b strings.Builder
	b.WriteString(title(s) + "\n" + limitLine(s.Limits, w) + "\n")
	for _, g := range groups {
		first := true
		for _, a := range s.Agents {
			if a.State != g.state {
				continue
			}
			if first {
				b.WriteString("\n" + dim.Render(g.title) + "\n")
				first = false
			}
			b.WriteString(row(a, w, 0) + "\n")
		}
	}
	return b.String()
}

func num(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.0fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func usd(s engine.Slice) string {
	if !s.Priced && s.USD == 0 {
		return "unpriced"
	}
	return fmt.Sprintf("$%.2f", s.USD)
}

// PrintUsage is the usage page, also used by the screen.
func PrintUsage(u engine.Usage) string {
	var b strings.Builder
	for _, l := range u.Limits {
		n := map[string]string{"5h": "5-hour limit", "7d": "Weekly limit"}[l.Window]
		b.WriteString(fit(n, 14) + bar(l.Pct, 30, limitStyle(l.Pct)) + fmt.Sprintf(" %3.0f%%  ", l.Pct) + resets(l) + dim.Render("  "+l.Account) + "\n")
		if !l.Expired {
			x := fmt.Sprintf("%.0f of those points came from agents on this machine", l.Here)
			if l.Hits > 0 {
				x += ", and at this pace it runs out " + time.UnixMilli(l.Hits).Format("Mon 3:04 PM")
			}
			b.WriteString(strings.Repeat(" ", 14) + dim.Render(x) + "\n")
		}
	}
	if len(u.Limits) == 0 {
		b.WriteString(dim.Render("No plan reading yet. It arrives with your next Claude Code reply after `muster install`.") + "\n")
	}
	fmt.Fprintf(&b, "\n%s  %s tokens over %d days %s\n", bold.Render(fmt.Sprintf("$%.2f", u.USD)), num(u.Tokens), u.Days, dim.Render("(API prices, for comparison; your plan doesn't bill per token)"))
	if u.Unpriced > 0 {
		fmt.Fprintf(&b, "%s\n", need.Render(fmt.Sprintf("%d replies used a model with no known price, so this is a minimum", u.Unpriced)))
	}
	b.WriteString("\n" + dim.Render(fit("BY TASK", 46)+fmt.Sprintf("%9s %9s %10s %8s", "of 5h", "of week", "API price", "tokens")) + "\n")
	for i, s := range u.Sessions {
		if i == 14 {
			break
		}
		sh := func(p float64) string {
			if p < 0.05 {
				return "-"
			}
			return fmt.Sprintf("~%.1f%%", p)
		}
		b.WriteString(fit(s.Name, 46) + fmt.Sprintf("%9s %9s %10s %8s\n", sh(s.Share5), sh(s.Share7), usd(s), num(s.Tokens)))
	}
	for _, g := range []struct {
		t string
		s []engine.Slice
	}{{"BY PROJECT", u.Projects}, {"BY MODEL", u.Models}, {"BY LOGIN", u.Accounts}, {"MAIN OR SUBAGENT", u.Subs}} {
		b.WriteString("\n" + dim.Render(g.t) + "\n")
		top := 0.01
		for _, s := range g.s {
			top = max(top, s.USD)
		}
		for i, s := range g.s {
			if i == 6 {
				break
			}
			b.WriteString(fit(s.Name, 30) + bar(100*s.USD/top, 24, work) + fmt.Sprintf(" %10s %8s\n", usd(s), num(s.Tokens)))
		}
	}
	return b.String()
}

// StatusLine is shown inside Claude Code when you had no status line of your own.
func StatusLine(in []byte) string {
	var m struct {
		Model struct {
			Name string `json:"display_name"`
		} `json:"model"`
		Ctx struct {
			Used float64 `json:"used_percentage"`
		} `json:"context_window"`
		Limits map[string]struct {
			Pct    float64 `json:"used_percentage"`
			Resets int64   `json:"resets_at"`
		} `json:"rate_limits"`
	}
	json.Unmarshal(in, &m)
	p := []string{m.Model.Name, fmt.Sprintf("memory %.0f%%", m.Ctx.Used)}
	for _, k := range [][2]string{{"five_hour", "5h"}, {"seven_day", "week"}} {
		if l, ok := m.Limits[k[0]]; ok {
			p = append(p, fmt.Sprintf("%s %.0f%% resets in %s", k[1], l.Pct, dur(l.Resets*1000-time.Now().UnixMilli())))
		}
	}
	return strings.Join(p, " · ")
}
