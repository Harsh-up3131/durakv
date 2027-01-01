package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Harsh-up3131/durakv/internal/resp"
)

const databaseTimeout = 2 * time.Second

// database sends commands to DuraKV. Every command uses a new connection. On
// one machine that costs little, and no connection can be left over from
// before a crash.
type database struct{ addr string }

// do runs one command. After an error it is unknown whether the command ran.
func (d database) do(ctx context.Context, args ...string) (resp.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", d.addr)
	if err != nil {
		return resp.Reply{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() }) // ends a waiting read or write
	defer stop()

	w := resp.NewWriter(conn)
	w.Array(len(args))
	for _, arg := range args {
		w.Bulk(arg)
	}
	if err := w.Flush(); err != nil {
		return resp.Reply{}, err
	}
	return resp.NewReader(conn).ReadReply()
}

func (d database) ping(ctx context.Context) (struct{}, error) {
	reply, err := d.do(ctx, "PING")
	if err == nil && reply.Text != "PONG" {
		err = fmt.Errorf("unexpected reply to PING: %q", reply.Text)
	}
	return struct{}{}, err
}

// Stats is what the page shows about the server.
type Stats struct {
	Uptime       int64 `json:"uptime_seconds"`
	OpsPerSecond int64 `json:"ops_per_second"`
	Memory       int64 `json:"memory_bytes"`
	MaxMemory    int64 `json:"max_memory_bytes"`
	Keys         int64 `json:"keys"`
	Hits         int64 `json:"hits"`
	Misses       int64 `json:"misses"`
	LogSize      int64 `json:"log_bytes"`
}

func (d database) stats(ctx context.Context) (Stats, error) {
	reply, err := d.do(ctx, "INFO")
	if err != nil {
		return Stats{}, err
	}
	if reply.Kind != '$' {
		return Stats{}, errors.New("unexpected reply to INFO: " + reply.Text)
	}
	return parseStats(reply.Text)
}

// processID returns the ID of the process that answers.
func (d database) processID(ctx context.Context) (int, error) {
	reply, err := d.do(ctx, "INFO", "server")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(infoValues(reply.Text)["process_id"])
}

func infoValues(info string) map[string]string {
	values := make(map[string]string)
	for line := range strings.SplitSeq(info, "\r\n") {
		if name, value, ok := strings.Cut(line, ":"); ok {
			values[name] = value
		}
	}
	return values
}

func parseStats(info string) (Stats, error) {
	values := infoValues(info)
	// "keys=5,expires=2"
	keys, _, _ := strings.Cut(values["db0"], ",")
	values["keys"] = strings.TrimPrefix(keys, "keys=")

	var s Stats
	for name, field := range map[string]*int64{
		"uptime_in_seconds":         &s.Uptime,
		"instantaneous_ops_per_sec": &s.OpsPerSecond,
		"used_memory":               &s.Memory,
		"maxmemory":                 &s.MaxMemory,
		"keys":                      &s.Keys,
		"keyspace_hits":             &s.Hits,
		"keyspace_misses":           &s.Misses,
		"aof_current_size":          &s.LogSize,
	} {
		n, err := strconv.ParseInt(values[name], 10, 64)
		if err != nil {
			return Stats{}, fmt.Errorf("INFO: bad value for %s: %w", name, err)
		}
		*field = n
	}
	return s, nil
}

const cacheTime = time.Second

// cached remembers the result of get, errors included, for cacheTime. However
// many visitors ask, the database is asked once.
type cached[T any] struct {
	get func(context.Context) (T, error)

	mu    sync.Mutex
	until time.Time
	value T
	err   error
}

func (c *cached[T]) load() (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !time.Now().Before(c.until) {
		// Not the context of a request: others use the result too.
		c.value, c.err = c.get(context.Background())
		c.until = time.Now().Add(cacheTime)
	}
	return c.value, c.err
}
