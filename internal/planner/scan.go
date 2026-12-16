// Package planner turns a question into a plan: which independent
// computations it needs, under which conditions, and how their results relate.
package planner

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/source"
)

type kind int

const (
	kService kind = iota
	kRegion
	kDoc
	kCount
	kDuration
	kVague // a duration whose length is not fixed (month, year)
	kMoney
	kPercent
	kNumber
	kEach
	kTogether
	kSum
	kCompare
	kMinus
	kExcludePrev
	kExcludeNext
	kRank
	kRankAsc
	kHowMuch
	kDiscount
	kThreshold
	kBackref
	kTable
)

type token struct {
	kind       kind
	start, end int
	id         string
	val        int64
	each       bool // quantity carries a per-item marker
	collective bool // quantity is introduced as a shared total
	from       bool // service marked as the thing subtracted from
	next       bool // count written directly before the entity it belongs to
}

type term struct {
	alias string
	kind  kind
	id    string
}

// Lexicon is the versioned vocabulary questions are read with. Aliases of one
// entity resolve to one id, so different spellings of the same thing produce
// the same key.
type Lexicon struct {
	Version int
	terms   []term
	names   map[string]source.Named
}

// NewLexicon builds the vocabulary of a catalog.
func NewLexicon(c *source.Catalog) *Lexicon {
	l := &Lexicon{Version: c.LexiconVersion, names: map[string]source.Named{}}
	add := func(list []source.Named, k kind, prefix string) {
		for _, n := range list {
			l.names[prefix+n.ID] = n
			for _, a := range n.Aliases {
				l.terms = append(l.terms, term{a, k, n.ID})
			}
		}
	}
	add(c.Services, kService, "service/")
	add(c.Regions, kRegion, "region/")
	add(c.Docs, kDoc, "doc/")
	sort.SliceStable(l.terms, func(i, j int) bool { return len(l.terms[i].alias) > len(l.terms[j].alias) })
	return l
}

// Service returns the catalog entry of a service id.
func (l *Lexicon) Service(id string) (source.Named, bool) {
	n, ok := l.names["service/"+id]
	return n, ok
}

// Region returns the catalog entry of a region id.
func (l *Lexicon) Region(id string) (source.Named, bool) {
	n, ok := l.names["region/"+id]
	return n, ok
}

// Doc returns the catalog entry of a document id.
func (l *Lexicon) Doc(id string) (source.Named, bool) { n, ok := l.names["doc/"+id]; return n, ok }

type phrase struct {
	text string
	kind kind
}

// Phrases are matched longest first, so "총액" wins over "총".
var phrases = func() []phrase {
	groups := map[kind][]string{
		kEach:        {"각각", "각자", "각기", "마다", "each", "apiece", "respectively"},
		kTogether:    {"합쳐서", "합쳐", "합해서", "통틀어", "도합", "총", "combined", "altogether", "in total", "together"},
		kSum:         {"합계", "총액", "총합", "총비용", "총 비용", "총금액", "총 금액", "전체 비용", "전체 금액", "더하면", "더한", "합산", "total", "sum"},
		kCompare:     {"어느 쪽", "어느쪽", "어느 것", "어느것", "어느 게", "어느게", "어떤 게", "어떤게", "뭐가", "무엇이", "더 비싸", "더 비싼", "더 싸", "더 싼", "더 저렴", "차이", "차액", "비교", "which", "difference", "more expensive", "cheaper", "compare"},
		kMinus:       {"빼면", "뺀", "빼기", "뺐을", "minus", "subtract"},
		kExcludePrev: {"제외", "빼고", "말고", "없이"},
		kExcludeNext: {"except", "excluding", "exclude", "without"},
		kRank:        {"순위", "순서대로", "비싼 순", "비싼순", "rank", "ranking", "order by", "sort"},
		kRankAsc:     {"싼 순", "싼순", "저렴한 순", "저렴한순", "cheapest first", "ascending"},
		kHowMuch:     {"얼마", "비용", "요금", "가격", "금액", "how much", "cost", "price"},
		kDiscount:    {"할인", "discount"},
		kThreshold:   {"이상이면", "이상일 때", "이상일때", "이상인 경우", "이상", "넘으면", "초과하면", "or more", "at least"},
		kBackref:     {"방금", "아까", "직전", "이전 질문", "앞 질문", "위 질문", "그 조건", "같은 조건", "거기서", "거기에", "그거", "previous", "same as before", "that one", "from that", "last one"},
		kTable:       {"표로", "테이블로", "표 형태", "as a table", "in a table"},
	}
	var out []phrase
	for k, list := range groups {
		for _, t := range list {
			out = append(out, phrase{t, k})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i].text) != len(out[j].text) {
			return len(out[i].text) > len(out[j].text)
		}
		return out[i].text < out[j].text
	})
	return out
}()

type unit struct {
	text string
	kind kind
	mul  int64 // minutes per unit for durations
}

