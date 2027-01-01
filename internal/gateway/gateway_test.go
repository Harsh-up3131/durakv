package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Harsh-up3131/durakv/internal/engine"
	"github.com/Harsh-up3131/durakv/internal/server"
)

// startDatabase runs a real DuraKV server in this process.
func startDatabase(t *testing.T) (*engine.Engine, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New()
	cfg := server.DefaultConfig()
	cfg.Log = slog.New(slog.DiscardHandler)
	srv := server.New(e, cfg)
	go srv.Serve(l)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	})
	return e, l.Addr().String()
}

// process is a stand-in for a Supervisor.
type process struct {
	down bool
	err  error
}

func (p process) Ready() bool { return !p.down }

func (p process) Crash(context.Context) (time.Duration, error) {
	return 12345 * time.Microsecond, p.err
}

func newGateway(db string) http.Handler { return newGatewayFor(db, process{}) }

func newGatewayFor(db string, p Process) http.Handler {
	return New(Config{
		Process:      p,
		Database:     db,
		TrustedProxy: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		Log:          slog.New(slog.DiscardHandler),
	})
}

// browser keeps its cookie like a real one.
type browser struct {
	h      http.Handler
	addr   string
	cookie *http.Cookie
}

func (b *browser) request(method, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = b.addr + ":1234"
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	for i := 0; i < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	if c := w.Result().Cookies(); len(c) > 0 {
		b.cookie = c[0]
	}
	return w
}

func (b *browser) send(line string, header ...string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"command": line})
	return b.request("POST", "/api/command", string(body), header...)
}

func (b *browser) expect(t *testing.T, line, want string) {
	t.Helper()
	w := b.send(line)
	if got := strings.TrimSpace(w.Body.String()); w.Code != 200 || got != want {
		t.Errorf("%.60s: got %d %s, want %s", line, w.Code, got, want)
	}
}

func TestCommands(t *testing.T) {
	_, db := startDatabase(t)
	b := &browser{h: newGateway(db), addr: "1.1.1.1"}
	b.expect(t, `SET greeting "hello world"`, `{"type":"status","value":"OK"}`)
	b.expect(t, `GET greeting`, `{"type":"value","value":"hello world"}`)
	b.expect(t, `TTL greeting`, `{"type":"integer","value":600}`)
	b.expect(t, `SET greeting x NX`, `{"type":"null"}`)
	b.expect(t, `SET empty ""`, `{"type":"status","value":"OK"}`)
	b.expect(t, `GET empty`, `{"type":"value","value":""}`)
	b.expect(t, `DEL greeting empty`, `{"type":"integer","value":2}`)
	b.expect(t, `EXISTS greeting`, `{"type":"integer","value":0}`)
	b.expect(t, `SET a b EX 0`, `{"type":"error","value":"ERR invalid expire time in 'set' command"}`)
	b.expect(t, `FLUSHALL`, `{"type":"error","value":"ERR this demo allows only SET, GET, DEL, EXISTS, TTL and EXPIRE"}`)
}

func TestLongestCommandFits(t *testing.T) {
	_, db := startDatabase(t)
	b := &browser{h: newGateway(db), addr: "1.1.1.1"}
	// JSON needs six bytes for each of these characters.
	key, value := strings.Repeat("\x01", 256), strings.Repeat("\x01", 4096)
	b.expect(t, "SET "+key+" "+value, `{"type":"status","value":"OK"}`)
	if w := b.send("SET a " + strings.Repeat("x", maxBodyBytes)); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("huge body: got %d", w.Code)
	}
}

func TestVisitorsAreSeparate(t *testing.T) {
	e, db := startDatabase(t)
	h := newGateway(db)
	a, b := &browser{h: h, addr: "1.1.1.1"}, &browser{h: h, addr: "1.1.1.1"}
	a.expect(t, "SET name a", `{"type":"status","value":"OK"}`)
	b.expect(t, "GET name", `{"type":"null"}`)
	b.expect(t, "SET name b", `{"type":"status","value":"OK"}`)
	b.expect(t, "DEL name", `{"type":"integer","value":1}`)
	a.expect(t, "GET name", `{"type":"value","value":"a"}`)
	b.expect(t, "GET "+a.cookie.Value+":name", `{"type":"null"}`)
	if _, ok := e.Get(a.cookie.Value + ":name"); !ok {
		t.Error("the key is not stored under the session")
	}
}

