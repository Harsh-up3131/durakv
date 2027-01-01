package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Harsh-up3131/durakv/internal/resp"
)

func manual(t *testing.T) string {
	t.Helper()
	page, err := pageFiles.ReadFile("page/manual.html")
	if err != nil {
		t.Fatal(err)
	}
	return string(page)
}

// Every command in the manual is run in order, and must give the reply shown.
func TestManualExamples(t *testing.T) {
	_, demoDB := startDatabase(t)
	_, ownDB := startDatabase(t)
	visitor := &browser{h: newGateway(demoDB)}
	ran := map[string]int{}
	for i, m := range regexp.MustCompile(`<li data-on="(\w+)"><code>(.*?)</code><samp>(.*?)</samp>(?:<a href="/#([^"]*)")?`).FindAllStringSubmatch(manual(t), -1) {
		where, line, want := m[1], html.UnescapeString(m[2]), html.UnescapeString(m[3])
		ran[where]++
		var got reply
		if where == "demo" {
			visitor.addr = fmt.Sprintf("1.1.1.%d", i) // stays under the limit of one address
			if err := json.Unmarshal(visitor.send(line).Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if link, err := url.PathUnescape(m[4]); err != nil || link != line {
				t.Errorf("%s: the link opens %q", line, link)
			}
		} else {
			args, err := split(line)
			if err != nil {
				t.Fatal(err)
			}
			var res resp.Reply
			if res, err = (database{ownDB}).do(context.Background(), args...); err != nil {
				t.Fatal(err)
			}
			got = toJSON(res)
		}
		if shown := show(got); shown != want && !(strings.HasPrefix(line, "TTL") && closeTo(shown, want)) {
			t.Errorf("%s: got %s, the manual says %s", line, shown, want)
		}
	}
	if ran["demo"] < 15 || ran["server"] < 10 {
		t.Errorf("found only %v examples", ran)
	}
}

// show writes a reply as the console and redis-cli do.
func show(r reply) string {
	switch r.Type {
	case "value":
		return strconv.Quote(r.Value.(string))
	case "integer":
		return fmt.Sprintf("(integer) %v", r.Value)
	case "null":
		return "(nil)"
	case "error":
		return fmt.Sprintf("(error) %v", r.Value)
	}
	return fmt.Sprint(r.Value)
}

// closeTo allows for the seconds that a slow test takes.
func closeTo(got, want string) bool {
	var g, w int
	fmt.Sscanf(got, "(integer) %d", &g)
	fmt.Sscanf(want, "(integer) %d", &w)
	return g > 0 && g <= w && g >= w-3
}

// The manual must name every setting of the server and every command.
func TestManualIsComplete(t *testing.T) {
	page := manual(t)
	help, _ := exec.Command(program, "--help").CombinedOutput()
	flags := regexp.MustCompile(`(?m)^  -(\w+)`).FindAllStringSubmatch(string(help), -1)
	if len(flags) < 6 {
		t.Fatalf("found only the flags %q", flags)
	}
	for _, flag := range flags {
		if !strings.Contains(page, "--"+flag[1]) {
			t.Errorf("the manual has no --%s", flag[1])
		}
	}
	// COMMAND is left out: it exists only for redis-cli.
	for _, name := range strings.Fields("PING ECHO SET GET DEL EXISTS INCR EXPIRE TTL PERSIST DBSIZE INFO BGREWRITEAOF EX PX NX XX") {
		if !regexp.MustCompile(`\b` + name + `\b`).MatchString(page) {
			t.Errorf("the manual has no %s", name)
		}
	}
	for _, link := range regexp.MustCompile(`href="#([^"]+)"`).FindAllStringSubmatch(page, -1) {
		if !strings.Contains(page, `id="`+link[1]+`"`) {
			t.Errorf("the link #%s leads nowhere", link[1])
		}
	}
}
