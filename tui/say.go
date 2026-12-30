package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"muster/engine"
)

// word returns the @name being typed, if the cursor is still in the names.
func word(v string) (head, w string, ok bool) {
	i := strings.LastIndex(v, " ") + 1
	for _, f := range strings.Fields(v[:i]) {
		if !strings.HasPrefix(f, "@") {
			return "", "", false
		}
	}
	return v[:i], strings.ToLower(strings.TrimPrefix(v[i:], "@")), strings.HasPrefix(v[i:], "@")
}

func (m *model) matches(w string) (out []string) {
	for _, a := range m.s.Agents {
		if strings.HasPrefix(a.Handle, w) {
			out = append(out, a.Handle)
		}
	}
	for _, x := range []string{"all", "working"} {
		if strings.HasPrefix(x, w) {
			out = append(out, x)
		}
	}
	return
}

// complete fills in as much of the name as is certain, or steps through the
// choices when Tab is pressed again.
func (m *model) complete() {
	head, w, ok := word(m.ti.Value())
	if !ok {
		return
	}
	c := m.matches(w)
	if len(c) == 0 {
		return
	}
	p := c[0]
	for _, x := range c[1:] {
		for !strings.HasPrefix(x, p) {
			p = p[:len(p)-1]
		}
	}
	if len(c) == 1 {
		p += " "
	} else if p == w {
		p = c[0] + " "
	}
	m.ti.SetValue(head + "@" + p)
	m.ti.CursorEnd()
}

func (m *model) sayLabel() string {
	_, w, ok := word(m.ti.Value())
	if !ok {
		return "Enter sends it"
	}
	c := m.matches(w)
	if len(c) == 0 {
		return "No agent is called @" + w
	}
	return "To: " + ansi.Truncate("@"+strings.Join(c, "  @"), max(10, m.w-24), "…") + "   Tab fills in"
}

func (m *model) say(v string) tea.Cmd {
	return func() tea.Msg {
		var o []engine.Said
		if err := m.c.Do(context.Background(), "POST", "/api/say", map[string]string{"text": v}, &o); err != nil {
			return flash{err.Error(), true}
		}
		var p []string
		good := 0
		for _, x := range o {
			if x.OK {
				good++
			} else {
				p = append(p, x.Name+": "+x.Text)
			}
		}
		if len(p) == 0 && len(o) == 1 {
			return flash{o[0].Name + ": " + o[0].Text, false}
		}
		if len(p) == 0 {
			return flash{fmt.Sprintf("Sent to %d agents", good), false}
		}
		return flash{fmt.Sprintf("Sent to %d of %d. ", good, len(o)) + strings.Join(p, "; "), true}
	}
}

func (m *model) setTheme(t string) {
	m.theme = t
	lipgloss.SetHasDarkBackground(t == "dark" || t != "light" && m.dark)
}

func (m *model) nextTheme() tea.Cmd {
	n := map[string]string{"light": "dark", "dark": "auto"}[m.theme]
	if n == "" {
		n = "light"
	}
	m.setTheme(n)
	m.flash, m.flashAt = flash{map[string]string{"light": "Light", "dark": "Dark", "auto": "Matching your terminal"}[n], false}, time.Now()
	return m.post("/api/config", map[string]string{"theme": n}, m.flash.text)
}

// paint fills the screen with the chosen theme's own background. Automatic
// leaves the terminal's colors alone.
func paint(s, theme string, w, h int) string {
	base := map[string]string{"light": "\x1b[48;5;255m\x1b[38;5;234m", "dark": "\x1b[48;5;233m\x1b[38;5;253m"}[theme]
	if base == "" || w == 0 {
		return s
	}
	fix := strings.NewReplacer("\x1b[0m", "\x1b[0m"+base, "\x1b[m", "\x1b[m"+base)
	lines := strings.Split(s, "\n")
	for len(lines) < h {
		lines = append(lines, "")
	}
	for i, l := range lines {
		lines[i] = base + fix.Replace(l) + strings.Repeat(" ", max(0, w-ansi.StringWidth(l))) + "\x1b[0m"
	}
	return strings.Join(lines, "\n")
}
