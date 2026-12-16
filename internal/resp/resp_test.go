package resp

import (
	"bufio"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestCommandRoundTrip(t *testing.T) {
	wire := AppendCommand(nil, "SPLICE.ASK", "서울에서 Alpha 한 대", 42, []byte{0, 1, '\r', '\n'})
	args, err := ReadCommand(bufio.NewReader(bytes.NewReader(wire)), 1<<20, nil)
	if err != nil || len(args) != 4 || string(args[0]) != "SPLICE.ASK" || string(args[1]) != "서울에서 Alpha 한 대" || string(args[2]) != "42" || !bytes.Equal(args[3], []byte{0, 1, '\r', '\n'}) {
		t.Fatalf("%q %v", args, err)
	}
	// The slice-based parser must agree and report how much it consumed.
	two := append(append([]byte(nil), wire...), wire...)
	got, n, err := ParseCommand(two, 1<<20, nil)
	if err != nil || n != len(wire) || len(got) != 4 || string(got[1]) != "서울에서 Alpha 한 대" {
		t.Fatalf("n=%d %q %v", n, got, err)
	}
}

func TestParseCommandWaitsForACompleteCommand(t *testing.T) {
	wire := AppendCommand(nil, "PING", "hello")
	for cut := 0; cut < len(wire); cut++ {
		if _, n, err := ParseCommand(wire[:cut], 1<<20, nil); n != 0 || err != nil {
			t.Fatalf("cut at %d: n=%d err=%v", cut, n, err)
		}
	}
	if _, n, err := ParseCommand(wire, 1<<20, nil); n != len(wire) || err != nil {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestInlineCommands(t *testing.T) {
	args, n, err := ParseCommand([]byte("SPLICE.ASK \"two words\" plain\r\nPING\r\n"), 1<<20, nil)
	if err != nil || n != 30 || len(args) != 3 || string(args[1]) != "two words" {
		t.Fatalf("n=%d %q %v", n, args, err)
	}
}

func TestLimitsAndMalformedInput(t *testing.T) {
	big := AppendCommand(nil, "SPLICE.ASK", strings.Repeat("x", 5000))
	if _, _, err := ParseCommand(big, 1024, nil); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized command: %v", err)
	}
	if _, err := ReadCommand(bufio.NewReader(bytes.NewReader(big)), 1024, nil); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversized command (reader): %v", err)
	}
	for _, bad := range []string{"*2\r\n:1\r\n", "*x\r\n", "*1\r\n$-5\r\n", "*100\r\n"} {
		if _, _, err := ParseCommand([]byte(bad), 1024, nil); !errors.Is(err, ErrProtocol) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestReadValue(t *testing.T) {
	var b []byte
	b = AppendSimple(b, "OK")
	b = AppendError(b, "ERR nope")
	b = AppendInt(b, -7)
	b = AppendBulkString(b, "값")
	b = AppendNull(b)
	b = AppendArrayHeader(b, 2)
	b = AppendInt(b, 1)
	b = AppendBulk(b, []byte("x"))
	rd := bufio.NewReader(bytes.NewReader(b))
	read := func() Value {
		v, err := ReadValue(rd, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := read(); v.Kind != Simple || v.String() != "OK" {
		t.Errorf("%+v", v)
	}
	if v := read(); v.Kind != Error || v.String() != "ERR nope" {
		t.Errorf("%+v", v)
	}
	if v := read(); v.Kind != Int || v.Int != -7 {
		t.Errorf("%+v", v)
	}
	if v := read(); v.Kind != Bulk || v.String() != "값" {
		t.Errorf("%+v", v)
	}
	if v := read(); !v.Null {
		t.Errorf("%+v", v)
	}
	if v := read(); v.Kind != Array || len(v.Arr) != 2 || v.Arr[1].String() != "x" {
		t.Errorf("%+v", v)
	}
}
