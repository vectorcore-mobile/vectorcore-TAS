package imap

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxLine    = 8 << 10 // RFC 2683 §3.2.1.5 asks for at least 8000 octets
	maxLiteral = 8 << 10 // all of a command: no messages are uploaded
)

var (
	errSyntax  = errors.New("syntax error")
	errTooLong = errors.New("too long")
)

// token is a part of a command, RFC 3501 §4.
type token struct {
	kind byte // 'a' atom, 's' string, '(' or ')'
	s    string
}

// is reports whether a token is this atom.
func (t token) is(atom string) bool { return t.kind == 'a' && strings.EqualFold(t.s, atom) }

func (t token) text() bool { return t.kind == 'a' || t.kind == 's' }

// readLine reads one line without its end.
func readLine(r *bufio.Reader) (string, error) {
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		if b = append(b, part...); len(b) > maxLine {
			return "", errTooLong
		}
		if err == nil {
			return string(bytes.TrimSuffix(bytes.TrimSuffix(b, []byte{'\n'}), []byte{'\r'})), nil
		}
		if err != bufio.ErrBufferFull {
			return "", err
		}
	}
}

// readCommand reads a command with its literals; each is a NUL in the text. more
// asks the client for a literal. errSyntax and errTooLong leave the connection
// usable; the text so far has the tag.
func readCommand(r *bufio.Reader, more func() error) (text string, literals []string, err error) {
	total := 0
	for {
		line, err := readLine(r)
		if err != nil {
			if err == errTooLong { // where the next command begins is not known
				err = io.ErrUnexpectedEOF
			}
			return text, nil, err
		}
		if strings.IndexByte(line, 0) >= 0 {
			return text + line, nil, errSyntax
		}
		// literal = "{" number "}" CRLF, at the end of the line.
		i := strings.LastIndexByte(line, '{')
		if i < 0 || !strings.HasSuffix(line, "}") {
			return text + line, literals, nil
		}
		n, err := strconv.ParseUint(line[i+1:len(line)-1], 10, 32)
		if err != nil {
			return text + line, literals, nil
		}
		text += line[:i]
		// Not asked for, the client does not send it (§7.5).
		if total += int(n); total > maxLiteral || len(literals) > 100 || len(text) > maxLine {
			return text, nil, errTooLong
		}
		if err := more(); err != nil {
			return text, nil, err
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return text, nil, err
		}
		text += "\x00"
		literals = append(literals, string(b))
	}
}

// tokens splits what follows the command's name.
func tokens(s string, literals []string) (out []token, err error) {
	for i := 0; i < len(s); {
		switch s[i] {
		case ' ':
			i++
		case '(', ')':
			out = append(out, token{kind: s[i]})
			i++
		case 0:
			if len(literals) == 0 {
				return nil, errSyntax
			}
			out = append(out, token{'s', literals[0]})
			literals = literals[1:]
			i++
		case '"':
			var b []byte
			for i++; ; i++ {
				if i >= len(s) {
					return nil, errSyntax
				}
				if s[i] == '"' {
					i++
					break
				}
				if s[i] == '\\' {
					if i++; i >= len(s) {
						return nil, errSyntax
					}
				}
				b = append(b, s[i])
			}
			out = append(out, token{'s', string(b)})
		default:
			// An atom; the section of a FETCH item belongs to it.
			from := i
			for i < len(s) && strings.IndexByte(" ()\"\x00", s[i]) < 0 {
				if s[i] == '[' {
					n := strings.IndexByte(s[i:], ']')
					if n < 0 || strings.IndexByte(s[i:i+n], 0) >= 0 {
						return nil, errSyntax
					}
					i += n
				}
				i++
			}
			out = append(out, token{'a', s[from:i]})
		}
	}
	return out, nil
}

// set is a sequence set, RFC 3501 §9 sequence-set. 0 is "*".
type set [][2]uint32

func parseSet(s string) (out set, err error) {
	number := func(v string) uint32 {
		if v == "*" {
			return 0
		}
		n, e := strconv.ParseUint(v, 10, 32)
		if e != nil || n == 0 {
			err = errSyntax
		}
		return uint32(n)
	}
	for v := range strings.SplitSeq(s, ",") {
		a, b, ok := strings.Cut(v, ":")
		if !ok {
			b = a
		}
		out = append(out, [2]uint32{number(a), number(b)})
	}
	return out, err
}

// has reports whether n is in the set when last is the largest number in use.
func (s set) has(n, last uint32) bool {
	return slices.ContainsFunc(s, func(r [2]uint32) bool {
		a, b := r[0], r[1]
		if a == 0 {
			a = last
		}
		if b == 0 {
			b = last
		}
		return min(a, b) <= n && n <= max(a, b)
	})
}

// quote writes a string, or NIL when there is none.
func quote(s string) string {
	if s == "" {
		return "NIL"
	}
	return quoted(s)
}

func quoted(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' }) {
		return fmt.Sprintf("{%d}\r\n%s", len(s), s)
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// params reads the "key=value, key="value"" lists of DIGEST-MD5, RFC 2831 §7.1.
// Keys are lower case; one that comes twice is an error.
func params(s string) (map[string]string, error) {
	out := map[string]string{}
	for {
		s = strings.TrimLeft(s, ", \t\r\n")
		if s == "" {
			return out, nil
		}
		k, rest, ok := strings.Cut(s, "=")
		if !ok {
			return nil, errSyntax
		}
		k = strings.ToLower(strings.TrimSpace(k))
		rest = strings.TrimLeft(rest, " \t")
		var v []byte
		if strings.HasPrefix(rest, `"`) {
			i := 1
			for ; i < len(rest) && rest[i] != '"'; i++ {
				if rest[i] == '\\' && i+1 < len(rest) {
					i++
				}
				v = append(v, rest[i])
			}
			if i >= len(rest) {
				return nil, errSyntax
			}
			s = rest[i+1:]
		} else {
			i := strings.IndexByte(rest, ',')
			if i < 0 {
				i = len(rest)
			}
			v, s = []byte(strings.TrimSpace(rest[:i])), rest[i:]
		}
		if _, twice := out[k]; twice {
			return nil, errSyntax
		}
		out[k] = string(v)
	}
}

// match is LIST's: % is anything but the hierarchy delimiter, which we do not
// have, so it is as *. RFC 3501 §6.3.8.
func match(pattern, name string) bool {
	at := make([]bool, len(name)+1) // the places in name the pattern so far can end at
	at[0] = true
	for _, p := range []byte(pattern) {
		if p == '*' || p == '%' {
			for i := 1; i < len(at); i++ {
				at[i] = at[i] || at[i-1]
			}
			continue
		}
		for i := len(name); i > 0; i-- {
			at[i] = at[i-1] && name[i-1] == p
		}
		at[0] = false
	}
	return at[len(name)]
}

const internalDate = "02-Jan-2006 15:04:05 -0700" // RFC 3501 §9 date-time

func parseDate(s string) (time.Time, error) { return time.Parse("2-Jan-2006", s) }