var units = func() []unit {
	list := []unit{
		{"개월", kVague, 0}, {"달", kVague, 0}, {"months", kVague, 0}, {"month", kVague, 0}, {"년", kVague, 0}, {"years", kVague, 0}, {"year", kVague, 0},
		{"시간", kDuration, 60}, {"hours", kDuration, 60}, {"hour", kDuration, 60}, {"hrs", kDuration, 60}, {"hr", kDuration, 60}, {"h", kDuration, 60},
		{"분", kDuration, 1}, {"minutes", kDuration, 1}, {"minute", kDuration, 1}, {"mins", kDuration, 1}, {"min", kDuration, 1},
		{"일", kDuration, 1440}, {"days", kDuration, 1440}, {"day", kDuration, 1440},
		{"주일", kDuration, 10080}, {"주", kDuration, 10080}, {"weeks", kDuration, 10080}, {"week", kDuration, 10080},
		{"대", kCount, 0}, {"개", kCount, 0}, {"instances", kCount, 0}, {"instance", kCount, 0}, {"nodes", kCount, 0}, {"node", kCount, 0},
		{"servers", kCount, 0}, {"server", kCount, 0}, {"units", kCount, 0}, {"unit", kCount, 0},
		{"원", kMoney, 0}, {"krw", kMoney, 0}, {"won", kMoney, 0},
		{"%", kPercent, 0}, {"퍼센트", kPercent, 0}, {"프로", kPercent, 0}, {"percent", kPercent, 0},
	}
	sort.SliceStable(list, func(i, j int) bool { return len(list[i].text) > len(list[j].text) })
	return list
}()

var numerals = func() []struct {
	text string
	val  int64
} {
	m := map[string]int64{
		"하나": 1, "둘": 2, "셋": 3, "넷": 4, "한": 1, "두": 2, "세": 3, "네": 4, "다섯": 5, "여섯": 6, "일곱": 7, "여덟": 8, "아홉": 9, "열": 10, "스무": 20,
		"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10, "a single": 1, "single": 1,
	}
	var out []struct {
		text string
		val  int64
	}
	for k, v := range m {
		out = append(out, struct {
			text string
			val  int64
		}{k, v})
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].text) != len(out[j].text) {
			return len(out[i].text) > len(out[j].text)
		}
		return out[i].text < out[j].text
	})
	return out
}()

func isWord(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') }

// bounded reports whether s[i:j] stands as its own word where it is ASCII.
// Hangul attaches particles directly, so only the ASCII edges are checked.
func bounded(s string, i, j int) bool {
	if isWord(s[i]) && i > 0 && isWord(s[i-1]) {
		return false
	}
	if isWord(s[j-1]) && j < len(s) && isWord(s[j]) {
		return false
	}
	return true
}

func skipSpaces(s string, i int) int {
	for i < len(s) && s[i] == ' ' {
		i++
	}
	return i
}

// scanDigits reads "1,234.5" and returns the value in thousandths.
func scanDigits(s string, i int) (milli int64, j int, ok bool) {
	j = i
	var whole int64
	digits := 0
	for j < len(s) {
		c := s[j]
		if c >= '0' && c <= '9' {
			if whole > 1e14 {
				return 0, i, false
			}
			whole = whole*10 + int64(c-'0')
			digits++
			j++
		} else if c == ',' && digits > 0 && j+1 < len(s) && s[j+1] >= '0' && s[j+1] <= '9' {
			j++
		} else {
			break
		}
	}
	if digits == 0 {
		return 0, i, false
	}
	milli = whole * 1000
	if j+1 < len(s) && s[j] == '.' && s[j+1] >= '0' && s[j+1] <= '9' {
		j++
		scale := int64(100)
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			milli += int64(s[j]-'0') * scale
			scale /= 10
			j++
		}
	}
	for _, m := range []struct {
		t string
		v int64
	}{{"백만", 1000000}, {"만", 10000}, {"천", 1000}, {"억", 100000000}} {
		if strings.HasPrefix(s[j:], m.t) {
			milli *= m.v
			j += len(m.t)
			break
		}
	}
	return milli, j, true
}

