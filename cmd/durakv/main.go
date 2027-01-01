// Command durakv is the DuraKV server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Harsh-up3131/durakv/internal/aof"
	"github.com/Harsh-up3131/durakv/internal/engine"
	"github.com/Harsh-up3131/durakv/internal/server"
)

const (
	shutdownTimeout = 10 * time.Second
	minCompactSize  = 64 << 20 // smaller logs load quickly anyway
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // a second signal ends the program at once
	err := run(ctx, os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "durakv:", err)
		os.Exit(1)
	}
}

// run loads the data and serves until ctx ends, then shuts down.
func run(ctx context.Context, args []string, stderr io.Writer) (err error) {
	cfg := server.DefaultConfig()
	cfg.Log = slog.New(slog.NewTextHandler(stderr, nil))

	flags := flag.NewFlagSet("durakv", flag.ContinueOnError)
	flags.SetOutput(stderr)
	addr := flags.String("addr", "127.0.0.1:6379", "listen address; there is no authentication, so keep it local")
	flags.IntVar(&cfg.MaxClients, "maxclients", cfg.MaxClients, "most clients connected at once")
	dir := flags.String("dir", "./data", "folder for the log; created if missing")
	fsync := flags.String("fsync", string(aof.EverySec), "when to force writes onto the disk: always, everysec or no")
	maxMemory := flags.Int64("maxmemory", 0, "estimated memory for data in bytes before the least recently used keys are evicted; 0 means no limit")
	repair := flags.Bool("repair", false, "if the log is damaged in the middle, save a copy and remove everything from there on")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if cfg.MaxClients < 1 {
		return errors.New("--maxclients must be at least 1")
	}
	if *maxMemory < 0 {
		return errors.New("--maxmemory must not be negative")
	}
	policy, err := aof.ParseFsync(*fsync)
	if err != nil {
		return err
	}

	e := engine.New()
	start, records := time.Now(), 0
	log, err := aof.Open(*dir, aof.Options{Fsync: policy, Repair: *repair, Logger: cfg.Log}, func(r aof.Record) error {
		records++
		return e.Replay(r)
	})
	if err != nil {
		return err
	}
	// Runs after Shutdown, when no command can be writing any more.
	defer func() { err = errors.Join(err, log.Close()) }()
	expired := e.RemoveExpired()
	e.LogTo(log)
	evicted, err := e.LimitMemory(*maxMemory)
	if err != nil {
		return err
	}
	cfg.Log.Info("data loaded", "dir", *dir, "fsync", policy, "records", records, "keys", e.Len(), "expired", expired, "evicted", evicted, "memory", e.MemoryUsed(), "took", time.Since(start))

	// Listen only now, so clients never see partly loaded data.
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	cleanup, stopCleanup := context.WithCancel(ctx)
	defer stopCleanup()
	go e.RemoveExpiredInBackground(cleanup)
	go e.CompactAutomatically(cleanup, minCompactSize)
	srv := server.New(e, cfg)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	cfg.Log.Info("listening", "addr", l.Addr().String())

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	cfg.Log.Info("shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		cfg.Log.Warn("some clients were disconnected before their commands finished", "err", err)
	}
	return nil
}
