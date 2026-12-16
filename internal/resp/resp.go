// Package resp implements the RESP2 wire format. The same codec serves the
// optional SpliceCache listener and the client that talks to the remote store.
package resp

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Kind identifies a RESP2 reply type.
type Kind byte

const (
	Simple Kind = '+'
	Error  Kind = '-'
	Int    Kind = ':'
	Bulk   Kind = '$'
	Array  Kind = '*'
)

// Value is one decoded RESP2 reply.
type Value struct {
	Kind Kind
	Str  []byte
	Int  int64
	Arr  []Value
	Null bool
}

var (
	// ErrProtocol reports malformed input.
	ErrProtocol = errors.New("resp: protocol error")
	// ErrTooLarge reports a frame beyond the configured limit.
	ErrTooLarge = errors.New("resp: frame exceeds limit")
)

func (v Value) String() string {
	switch v.Kind {
	case Int:
		return strconv.FormatInt(v.Int, 10)
	default:
		return string(v.Str)
	}
}

// AsInt returns the reply as an integer when it is one or parses as one.
func (v Value) AsInt() (int64, bool) {
	if v.Kind == Int {
		return v.Int, true
	}
	if v.Null {
		return 0, false
	}
	n, err := strconv.ParseInt(string(v.Str), 10, 64)
	return n, err == nil
}

func readLine(r *bufio.Reader, max int) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		return nil, ErrTooLarge
	}
	if err != nil {
		return nil, err
	}
	if len(line) > max+2 {
		return nil, ErrTooLarge
	}
	n := len(line)
	if n >= 2 && line[n-2] == '\r' {
		return line[:n-2], nil
	}
	return line[:n-1], nil
}

func parseLen(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, ErrProtocol
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
	}
	n := 0
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' || n > 1<<40 {
			return 0, ErrProtocol
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		return -n, nil
	}
	return n, nil
}

// ReadValue decodes one reply. max bounds the size of any single bulk string.
func ReadValue(r *bufio.Reader, max int) (Value, error) { return readValue(r, max, 0) }

func readValue(r *bufio.Reader, max, depth int) (Value, error) {
	if depth > 8 {
		return Value{}, ErrProtocol
	}
	line, err := readLine(r, 64*1024)
	if err != nil {
		return Value{}, err
	}
	if len(line) == 0 {
		return Value{}, ErrProtocol
	}
	body := line[1:]
	switch Kind(line[0]) {
	case Simple:
		return Value{Kind: Simple, Str: append([]byte(nil), body...)}, nil
	case Error:
		return Value{Kind: Error, Str: append([]byte(nil), body...)}, nil
	case Int:
		n, err := strconv.ParseInt(string(body), 10, 64)
		if err != nil {
			return Value{}, ErrProtocol
		}
		return Value{Kind: Int, Int: n}, nil
	case Bulk:
		n, err := parseLen(body)
		if err != nil {
			return Value{}, err
		}
		if n < 0 {
			return Value{Kind: Bulk, Null: true}, nil
		}
		if n > max {
			return Value{}, ErrTooLarge
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return Value{}, err
		}
		return Value{Kind: Bulk, Str: buf[:n]}, nil
	case Array:
		n, err := parseLen(body)
		if err != nil {
			return Value{}, err
		}
		if n < 0 {
			return Value{Kind: Array, Null: true}, nil
		}
		if n > 1<<20 {
			return Value{}, ErrTooLarge
		}
		arr := make([]Value, n)
		for i := range arr {
			if arr[i], err = readValue(r, max, depth+1); err != nil {
				return Value{}, err
			}
		}
		return Value{Kind: Array, Arr: arr}, nil
	}
	return Value{}, ErrProtocol
}

// ReadCommand decodes one client command: either an array of bulk strings or
// a space-separated inline line. args is reused between calls when it has room.
func ReadCommand(r *bufio.Reader, max int, args [][]byte) ([][]byte, error) {
	args = args[:0]
	line, err := readLine(r, 64*1024)
	if err != nil {
		return nil, err
	}
	if len(line) == 0 {
		return args, nil
	}
	if line[0] != '*' {
		return splitInline(line, args)
	}
	n, err := parseLen(line[1:])
	if err != nil || n < 0 || n > 64 {
		return nil, ErrProtocol
	}
	total := 0
	for i := 0; i < n; i++ {
		head, err := readLine(r, 64)
		if err != nil {
			return nil, err
		}
		if len(head) == 0 || head[0] != '$' {
			return nil, ErrProtocol
		}
		sz, err := parseLen(head[1:])
		if err != nil || sz < 0 {
			return nil, ErrProtocol
		}
		total += sz
		if total > max {
			return nil, ErrTooLarge
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, buf[:sz])
	}
	return args, nil
}

