// Package web is the local website and the API that the terminal screen, the
// hooks and the agents' tools also use.
package web

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"muster/engine"
)

//go:embed ui
var ui embed.FS

type server struct {
	e     *engine.Engine
	token string
	hosts map[string]bool
}

type fn func(r *http.Request) (any, error)

// Tailnet finds this machine's Tailscale address, and only if it is really up.
func Tailnet() (string, error) {
	var out []byte
	var err error
	for _, b := range []string{"tailscale", "/Applications/Tailscale.app/Contents/MacOS/Tailscale"} {
		if out, err = exec.Command(b, "ip", "-4").Output(); err == nil {
			break
		}
	}
	if err != nil {
		return "", errors.New("Tailscale isn't running")
	}
	ip := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if strings.HasPrefix(a.String(), ip+"/") {
			return ip, nil
		}
	}
	return "", errors.New("Tailscale is installed but not connected")
}

func body[T any](r *http.Request) (T, error) {
	var v T
	err := json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&v)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return v, err
}

type msg map[string]any

func ok(err error) (any, error) { return msg{"ok": err == nil}, err }

func Serve(e *engine.Engine) error {
	tok, err := engine.Token()
	if err != nil {
		return err
	}
	c := e.Config()
	s := &server{e: e, token: tok, hosts: map[string]bool{}}
	port := strconv.Itoa(c.Port)
	addrs := []string{"127.0.0.1"}
	if c.Bind == "tailnet" {
		ip, err := Tailnet()
		if err != nil { // never fall back to a wider address
			fmt.Println("Phone access is off:", err)
		} else {
			addrs = append(addrs, ip)
		}
	}
	for _, a := range append(addrs, "localhost") {
		s.hosts[net.JoinHostPort(a, port)] = true
	}
	h := s.routes()
	errs := make(chan error, 2)
	for _, a := range addrs {
		l, err := net.Listen("tcp", net.JoinHostPort(a, port))
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		go func() { errs <- srv.Serve(l) }()
	}
	go e.Run()
	return <-errs
}

