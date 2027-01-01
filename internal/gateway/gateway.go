// Package gateway is the HTTP API of the web demo. It is an ordinary client of
// DuraKV, and holds every limit that makes it safe to let strangers use it.
package gateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Harsh-up3131/durakv/internal/resp"
)

const (
	// Enough for the longest command, even if JSON needs six bytes for each of
	// its characters.
	maxBodyBytes = 64 << 10

	sessionCookie = "session"
	sessionBytes  = 16

	restarting = "DuraKV is restarting. Try again in a moment."
)

var (
	eachVisitor = rate{perSecond: 5, burst: 20}
	allVisitors = rate{perSecond: 50, burst: 100}
)

// Config holds the settings of a gateway.
type Config struct {
	Database     string         // address of DuraKV
	Process      Process        // the running DuraKV
	TrustedProxy []netip.Prefix // addresses whose X-Forwarded headers are believed
	ClientHeader string         // where the trusted proxy puts the visitor's address; X-Forwarded-For if empty
	Log          *slog.Logger
}

// Process is the DuraKV process, as run by a Supervisor.
type Process interface {
	Ready() bool
	Crash(context.Context) (time.Duration, error)
}

type gateway struct {
	cfg     Config
	db      database
	limiter *limiter

	proxySeen sync.Once

	stats  cached[Stats]
	health cached[struct{}]
}

// New returns the handler for the whole site.
func New(cfg Config) http.Handler {
	db := database{cfg.Database}
	g := &gateway{
		cfg:     cfg,
		db:      db,
		limiter: newLimiter(eachVisitor, allVisitors),
		stats:   cached[Stats]{get: db.stats},
		health:  cached[struct{}]{get: db.ping},
	}
	mux := http.NewServeMux()
	addPage(mux)
	mux.HandleFunc("POST /api/command", g.command)
	mux.HandleFunc("POST /api/crash", g.crash)
	mux.HandleFunc("GET /api/stats", g.getStats)
	mux.HandleFunc("GET /health", g.getHealth)
	// Other websites must not be able to send commands for a visitor.
	return http.NewCrossOriginProtection().Handler(mux)
}

// reply is the JSON form of a reply from DuraKV.
type reply struct {
	Type  string `json:"type"`            // status, error, integer, value or null
	Value any    `json:"value,omitempty"` // text, or a number for integer
}

