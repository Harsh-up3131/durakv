// Command durakv-gateway serves the web demo of DuraKV.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Harsh-up3131/durakv/internal/gateway"
)

const shutdownTimeout = 5 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	context.AfterFunc(ctx, stop) // a second signal ends the program at once
	err := run(ctx, os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "durakv-gateway:", err)
		os.Exit(1)
	}
}

// run starts DuraKV and serves until ctx ends, then stops both.
func run(ctx context.Context, args []string, stderr io.Writer) error {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	cfg := gateway.Config{Log: log}
	flags := flag.NewFlagSet("durakv-gateway", flag.ContinueOnError)
	flags.SetOutput(stderr)
	addr := flags.String("addr", "127.0.0.1:8080", "listen address")
	// Not a usual port, which may belong to another server on the same machine.
	flags.StringVar(&cfg.Database, "db", "127.0.0.1:6390", "address where DuraKV will listen; keep it local")
	program := flags.String("durakv", "", "the durakv program (default: next to this program)")
	dir := flags.String("dir", "./demo-data", "folder for DuraKV's log")
	// Hosts that run an image often let you set only the environment.
	proxy := flags.String("trusted-proxy", os.Getenv("TRUSTED_PROXY"), "network of the reverse proxy, such as 172.18.0.0/16, or several with commas; its X-Forwarded headers are believed (or set TRUSTED_PROXY)")
	flags.StringVar(&cfg.ClientHeader, "client-header", cmp.Or(os.Getenv("CLIENT_HEADER"), "X-Forwarded-For"), "header in which the proxy gives the visitor's address (or set CLIENT_HEADER)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *proxy != "" {
		for network := range strings.SplitSeq(*proxy, ",") {
			prefix, err := netip.ParsePrefix(strings.TrimSpace(network))
			if err != nil {
				return fmt.Errorf("--trusted-proxy: %w", err)
			}
			cfg.TrustedProxy = append(cfg.TrustedProxy, prefix)
		}
	}

	if *program == "" {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		*program = filepath.Join(filepath.Dir(self), "durakv")
	}
	if _, err := os.Stat(*program); err != nil {
		return fmt.Errorf("can't find DuraKV; build both programs with \"go build -o bin/ ./cmd/...\" or set --durakv: %w", err)
	}

	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	defer l.Close()
	supervisor, err := gateway.StartSupervisor(ctx, gateway.SupervisorConfig{
		Program: *program, Addr: cfg.Database, Dir: *dir, Stderr: stderr, Log: log,
	})
	if ctx.Err() != nil && supervisor == nil {
		return nil // stopped while starting
	}
	if err != nil {
		return err
	}
	defer supervisor.Stop() // after the last request
	cfg.Process = supervisor
	srv := &http.Server{
		Handler:           gateway.New(cfg),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	log.Info("listening", "url", "http://"+l.Addr().String(), "db", cfg.Database)

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(ctx)
}
