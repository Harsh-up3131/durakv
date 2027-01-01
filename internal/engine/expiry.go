package engine

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/Harsh-up3131/durakv/internal/aof"
)

// Keys expire at an exact time, stored in the log with the key. Removing an
// expired key is therefore not logged: after a restart it is expired as well.

// ErrInvalidExpiry means the time to live is not positive, or so long that the
// expiry time does not fit in 64 bits.
var ErrInvalidExpiry = errors.New("invalid expire time")

// Results of TTL for keys without a remaining time.
const (
	NoExpiry = -1
	NoKey    = -2
)

// expiryAfter returns the time ttl milliseconds from now.
func expiryAfter(ttl int64) (int64, error) {
	now := time.Now().UnixMilli()
	if ttl > math.MaxInt64-now {
		return 0, ErrInvalidExpiry
	}
	return now + ttl, nil
}

func (ent entry) expired() bool {
	return ent.expireAt != 0 && time.Now().UnixMilli() >= ent.expireAt
}

// SetWithTTL is Set for a key that expires after ttl milliseconds.
func (e *Engine) SetWithTTL(key, value string, cond Condition, ttl int64) (bool, error) {
	if ttl <= 0 {
		return false, ErrInvalidExpiry
	}
	expireAt, err := expiryAfter(ttl)
	if err != nil {
		return false, err
	}
	return e.set(key, entry{value: value, expireAt: expireAt}, cond)
}

// Expire makes key expire after ttl milliseconds, and returns false if the key
// is missing. If ttl is zero or negative, the key is deleted.
func (e *Engine) Expire(key string, ttl int64) (bool, error) {
	expireAt, err := expiryAfter(ttl)
	if err != nil {
		return false, err
	}
	var found bool
	err = e.write(func() error {
		var ent entry
		if ent, found = e.lookup(key); !found {
			return nil
		}
		if ttl <= 0 {
			e.logChange(aof.Record{Op: aof.OpDel, Key: key})
			e.remove(key)
			return nil
		}
		return e.setExpiry(key, ent, expireAt)
	})
	return found && err == nil, err
}

// Persist removes the expiry of key. It returns false if there was none.
func (e *Engine) Persist(key string) (bool, error) {
	var found bool
	err := e.write(func() error {
		ent, ok := e.lookup(key)
		if found = ok && ent.expireAt != 0; !found {
			return nil
		}
		return e.setExpiry(key, ent, 0)
	})
	return found && err == nil, err
}

func (e *Engine) setExpiry(key string, ent entry, expireAt int64) error {
	ent.expireAt = expireAt
	return e.put(aof.Record{Op: aof.OpExpire, Key: key, ExpireAt: expireAt}, ent)
}

// TTL returns how many milliseconds key has left, NoExpiry or NoKey. As in
// Redis, this does not count as using the key.
func (e *Engine) TTL(key string) int64 {
	e.mu.Lock()
	defer e.mu.Unlock()

	ent, ok := e.lookup(key)
	switch {
	case !ok:
		return NoKey
	case ent.expireAt == 0:
		return NoExpiry
	}
	// The clock may have moved on since lookup.
	return max(0, ent.expireAt-time.Now().UnixMilli())
}

// RemoveExpired removes every expired key. Call it after the last Replay, which
// keeps expired keys because a later record may make them permanent.
func (e *Engine) RemoveExpired() int {
	e.mu.Lock()
	defer e.mu.Unlock()

	_, removed := e.checkExpiring(len(e.expiring))
	return removed
}

const (
	expiryInterval = 100 * time.Millisecond
	expirySample   = 20
)

// RemoveExpiredInBackground removes expired keys that nobody asks for, until ctx
// ends. Instead of checking every key it takes small samples, and continues
// while more than a quarter of a sample has expired. Commands can run between
// samples.
func (e *Engine) RemoveExpiredInBackground(ctx context.Context) {
	tick := time.NewTicker(expiryInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for ctx.Err() == nil {
			e.mu.Lock()
			checked, removed := e.checkExpiring(expirySample)
			e.mu.Unlock()
			if removed*4 <= checked {
				break
			}
		}
	}
}

// checkExpiring checks up to n keys that have an expiry and removes those that
// have expired. Go starts each loop over a map at a random place, which makes
// the keys a rough random sample.
func (e *Engine) checkExpiring(n int) (checked, removed int) {
	for key := range e.expiring {
		if checked == n {
			break
		}
		checked++
		if e.data[key].expired() {
			e.remove(key)
			e.expired++
			removed++
		}
	}
	return checked, removed
}
