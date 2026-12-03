package config

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// maxDotenv is the most bytes a dotenv file may have. A file of settings is a few lines; one over
// this is not one.
const maxDotenv = 1 << 20

// dotEntry is one NAME=value line of a dotenv file.
type dotEntry struct {
	name  string
	value string
	line  int
}

// dotProblem is a line the subset refuses. Its message never holds the line's text, since the
// text is a value, or the start of one.
type dotProblem struct {
	line int
	msg  string
}

// parseDotenv reads the subset EnvFile documents. It reports every line it refuses, and the
// entries of the lines it accepts.
func parseDotenv(data []byte) (entries []dotEntry, probs []dotProblem) {
	text := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	first := map[string]int{}
	for i, raw := range strings.Split(text, "\n") {
		n := i + 1
		line := strings.TrimSuffix(raw, "\r")
		if !utf8.ValidString(line) {
			probs = append(probs, dotProblem{n, "the line is not valid UTF-8"})
			continue
		}
		s := strings.TrimLeft(line, " \t")
		if s == "" || s[0] == '#' {
			continue
		}
		if rest, ok := strings.CutPrefix(s, "export"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			s = strings.TrimLeft(rest, " \t")
		}
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			probs = append(probs, dotProblem{n, "the line is not NAME=value; write NAME=value, or NAME= for an empty value, or start the line with # for a comment"})
			continue
		}
		name := s[:eq]
		if name != strings.TrimRight(name, " \t") {
			probs = append(probs, dotProblem{n, "there is a space before the =; write NAME=value with none"})
			continue
		}
		if !validEnvName(name) {
			probs = append(probs, dotProblem{n, "the name before the = is not valid; a name is letters, digits and _, and does not start with a digit"})
			continue
		}
		value, msg := dotValue(strings.TrimLeft(s[eq+1:], " \t"))
		if msg != "" {
			probs = append(probs, dotProblem{n, name + ": " + msg})
			continue
		}
		if prev, dup := first[name]; dup {
			probs = append(probs, dotProblem{n, fmt.Sprintf("%s is already set on line %d; set a name once in a file", name, prev)})
			continue
		}
		first[name] = n
		entries = append(entries, dotEntry{name, value, n})
	}
	return entries, probs
}

func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

const (
	noExpansion = "the value has a $ followed by a name or {, which this file does not expand (no variable is substituted in a dotenv file); if the text is meant literally, put the value in single quotes"
	badControl  = "the value has a control character, which a dotenv value does not hold; write a newline as \\n inside double quotes"
)

// dotValue reads the text after the = of a line, leading space removed: one value and an optional
// comment. It returns the value, or what is wrong with the text, in words that do not repeat it.
func dotValue(s string) (string, string) {
	if s == "" {
		return "", ""
	}
	switch s[0] {
	case '\'':
		end := strings.IndexByte(s[1:], '\'')
		if end < 0 {
			return "", "the single-quoted value is not closed on this line; a value is one line, and a single-quoted value cannot hold a quote or a newline"
		}
		if msg := afterQuote(s[end+2:]); msg != "" {
			return "", msg
		}
		v := s[1 : end+1]
		if hasControl(v) {
			return "", badControl
		}
		return v, ""
	case '"':
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			switch c := s[i]; c {
			case '"':
				if msg := afterQuote(s[i+1:]); msg != "" {
					return "", msg
				}
				return b.String(), ""
			case '\\':
				i++
				if i == len(s) {
					return "", "the double-quoted value is not closed on this line; a value is one line, write a newline as \\n"
				}
				switch s[i] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '"', '\\':
					b.WriteByte(s[i])
				case '$':
					return "", "\\$ is not an escape, and $ is not special in a double-quoted value unless a name or { follows it; write the $ as it is, or put the value in single quotes"
				default:
					return "", "a backslash in a double-quoted value is followed by n, r, t, \" or \\; write a literal backslash as \\\\, or put the value in single quotes"
				}
			case '$':
				if expands(s[i+1:]) {
					return "", noExpansion
				}
				b.WriteByte(c)
			default:
				if c < ' ' && c != '\t' || c == 0x7f {
					return "", badControl
				}
				b.WriteByte(c)
			}
		}
		return "", "the double-quoted value is not closed on this line; a value is one line, write a newline as \\n"
	}
	// Unquoted: up to a # that follows a space or a tab, and trimmed.
	end := len(s)
	for i := 1; i < len(s); i++ {
		if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
			end = i
			break
		}
	}
	v := strings.TrimRight(s[:end], " \t")
	if hasControl(v) {
		return "", badControl
	}
	for i := 0; i < len(v); i++ {
		if v[i] == '$' && expands(v[i+1:]) {
			return "", noExpansion
		}
	}
	return v, ""
}

// afterQuote checks what follows a closing quote: nothing, or a comment after a space.
func afterQuote(rest string) string {
	t := strings.TrimLeft(rest, " \t")
	if t == "" || t[0] == '#' && len(t) < len(rest) {
		return ""
	}
	return "there is text after the closing quote; a value is one quoted piece, followed by nothing or by a # comment after a space"
}

// expands says whether the text after a $ would be a variable in a shell: a name or {.
func expands(after string) bool {
	if after == "" {
		return false
	}
	c := after[0]
	return c == '{' || c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < ' ' && c != '\t' || c == 0x7f {
			return true
		}
	}
	return false
}
