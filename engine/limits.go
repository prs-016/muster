package engine

import (
	"database/sql"
	"sort"
	"time"
)

type execer interface {
	Exec(string, ...any) (sql.Result, error)
}

// putLimit stores a plan-limit reading, skipping repeats of the last one.
func putLimit(x execer, account, win string, ts int64, pct float64, resets int64) {
	x.Exec(`INSERT INTO limits SELECT ?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM (SELECT pct, resets, ts FROM limits WHERE account=? AND win=? ORDER BY ts DESC LIMIT 1) WHERE (pct=? AND ABS(resets-?)<60000 AND ?-ts<300000) OR ts>=?)`,
		account, win, ts, pct, resets, account, win, pct, resets, ts, ts)
}

type spend struct {
	ts      int64
	session string
	usd     float64
}

var windows = map[string]int64{"5h": 5 * 3600e3, "7d": 7 * 24 * 3600e3}

// split shares out each rise in the account-wide percentage among the sessions
// that were spending just before it. Claude Code only reports the total, so a
// task's share is always an estimate. A rise with no local spending came from
// somewhere else, such as claude.ai or another computer, and is left out.
func split(readings [][2]float64, use []spend) (share map[string]float64, here float64) {
	share = map[string]float64{}
	j := 0
	for i := 1; i < len(readings); i++ {
		rise := readings[i][1] - readings[i-1][1]
		by, sum := map[string]float64{}, 0.0
		for j < len(use) && float64(use[j].ts) <= readings[i][0] {
			by[use[j].session] += use[j].usd
			sum += use[j].usd
			j++
		}
		if rise <= 0 || sum <= 0 {
			continue
		}
		for s, u := range by {
			share[s] += rise * u / sum
		}
		here += rise
	}
	return
}

func (e *Engine) computeShares() {
	now := nowMs()
	shares := map[string][3]float64{}
	var limits []Limit
	for _, ac := range e.accts {
		for _, w := range []string{"5h", "7d"} {
			l := Limit{Account: ac.Label, Window: w}
			if e.db.QueryRow(`SELECT ts,pct,resets FROM limits WHERE account=? AND win=? ORDER BY ts DESC LIMIT 1`, ac.Label, w).Scan(&l.Seen, &l.Pct, &l.Resets) != nil {
				continue
			}
			if l.Resets < now { // that window is over and nothing has used the new one yet
				l.Expired, l.Pct = true, 0
				limits = append(limits, l)
				continue
			}
			start := l.Resets - windows[w]
			read := [][2]float64{{float64(start), 0}}
			if rows, err := e.db.Query(`SELECT ts,pct FROM limits WHERE account=? AND win=? AND ts>=? AND ABS(resets-?)<600000 ORDER BY ts`, ac.Label, w, start, l.Resets); err == nil {
				for rows.Next() {
					var t int64
					var p float64
					rows.Scan(&t, &p)
					// Sessions report at different moments, so an older, lower number can arrive late.
					if p >= read[len(read)-1][1] {
						read = append(read, [2]float64{float64(t), p})
					}
				}
				rows.Close()
			}
			var use []spend
			if rows, err := e.db.Query(`SELECT ts,session,CASE WHEN priced=1 THEN usd ELSE (inp+out*5+cr*0.1+cw5*1.25+cw1*2)/1e6 END FROM usage WHERE account=? AND ts>=? ORDER BY ts`, ac.Label, start); err == nil {
				for rows.Next() {
					var s spend
					rows.Scan(&s.ts, &s.session, &s.usd)
					use = append(use, s)
				}
				rows.Close()
			}
			sh, here := split(read, use)
			l.Here = here
			i := 0
			if w == "7d" {
				i = 1
			}
			for s, v := range sh {
				x := shares[s]
				x[i] = v
				shares[s] = x
			}
			// Pace: how much the number rose over the last half hour.
			span := int64(1800e3)
			if w == "7d" {
				span = 24 * 3600e3
			}
			from := read[0]
			for _, r := range read {
				if int64(r[0]) <= now-span {
					from = r
				}
			}
			if hrs := (float64(now) - max(from[0], float64(now-span))) / 3600e3; hrs > 0.05 {
				l.PerHour = (l.Pct - from[1]) / hrs
				if l.PerHour > 0.01 {
					if hit := now + int64((100-l.Pct)/l.PerHour*3600e3); hit < l.Resets {
						l.Hits = hit
					}
				}
			}
			if w == "5h" {
				tot, by := 0.0, map[string]float64{}
				for _, u := range use {
					if u.ts > now-1800e3 {
						by[u.session] += u.usd
						tot += u.usd
					}
				}
				for s, u := range by {
					x := shares[s]
					if tot > 0 {
						x[2] = l.PerHour * u / tot
					}
					shares[s] = x
				}
			}
			limits = append(limits, l)
		}
	}
	e.smu.Lock()
	e.shares, e.limits = shares, limits
	e.smu.Unlock()
}

// ---- reports for the Usage page ----