func (s *server) authed(r *http.Request) bool {
	t := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if c, err := r.Cookie("muster"); t == "" && err == nil {
		t = c.Value
	}
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only our own addresses, so a website can't point its name at this port.
		if !s.hosts[r.Host] {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		// A change must come from this page or from a tool, never another site.
		if o := r.Header.Get("Origin"); r.Method != "GET" && o != "" && o != "http://"+r.Host {
			http.Error(w, "wrong origin", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-src http://127.0.0.1:* http://localhost:*; object-src 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func (s *server) routes() http.Handler {
	m := http.NewServeMux()
	e := s.e
	api := func(pat string, f fn) {
		m.HandleFunc(pat, func(w http.ResponseWriter, r *http.Request) {
			if !s.authed(r) {
				w.WriteHeader(http.StatusUnauthorized)
				w.Write([]byte(`{"error":"Open the link from muster url to sign in on this device"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			v, err := f(r)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				v = msg{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(v)
		})
	}
	id := func(r *http.Request) string { return r.PathValue("id") }
	n := func(r *http.Request, k string, d int) int {
		if v, err := strconv.Atoi(r.URL.Query().Get(k)); err == nil {
			return v
		}
		return d
	}

	// Signing in: the link from `muster url` sets a cookie and drops the token
	// from the address bar.
	m.HandleFunc("GET /in/{token}", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.PathValue("token")), []byte(s.token)) != 1 {
			http.Error(w, "This link is out of date. Run: muster url", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "muster", Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 180 * 86400})
		w.Header().Set("Content-Type", "text/html")
		// A page rather than a redirect: a strict cookie isn't sent on the
		// redirect that follows a link tapped in another app.
		w.Write([]byte(`<!doctype html><meta http-equiv="refresh" content="0;url=/">`))
	})
	files, _ := fs.Sub(ui, "ui")
	m.Handle("GET /", http.FileServer(http.FS(files)))

	api("GET /api/state", func(r *http.Request) (any, error) { return e.State(), nil })
	m.HandleFunc("GET /api/stream", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f, okf := w.(http.Flusher)
		if !okf {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		ch, stop := e.Watch()
		defer stop()
		for {
			b, _ := json.Marshal(e.State())
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return
			}
			f.Flush()
			select {
			case <-r.Context().Done():
				return
			case <-ch:
			}
			time.Sleep(300 * time.Millisecond)
		}
	})

	// Signals from agents.
	m.HandleFunc("POST /api/hook", func(w http.ResponseWriter, r *http.Request) {
		if !s.authed(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		in, err := body[map[string]any](r)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out, wait, cancel := e.Hook(in, r.Header.Get("X-Pane"))
		if wait != nil {
			select {
			case out = <-wait:
			case <-r.Context().Done():
				cancel()
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if out != nil {
			json.NewEncoder(w).Encode(out)
		}
	})
	api("POST /api/status", func(r *http.Request) (any, error) {
		b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		e.Status(b)
		return ok(err)
	})
	api("POST /api/report", func(r *http.Request) (any, error) {
		v, err := body[struct {
			Session, Step string
			Done, Total   int
			Pct           float64
		}](r)
		if err != nil {
			return nil, err
		}
		return ok(e.Report(v.Session, v.Done, v.Total, v.Pct, v.Step))
	})
	api("POST /api/foreign", func(r *http.Request) (any, error) {
		v, err := body[engine.Foreign](r)
		if err != nil {
			return nil, err
		}
		return ok(e.Foreign(v))
	})

	// One agent.
	api("GET /api/agents/{id}/timeline", func(r *http.Request) (any, error) { return e.Timeline(id(r)) })
	api("GET /api/agents/{id}/diff", func(r *http.Request) (any, error) { t, err := e.Diff(id(r)); return msg{"text": t}, err })
	api("GET /api/agents/{id}/pane", func(r *http.Request) (any, error) { t, err := e.Pane(id(r)); return msg{"text": t}, err })
	api("GET /api/agents/{id}/files", func(r *http.Request) (any, error) { return e.Files(id(r), r.URL.Query().Get("path")) })
	api("GET /api/agents/{id}/file", func(r *http.Request) (any, error) {
		t, err := e.File(id(r), r.URL.Query().Get("path"))
		return msg{"text": t}, err
	})
	api("GET /api/agents/{id}/command", func(r *http.Request) (any, error) {
		a := e.Agent(id(r))
		if a == nil {
			return nil, errors.New("no such agent")
		}
		return msg{"text": e.OpenCommand(a)}, nil
	})
	api("POST /api/agents/{id}/answer", func(r *http.Request) (any, error) {
		v, err := body[engine.Answer](r)
		if err != nil {
			return nil, err
		}
		return ok(e.Answer(id(r), v))
	})
	api("POST /api/agents/{id}/send", func(r *http.Request) (any, error) {
		v, err := body[struct{ Text string }](r)
		if err != nil {
			return nil, err
		}
		t, err := e.Send(id(r), v.Text)
		return msg{"text": t}, err
	})
	api("POST /api/say", func(r *http.Request) (any, error) {
		v, err := body[struct {
			To   []string
			Text string
		}](r)
		if err != nil {
			return nil, err
		}
		return e.Say(v.To, v.Text)
	})
	api("POST /api/agents/{id}/key", func(r *http.Request) (any, error) {
		v, err := body[struct{ Key string }](r)
		if err != nil {
			return nil, err
		}
		return ok(e.Key(id(r), v.Key))
	})
	api("POST /api/agents/{id}/interrupt", func(r *http.Request) (any, error) { return ok(e.Interrupt(id(r))) })
	api("POST /api/agents/{id}/stop", func(r *http.Request) (any, error) { return ok(e.Stop(id(r))) })
	api("POST /api/agents/{id}/ack", func(r *http.Request) (any, error) { e.Ack(id(r)); return ok(nil) })
	api("POST /api/agents/{id}/open", func(r *http.Request) (any, error) { t, err := e.Open(id(r)); return msg{"text": t}, err })
	api("POST /api/agents/{id}/resume", func(r *http.Request) (any, error) {
		v, _ := body[struct{ Text string }](r)
		t, err := e.Resume(id(r), v.Text)
		return msg{"text": t}, err
	})
	api("POST /api/start", func(r *http.Request) (any, error) {
		v, err := body[engine.StartReq](r)
		if err != nil {
			return nil, err
		}
		t, err := e.Start(v)
		return msg{"id": t}, err
	})
	api("GET /api/makers", func(r *http.Request) (any, error) { return engine.Makers(), nil })
	api("GET /api/wall", func(r *http.Request) (any, error) { return e.Wall(), nil })

	// Pages.
	api("GET /api/usage", func(r *http.Request) (any, error) { return e.Usage(n(r, "days", 7)) })
	api("GET /api/machine", func(r *http.Request) (any, error) { return e.Machine(), nil })
	api("POST /api/machine/close", func(r *http.Request) (any, error) {
		v, err := body[struct{ Name string }](r)
		if err != nil {
			return nil, err
		}
		return ok(e.CloseIdle(v.Name))
	})
	api("GET /api/search", func(r *http.Request) (any, error) { return e.Search(r.URL.Query().Get("q")) })
	api("GET /api/events", func(r *http.Request) (any, error) {
		return e.Events(min(500, n(r, "limit", 150)), int64(n(r, "since", 0)))
	})
	api("GET /api/recap", func(r *http.Request) (any, error) {
		d := r.URL.Query().Get("day")
		if d == "" {
			d = time.Now().Format("2006-01-02")
		}
		return e.Recap(d)
	})
	api("GET /api/suggest", func(r *http.Request) (any, error) { return e.Suggest(), nil })
	api("GET /api/focus", func(r *http.Request) (any, error) { return e.Focus(time.Now().Format("2006-01-02")), nil })
	api("GET /api/wires", func(r *http.Request) (any, error) { return e.Wires(), nil })
	api("POST /api/alerts/dismiss", func(r *http.Request) (any, error) {
		v, err := body[struct{ Key string }](r)
		if err != nil {
			return nil, err
		}
		e.Dismiss(v.Key)
		return ok(nil)
	})
	api("GET /api/config", func(r *http.Request) (any, error) { return e.Config(), nil })
	api("POST /api/config", func(r *http.Request) (any, error) {
		c := e.Config() // fields that aren't sent keep their value
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&c); err != nil {
			return nil, err
		}
		for _, p := range c.Panels {
			if !strings.HasPrefix(p.URL, "http://localhost:") && !strings.HasPrefix(p.URL, "http://127.0.0.1:") {
				return nil, errors.New("a panel must be on this machine, such as http://localhost:3000")
			}
		}
		if c.Port < 1024 || c.Port > 65535 || (c.Bind != "local" && c.Bind != "tailnet") {
			return nil, errors.New("port must be 1024 to 65535 and bind must be local or tailnet")
		}
		if c.Theme != "auto" && c.Theme != "light" && c.Theme != "dark" {
			return nil, errors.New("theme must be auto, light or dark")
		}
		return ok(e.SetConfig(c))
	})

	// Queue, claims, crew.
	api("GET /api/tasks", func(r *http.Request) (any, error) { return e.Tasks() })
	api("POST /api/tasks", func(r *http.Request) (any, error) {
		v, err := body[engine.Task](r)
		if err != nil {
			return nil, err
		}
		i, err := e.AddTask(v)
		return msg{"id": i}, err
	})
	api("POST /api/tasks/claim", func(r *http.Request) (any, error) {
		v, err := body[struct {
			ID     int64
			Worker string
		}](r)
		if err != nil {
			return nil, err
		}
		return e.ClaimTask(v.ID, v.Worker, 2*time.Hour)
	})
	tid := func(r *http.Request) int64 { i, _ := strconv.ParseInt(id(r), 10, 64); return i }
	api("POST /api/tasks/{id}/start", func(r *http.Request) (any, error) { b, err := e.StartTask(tid(r)); return msg{"id": b}, err })
	api("POST /api/tasks/{id}/finish", func(r *http.Request) (any, error) {
		v, err := body[struct {
			Token  int64
			Result string
		}](r)
		if err != nil {
			return nil, err
		}
		return ok(e.FinishTask(tid(r), v.Token, v.Result))
	})
	api("POST /api/tasks/{id}/state", func(r *http.Request) (any, error) {
		v, err := body[struct{ State string }](r)
		if err != nil {
			return nil, err
		}
		return ok(e.SetTask(tid(r), v.State))
	})
	api("GET /api/claims", func(r *http.Request) (any, error) { return e.Claims(), nil })
	api("POST /api/claims", func(r *http.Request) (any, error) {
		v, err := body[struct {
			Session, Cwd string
			Paths        []string
		}](r)
		if err != nil {
			return nil, err
		}
		t, err := e.ClaimFiles(v.Session, v.Cwd, v.Paths, 30*time.Minute)
		return msg{"token": t}, err
	})
	api("POST /api/claims/release", func(r *http.Request) (any, error) {
		v, err := body[struct {
			Session string
			Token   int64
		}](r)
		if err != nil {
			return nil, err
		}
		if v.Token == 0 { // you, clearing a stuck claim from the board
			e.ReleaseAll(v.Session)
			return ok(nil)
		}
		return ok(e.ReleaseFiles(v.Session, v.Token))
	})
	api("GET /api/crews", func(r *http.Request) (any, error) { return e.Crews(), nil })
	api("POST /api/crews", func(r *http.Request) (any, error) {
		v, err := body[struct {
			Task, Dir, Size string
			Auto            bool
		}](r)
		if err != nil {
			return nil, err
		}
		return e.PlanCrew(v.Task, v.Dir, v.Size, v.Auto)
	})
	api("POST /api/crews/{id}/next", func(r *http.Request) (any, error) { b, err := e.NextRole(id(r)); return msg{"id": b}, err })
	api("GET /api/crews/{id}/{role}", func(r *http.Request) (any, error) {
		t, err := e.Artifact(id(r), r.PathValue("role"))
		return msg{"text": t}, err
	})

	// Automations.
	api("GET /api/automations", func(r *http.Request) (any, error) { return e.Automations() })
	api("POST /api/automations/{id}/fix", func(r *http.Request) (any, error) { b, err := e.FixAutomation(id(r)); return msg{"id": b}, err })
	api("POST /api/automations/{id}/shell", func(r *http.Request) (any, error) {
		hs, err := e.Automations()
		for _, h := range hs {
			if h.Name == id(r) && h.Home != "" {
				return ok(e.OpenShell(h.Home))
			}
		}
		if err == nil {
			err = errors.New("that automation has no home folder")
		}
		return nil, err
	})
	api("POST /api/beat/{id}", func(r *http.Request) (any, error) {
		v, _ := body[struct {
			Fail bool
			Note string
		}](r)
		return ok(e.Beat(id(r), !v.Fail, v.Note))
	})

	// Jobs and money.
	api("GET /api/jobs", func(r *http.Request) (any, error) { return e.Jobs(r.URL.Query().Get("q")) })
	api("POST /api/jobs", func(r *http.Request) (any, error) {
		v, err := body[engine.Job](r)
		if err != nil {
			return nil, err
		}
		k, err := e.PutJob(v)
		return msg{"key": k}, err
	})
	api("POST /api/jobs/drop", func(r *http.Request) (any, error) {
		v, err := body[struct{ Key string }](r)
		if err != nil {
			return nil, err
		}
		return ok(e.DropJob(v.Key))
	})
	api("POST /api/jobs/sync", func(r *http.Request) (any, error) {
		v, err := body[struct{ Source string }](r)
		if err != nil {
			return nil, err
		}
		c, err := e.SyncJobs(v.Source)
		return msg{"count": c}, err
	})
	api("GET /api/services", func(r *http.Request) (any, error) { return e.Services() })
	api("POST /api/services", func(r *http.Request) (any, error) {
		v, err := body[engine.Service](r)
		if err != nil {
			return nil, err
		}
		return ok(e.PutService(v))
	})
	api("POST /api/services/drop", func(r *http.Request) (any, error) {
		v, err := body[struct{ ID string }](r)
		if err != nil {
			return nil, err
		}
		return ok(e.DropService(v.ID))
	})
	api("POST /api/services/scan", func(r *http.Request) (any, error) { c, err := e.ScanBills(); return msg{"count": c}, err })
	api("POST /api/route", func(r *http.Request) (any, error) {
		v, err := body[struct{ Prompt, Must string }](r)
		if err != nil {
			return nil, err
		}
		return e.Route(v.Prompt, v.Must)
	})
	return s.guard(m)
}

// ---- client ----

type Client struct {
	Base, Token string
	HTTP        *http.Client
}

func NewClient() (*Client, error) {
	c, err := engine.LoadConfig()
	if err != nil {
		return nil, err
	}
	t, err := engine.Token()
	return &Client{Base: "http://127.0.0.1:" + strconv.Itoa(c.Port), Token: t, HTTP: &http.Client{Transport: &http.Transport{Proxy: nil}}}, err
}

var ErrDown = errors.New("muster isn't running. Start it with: muster start")

// Do makes one call. in may be nil, raw bytes or anything JSON can hold.
func (c *Client) Do(ctx context.Context, method, path string, in, out any, head ...string) error {
	var rd io.Reader
	switch x := in.(type) {
	case nil:
	case []byte:
		rd = strings.NewReader(string(x))
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		rd = strings.NewReader(string(b))
	}
	r, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+c.Token)
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	x, err := c.HTTP.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrDown
	}
	defer x.Body.Close()
	b, err := io.ReadAll(x.Body)
	if err != nil {
		return err
	}
	if x.StatusCode >= 400 {
		var e struct{ Error string }
		json.Unmarshal(b, &e)
		if e.Error == "" {
			e.Error = x.Status
		}
		return errors.New(e.Error)
	}
	if o, okb := out.(*[]byte); okb {
		*o = b
		return nil
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}
