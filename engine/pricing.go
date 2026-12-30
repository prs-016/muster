package engine

import "strings"

// Rate is US dollars per million tokens. Subscribers don't pay these: muster
// uses them to compare tasks and to show what the same work would cost on the API.
type Rate struct {
	In   float64 `json:"in"`
	Out  float64 `json:"out"`
	Read float64 `json:"read"`
	W5   float64 `json:"write5m"`
	W1   float64 `json:"write1h"`
}

// From platform.claude.com/docs/en/about-claude/pricing, read 2026-12-30.
// The longest matching prefix wins. Override or add with "prices" in config.json.
var rates = map[string]Rate{
	"claude-fable-5-2":  {8, 40, .20, 10, 16},
	"claude-fable-5-1":  {10, 50, .25, 12.5, 20},
	"claude-fable-5":    {10, 50, 1, 12.5, 20},
	"claude-mythos-5-2": {8, 40, .20, 10, 16},
	"claude-mythos-5-1": {10, 50, .25, 12.5, 20},
	"claude-mythos-5":   {10, 50, 1, 12.5, 20},
	"claude-opus-5-6":   {4, 20, .20, 5, 8},
	"claude-opus-5-5":   {4, 20, .20, 5, 8},
	"claude-opus-5":     {5, 25, .5, 6.25, 10},
	"claude-opus-4-8":   {5, 25, .5, 6.25, 10},
	"claude-opus-4-7":   {5, 25, .5, 6.25, 10},
	"claude-opus-4-6":   {5, 25, .5, 6.25, 10},
	"claude-opus-4-5":   {5, 25, .5, 6.25, 10},
	"claude-opus-4":     {15, 75, 1.5, 18.75, 30},
	"claude-sonnet-5-6": {2, 10, .10, 2.5, 4},
	"claude-sonnet-5-5": {2, 10, .10, 2.5, 4},
	"claude-sonnet-5":   {2, 10, .20, 2.5, 4},
	"claude-sonnet-4":   {3, 15, .30, 3.75, 6},
	"claude-haiku-5-5":  {.10, .50, .01, .125, .20},
	"claude-haiku-4-5":  {1, 5, .10, 1.25, 2},
}

type Tokens struct {
	In, Out, Read, W5, W1 int64
}

func (t Tokens) Total() int64  { return t.In + t.Out + t.Read + t.W5 + t.W1 }
func (t Tokens) Prompt() int64 { return t.In + t.Read + t.W5 + t.W1 }

// price returns the cost and whether the model is one we have a rate for. An
// unknown model is reported as unpriced, never as free.
func price(custom map[string]Rate, model string, t Tokens, fast bool) (float64, bool) {
	find := func(m map[string]Rate) (Rate, bool) {
		best, ok := "", false
		for k := range m {
			if strings.HasPrefix(model, k) && len(k) >= len(best) {
				best, ok = k, true
			}
		}
		return m[best], ok
	}
	r, ok := find(custom)
	if !ok {
		r, ok = find(rates)
		if strings.HasPrefix(model, "claude-haiku-5-5") && t.Prompt() > 100_000 {
			r = Rate{.50, 2.50, .05, .625, 1}
		}
	}
	if !ok {
		return 0, false
	}
	usd := (float64(t.In)*r.In + float64(t.Out)*r.Out + float64(t.Read)*r.Read + float64(t.W5)*r.W5 + float64(t.W1)*r.W1) / 1e6
	if fast {
		usd *= 2
	}
	return usd, true
}
