package main

import (
	"context"
	"io"
	"testing"
	"time"
)

func TestRunStopsCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := run(ctx, []string{"--addr", "127.0.0.1:0", "--trusted-proxy", "172.18.0.0/16"}, io.Discard); err != nil {
		t.Error(err)
	}
}

func TestRunRejectsBadStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, args := range [][]string{
		{"extra"},
		{"--nope"},
		{"--addr", "nonsense"},
		{"--trusted-proxy", "172.18.0.1"}, // not a network
	} {
		if err := run(ctx, args, io.Discard); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}
