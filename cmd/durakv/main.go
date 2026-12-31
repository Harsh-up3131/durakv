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

	"github.com/Harsh-up3131/durakv/internal/engine"
	"github.com/Harsh-up3131/durakv/internal/server"
)

const shutdownTimeout = 10 * time.Second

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

// run serves until ctx ends, then shuts down.
func run(ctx context.Context, args []string, stderr io.Writer) error {
	cfg := server.DefaultConfig()
	cfg.Log = slog.New(slog.NewTextHandler(stderr, nil))

	flags := flag.NewFlagSet("durakv", flag.ContinueOnError)
	flags.SetOutput(stderr)
	addr := flags.String("addr", "127.0.0.1:6379", "listen address; there is no authentication, so keep it local")
	flags.IntVar(&cfg.MaxClients, "maxclients", cfg.MaxClients, "most clients connected at once")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if cfg.MaxClients < 1 {
		return errors.New("--maxclients must be at least 1")
	}

	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	srv := server.New(engine.New(), cfg)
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
