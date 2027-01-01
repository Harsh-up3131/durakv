package server

import (
	"fmt"
	"os"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Harsh-up3131/durakv/internal/resp"
)

// stats counts what happened since the server started.
type stats struct {
	started     time.Time
	connections atomic.Int64 // accepted
	rejected    atomic.Int64 // refused because of MaxClients
	commands    atomic.Int64
	perSecond   atomic.Int64 // commands in the last full second
}

// measureRate updates perSecond until stop is closed.
func (s *stats) measureRate(stop <-chan struct{}) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	before := s.commands.Load()
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		now := s.commands.Load()
		s.perSecond.Store(now - before)
		before = now
	}
}

// info replies with statistics in the format of Redis: "name:value" lines in
// sections. Names are those of Redis where the meaning is the same.
func info(s *Server, w *resp.Writer, args []string) {
	e := s.engine.Stats()
	s.mu.Lock()
	clients := len(s.conns)
	s.mu.Unlock()
	saving := "ok"
	if e.Log.Failing {
		saving = "err"
	}
	rewriting := 0
	if e.Compacting {
		rewriting = 1
	}

	type field struct {
		name  string
		value any
	}
	sections := []struct {
		name   string
		fields []field
	}{
		{"Server", []field{
			{"process_id", os.Getpid()},
			{"uptime_in_seconds", int64(time.Since(s.stats.started).Seconds())},
		}},
		{"Clients", []field{
			{"connected_clients", clients},
			{"maxclients", s.cfg.MaxClients},
			{"blocked_clients", 0}, // no command blocks, but redis-cli --stat needs it
		}},
		{"Memory", []field{
			{"used_memory", e.MemoryUsed},
			{"maxmemory", e.MaxMemory},
			{"process_memory", processMemory()},
		}},
		{"Persistence", []field{
			{"aof_current_size", e.Log.Size},
			{"aof_last_write_status", saving},
			{"aof_rewrite_in_progress", rewriting},
			{"aof_rewrites", e.Log.Compactions},
		}},
		{"Stats", []field{
			{"total_connections_received", s.stats.connections.Load()},
			{"rejected_connections", s.stats.rejected.Load()},
			{"total_commands_processed", s.stats.commands.Load()},
			{"instantaneous_ops_per_sec", s.stats.perSecond.Load()},
			{"keyspace_hits", e.Hits},
			{"keyspace_misses", e.Misses},
			{"expired_keys", e.Expired},
			{"evicted_keys", e.Evicted},
		}},
		{"Keyspace", []field{
			{"db0", fmt.Sprintf("keys=%d,expires=%d", e.Keys, e.Expiring)},
		}},
	}
	var sb strings.Builder
	for _, section := range sections {
		if len(args) > 0 && !strings.EqualFold(args[0], section.name) {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\r\n")
		}
		fmt.Fprintf(&sb, "# %s\r\n", section.name)
		for _, f := range section.fields {
			fmt.Fprintf(&sb, "%s:%v\r\n", f.name, f.value)
		}
	}
	w.Bulk(sb.String())
}

// processMemory returns the memory that Go holds for the whole program. It is
// more than the data, because it includes garbage that is not cleaned up yet.
func processMemory() uint64 {
	samples := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
	}
	metrics.Read(samples)
	return samples[0].Value.Uint64() - samples[1].Value.Uint64()
}
