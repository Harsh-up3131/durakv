package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	maxMemory = 64 << 20 // for the data of all visitors

	crashEvery   = time.Minute
	recoveryWait = 10 * time.Second // longest time a crash request waits

	pollEvery = 10 * time.Millisecond
	stopWait  = 12 * time.Second // DuraKV gives its own clients 10 seconds

	// The pause before a restart that nobody asked for. It doubles each time,
	// and starts again at the minimum after a run of stableAfter.
	minRetry    = 100 * time.Millisecond
	maxRetry    = 5 * time.Second
	stableAfter = 10 * time.Second
)

var (
	errNotReady = errors.New("DuraKV is not running")
	errStopped  = errors.New("the supervisor was stopped")
)

// tooSoonError means that the last crash is less than crashEvery ago.
type tooSoonError struct{ wait time.Duration }

func (e tooSoonError) Error() string { return fmt.Sprintf("next crash allowed in %v", e.wait) }

// SupervisorConfig says how to run DuraKV.
type SupervisorConfig struct {
	Program string // path of the durakv program
	Addr    string // where it listens
	Dir     string // folder for its log
	Stderr  io.Writer
	Log     *slog.Logger
}

// Supervisor runs DuraKV as a child process, and starts it again whenever it
// ends. It is safe for concurrent use.
type Supervisor struct {
	cfg  SupervisorConfig
	db   database
	stop chan struct{} // closed by Stop
	done chan struct{} // closed when the child is gone for good
	once sync.Once

	mu        sync.Mutex
	child     *child
	ready     bool
	up        chan struct{} // closed when ready becomes true
	crashed   bool          // the child was killed on purpose
	lastCrash time.Time
}

type child struct {
	cmd     *exec.Cmd
	started time.Time
	exited  chan struct{} // closed after the process ended
	err     error         // why it ended; read only after exited
}

// StartSupervisor starts DuraKV and waits until it answers. If this first start
// fails, it does not try again. ctx can end only the first start; after that,
// use Stop.
func StartSupervisor(ctx context.Context, cfg SupervisorConfig) (*Supervisor, error) {
	s := &Supervisor{
		cfg:  cfg,
		db:   database{cfg.Addr},
		stop: make(chan struct{}),
		done: make(chan struct{}),
		up:   make(chan struct{}),
	}
	keep := context.AfterFunc(ctx, func() { s.once.Do(func() { close(s.stop) }) })
	defer keep()
	c, err := s.launch()
	if err != nil {
		return nil, err
	}
	go s.supervise(c)
	return s, nil
}

// Stop ends DuraKV cleanly and waits until it is gone.
func (s *Supervisor) Stop() {
	s.once.Do(func() { close(s.stop) })
	<-s.done
}

// Ready reports whether DuraKV can take commands.
func (s *Supervisor) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

// Crash kills DuraKV with SIGKILL, which gives it no chance to clean up. It
// returns the time until the restarted process answers with its data loaded. If
// ctx ends first, the restart still goes on.
func (s *Supervisor) Crash(ctx context.Context) (time.Duration, error) {
	s.mu.Lock()
	start := time.Now()
	if wait := crashEvery - start.Sub(s.lastCrash); !s.lastCrash.IsZero() && wait > 0 {
		s.mu.Unlock()
		return 0, tooSoonError{wait}
	}
	if !s.ready {
		s.mu.Unlock()
		return 0, errNotReady
	}
	s.lastCrash = start
	s.crashed = true
	s.setDown()
	up := s.up
	s.child.cmd.Process.Kill() // fails only if it has just ended by itself
	s.mu.Unlock()
	s.cfg.Log.Info("crash requested")

	select {
	case <-up:
		return time.Since(start), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// setDown needs s.mu.
func (s *Supervisor) setDown() {
	if s.ready {
		s.ready = false
		s.up = make(chan struct{})
	}
}

// supervise restarts the child until Stop is called.
func (s *Supervisor) supervise(c *child) {
	defer close(s.done)
	retry := minRetry
	for {
		if c != nil {
			select {
			case <-s.stop:
				s.end(c)
				return
			case <-c.exited:
			}
			s.mu.Lock()
			s.setDown()
			crashed := s.crashed
			s.crashed = false
			s.mu.Unlock()
			if time.Since(c.started) >= stableAfter {
				retry = minRetry
			}
			if !crashed {
				s.cfg.Log.Error("DuraKV ended by itself", "err", c.err, "restart_in", retry)
				if !s.pause(&retry) {
					return
				}
			}
		}
		var err error
		if c, err = s.launch(); errors.Is(err, errStopped) {
			return
		} else if err != nil {
			s.cfg.Log.Error("DuraKV did not start", "err", err, "retry_in", retry)
			if !s.pause(&retry) {
				return
			}
		}
	}
}

// pause waits for *retry and doubles it. It returns false after Stop.
func (s *Supervisor) pause(retry *time.Duration) bool {
	select {
	case <-s.stop:
		return false
	case <-time.After(*retry):
		*retry = min(*retry*2, maxRetry)
		return true
	}
}

// launch starts DuraKV and waits until it answers. On an error no process is
// left running.
func (s *Supervisor) launch() (*child, error) {
	cmd := exec.Command(s.cfg.Program,
		"--addr", s.cfg.Addr,
		"--dir", s.cfg.Dir,
		"--maxmemory", strconv.Itoa(maxMemory))
	cmd.Stderr = s.cfg.Stderr
	// Ctrl+C in a terminal goes to the whole process group. In its own group,
	// the child lives until the gateway has finished its requests.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c := &child{cmd: cmd, started: time.Now(), exited: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		c.err = cmd.Wait()
		close(c.exited)
	}()

	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for answered := false; !answered; {
		select {
		case <-s.stop:
			s.end(c)
			return nil, errStopped
		case <-c.exited:
			return nil, fmt.Errorf("DuraKV ended before it was ready: %w", c.err)
		case <-tick.C:
		}
		// Another program may be using the address, so check who answers.
		pid, err := s.db.processID(context.Background())
		answered = err == nil && pid == cmd.Process.Pid
	}
	s.mu.Lock()
	s.child = c
	s.ready = true
	close(s.up)
	s.mu.Unlock()
	s.cfg.Log.Info("DuraKV is ready", "pid", cmd.Process.Pid, "took", time.Since(c.started))
	return c, nil
}

// end stops a child cleanly, or by force if that takes too long.
func (s *Supervisor) end(c *child) {
	s.mu.Lock()
	s.setDown()
	s.mu.Unlock()
	c.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-c.exited:
	case <-time.After(stopWait):
		s.cfg.Log.Warn("DuraKV did not stop in time")
		c.cmd.Process.Kill()
		<-c.exited
	}
}
