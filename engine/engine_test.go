package engine

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T) (*Engine, string) {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("MUSTER_HOME", filepath.Join(h, ".muster"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	os.MkdirAll(filepath.Join(h, ".claude", "projects", "p"), 0o755)
	os.MkdirAll(filepath.Join(h, ".codex", "sessions", "2026"), 0o755)
	e, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.db.Close() })
	return e, h
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestSplitSharesEachRise(t *testing.T) {
	share, here := split([][2]float64{{0, 10}, {100, 16}, {200, 20}, {300, 22}},
		[]spend{{50, "a", 2}, {60, "b", 1}, {150, "b", 5}})
	// 6 points split 2:1, then 4 to b, then 2 with nobody spending here.
	if !near(share["a"], 4) || !near(share["b"], 6) || !near(here, 10) {
		t.Fatal(share, here)
	}
}

func TestPrice(t *testing.T) {
	usd, ok := price(nil, "claude-opus-5-6", Tokens{In: 1e6}, false)
	if !ok || usd <= 0 {
		t.Fatal(usd, ok)
	}
	if _, ok := price(nil, "someone-elses-model", Tokens{In: 1e6}, false); ok {
		t.Fatal("an unknown model must stay unpriced, not cost $0")
	}
	if u, ok := price(map[string]Rate{}, "", Tokens{}, false); u != 0 {
		t.Fatal(u, ok)
	}
}

func reply(id string, out int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","sessionId":"s1","cwd":"/x/shop","message":{"id":"%s","role":"assistant","model":"claude-opus-5-6","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":%d}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), id, out)
}

// The same reply appears on several lines and again in a resumed session.
func TestRepliesCountOnce(t *testing.T) {
	e, h := open(t)
	d := filepath.Join(h, ".claude", "projects", "p")
	os.WriteFile(filepath.Join(d, "s1.jsonl"), []byte(reply("m1", 5)+reply("m1", 50)), 0o644)
	os.WriteFile(filepath.Join(d, "s2.jsonl"), []byte(reply("m1", 50)+reply("m2", 10)), 0o644)
	// Seen running before its transcript is read: it must still get its login.
	e.sessions["s1"] = &Session{ID: "s1", Provider: "claude", Files: map[string]int64{}, Subs: map[string]*Sub{}}
	e.scan()
	e.scan()
	u, err := e.Usage(1)
	if err != nil {
		t.Fatal(err)
	}
	if u.Out != 60 || u.In != 200 {
		t.Fatal(u.Out, u.In)
	}
	for _, a := range u.Accounts {
		if a.Name == "" {
			t.Fatal("usage without a login never gets a plan share")
		}
	}
}

// A transcript can be read halfway through a line being written.
func TestHalfWrittenLine(t *testing.T) {
	e, h := open(t)
	p := filepath.Join(h, ".claude", "projects", "p", "s1.jsonl")
	r := reply("m1", 7)
	os.WriteFile(p, []byte(r[:80]), 0o644)
	e.scan()
	os.WriteFile(p, []byte(r), 0o644)
	e.scan()
	if u, _ := e.Usage(1); u.Out != 7 {
		t.Fatal(u.Out)
	}
}

func TestCodex(t *testing.T) {
	e, h := open(t)
	n := time.Now()
	id := "0199aaaa-1111-7222-8333-444455556666"
	ln := func(typ, p string) string {
		return fmt.Sprintf(`{"timestamp":"%s","type":"%s","payload":%s}`+"\n", n.UTC().Format(time.RFC3339Nano), typ, p)
	}
	os.WriteFile(filepath.Join(h, ".codex", "sessions", "2026", "rollout-2026-12-30T01-00-00-"+id+".jsonl"), []byte(
		ln("session_meta", `{"id":"`+id+`","cwd":"/x/shop","git":{"branch":"main"}}`)+
			ln("turn_context", `{"cwd":"/x/shop","model":"gpt-5-codex"}`)+
			ln("event_msg", `{"type":"user_message","message":"fix it"}`)+
			ln("response_item", `{"type":"function_call","name":"update_plan","call_id":"1","arguments":"{\"plan\":[{\"step\":\"a\",\"status\":\"completed\"},{\"step\":\"b\",\"status\":\"pending\"}]}"}`)+
			ln("event_msg", fmt.Sprintf(`{"type":"token_count","info":{"last_token_usage":{"input_tokens":100,"cached_input_tokens":40,"output_tokens":9},"total_token_usage":{"total_tokens":109},"model_context_window":200000},"rate_limits":{"primary":{"used_percent":12,"window_minutes":300,"resets_at":%d}}}`, n.Unix()+3600))), 0o644)
	e.scan()
	s := e.sessions[id]
	if s == nil || s.State != "working" || len(s.Todos) != 2 || s.Model != "gpt-5-codex" || s.Prompt != "fix it" {
		t.Fatalf("%+v", s)
	}
	u, _ := e.Usage(1)
	if u.In != 60 || u.Read != 40 || u.Unpriced != 1 {
		t.Fatal(u.In, u.Read, u.Unpriced)
	}
	var pct float64
	e.db.QueryRow(`SELECT pct FROM limits WHERE win='5h'`).Scan(&pct)
	if pct != 12 {
		t.Fatal(pct)
	}
}

func TestOnlyOneWorkerGetsATask(t *testing.T) {
	e, _ := open(t)
	id, _ := e.AddTask(Task{Title: "x", Dir: "/tmp"})
	var wg sync.WaitGroup
	won := make(chan Task, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if k, err := e.ClaimTask(0, fmt.Sprint(i), time.Hour); err == nil {
				won <- k
			}
		}()
	}
	wg.Wait()
	if len(won) != 1 {
		t.Fatal(len(won))
	}
	old := <-won
	e.db.Exec(`UPDATE tasks SET lease=1`) // the first worker went quiet
	k, err := e.ClaimTask(id, "second", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if e.FinishTask(id, old.Token, "late") == nil {
		t.Fatal("a worker that lost its task overwrote the new one")
	}
	if err := e.FinishTask(id, k.Token, "ok"); err != nil {
		t.Fatal(err)
	}
}

func TestClaimsCoverFolders(t *testing.T) {
	e, _ := open(t)
	if _, err := e.ClaimFiles("a", "/w", []string{"src"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ClaimFiles("b", "/w", []string{"docs", "src/x.go"}, time.Hour); err == nil {
		t.Fatal("got a file inside someone's folder")
	}
	if _, held := e.heldByOther("/w/docs", "c"); held {
		t.Fatal("a refused claim must take nothing")
	}
	if _, held := e.heldByOther("/w/srcs/y.go", "b"); held {
		t.Fatal("srcs is not inside src")
	}
}

func TestInsideStaysInside(t *testing.T) {
	d := t.TempDir()
	root := filepath.Join(d, "repo")
	os.MkdirAll(root, 0o755)
	os.WriteFile(filepath.Join(d, "secret"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(root, "ok"), []byte("x"), 0o600)
	os.Symlink(filepath.Join(d, "secret"), filepath.Join(root, "link"))
	if _, err := inside(root, "ok"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../secret", "link", "/../secret"} {
		if g, err := inside(root, p); err == nil {
			t.Fatal(p, g)
		}
	}
}

func TestInstallPutsThingsBack(t *testing.T) {
	_, h := open(t)
	p := filepath.Join(h, ".claude", "settings.json")
	t.Setenv("PATH", t.TempDir()) // no real claude here
	const mine = `{"hooks":{"Stop":[{"hooks":[{"command":"say done > /tmp/x","type":"command"}]}]},"permissions":{"allow":["Bash(ls)"]},"statusLine":{"command":"mine","type":"command"}}`
	os.WriteFile(p, []byte(mine), 0o644)
	for i := 0; i < 2; i++ { // twice, as an upgrade would
		if _, err := Install(true); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "say done") || !strings.Contains(string(b), "PermissionRequest") {
		t.Fatal(string(b))
	}
	if _, err := Install(false); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(p)
	if strings.Join(strings.Fields(string(b)), "") != strings.Join(strings.Fields(mine), "") {
		t.Fatal(string(b))
	}
	os.WriteFile(p, []byte("{broken"), 0o644)
	if _, err := Install(true); err == nil {
		t.Fatal("must not touch a file it can't read")
	}
	if b, _ := os.ReadFile(p); string(b) != "{broken" {
		t.Fatal(string(b))
	}
}

func TestWhoAMessageGoesTo(t *testing.T) {
	list := []*Agent{{ID: "aaaa1", Name: "Fix login!", Live: true, State: "working"}, {ID: "bbbb2", Name: "fix-login", Live: true, State: "needs"}, {ID: "cccc3", Name: "all", State: "done"}, {ID: "dddd4", Name: "日本", State: "done"}}
	handles(list)
	got := fmt.Sprint(list[0].Handle, list[1].Handle, list[2].Handle, list[3].Handle)
	if got != fmt.Sprint("fix-login", "fix-login-bbbb", "all-cccc", "日本") {
		t.Fatal(got)
	}
	for n, want := range map[string]int{"all": 2, "working": 1, "fix-login": 1, "all-c": 1} {
		if as, err := aim(list, n); err != nil || len(as) != want {
			t.Fatal(n, len(as), err)
		}
	}
	for _, n := range []string{"fix", "nobody", ""} {
		if as, err := aim(list, n); err == nil {
			t.Fatal(n, as)
		}
	}
	to, text := splitLine("  @a, @b  ask @c\nabout it")
	if fmt.Sprint(to) != "[a b]" || text != "ask @c\nabout it" {
		t.Fatal(to, text)
	}
}
