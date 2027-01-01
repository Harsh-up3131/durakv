// Package server accepts TCP connections and passes their commands to the
// engine. It knows nothing about how data is stored.
package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Harsh-up3131/durakv/internal/engine"
	"github.com/Harsh-up3131/durakv/internal/resp"
)

// Config holds the limits on connections. Every field must be set.
type Config struct {
	MaxClients   int           // further connections are refused
	IdleTimeout  time.Duration // longest wait for one complete command
	WriteTimeout time.Duration // longest wait for a client to accept data
	Log          *slog.Logger
}

// DefaultConfig returns the documented defaults.
func DefaultConfig() Config {
	return Config{
		MaxClients:   1000,
		IdleTimeout:  5 * time.Minute,
		WriteTimeout: 30 * time.Second,
		Log:          slog.Default(),
	}
}

// Server serves one engine to many clients, with one goroutine for each.
type Server struct {
	engine *engine.Engine
	cfg    Config
	stats  stats

	// closing is only set while holding mu, so no connection can be added once
	// Shutdown has started. Connections read it without the lock.
	closing atomic.Bool

	mu       sync.Mutex // guards listener and conns
	listener net.Listener
	conns    map[*conn]struct{}
	running  sync.WaitGroup // one for each entry in conns
}

// New returns a Server for e.
func New(e *engine.Engine, cfg Config) *Server {
	s := &Server{engine: e, cfg: cfg, conns: make(map[*conn]struct{})}
	s.stats.started = time.Now()
	return s
}

// Serve accepts connections on l until Shutdown is called, then returns nil. It
// closes l. Call it once.
func (s *Server) Serve(l net.Listener) error {
	defer l.Close()
	s.mu.Lock()
	s.listener = l
	closing := s.closing.Load()
	s.mu.Unlock()
	if closing {
		return nil
	}
	stop := make(chan struct{})
	defer close(stop)
	go s.stats.measureRate(stop)

	const maxDelay = time.Second
	delay := 5 * time.Millisecond
	for {
		nc, err := l.Accept()
		if s.closing.Load() {
			if err == nil {
				nc.Close()
			}
			return nil
		}
		if errors.Is(err, net.ErrClosed) {
			return err
		}
		if err != nil {
			// Usually temporary, such as too many open files. Existing clients
			// still work, so wait and try again instead of stopping.
			s.cfg.Log.Error("accept failed", "err", err, "retry_in", delay)
			time.Sleep(delay)
			delay = min(delay*2, maxDelay)
			continue
		}
		delay = 5 * time.Millisecond

		c := &conn{Conn: nc, server: s}
		c.w = resp.NewWriter(c)
		if !s.add(c) {
			s.stats.rejected.Add(1)
			c.w.Error("ERR max number of clients reached")
			c.w.Flush() // fits in the empty socket buffer, so it can't block
			nc.Close()
			continue
		}
		s.stats.connections.Add(1)
		go func() {
			defer s.remove(c)
			defer nc.Close()
			c.serve()
		}()
	}
}

// Shutdown stops accepting connections, lets commands that are running finish
// and send their replies, and closes every connection. If ctx ends first, it
// closes them at once and returns the error of ctx. No command is running when
// it returns.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closing.Store(true)
	if s.listener != nil {
		s.listener.Close()
	}
	for c := range s.conns {
		c.SetReadDeadline(time.Unix(1, 0)) // wakes connections waiting for input
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	for c := range s.conns {
		c.Conn.Close()
	}
	s.mu.Unlock()
	<-done
	return ctx.Err()
}

// add registers c, or returns false if the server is full or closing.
func (s *Server) add(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing.Load() || len(s.conns) >= s.cfg.MaxClients {
		return false
	}
	s.conns[c] = struct{}{}
	s.running.Add(1)
	return true
}

func (s *Server) remove(c *conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	s.running.Done()
}

var errClosing = errors.New("server is shutting down")

// conn is one client. Its Read and Write add the timeouts, and are called by
// the buffers in resp.Reader and resp.Writer only when they need the network.
type conn struct {
	net.Conn
	server *Server
	w      *resp.Writer

	// newCommand is true until the first network read for a command, which
	// starts the time limit for the whole command.
	newCommand bool
}

// serve runs commands until the client leaves, breaks the protocol or is too
// slow, or the server shuts down.
func (c *conn) serve() {
	r := resp.NewReader(c)
	for !c.server.closing.Load() {
		c.newCommand = true
		args, err := r.ReadCommand()
		var perr *resp.ProtocolError
		if errors.As(err, &perr) {
			c.w.Error("ERR " + perr.Error())
			c.sayGoodbye()
			return
		}
		if errors.Is(err, errClosing) {
			break
		}
		if err != nil {
			return // earlier replies were already sent by Read
		}
		c.server.dispatch(c.w, args)
	}
	c.sayGoodbye()
}

// Read sends all finished replies before waiting for input. This gives
// pipelined commands one combined reply, and never leaves a client waiting for
// a reply while we wait for the rest of its next command.
func (c *conn) Read(p []byte) (int, error) {
	if err := c.w.Flush(); err != nil {
		return 0, err
	}
	if c.newCommand {
		c.newCommand = false
		c.SetReadDeadline(time.Now().Add(c.server.cfg.IdleTimeout))
	}
	// This check must follow SetReadDeadline: if Shutdown set its own deadline
	// just before and we replaced it, closing is already true.
	if c.server.closing.Load() {
		return 0, errClosing
	}
	return c.Conn.Read(p)
}

func (c *conn) Write(p []byte) (int, error) {
	c.SetWriteDeadline(time.Now().Add(c.server.cfg.WriteTimeout))
	return c.Conn.Write(p)
}

// sayGoodbye sends the last replies and gives them time to arrive. Closing a
// TCP connection with unread input resets it: replies still queued on our side
// can be lost, and the client gets an error or hangs instead of a clean end.
func (c *conn) sayGoodbye() {
	const (
		maxWait = time.Second
		maxRead = 4 * resp.MaxCommandSize
	)
	if c.w.Flush() != nil {
		return
	}
	if tcp, ok := c.Conn.(*net.TCPConn); ok {
		tcp.CloseWrite()
		tcp.SetReadDeadline(time.Now().Add(maxWait))
		io.CopyN(io.Discard, tcp, maxRead)
	}
}