func (g *gateway) command(w http.ResponseWriter, r *http.Request) {
	addr, https := g.visitor(r)
	if !g.allow(w, addr) {
		return
	}
	var body struct {
		Command string `json:"command"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeProblem(w, http.StatusRequestEntityTooLarge, "The command is too long.")
			return
		}
		writeProblem(w, http.StatusBadRequest, `Expected JSON such as {"command": "GET name"}.`)
		return
	}

	args, err := split(body.Command)
	if err == nil {
		args, err = prepare(session(w, r, https)+":", args)
	}
	if err != nil {
		writeJSON(w, http.StatusOK, reply{"error", err.Error()})
		return
	}
	if !g.ready(w) {
		return
	}
	res, err := g.db.do(r.Context(), args...)
	if err != nil {
		g.cfg.Log.Warn("command failed", "command", args[0], "err", err)
		writeProblem(w, http.StatusServiceUnavailable, "The database did not answer. If this was a change, it may or may not be saved.")
		return
	}
	writeJSON(w, http.StatusOK, toJSON(res))
}

// allow answers the request itself if the visitor sends too many.
func (g *gateway) allow(w http.ResponseWriter, addr netip.Addr) bool {
	if g.limiter.allow(addr) {
		return true
	}
	w.Header().Set("Retry-After", "1")
	writeProblem(w, http.StatusTooManyRequests, "Too many commands. Wait a moment.")
	return false
}

// ready answers the request itself if DuraKV is not running.
func (g *gateway) ready(w http.ResponseWriter) bool {
	if g.cfg.Process.Ready() {
		return true
	}
	writeProblem(w, http.StatusServiceUnavailable, restarting)
	return false
}

// crash kills DuraKV and replies when it is back.
func (g *gateway) crash(w http.ResponseWriter, r *http.Request) {
	addr, _ := g.visitor(r)
	if !g.allow(w, addr) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recoveryWait)
	defer cancel()
	took, err := g.cfg.Process.Crash(ctx)
	var tooSoon tooSoonError
	switch {
	case errors.As(err, &tooSoon):
		seconds := int(math.Ceil(tooSoon.wait.Seconds()))
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeProblem(w, http.StatusTooManyRequests, fmt.Sprintf("Someone crashed it less than a minute ago. Try again in %d s.", seconds))
	case errors.Is(err, errNotReady):
		writeProblem(w, http.StatusServiceUnavailable, restarting)
	case err != nil:
		writeProblem(w, http.StatusServiceUnavailable, "DuraKV was killed, and its restart is taking longer than usual.")
	default:
		writeJSON(w, http.StatusOK, map[string]float64{"recovery_ms": float64(took.Microseconds()) / 1000})
	}
}

func toJSON(r resp.Reply) reply {
	switch {
	case r.Null:
		return reply{Type: "null"}
	case r.Kind == ':':
		return reply{"integer", r.Int}
	case r.Kind == '+':
		return reply{"status", r.Text}
	case r.Kind == '-':
		return reply{"error", r.Text}
	}
	return reply{"value", r.Text}
}

func (g *gateway) getStats(w http.ResponseWriter, _ *http.Request) {
	if !g.ready(w) {
		return
	}
	s, err := g.stats.load()
	if err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "The database did not answer.")
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (g *gateway) getHealth(w http.ResponseWriter, _ *http.Request) {
	if !g.ready(w) {
		return
	}
	if _, err := g.health.load(); err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "The database did not answer.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// visitor returns the address of the visitor, and whether they use HTTPS. Only
// the trusted proxy may say that it passes on a request for someone else.
func (g *gateway) visitor(r *http.Request) (addr netip.Addr, https bool) {
	// The server always sets a valid address. Otherwise the zero Addr is
	// limited like any other.
	remote, _ := netip.ParseAddrPort(r.RemoteAddr)
	addr = remote.Addr().Unmap()
	trusted := slices.ContainsFunc(g.cfg.TrustedProxy, func(p netip.Prefix) bool { return p.Contains(addr) })
	if proto := r.Header.Values("X-Forwarded-Proto"); len(proto) > 0 {
		// A wrong setting would otherwise go unnoticed: everyone would share
		// the rate limit of the proxy.
		g.proxySeen.Do(func() {
			g.cfg.Log.Info("first request through a proxy", "proxy", addr, "trusted", trusted, "proto", proto)
		})
	}
	if !trusted {
		return addr, r.TLS != nil
	}
	// With several proxies this can be a list. A visitor who fakes it only
	// makes their own cookie stricter.
	https = strings.Contains(strings.Join(r.Header.Values("X-Forwarded-Proto"), ","), "https")
	// The proxy adds the address it saw at the end. Anything before that came
	// from the visitor.
	if headers := r.Header.Values(cmp.Or(g.cfg.ClientHeader, "X-Forwarded-For")); len(headers) > 0 {
		list := headers[len(headers)-1]
		last := strings.TrimSpace(list[strings.LastIndexByte(list, ',')+1:])
		if forwarded, err := netip.ParseAddr(last); err == nil {
			addr = forwarded
		}
	}
	return addr, https
}

// session returns the visitor's session ID, and gives them one if needed. All
// IDs have the same length, so no key of one session can look like a key of
// another.
func session(w http.ResponseWriter, r *http.Request, https bool) string {
	if c, err := r.Cookie(sessionCookie); err == nil && validSession(c.Value) {
		return c.Value
	}
	id := make([]byte, sessionBytes)
	rand.Read(id) // never fails
	value := hex.EncodeToString(id)
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/",
		HttpOnly: true, Secure: https, SameSite: http.SameSiteStrictMode,
	})
	return value
}

func validSession(s string) bool {
	id, err := hex.DecodeString(s)
	return err == nil && len(id) == sessionBytes && s == strings.ToLower(s)
}

func writeProblem(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) // fails only if the visitor is gone
}
