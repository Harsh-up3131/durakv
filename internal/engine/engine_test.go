package engine

import "testing"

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
			e.Set(tt.key, tt.value)
			wantValue(t, e, tt.key, tt.value)
		})
	}
}

func TestSetReplacesOnlyThatKey(t *testing.T) {
	e := New()
	e.Set("a", "1")
	e.Set("b", "2")
	e.Set("a", "3")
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
			e.Set("a", "1")
			e.Set("b", "2")
			e.Set("keep", "3")
			if got := e.Del(tt.keys...); got != tt.want {
				t.Errorf("Del(%q) = %d, want %d", tt.keys, got, tt.want)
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
			e.Set("a", "1")
			e.Set("empty", "")
			if got := e.Exists(tt.keys...); got != tt.want {
				t.Errorf("Exists(%q) = %d, want %d", tt.keys, got, tt.want)
			}
		})
	}
}
