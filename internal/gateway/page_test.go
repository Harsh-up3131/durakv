package gateway

import (
	"regexp"
	"strings"
	"testing"
)

func TestPage(t *testing.T) {
	b := &browser{h: newGatewayFor("", process{down: true}), addr: "1.1.1.1"} // loads even while DuraKV is down
	w := b.request("GET", "/", "")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("got %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	policy := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self';", "require-trusted-types-for 'script'", "frame-ancestors 'none'"} {
		if !strings.Contains(policy, want) {
			t.Errorf("policy %q has no %s", policy, want)
		}
	}
	used := w.Body.String() + b.request("GET", "/style.css", "").Body.String()
	files := regexp.MustCompile(`(?:src=|href=|url\()"(/[^"]*)"`).FindAllStringSubmatch(used, -1)
	if len(files) != 9 { // with the two pages themselves
		t.Errorf("page uses %q, want 9 files", files)
	}
	for _, file := range files {
		w := b.request("GET", file[1], "")
		if w.Code != 200 {
			t.Errorf("%s: got %d", file[1], w.Code)
		}
		if w := b.request("GET", file[1], "", "If-None-Match", w.Header().Get("ETag")); w.Code != 304 {
			t.Errorf("%s again: got %d, want 304", file[1], w.Code)
		}
	}
}
