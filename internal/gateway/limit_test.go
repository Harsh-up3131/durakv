package gateway

import (
	"fmt"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

// count returns how many of n requests are allowed.
func count(l *limiter, addr string, n int) int {
	allowed := 0
	for range n {
		if l.allow(netip.MustParseAddr(addr)) {
			allowed++
		}
	}
	return allowed
}

func TestLimitPerAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(rate{5, 20}, rate{1000, 1000})
		if got := count(l, "1.1.1.1", 50); got != 20 {
			t.Errorf("burst: %d allowed, want 20", got)
		}
		if got := count(l, "::ffff:1.1.1.1", 1); got != 0 {
			t.Error("the same address in IPv6 form has its own limit")
		}
		if got := count(l, "1.1.1.2", 50); got != 20 {
			t.Errorf("another address: %d allowed, want 20", got)
		}
		time.Sleep(time.Second)
		if got := count(l, "1.1.1.1", 50); got != 5 {
			t.Errorf("after a second: %d allowed, want 5", got)
		}
		time.Sleep(time.Hour)
		if got := count(l, "1.1.1.1", 50); got != 20 {
			t.Errorf("after an hour: %d allowed, want 20", got)
		}
	})
}

func TestLimitCountsIPv6NetworkOnce(t *testing.T) {
	l := newLimiter(rate{0, 5}, rate{0, 100})
	if got := count(l, "2001:db8:0:1::1", 9) + count(l, "2001:db8:0:1:ffff::2%eth0", 9); got != 5 {
		t.Errorf("one network: %d allowed, want 5", got)
	}
	if got := count(l, "2001:db8:0:2::1", 9); got != 5 {
		t.Errorf("another network: %d allowed, want 5", got)
	}
}

func TestLimitForEveryone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(rate{5, 20}, rate{50, 100})
		// One flood uses only its own share of the total.
		if got := count(l, "9.9.9.9", 10_000); got != 20 {
			t.Errorf("flood: %d allowed, want 20", got)
		}
		total := 0
		for i := range 50 {
			total += count(l, fmt.Sprintf("1.1.1.%d", i), 10)
		}
		if total != 80 {
			t.Errorf("everyone else: %d allowed, want 80", total)
		}
	})
}

func TestLimiterForgetsIdleAddresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(rate{1, 20}, rate{1000, 1000})
		count(l, "1.1.1.1", 1)
		count(l, "2.2.2.2", 20)
		time.Sleep(sweepEvery)
		count(l, "3.3.3.3", 1)
		if len(l.byAddr) != 2 {
			t.Errorf("%d addresses, want 2: the full bucket should be gone", len(l.byAddr))
		}
		if got := count(l, "2.2.2.2", 20); got != 10 {
			t.Errorf("after the sweep: %d allowed, want 10", got)
		}
	})
}
