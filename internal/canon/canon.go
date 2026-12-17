// Package canon provides the deterministic encoding and text folding that every
// SpliceCache key is derived from. Two inputs produce the same bytes if and only
// if they mean the same thing to the cache.
package canon

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Append writes the canonical form of v to b.
//
// Every value carries a one-byte type tag and, where it has variable size, a
// length prefix. An absent map key and an explicit null therefore never
// collide, and a list keeps its order because order is part of its meaning.
func Append(b []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(b, 'n')
	case bool:
		if x {
			return append(b, 't')
		}
		return append(b, 'f')
	case int:
		return appendInt(b, int64(x))
	case int32:
		return appendInt(b, int64(x))
	case int64:
		return appendInt(b, x)
	case uint64:
		return appendInt(b, int64(x))
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return appendInt(b, int64(x))
		}
		s := strconv.FormatFloat(x, 'g', -1, 64)
		b = append(b, 'd')
		b = binary.AppendUvarint(b, uint64(len(s)))
		return append(b, s...)
	case string:
		b = append(b, 's')
		b = binary.AppendUvarint(b, uint64(len(x)))
		return append(b, x...)
	case []byte:
		b = append(b, 'b')
		b = binary.AppendUvarint(b, uint64(len(x)))
		return append(b, x...)
	case []string:
		b = append(b, 'l')
		b = binary.AppendUvarint(b, uint64(len(x)))
		for _, s := range x {
			b = Append(b, s)
		}
		return b
	case []any:
		b = append(b, 'l')
		b = binary.AppendUvarint(b, uint64(len(x)))
		for _, e := range x {
			b = Append(b, e)
		}
		return b
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b = append(b, 'm')
		b = binary.AppendUvarint(b, uint64(len(keys)))
		for _, k := range keys {
			b = Append(b, k)
			b = Append(b, x[k])
		}
		return b
	default:
		panic(fmt.Sprintf("canon: unsupported type %T", v))
	}
}

func appendInt(b []byte, v int64) []byte {
	b = append(b, 'i')
	return binary.BigEndian.AppendUint64(b, uint64(v))
}

// Bytes returns the canonical encoding of v.
func Bytes(v any) []byte { return Append(make([]byte, 0, 128), v) }

// Sum returns the SHA-256 digest of the canonical encoding of v.
func Sum(v any) [32]byte { return sha256.Sum256(Bytes(v)) }

// Hex returns the lowercase hex SHA-256 digest of the canonical encoding of v.
func Hex(v any) string {
	d := Sum(v)
	return hex.EncodeToString(d[:])
}

// HexBytes hashes raw bytes that are already canonical.
func HexBytes(b []byte) string {
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// MAC returns hex(HMAC-SHA256(secret, canonical(v))).
func MAC(secret []byte, v any) string {
	m := hmac.New(sha256.New, secret)
	m.Write(Bytes(v))
	return hex.EncodeToString(m.Sum(nil))
}

const (
	hangulBase = 0xAC00
	leadBase   = 0x1100
	vowelBase  = 0x1161
	tailBase   = 0x11A7
	leadCount  = 19
	vowelCount = 21
	tailCount  = 28
)

// Fold maps text that differs only in presentation onto one spelling:
// decomposed Hangul is composed, full-width forms become ASCII, letters are
// lower-cased and runs of white space collapse to a single space.
func Fold(s string) string {
	rs := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		case r == 0x3000 || r == 0x00A0 || r == '\t' || r == '\n' || r == '\r':
			r = ' '
		}
		// Compose conjoining jamo: lead+vowel, then syllable+tail.
		if n := len(rs); n > 0 {
			last := rs[n-1]
			if last >= leadBase && last < leadBase+leadCount && r >= vowelBase && r < vowelBase+vowelCount {
				rs[n-1] = hangulBase + ((last-leadBase)*vowelCount+(r-vowelBase))*tailCount
				continue
			}
			if last >= hangulBase && last < hangulBase+leadCount*vowelCount*tailCount &&
				(last-hangulBase)%tailCount == 0 && r > tailBase && r < tailBase+tailCount {
				rs[n-1] = last + (r - tailBase)
				continue
			}
			if r == ' ' && last == ' ' {
				continue
			}
		}
		rs = append(rs, unicode.ToLower(r))
	}
	return strings.TrimSpace(string(rs))
}

// HasFinalConsonant reports whether the last Hangul syllable of s ends in a
// consonant. It drives Korean particle selection in rendered answers.
func HasFinalConsonant(s string) (final bool, known bool) {
	rs := []rune(s)
	for i := len(rs) - 1; i >= 0; i-- {
		r := rs[i]
		if r >= hangulBase && r < hangulBase+leadCount*vowelCount*tailCount {
			return (r-hangulBase)%tailCount != 0, true
		}
		if unicode.IsDigit(r) {
			// Sino-Korean readings of the digits 0,1,3,6,7,8 end in a consonant.
			return strings.ContainsRune("013678", r), true
		}
		if unicode.IsLetter(r) {
			return false, false
		}
	}
	return false, false
}

// IsHangul reports whether s contains any Hangul syllable.
func IsHangul(s string) bool {
	for _, r := range s {
		if r >= hangulBase && r < hangulBase+leadCount*vowelCount*tailCount {
			return true
		}
	}
	return false
}
