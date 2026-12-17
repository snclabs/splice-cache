package resp

import (
	"bufio"
	"bytes"
	"math/rand"
	"testing"
)

// G: 1,000 generated wire inputs. Valid commands must round-trip exactly,
// incomplete ones must wait for more input, and garbage must never crash
// the parser or make it claim more bytes than it was given.
func TestScenarioWireInputs(t *testing.T) {
	rng := rand.New(rand.NewSource(606))
	failures, cases := 0, 0
	fail := func(format string, a ...any) {
		failures++
		if failures <= 15 {
			t.Errorf(format, a...)
		}
	}
	safely := func(name string, input []byte, f func()) {
		defer func() {
			if v := recover(); v != nil {
				fail("%s: panic %v on %q", name, v, input)
			}
		}()
		f()
	}
	randomBytes := func(n int) []byte {
		b := make([]byte, n)
		rng.Read(b)
		return b
	}
	for i := 0; i < 1000; i++ {
		cases++
		switch i % 3 {
		case 0: // valid command, including binary arguments and line breaks
			args := make([]any, 1+rng.Intn(8))
			want := make([][]byte, len(args))
			for k := range args {
				b := randomBytes(rng.Intn(64))
				if rng.Intn(4) == 0 {
					b = append(b, '\r', '\n')
				}
				args[k], want[k] = b, b
			}
			wire := AppendCommand(nil, args...)
			safely("parse", wire, func() {
				got, n, err := ParseCommand(wire, 1<<20, nil)
				if err != nil || n != len(wire) || len(got) != len(want) {
					fail("valid command: n=%d/%d err=%v args=%d/%d", n, len(wire), err, len(got), len(want))
					return
				}
				for k := range want {
					if !bytes.Equal(got[k], want[k]) {
						fail("argument %d changed", k)
					}
				}
				got2, err := ReadCommand(bufio.NewReader(bytes.NewReader(wire)), 1<<20, nil)
				if err != nil || len(got2) != len(want) {
					fail("reader disagrees: %v", err)
				}
			})
		case 1: // a valid command cut short
			args := make([]any, 1+rng.Intn(5))
			for k := range args {
				args[k] = randomBytes(1 + rng.Intn(40))
			}
			wire := AppendCommand(nil, args...)
			cut := wire[:rng.Intn(len(wire))]
			safely("truncated", cut, func() {
				if _, n, err := ParseCommand(cut, 1<<20, nil); n != 0 || err != nil {
					fail("incomplete input consumed: n=%d err=%v", n, err)
				}
			})
		default: // garbage, sometimes dressed as a header
			junk := randomBytes(rng.Intn(200))
			if rng.Intn(2) == 0 {
				junk = append([]byte(pick([]string{"*", "*3\r\n$", "*1\r\n$-", "*99999999\r\n", "$5\r\n", "*2\r\n$3\r\nabc\r\n$"})), junk...)
			}
			safely("garbage", junk, func() {
				_, n, _ := ParseCommand(junk, 1<<16, nil)
				if n < 0 || n > len(junk) {
					fail("claimed %d bytes of %d", n, len(junk))
				}
				ReadCommand(bufio.NewReader(bytes.NewReader(junk)), 1<<16, nil)
				ReadValue(bufio.NewReader(bytes.NewReader(junk)), 1<<16)
			})
		}
	}
	t.Logf("EVIDENCE scenario G wire inputs: %d cases, %d failures", cases, failures)
}

func pick(list []string) string { return list[rand.Intn(len(list))] }