// scanQuantity reads a number followed by a unit at position i.
func (l *Lexicon) scanQuantity(s string, i int) (token, bool) {
	milli, j, ok := scanDigits(s, i)
	if ok && i > 0 && isWord(s[i-1]) {
		return token{}, false // digits inside an identifier, not a quantity
	}
	if !ok {
		if i > 0 && s[i-1] != ' ' {
			return token{}, false
		}
		for _, n := range numerals {
			if strings.HasPrefix(s[i:], n.text) {
				milli, j, ok = n.val*1000, i+len(n.text), true
				break
			}
		}
		if !ok {
			return token{}, false
		}
		// A numeral word only counts when a unit or an entity follows it.
		k := skipSpaces(s, j)
		if _, _, found := matchUnit(s, k); !found && l.matchTerm(s, k).kind != kService {
			return token{}, false
		}
		if k == j && l.matchTerm(s, k).kind == kService {
			return token{}, false
		}
	}
	k := skipSpaces(s, j)
	u, end, found := matchUnit(s, k)
	if !found {
		// "2 alpha", "one beta": a bare count placed before its entity.
		if m := l.matchTerm(s, k); k > j && m.end > 0 && m.kind == kService && milli%1000 == 0 && milli > 0 {
			return token{kind: kCount, start: i, end: j, val: milli / 1000, next: true}, true
		}
		return token{kind: kNumber, start: i, end: j, val: milli}, true
	}
	t := token{kind: u.kind, start: i, end: end}
	switch u.kind {
	case kDuration:
		minutes := milli * u.mul
		if minutes%1000 != 0 || minutes <= 0 {
			return token{kind: kVague, start: i, end: end}, true
		}
		t.val = minutes / 1000
	case kCount, kMoney, kPercent:
		if milli%1000 != 0 || milli <= 0 {
			return token{kind: kVague, start: i, end: end}, true
		}
		t.val = milli / 1000
	}
	if strings.HasPrefix(s[t.end:], "씩") {
		t.each = true
		t.end += len("씩")
	}
	return t, true
}

func matchUnit(s string, i int) (unit, int, bool) {
	for _, u := range units {
		if strings.HasPrefix(s[i:], u.text) {
			j := i + len(u.text)
			if isWord(u.text[len(u.text)-1]) && j < len(s) && isWord(s[j]) {
				continue
			}
			return u, j, true
		}
	}
	return unit{}, i, false
}

func isIDByte(c byte) bool { return isWord(c) || c == '-' || c == '_' || c == '.' }

// scan tokenizes folded text.
func (l *Lexicon) scan(s string) []token {
	var toks []token
	for i := 0; i < len(s); {
		if s[i] == ' ' {
			i++
			continue
		}
		// Explicit document references: "doc:<id>" and "문서 <id>".
		if ref := docRef(s, i); ref.end > 0 {
			toks = append(toks, ref)
			i = ref.end
			continue
		}
		if matched := l.matchTerm(s, i); matched.end > 0 {
			if matched.kind == kService {
				rest := s[matched.end:]
				before := s[:matched.start]
				matched.from = strings.HasPrefix(rest, "에서") || strings.HasSuffix(before, "from ")
			}
			toks = append(toks, matched)
			i = matched.end
			continue
		}
		if q, ok := l.scanQuantity(s, i); ok {
			toks = append(toks, q)
			i = q.end
			continue
		}
		if strings.HasPrefix(s[i:], "하루") {
			toks = append(toks, token{kind: kDuration, start: i, end: i + len("하루"), val: 1440})
			i += len("하루")
			continue
		}
		if strings.HasPrefix(s[i:], "이틀") {
			toks = append(toks, token{kind: kDuration, start: i, end: i + len("이틀"), val: 2880})
			i += len("이틀")
			continue
		}
		hit := false
		for _, p := range phrases {
			if strings.HasPrefix(s[i:], p.text) && bounded(s, i, i+len(p.text)) {
				toks = append(toks, token{kind: p.kind, start: i, end: i + len(p.text)})
				i += len(p.text)
				hit = true
				break
			}
		}
		if hit {
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	// A "together"/"총" marker directly before a quantity makes that quantity
	// a shared total; anywhere else it asks for a sum.
	for k := range toks {
		if toks[k].kind != kTogether {
			continue
		}
		if k+1 < len(toks) && (toks[k+1].kind == kDuration || toks[k+1].kind == kCount) &&
			strings.TrimSpace(s[toks[k].end:toks[k+1].start]) == "" {
			toks[k+1].collective = true
			continue
		}
		if s[toks[k].start:toks[k].end] != "총" {
			toks[k].kind = kSum
		}
	}
	return toks
}

func docRef(s string, i int) token {
	for _, prefix := range []string{"doc:", "문서 "} {
		if !strings.HasPrefix(s[i:], prefix) {
			continue
		}
		j := i + len(prefix)
		k := j
		for k < len(s) && isIDByte(s[k]) {
			k++
		}
		for k > j && (s[k-1] == '.' || s[k-1] == '-') {
			k--
		}
		if k > j {
			return token{kind: kDoc, start: i, end: k, id: s[j:k]}
		}
	}
	return token{}
}

func (l *Lexicon) matchTerm(s string, i int) token {
	for _, t := range l.terms {
		if strings.HasPrefix(s[i:], t.alias) && bounded(s, i, i+len(t.alias)) {
			return token{kind: t.kind, start: i, end: i + len(t.alias), id: t.id}
		}
	}
	return token{}
}

// onlyJoiners reports whether text between two quantities merely joins them.
func onlyJoiners(gap string) bool {
	gap = strings.TrimSpace(gap)
	for _, j := range []string{"그리고", "이랑", "하고", "and", "와", "과", "랑", "및", ",", "·", "/", " "} {
		gap = strings.ReplaceAll(gap, j, "")
	}
	return gap == ""
}

// Fold exposes the text folding used for scanning.
func Fold(s string) string { return canon.Fold(s) }