func TestSessionCookie(t *testing.T) {
	_, db := startDatabase(t)
	h := newGateway(db)
	b := &browser{h: h, addr: "1.1.1.1"}
	b.send("GET a")
	first := b.cookie
	if first == nil || !validSession(first.Value) || !first.HttpOnly || first.Secure || first.SameSite != http.SameSiteStrictMode {
		t.Fatalf("bad cookie: %v", first)
	}
	if w := b.send("GET a"); len(w.Result().Cookies()) != 0 {
		t.Error("a visitor with a session got another one")
	}
	for _, value := range []string{"", "x", first.Value[:30], first.Value + "00", strings.Repeat("A", 32), strings.Repeat("z", 32)} {
		b.cookie = &http.Cookie{Name: sessionCookie, Value: value}
		b.send("GET a")
		if b.cookie.Value == value {
			t.Errorf("session %q was accepted", value)
		}
	}

	for proto, want := range map[string]bool{"https": true, "https,http": true, "https, https": true, "http": false} {
		viaProxy := &browser{h: h, addr: "10.0.0.1"}
		viaProxy.send("GET a", "X-Forwarded-Proto", proto)
		if viaProxy.cookie.Secure != want {
			t.Errorf("proto %q: Secure is %v, want %v", proto, viaProxy.cookie.Secure, want)
		}
	}
}

func TestBadRequests(t *testing.T) {
	_, db := startDatabase(t)
	b := &browser{h: newGateway(db), addr: "1.1.1.1"}
	for _, tt := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/command", "", 400},
		{"POST", "/api/command", "GET a", 400},
		{"POST", "/api/command", `{"command": 5}`, 400},
		{"GET", "/api/command", "", 405},
		{"GET", "/other", "", 404},
	} {
		if w := b.request(tt.method, tt.path, tt.body); w.Code != tt.want {
			t.Errorf("%s %s %q: got %d, want %d", tt.method, tt.path, tt.body, w.Code, tt.want)
		}
	}
}

func TestOtherWebsitesAreRefused(t *testing.T) {
	_, db := startDatabase(t)
	b := &browser{h: newGateway(db), addr: "1.1.1.1"}
	if w := b.send("GET a", "Sec-Fetch-Site", "cross-site"); w.Code != 403 {
		t.Errorf("cross-site: got %d, want 403", w.Code)
	}
	if w := b.send("GET a", "Origin", "https://evil.example"); w.Code != 403 {
		t.Errorf("other origin: got %d, want 403", w.Code)
	}
	if w := b.send("GET a", "Sec-Fetch-Site", "same-origin"); w.Code != 200 {
		t.Errorf("own page: got %d, want 200", w.Code)
	}
}

func TestFloodIsRefused(t *testing.T) {
	_, db := startDatabase(t)
	h := newGateway(db)
	b := &browser{h: h, addr: "1.1.1.1"}
	var w *httptest.ResponseRecorder
	for range 60 { // more than the burst and what comes back meanwhile
		w = b.send("FLUSHALL") // refused commands count too
	}
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Errorf("got %d, want 429 with Retry-After", w.Code)
	}
	if w := (&browser{h: h, addr: "2.2.2.2"}).send("GET a"); w.Code != 200 {
		t.Errorf("another visitor: got %d, want 200", w.Code)
	}
}

func TestVisitorAddress(t *testing.T) {
	g := &gateway{cfg: Config{TrustedProxy: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}, Log: slog.New(slog.DiscardHandler)}}
	for _, tt := range []struct {
		remote    string
		forwarded []string
		want      string
	}{
		{"1.1.1.1:5", nil, "1.1.1.1"},
		{"1.1.1.1:5", []string{"6.6.6.6"}, "1.1.1.1"}, // not from the proxy
		{"10.0.0.1:5", []string{"2.2.2.2"}, "2.2.2.2"},
		{"10.0.0.1:5", []string{"6.6.6.6, 2.2.2.2"}, "2.2.2.2"},
		{"10.0.0.1:5", []string{"6.6.6.6,7.7.7.7,2.2.2.2"}, "2.2.2.2"},
		{"10.0.0.1:5", []string{"6.6.6.6", "2.2.2.2"}, "2.2.2.2"},
		{"10.0.0.1:5", []string{"nonsense"}, "10.0.0.1"},
		{"10.0.0.1:5", nil, "10.0.0.1"},
		{"[fd00::1]:5", []string{"2.2.2.2"}, "2.2.2.2"}, // the second network
		{"[fe80::1]:5", []string{"2.2.2.2"}, "fe80::1"},
		{"[::ffff:10.0.0.1]:5", []string{"2001:db8::1"}, "2001:db8::1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tt.remote
		r.Header["X-Forwarded-For"] = tt.forwarded
		if got, _ := g.visitor(r); got.String() != tt.want {
			t.Errorf("%s %q: got %s, want %s", tt.remote, tt.forwarded, got, tt.want)
		}
	}
	// With another header, X-Forwarded-For means nothing.
	g.cfg.ClientHeader = "CF-Connecting-IP"
	other := httptest.NewRequest("GET", "/", nil)
	other.RemoteAddr = "10.0.0.1:5"
	other.Header.Set("X-Forwarded-For", "6.6.6.6")
	if got, _ := g.visitor(other); got.String() != "10.0.0.1" {
		t.Errorf("other header missing: got %s, want the proxy", got)
	}
	other.Header.Set("CF-Connecting-IP", "2.2.2.2")
	if got, _ := g.visitor(other); got.String() != "2.2.2.2" {
		t.Errorf("other header: got %s, want 2.2.2.2", got)
	}

	// Without a trusted proxy, nobody is believed.
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:5"
	r.Header.Set("X-Forwarded-For", "6.6.6.6")
	r.Header.Set("X-Forwarded-Proto", "https")
	if got, https := (&gateway{cfg: Config{Log: slog.New(slog.DiscardHandler)}}).visitor(r); got.String() != "10.0.0.1" || https {
		t.Errorf("no proxy: got %s, %v", got, https)
	}
}

