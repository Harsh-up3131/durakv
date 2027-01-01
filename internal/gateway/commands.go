package gateway

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Limits on one command from a visitor.
const (
	maxKeyBytes   = 256
	maxValueBytes = 4 << 10
	maxKeys       = 10 // in one DEL or EXISTS
	maxTTL        = 10 * time.Minute
)

var (
	errQuotes  = errors.New("ERR unbalanced quotes")
	errSyntax  = errors.New("ERR syntax error")
	errInteger = errors.New("ERR value is not an integer or out of range")
)

// split turns a typed line into arguments. Spaces separate them, unless they
// are in single or double quotes. In double quotes, \n is a line break and a
// backslash before any other character gives that character.
func split(line string) ([]string, error) {
	var args []string
	for {
		line = strings.TrimLeft(line, " \t\r\n")
		if line == "" {
			return args, nil
		}
		var arg strings.Builder
		if quote := line[0]; quote == '"' || quote == '\'' {
			i := 1
			for ; i < len(line) && line[i] != quote; i++ {
				c := line[i]
				if c == '\\' && quote == '"' && i+1 < len(line) {
					i++
					if c = line[i]; c == 'n' {
						c = '\n'
					}
				}
				arg.WriteByte(c)
			}
			if i >= len(line) {
				return nil, errQuotes
			}
			line = line[i+1:]
			if line != "" && !strings.ContainsRune(" \t\r\n", rune(line[0])) {
				return nil, errQuotes // text right after the closing quote
			}
		} else {
			end := strings.IndexAny(line, " \t\r\n")
			if end < 0 {
				end = len(line)
			}
			arg.WriteString(line[:end])
			line = line[end:]
		}
		args = append(args, arg.String())
	}
}

// prepare checks a visitor's command and returns the one to send to DuraKV.
// Only what is known to be safe gets through: every key gets the prefix, and
// every key that is stored gets an expiry of at most maxTTL. An error is meant
// for the visitor.
func prepare(prefix string, args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, errors.New("ERR empty command")
	}
	name, args := strings.ToUpper(args[0]), args[1:]
	wrongCount := fmt.Errorf("ERR wrong number of arguments for '%s' command", strings.ToLower(name))

	switch name {
	case "GET", "TTL":
		if len(args) != 1 {
			return nil, wrongCount
		}
		return withKeys(name, prefix, args)
	case "DEL", "EXISTS":
		if len(args) == 0 {
			return nil, wrongCount
		}
		if len(args) > maxKeys {
			return nil, fmt.Errorf("ERR too many keys (this demo allows %d)", maxKeys)
		}
		return withKeys(name, prefix, args)
	case "EXPIRE":
		if len(args) != 2 {
			return nil, wrongCount
		}
		out, err := withKeys(name, prefix, args[:1])
		if err != nil {
			return nil, err
		}
		seconds, err := capTTL(args[1], time.Second)
		if err != nil {
			return nil, err
		}
		return append(out, seconds), nil
	case "SET":
		if len(args) < 2 {
			return nil, wrongCount
		}
		return prepareSet(prefix, args)
	}
	return nil, errors.New("ERR this demo allows only SET, GET, DEL, EXISTS, TTL and EXPIRE")
}

func prepareSet(prefix string, args []string) ([]string, error) {
	out, err := withKeys("SET", prefix, args[:1])
	if err != nil {
		return nil, err
	}
	if len(args[1]) > maxValueBytes {
		return nil, fmt.Errorf("ERR value is too long (this demo allows %d bytes)", maxValueBytes)
	}
	out = append(out, args[1])

	hasTTL := false
	for i := 2; i < len(args); i++ {
		option := strings.ToUpper(args[i])
		out = append(out, option)
		switch option {
		case "NX", "XX":
			continue
		case "EX", "PX":
		default:
			return nil, errSyntax
		}
		if i++; i == len(args) {
			return nil, errSyntax
		}
		unit := time.Second
		if option == "PX" {
			unit = time.Millisecond
		}
		amount, err := capTTL(args[i], unit)
		if err != nil {
			return nil, err
		}
		out = append(out, amount)
		hasTTL = true
	}
	if !hasTTL {
		out = append(out, "EX", strconv.FormatInt(int64(maxTTL/time.Second), 10))
	}
	return out, nil
}

func withKeys(name, prefix string, keys []string) ([]string, error) {
	out := []string{name}
	for _, key := range keys {
		if len(key) > maxKeyBytes {
			return nil, fmt.Errorf("ERR key is too long (this demo allows %d bytes)", maxKeyBytes)
		}
		out = append(out, prefix+key)
	}
	return out, nil
}

// capTTL lowers an expiry, counted in units, to maxTTL. Like DuraKV, it accepts
// only the plain form of a number.
func capTTL(s string, unit time.Duration) (string, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != s {
		return "", errInteger
	}
	return strconv.FormatInt(min(n, int64(maxTTL/unit)), 10), nil
}