func splitInline(line []byte, args [][]byte) ([][]byte, error) {
	i := 0
	for i < len(line) {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= len(line) {
			break
		}
		var cur []byte
		if line[i] == '"' || line[i] == '\'' {
			q := line[i]
			i++
			for i < len(line) && line[i] != q {
				if line[i] == '\\' && q == '"' && i+1 < len(line) {
					i++
				}
				cur = append(cur, line[i])
				i++
			}
			if i >= len(line) {
				return nil, ErrProtocol
			}
			i++
		} else {
			start := i
			for i < len(line) && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			cur = append(cur, line[start:i]...)
		}
		args = append(args, cur)
	}
	return args, nil
}

// AppendSimple appends "+s\r\n".
func AppendSimple(b []byte, s string) []byte { return append(append(append(b, '+'), s...), '\r', '\n') }

// AppendError appends "-s\r\n".
func AppendError(b []byte, s string) []byte { return append(append(append(b, '-'), s...), '\r', '\n') }

// AppendInt appends ":n\r\n".
func AppendInt(b []byte, n int64) []byte {
	b = append(b, ':')
	b = strconv.AppendInt(b, n, 10)
	return append(b, '\r', '\n')
}

// AppendBulk appends a bulk string.
func AppendBulk(b []byte, s []byte) []byte {
	b = append(b, '$')
	b = strconv.AppendInt(b, int64(len(s)), 10)
	b = append(b, '\r', '\n')
	b = append(b, s...)
	return append(b, '\r', '\n')
}

// AppendBulkString appends a bulk string from a Go string.
func AppendBulkString(b []byte, s string) []byte {
	b = append(b, '$')
	b = strconv.AppendInt(b, int64(len(s)), 10)
	b = append(b, '\r', '\n')
	b = append(b, s...)
	return append(b, '\r', '\n')
}

// AppendNull appends the null bulk string.
func AppendNull(b []byte) []byte { return append(b, '$', '-', '1', '\r', '\n') }

// AppendArrayHeader appends "*n\r\n".
func AppendArrayHeader(b []byte, n int) []byte {
	b = append(b, '*')
	b = strconv.AppendInt(b, int64(n), 10)
	return append(b, '\r', '\n')
}

// AppendCommand encodes a client command from mixed arguments.
func AppendCommand(b []byte, args ...any) []byte {
	b = AppendArrayHeader(b, len(args))
	for _, a := range args {
		switch x := a.(type) {
		case string:
			b = AppendBulkString(b, x)
		case []byte:
			b = AppendBulk(b, x)
		case int:
			b = AppendBulkString(b, strconv.Itoa(x))
		case int64:
			b = AppendBulkString(b, strconv.FormatInt(x, 10))
		default:
			b = AppendBulkString(b, fmt.Sprint(x))
		}
	}
	return b
}

// ParseCommand decodes one client command from the front of b without
// copying: the returned arguments point into b. It returns n == 0 when b does
// not yet hold a complete command.
func ParseCommand(b []byte, max int, args [][]byte) (out [][]byte, n int, err error) {
	args = args[:0]
	if len(b) == 0 {
		return args, 0, nil
	}
	line, next := lineAt(b, 0)
	if next < 0 {
		if len(b) > 64*1024 {
			return nil, 0, ErrTooLarge
		}
		return args, 0, nil
	}
	if len(line) == 0 {
		return args, next, nil
	}
	if line[0] != '*' {
		args, err = splitInline(line, args)
		return args, next, err
	}
	count, err := parseLen(line[1:])
	if err != nil || count < 0 || count > 64 {
		return nil, 0, ErrProtocol
	}
	pos, total := next, 0
	for i := 0; i < count; i++ {
		head, after := lineAt(b, pos)
		if after < 0 {
			if len(b)-pos > 64 {
				return nil, 0, ErrProtocol
			}
			return args[:0], 0, nil
		}
		if len(head) == 0 || head[0] != '$' {
			return nil, 0, ErrProtocol
		}
		size, err := parseLen(head[1:])
		if err != nil || size < 0 {
			return nil, 0, ErrProtocol
		}
		if total += size; total > max {
			return nil, 0, ErrTooLarge
		}
		if after+size+2 > len(b) {
			return args[:0], 0, nil
		}
		args = append(args, b[after:after+size])
		pos = after + size + 2
	}
	return args, pos, nil
}

// lineAt returns the line starting at pos and the offset after its terminator,
// or -1 when the line is not complete yet.
func lineAt(b []byte, pos int) ([]byte, int) {
	for i := pos; i < len(b); i++ {
		if b[i] == '\n' {
			end := i
			if end > pos && b[end-1] == '\r' {
				end--
			}
			return b[pos:end], i + 1
		}
	}
	return nil, -1
}
