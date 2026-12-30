package engine

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
)

// handles gives every agent a short name with no spaces, so a message can start
// with it. The first agent with a name keeps it; later ones add their id.
func handles(list []*Agent) {
	used := map[string]bool{"all": true, "working": true}
	for _, a := range list {
		var b strings.Builder
		for _, r := range strings.ToLower(a.Name) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' {
				b.WriteRune(r)
			} else if s := b.String(); s != "" && !strings.HasSuffix(s, "-") {
				b.WriteByte('-')
			}
		}
		h := strings.Trim(b.String(), "-.")
		if r := []rune(h); len(r) > 28 {
			h = strings.Trim(string(r[:28]), "-.")
		}
		if h == "" || used[h] {
			h = strings.Trim(h+"-"+a.ID[:min(4, len(a.ID))], "-")
		}
		if used[h] {
			h = a.ID
		}
		used[h] = true
		a.Handle = h
	}
}

// aim finds who a name means: "all" is every open agent, "working" the busy
// ones, and part of a name works while it fits only one agent.
func aim(list []*Agent, name string) ([]*Agent, error) {
	name = strings.ToLower(strings.TrimPrefix(name, "@"))
	var out, part []*Agent
	for _, a := range list {
		switch {
		case name == "all" && a.Live, name == "working" && a.State == "working":
			out = append(out, a)
		case a.ID == name || a.Handle == name:
			return []*Agent{a}, nil
		case name != "" && strings.HasPrefix(a.Handle, name):
			part = append(part, a)
		}
	}
	if name == "all" || name == "working" {
		if len(out) == 0 {
			return nil, errors.New("no agent is " + map[string]string{"all": "open", "working": "working"}[name])
		}
		return out, nil
	}
	if len(part) == 1 {
		return part, nil
	}
	if len(part) > 1 {
		return nil, fmt.Errorf("@%s fits %d agents, such as @%s and @%s", name, len(part), part[0].Handle, part[1].Handle)
	}
	return nil, errors.New("no agent is called @" + name)
}

// splitLine takes the leading @names off a message.
func splitLine(line string) (to []string, text string) {
	text = strings.TrimSpace(line)
	for strings.HasPrefix(text, "@") {
		i := strings.IndexFunc(text, unicode.IsSpace)
		if i < 0 {
			i = len(text)
		}
		to = append(to, strings.TrimRight(text[1:i], ",:"))
		text = strings.TrimSpace(text[i:])
	}
	return
}

type Said struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Text string `json:"text"`
}

// Say sends one message to several agents at once. Every name has to be right
// before anything is sent, so a typo never reaches only half of them.
func (e *Engine) Say(to []string, text string) ([]Said, error) {
	names, rest := splitLine(text)
	if len(to) == 0 {
		to, text = names, rest
	}
	if len(to) == 0 {
		return nil, errors.New("say who it is for, such as @all or @" + e.anyHandle())
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("write a message after the name")
	}
	list := e.State().Agents
	seen := map[string]bool{}
	var hit []*Agent
	for _, n := range to {
		as, err := aim(list, n)
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			if !seen[a.ID] {
				seen[a.ID] = true
				hit = append(hit, a)
			}
		}
	}
	out := make([]Said, len(hit))
	var wg sync.WaitGroup
	for i, a := range hit {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t, err := e.Send(a.ID, text)
			out[i] = Said{a.ID, a.Name, err == nil, t}
			if err != nil {
				out[i].Text = err.Error()
			}
		}()
	}
	wg.Wait()
	return out, nil
}

func (e *Engine) anyHandle() string {
	for _, a := range e.State().Agents {
		return a.Handle
	}
	return "name"
}
