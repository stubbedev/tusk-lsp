package config

import "strings"

// DotenvEntry is one assignment in a dotenv file. Line and Column are
// zero-based and locate the first byte of Key.
type DotenvEntry struct {
	Key    string
	Value  string
	Line   int
	Column int
}

type dotenvScanner struct {
	src  string
	pos  int
	line int
	col  int
	vars map[string]string
}

const byteOrderMark = "\uFEFF"

// ParseDotenv reads the assignments of a dotenv file in the format
// vlucas/phpdotenv 5 reads: `KEY=value` lines, optionally prefixed with
// `export`, with the key optionally quoted, `#` comments, single-quoted
// values taken literally, and double-quoted values with escapes. Quoted
// values may span lines. `${KEY}` in an unquoted or double-quoted value is
// replaced by the value of a key assigned earlier in the file, and kept as
// written otherwise, as the process environment isn't read here. A leading
// byte-order mark is skipped. Lines it can't read as an assignment are
// skipped, where phpdotenv rejects the whole file.
//
// Unlike phpdotenv, and like Symfony's Dotenv, which reads its files here
// too, `#` starts a comment in an unquoted value only after whitespace:
// `A=foo#bar` is `foo#bar`, where phpdotenv reads `foo`.
func ParseDotenv(content string) []DotenvEntry {
	s := dotenvScanner{src: strings.TrimPrefix(content, byteOrderMark), vars: map[string]string{}}
	var entries []DotenvEntry
	for !s.done() {
		if entry, ok := s.assignment(); ok {
			entries = append(entries, entry)
			s.vars[entry.Key] = entry.Value
		}
		s.skipLine()
	}
	return entries
}

func (s *dotenvScanner) done() bool {
	return s.pos >= len(s.src)
}

func (s *dotenvScanner) peek() byte {
	return s.src[s.pos]
}

func (s *dotenvScanner) advance() {
	if s.src[s.pos] == '\n' {
		s.line++
		s.col = 0
	} else {
		s.col++
	}
	s.pos++
}

func (s *dotenvScanner) skipBlanks() {
	for !s.done() && isDotenvBlank(s.peek()) {
		s.advance()
	}
}

func (s *dotenvScanner) skipLine() {
	for !s.done() && s.peek() != '\n' {
		s.advance()
	}
	if !s.done() {
		s.advance()
	}
}

func (s *dotenvScanner) word() string {
	start := s.pos
	for !s.done() && isDotenvKeyByte(s.peek()) {
		s.advance()
	}
	return s.src[start:s.pos]
}

func (s *dotenvScanner) assignment() (DotenvEntry, bool) {
	s.skipBlanks()
	line, col, key, ok := s.key()
	if ok && key == "export" && !s.done() && isDotenvBlank(s.peek()) {
		s.skipBlanks()
		line, col, key, ok = s.key()
	}
	if !ok {
		return DotenvEntry{}, false
	}
	s.skipBlanks()
	if s.done() || s.peek() != '=' {
		return DotenvEntry{}, false
	}
	s.advance()
	s.skipBlanks()
	return DotenvEntry{Key: key, Value: s.value(), Line: line, Column: col}, true
}

// key reads a key, bare or in matching quotes, and where its name starts.
func (s *dotenvScanner) key() (line, col int, key string, ok bool) {
	if s.done() || s.peek() != '"' && s.peek() != '\'' {
		line, col = s.line, s.col
		key = s.word()
		return line, col, key, key != ""
	}
	quote := s.peek()
	s.advance()
	line, col = s.line, s.col
	key = s.word()
	if key == "" || s.done() || s.peek() != quote {
		return 0, 0, "", false
	}
	s.advance()
	return line, col, key, true
}

func (s *dotenvScanner) value() string {
	if s.done() {
		return ""
	}
	switch s.peek() {
	case '"':
		return s.doubleQuoted()
	case '\'':
		return s.singleQuoted()
	}
	start := s.pos
	for !s.done() && s.peek() != '\n' {
		if s.peek() == '#' && s.pos > start && isDotenvBlank(s.src[s.pos-1]) {
			break
		}
		s.advance()
	}
	return s.interpolate(strings.TrimRight(s.src[start:s.pos], " \t\r"))
}

func (s *dotenvScanner) singleQuoted() string {
	s.advance()
	start := s.pos
	for !s.done() && s.peek() != '\'' {
		s.advance()
	}
	value := s.src[start:s.pos]
	if !s.done() {
		s.advance()
	}
	return value
}

func (s *dotenvScanner) doubleQuoted() string {
	s.advance()
	var out strings.Builder
	for !s.done() {
		c := s.peek()
		if c == '"' {
			s.advance()
			return out.String()
		}
		if c == '\\' && s.pos+1 < len(s.src) {
			if decoded, ok := dotenvEscape(s.src[s.pos+1]); ok {
				out.WriteByte(decoded)
				s.advance()
				s.advance()
				continue
			}
		}
		if value, n, ok := s.variable(s.src[s.pos:]); ok {
			out.WriteString(value)
			for range n {
				s.advance()
			}
			continue
		}
		out.WriteByte(c)
		s.advance()
	}
	return out.String()
}

// interpolate replaces each `${KEY}` in an unquoted value.
func (s *dotenvScanner) interpolate(raw string) string {
	if !strings.Contains(raw, "${") {
		return raw
	}
	var out strings.Builder
	for i := 0; i < len(raw); {
		if value, n, ok := s.variable(raw[i:]); ok {
			out.WriteString(value)
			i += n
			continue
		}
		out.WriteByte(raw[i])
		i++
	}
	return out.String()
}

// variable reads the `${KEY}` rest starts with, when KEY was assigned
// earlier: its value and the length of the reference.
func (s *dotenvScanner) variable(rest string) (string, int, bool) {
	name, ok := strings.CutPrefix(rest, "${")
	if !ok {
		return "", 0, false
	}
	end := 0
	for end < len(name) && isDotenvKeyByte(name[end]) {
		end++
	}
	if end == 0 || end == len(name) || name[end] != '}' {
		return "", 0, false
	}
	value, ok := s.vars[name[:end]]
	return value, end + 3, ok
}

func dotenvEscape(c byte) (byte, bool) {
	switch c {
	case '"', '\\':
		return c, true
	case 'n':
		return '\n', true
	case 'r':
		return '\r', true
	case 't':
		return '\t', true
	case 'f':
		return '\f', true
	case 'v':
		return '\v', true
	case '$':
		return '$', true
	}
	return 0, false
}

func isDotenvBlank(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r'
}

func isDotenvKeyByte(c byte) bool {
	return c == '_' || c == '.' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
