package canon

import "testing"

func TestEncodingSeparatesWhatMustDiffer(t *testing.T) {
	distinct := []any{
		nil, false, true, int64(0), int64(1), "", "1", "true", []any{}, []any{nil}, map[string]any{},
		map[string]any{"a": nil},         // an explicit null ...
		map[string]any{"a": int64(1)},    // ... is not a value ...
		map[string]any{"a": "1"},         // ... and a number is not its text
		[]any{"a", "b"}, []any{"b", "a"}, // order is part of a list
		[]any{"ab"}, []any{"a", "b", ""}, // boundaries survive concatenation
		[]any{[]any{"a"}, "b"}, []any{"a", []any{"b"}},
	}
	seen := map[string]int{}
	for i, v := range distinct {
		h := Hex(v)
		if j, dup := seen[h]; dup {
			t.Errorf("values %d (%#v) and %d (%#v) encode the same", j, distinct[j], i, v)
		}
		seen[h] = i
	}
}

func TestEncodingIgnoresWhatMustNotMatter(t *testing.T) {
	a := map[string]any{"service": "alpha", "count": int64(1), "minutes": int64(6000)}
	b := map[string]any{"minutes": int64(6000), "service": "alpha", "count": int64(1)}
	if Hex(a) != Hex(b) {
		t.Error("key order of a mapping changed the encoding")
	}
	// A number that arrived through JSON is the same number.
	if Hex(map[string]any{"n": float64(100)}) != Hex(map[string]any{"n": int64(100)}) {
		t.Error("100 as a float and 100 as an integer encode differently")
	}
	if Hex([]string{"a", "b"}) != Hex([]any{"a", "b"}) {
		t.Error("a string list and a generic list with the same items encode differently")
	}
}

func TestFold(t *testing.T) {
	// Built from code points so the source file itself stays composed.
	decomposed := string([]rune{0x110B, 0x1161, 0x11AF, 0x1111, 0x1161}) // conjoining jamo of two syllables
	composed := string([]rune{0xC54C, 0xD30C})
	fullwidth := string([]rune{0xFF21, 0xFF2C, 0xFF30, 0xFF28, 0xFF21, 0x3000, 0xFF11, 0xFF10, 0xFF10})
	cases := map[string]string{
		"  Alpha   BETA" + string(rune(9)): "alpha beta",
		fullwidth:                          "alpha 100",
		decomposed:                         composed,
		composed + " 100":                  composed + " 100",
	}
	for in, want := range cases {
		if got := Fold(in); got != want {
			t.Errorf("Fold(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFinalConsonant(t *testing.T) {
	for word, want := range map[string]bool{"알파": false, "베타": false, "감마": false, "서울": true, "부산": true, "v3": true, "v2": false} {
		got, known := HasFinalConsonant(word)
		if !known || got != want {
			t.Errorf("%s: got %v (known %v), want %v", word, got, known, want)
		}
	}
	if _, known := HasFinalConsonant("Alpha"); known {
		t.Error("a Latin word has no known reading")
	}
}

func TestMACDependsOnSecretAndValue(t *testing.T) {
	v := []any{"tenant", "group", int64(1), "ns"}
	a, b := MAC([]byte("secret-one"), v), MAC([]byte("secret-two"), v)
	if a == b || a != MAC([]byte("secret-one"), v) || a == MAC([]byte("secret-one"), []any{"tenant", "group", int64(2), "ns"}) {
		t.Error("the keyed digest must change with the secret and with the value, and with nothing else")
	}
}