type Slice struct {
	Name   string  `json:"name"`
	USD    float64 `json:"usd"`
	Tokens int64   `json:"tokens"`
	Msgs   int64   `json:"msgs"`
	Priced bool    `json:"priced"`
	Extra  string  `json:"extra,omitempty"`
	Share5 float64 `json:"share_5h,omitempty"`
	Share7 float64 `json:"share_7d,omitempty"`
}
type Day struct {
	Day    string             `json:"day"`
	USD    float64            `json:"usd"`
	Tokens int64              `json:"tokens"`
	By     map[string]float64 `json:"by"`
}
type Usage struct {
	Days      int            `json:"days"`
	USD       float64        `json:"usd"`
	Tokens    int64          `json:"tokens"`
	In        int64          `json:"in"`
	Out       int64          `json:"out"`
	Read      int64          `json:"read"`
	Write     int64          `json:"write"`
	Unpriced  int64          `json:"unpriced_msgs"`
	ByDay     []Day          `json:"by_day"`
	Hours     []Slice        `json:"hours"`
	Projects  []Slice        `json:"projects"`
	Models    []Slice        `json:"models"`
	Accounts  []Slice        `json:"accounts"`
	Sessions  []Slice        `json:"sessions"`
	Subs      []Slice        `json:"subs"`
	Heat      [7][24]float64 `json:"heat"`
	LimitLine []Limit        `json:"limit_line"`
	Limits    []Limit        `json:"limits"`
	PlanUSD   float64        `json:"plan_usd_month"`
}

func (e *Engine) Usage(days int) (Usage, error) {
	if days < 1 || days > 90 {
		days = 7
	}
	n := time.Now()
	mid := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, n.Location())
	from := mid.AddDate(0, 0, 1-days).UnixMilli()
	u := Usage{Days: days, PlanUSD: e.cfg().PlanUSDMonth}
	for d := 0; d < days; d++ {
		u.ByDay = append(u.ByDay, Day{Day: mid.AddDate(0, 0, d+1-days).Format("2006-01-02"), By: map[string]float64{}})
	}
	idx := map[string]int{}
	for i, d := range u.ByDay {
		idx[d.Day] = i
	}
	u.Hours = make([]Slice, 24)
	groups := []map[string]*Slice{{}, {}, {}, {}, {}}
	bump := func(g int, k string, usd float64, tok int64, priced bool) {
		s := groups[g][k]
		if s == nil {
			s = &Slice{Name: k, Priced: true}
			groups[g][k] = s
		}
		s.USD += usd
		s.Tokens += tok
		s.Msgs++
		s.Priced = s.Priced && priced
	}
	rows, err := e.db.Query(`SELECT ts,session,sub,project,model,account,inp,out,cr,cw5+cw1,usd,priced FROM usage WHERE ts>=?`, from)
	if err != nil {
		return u, err
	}
	defer rows.Close()
	for rows.Next() {
		var ts, in, out, cr, cw int64
		var se, sub, pr, mo, ac string
		var usd float64
		var p bool
		if err := rows.Scan(&ts, &se, &sub, &pr, &mo, &ac, &in, &out, &cr, &cw, &usd, &p); err != nil {
			return u, err
		}
		t := time.UnixMilli(ts)
		tok := in + out + cr + cw
		u.USD += usd
		u.Tokens += tok
		u.In += in
		u.Out += out
		u.Read += cr
		u.Write += cw
		if !p {
			u.Unpriced++
		}
		if i, ok := idx[t.Format("2006-01-02")]; ok {
			u.ByDay[i].USD += usd
			u.ByDay[i].Tokens += tok
			u.ByDay[i].By[pr] += usd
		}
		if ts >= mid.UnixMilli() {
			u.Hours[t.Hour()].USD += usd
			u.Hours[t.Hour()].Tokens += tok
		}
		u.Heat[int(t.Weekday())][t.Hour()] += usd
		bump(0, pr, usd, tok, p)
		bump(1, mo, usd, tok, p)
		bump(2, ac, usd, tok, p)
		bump(3, se, usd, tok, p)
		who := "main agents"
		if sub != "" {
			who = "subagents"
		}
		bump(4, who, usd, tok, p)
	}
	for _, a := range e.accts { // an account that spent nothing still gets a row
		if groups[2][a.Label] == nil {
			groups[2][a.Label] = &Slice{Name: a.Label, Priced: true}
		}
		groups[2][a.Label].Extra = first(a.Plan, a.Provider)
	}
	flat := func(m map[string]*Slice, max int) []Slice {
		out := []Slice{}
		for _, s := range m {
			out = append(out, *s)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].USD != out[j].USD {
				return out[i].USD > out[j].USD
			}
			return out[i].Tokens > out[j].Tokens
		})
		if len(out) > max {
			out = out[:max]
		}
		return out
	}
	u.Projects, u.Models, u.Accounts, u.Sessions, u.Subs = flat(groups[0], 30), flat(groups[1], 30), flat(groups[2], 30), flat(groups[3], 60), flat(groups[4], 2)
	e.mu.Lock()
	e.smu.Lock()
	for i := range u.Sessions {
		s := &u.Sessions[i]
		sh := e.shares[s.Name]
		s.Share5, s.Share7 = sh[0], sh[1]
		s.Extra = s.Name
		if x := e.sessions[s.Name]; x != nil {
			s.Name = first(x.Title, x.AITitle, clip(x.Prompt, 60), "session "+s.Name[:min(8, len(s.Name))])
		} else {
			s.Name = "session " + s.Name[:min(8, len(s.Name))]
		}
	}
	u.Limits = e.limits
	e.smu.Unlock()
	e.mu.Unlock()
	lr, err := e.db.Query(`SELECT account,win,ts,pct,resets FROM limits WHERE ts>=? ORDER BY ts`, from)
	if err != nil {
		return u, err
	}
	defer lr.Close()
	for lr.Next() {
		var l Limit
		lr.Scan(&l.Account, &l.Window, &l.Seen, &l.Pct, &l.Resets)
		u.LimitLine = append(u.LimitLine, l)
	}
	return u, nil
}
