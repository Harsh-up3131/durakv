package engine

import (
	"errors"
	"testing"
)

func wantValue(t *testing.T, e *Engine, key, want string) {
	t.Helper()
	if got, ok := e.Get(key); !ok || got != want {
		t.Errorf("Get(%q) = %q, %v; want %q, true", key, got, ok, want)
	}
}

func wantMissing(t *testing.T, e *Engine, key string) {
	t.Helper()
	if got, ok := e.Get(key); ok || got != "" {
		t.Errorf("Get(%q) = %q, %v; want missing", key, got, ok)
	}
}

func TestSetGet(t *testing.T) {
	tests := []struct{ name, key, value string }{
		{"plain", "name", "Harsh"},
		{"empty value is not missing", "k", ""},
		{"empty key", "", "v"},
		{"any bytes", "k\r\n\x00", "\x00\xff\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := New()
			wantMissing(t, e, tt.key)
			e.Set(tt.key, tt.value, Always)
			wantValue(t, e, tt.key, tt.value)
		})
	}
}

func TestSetReplacesOnlyThatKey(t *testing.T) {
	e := New()
	e.Set("a", "1", Always)
	e.Set("b", "2", Always)
	e.Set("a", "3", Always)
	wantValue(t, e, "a", "3")
	wantValue(t, e, "b", "2")
}

func TestDel(t *testing.T) {
	tests := []struct {
		name string
		keys []string
		want int
	}{
		{"one", []string{"a"}, 1},
		{"missing", []string{"x"}, 0},
		{"mixed", []string{"a", "x", "b"}, 2},
		{"repeated counts once", []string{"a", "a"}, 1},
		{"none", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := New()
			e.Set("a", "1", Always)
			e.Set("b", "2", Always)
			e.Set("keep", "3", Always)
			if got, err := e.Del(tt.keys...); err != nil || got != tt.want {
				t.Errorf("Del(%q) = %d, %v; want %d, nil", tt.keys, got, err, tt.want)
			}
			for _, key := range tt.keys {
				wantMissing(t, e, key)
			}
			wantValue(t, e, "keep", "3")
		})
	}
}

func TestExists(t *testing.T) {
	tests := []struct {
		name string
		keys []string
		want int
	}{
		{"one", []string{"a"}, 1},
		{"empty value exists", []string{"empty"}, 1},
		{"missing", []string{"x"}, 0},
		{"mixed", []string{"a", "x", "empty"}, 2},
		{"repeated counts twice", []string{"a", "a"}, 2},
		{"none", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := New()
			e.Set("a", "1", Always)
			e.Set("empty", "", Always)
			if got := e.Exists(tt.keys...); got != tt.want {
				t.Errorf("Exists(%q) = %d, want %d", tt.keys, got, tt.want)
			}
		})
	}
}

func TestSetConditions(t *testing.T) {
	tests := []struct {
		name   string
		cond   Condition
		exists bool
		want   bool
	}{
		{"NX on missing key", IfMissing, false, true},
		{"NX on existing key", IfMissing, true, false},
		{"XX on missing key", IfExists, false, false},
		{"XX on existing key", IfExists, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := New()
			if tt.exists {
				// An empty value must still count as existing.
				e.Set("k", "", Always)
			}
			if got, err := e.Set("k", "new", tt.cond); err != nil || got != tt.want {
				t.Fatalf("Set = %v, %v; want %v, nil", got, err, tt.want)
			}
			switch {
			case tt.want:
				wantValue(t, e, "k", "new")
			case tt.exists:
				wantValue(t, e, "k", "")
			default:
				wantMissing(t, e, "k")
			}
		})
	}
}

func TestIncr(t *testing.T) {
	tests := []struct {
		start string
		want  int64
		text  string
	}{
		{"0", 1, "1"},
		{"41", 42, "42"},
		{"-1", 0, "0"},
		{"9223372036854775806", 9223372036854775807, "9223372036854775807"},
		{"-9223372036854775808", -9223372036854775807, "-9223372036854775807"},
	}
	for _, tt := range tests {
		t.Run(tt.start, func(t *testing.T) {
			e := New()
			e.Set("n", tt.start, Always)
			if got, err := e.Incr("n"); err != nil || got != tt.want {
				t.Fatalf("Incr = %d, %v; want %d, nil", got, err, tt.want)
			}
			wantValue(t, e, "n", tt.text)
		})
	}
}

func TestIncrMissingKeyStartsAtZero(t *testing.T) {
	e := New()
	for want := int64(1); want <= 3; want++ {
		if got, err := e.Incr("n"); err != nil || got != want {
			t.Fatalf("Incr = %d, %v; want %d, nil", got, err, want)
		}
	}
	wantValue(t, e, "n", "3")
}

// The accepted and rejected forms were checked against Redis 8.12.2.
func TestIncrErrorsLeaveValueUnchanged(t *testing.T) {
	tests := []struct {
		value string
		want  error
	}{
		{"", ErrNotInteger},
		{"abc", ErrNotInteger},
		{"1.0", ErrNotInteger},
		{" 5", ErrNotInteger},
		{"5 ", ErrNotInteger},
		{"+5", ErrNotInteger},
		{"007", ErrNotInteger},
		{"-0", ErrNotInteger},
		{"9223372036854775808", ErrNotInteger},
		{"9223372036854775807", ErrOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			e := New()
			e.Set("n", tt.value, Always)
			if _, err := e.Incr("n"); !errors.Is(err, tt.want) {
				t.Fatalf("Incr error = %v, want %v", err, tt.want)
			}
			wantValue(t, e, "n", tt.value)
		})
	}
}

func TestLen(t *testing.T) {
	e := New()
	e.Set("a", "1", Always)
	e.Set("a", "2", Always)
	e.Set("b", "1", Always)
	e.Del("b", "missing")
	if got := e.Len(); got != 1 {
		t.Errorf("Len = %d, want 1", got)
	}
}