func TestStatsAndHealth(t *testing.T) {
	e, db := startDatabase(t)
	e.LimitMemory(64 << 20)
	e.Set("a", "1", engine.Always)
	e.Get("a")
	e.Get("b")
	b := &browser{h: newGateway(db), addr: "1.1.1.1"}
	w := b.request("GET", "/api/stats", "")
	var s Stats
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || w.Code != 200 {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if s.Keys != 1 || s.Hits != 1 || s.Misses != 1 || s.MaxMemory != 64<<20 || s.Memory != e.MemoryUsed() {
		t.Errorf("got %+v", s)
	}
	if w := b.request("GET", "/health", ""); w.Code != 200 {
		t.Errorf("health: got %d", w.Code)
	}
}

func TestDatabaseDown(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close() // nobody listens here now
	b := &browser{h: newGateway(l.Addr().String()), addr: "1.1.1.1"}
	for _, w := range []*httptest.ResponseRecorder{b.send("GET a"), b.request("GET", "/api/stats", ""), b.request("GET", "/health", "")} {
		if w.Code != 503 || strings.Contains(w.Body.String(), "127.0.0.1") {
			t.Errorf("got %d %s, want 503 without internal details", w.Code, w.Body)
		}
	}
}

func TestNothingIsSentWhileDown(t *testing.T) {
	_, db := startDatabase(t) // answers, as a stranger on the same address would
	b := &browser{h: newGatewayFor(db, process{down: true}), addr: "1.1.1.1"}
	for _, w := range []*httptest.ResponseRecorder{b.send("GET a"), b.request("GET", "/api/stats", ""), b.request("GET", "/health", "")} {
		if w.Code != 503 {
			t.Errorf("got %d %s, want 503", w.Code, w.Body)
		}
	}
}

func TestCrashReplies(t *testing.T) {
	for _, tt := range []struct {
		err        error
		code       int
		retryAfter string
		body       string
	}{
		{nil, 200, "", `{"recovery_ms":12.345}`},
		{tooSoonError{1500 * time.Millisecond}, 429, "2", "in 2 s"},
		{errNotReady, 503, "", "restarting"},
		{context.DeadlineExceeded, 503, "", "longer than usual"},
	} {
		b := &browser{h: newGatewayFor("", process{err: tt.err}), addr: "1.1.1.1"}
		w := b.request("POST", "/api/crash", "")
		if w.Code != tt.code || w.Header().Get("Retry-After") != tt.retryAfter || !strings.Contains(w.Body.String(), tt.body) {
			t.Errorf("%v: got %d %q %s", tt.err, w.Code, w.Header().Get("Retry-After"), w.Body)
		}
	}
	b := &browser{h: newGateway(""), addr: "1.1.1.1"}
	if w := b.request("POST", "/api/crash", "", "Sec-Fetch-Site", "cross-site"); w.Code != 403 {
		t.Errorf("from another website: got %d, want 403", w.Code)
	}
	if w := b.request("GET", "/api/crash", ""); w.Code != 405 {
		t.Errorf("GET: got %d, want 405", w.Code)
	}
	for range 60 {
		if w := b.request("POST", "/api/crash", ""); w.Code == 429 {
			return
		}
	}
	t.Error("crash requests are not limited per address")
}

func TestDatabaseThatHangs(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0") // accepts, but never answers
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	start := time.Now()
	b := &browser{h: newGateway(l.Addr().String()), addr: "1.1.1.1"}
	if w := b.send("GET a"); w.Code != 503 {
		t.Errorf("got %d, want 503", w.Code)
	}
	if took := time.Since(start); took < databaseTimeout || took > databaseTimeout+3*time.Second {
		t.Errorf("took %v, want about %v", took, databaseTimeout)
	}
}

func TestManyVisitorsAskOnce(t *testing.T) {
	var calls atomic.Int64
	c := cached[int64]{get: func(context.Context) (int64, error) {
		time.Sleep(10 * time.Millisecond) // lets the others arrive
		return calls.Add(1), nil
	}}
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() { c.load() })
	}
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("asked %d times, want once", n)
	}
}

func TestCacheExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		c := cached[int]{get: func(context.Context) (int, error) {
			calls++
			return calls, io.EOF
		}}
		c.load()
		time.Sleep(cacheTime - 1)
		if got, err := c.load(); got != 1 || err != io.EOF {
			t.Errorf("got %d, %v; want the first result and its error", got, err)
		}
		time.Sleep(1)
		if got, _ := c.load(); got != 2 {
			t.Errorf("after the cache time: got result %d, want 2", got)
		}
	})
}
