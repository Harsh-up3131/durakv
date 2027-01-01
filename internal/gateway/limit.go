package gateway

import (
	"net/netip"
	"sync"
	"time"
)

// A bucket holds tokens. Each request takes one, and they come back at a
// steady rate up to a maximum.
type bucket struct {
	tokens float64
	last   time.Time
}

// rate allows burst requests at once and perSecond over a longer time.
type rate struct{ perSecond, burst float64 }

func (b *bucket) refill(r rate, now time.Time) {
	b.tokens = min(r.burst, b.tokens+now.Sub(b.last).Seconds()*r.perSecond)
	b.last = now
}

const sweepEvery = 10 * time.Second

// limiter limits requests from each address and from everyone together. It is
// safe for concurrent use.
type limiter struct {
	each, all rate

	mu     sync.Mutex
	total  bucket
	byAddr map[netip.Addr]*bucket
	swept  time.Time
}

func newLimiter(each, all rate) *limiter {
	now := time.Now()
	return &limiter{
		each: each, all: all,
		total:  bucket{all.burst, now},
		byAddr: make(map[netip.Addr]*bucket),
		swept:  now,
	}
}

// allow reports whether a request from addr may run now.
func (l *limiter) allow(addr netip.Addr) bool {
	// One IPv6 user usually has a whole /64 network, so count it as one.
	if addr = addr.Unmap().WithZone(""); addr.Is6() {
		network, _ := addr.Prefix(64) // 64 is always valid for IPv6
		addr = network.Addr()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Sub(l.swept) >= sweepEvery {
		l.sweep(now)
	}

	b := l.byAddr[addr]
	if b == nil {
		b = &bucket{l.each.burst, now}
		l.byAddr[addr] = b
	}
	b.refill(l.each, now)
	l.total.refill(l.all, now)
	// The address comes first: requests refused here must not use up what is
	// left for everyone else.
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	if l.total.tokens < 1 {
		return false
	}
	l.total.tokens--
	return true
}

// sweep forgets addresses whose bucket is full again, as a new one would be.
func (l *limiter) sweep(now time.Time) {
	for addr, b := range l.byAddr {
		if b.refill(l.each, now); b.tokens == l.each.burst {
			delete(l.byAddr, addr)
		}
	}
	l.swept = now
}
