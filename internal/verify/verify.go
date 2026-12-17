// Package verify decides whether a result found by resemblance may actually
// stand in for the computation being asked for. Resemblance only nominates a
// candidate; every condition that changes the answer must match before reuse.
package verify

import (
	"fmt"
	"sort"
	"strings"

	"github.com/snclabs/splice-cache/internal/canon"
)

// Signature is the set of answer-changing conditions read from a text.
type Signature struct {
	Numbers   []string `json:"numbers,omitempty"`
	Aspects   []string `json:"aspects,omitempty"`
	Names     []string `json:"names,omitempty"`
	Times     []string `json:"times,omitempty"`
	Direction []string `json:"direction,omitempty"`
	Negated   bool     `json:"negated,omitempty"`
	// Words is every remaining content word, with particles removed. Two
	// texts whose content words differ are not treated as the same request,
	// whatever their similarity: a word present on one side only may be the
	// subject, the object or a qualifier of the question.
	Words []string `json:"-"`
}

var particles = []string{"에서의", "에서", "으로", "에게", "까지", "부터", "이랑", "하고", "을", "를", "이", "가", "은", "는", "의", "에", "로", "와", "과", "랑", "도", "만"}

// fillers are words that carry no condition of their own.
var fillers = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields("알려줘 알려 알려주세요 주세요 해줘 해주세요 보여줘 찾아줘 설명해줘 좀 것 등 및 그리고 대해 대해서 대한 관해 관한 무엇 뭐 어떤 어느 " +
		"시간 정도 관련 내용 부분 " +
		"please tell show me give find explain describe the a an of in on at to for from by with and or is are was were be it its this that " +
		"what which who how why when where did do does about time") {
		m[w] = true
	}
	return m
}()

func stem(w string) string {
	for _, p := range particles {
		if strings.HasSuffix(w, p) && len(w) >= len(p)+6 {
			return strings.TrimSuffix(w, p)
		}
	}
	return w
}

type cue struct {
	tag   string
	words []string
}

var aspectCues = []cue{
	{"cause", []string{"원인", "까닭", "이유", "왜 ", "때문", "탓", "cause", "why", "reason"}},
	{"effect", []string{"영향", "결과", "피해", "여파", "impact", "effect", "consequence", "affected"}},
	{"action", []string{"조치", "대응", "해결", "대책", "복구", "개선", "fix", "mitigation", "remediation", "action", "resolved"}},
	{"amount", []string{"얼마", "몇 ", "수치", "how much", "how many"}},
	{"time", []string{"언제", "시각", "when", "how long"}},
	{"method", []string{"어떻게", "방법", "how to", "how do"}},
}

var timeCues = []string{
	"지난주", "지난 주", "이번 주", "이번주", "다음 주", "지난달", "지난 달", "이번 달", "이번달", "어제", "오늘", "내일", "작년", "올해", "분기",
	"last week", "this week", "next week", "last month", "this month", "yesterday", "today", "tomorrow", "last year", "this year", "quarter",
}

var directionCues = []cue{
	{"up", []string{"증가", "늘어", "늘었", "올라", "올랐", "상승", "길어", "높아", "느려", "increase", "rise", "rose", "longer", "higher", "slower", "grew"}},
	{"down", []string{"감소", "줄어", "줄었", "내려", "내렸", "하락", "짧아", "낮아", "빨라", "decrease", "drop", "fell", "shorter", "lower", "faster", "shrank"}},
}

var negationCues = []string{"않", "안 ", "못 ", "아닌", "아니", "제외", "빼고", "말고", "없이", " not ", "n't", " no ", "never", "without", "except", "excluding"}

var plainWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields("a an the of in on at to for from by with and or is are was were be been it its this that these those " +
		"what which who how why when where did do does done has have had as about into over under than then so if but not no " +
		"cause reason impact effect consequence fix action last next week month year today yesterday tomorrow please show tell me " +
		"increase decrease longer shorter higher lower slower faster compare summary summarize") {
		m[w] = true
	}
	return m
}()

// Extract reads the signature of a text.
func Extract(text string) Signature {
	s := " " + canon.Fold(text) + " "
	var sig Signature
	for _, c := range aspectCues {
		for _, w := range c.words {
			if strings.Contains(s, w) {
				sig.Aspects = append(sig.Aspects, c.tag)
				break
			}
		}
	}
	for _, c := range directionCues {
		for _, w := range c.words {
			if strings.Contains(s, w) {
				sig.Direction = append(sig.Direction, c.tag)
				break
			}
		}
	}
	for _, w := range timeCues {
		if strings.Contains(s, w) {
			sig.Times = append(sig.Times, strings.ReplaceAll(w, " ", ""))
		}
	}
	for _, w := range negationCues {
		if strings.Contains(s, w) {
			sig.Negated = true
			break
		}
	}
	// Numbers keep the unit glued to them; latin words name systems and metrics.
	seenName := map[string]bool{}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			j := i
			for j < len(s) && s[j] != ' ' && s[j] != ',' || (j < len(s) && s[j] == ',' && j+1 < len(s) && s[j+1] >= '0' && s[j+1] <= '9') {
				j++
			}
			sig.Numbers = append(sig.Numbers, strings.ReplaceAll(strings.TrimRight(s[i:j], "?.!)"), ",", ""))
			i = j
		case c >= 'a' && c <= 'z':
			j := i
			for j < len(s) && ((s[j] >= 'a' && s[j] <= 'z') || (s[j] >= '0' && s[j] <= '9') || s[j] == '-' || s[j] == '_') {
				j++
			}
			if w := s[i:j]; len(w) >= 2 && !plainWords[w] && !seenName[w] {
				seenName[w] = true
				sig.Names = append(sig.Names, w)
			}
			i = j
		default:
			i++
		}
	}
	seenWord := map[string]bool{}
	for _, raw := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == ',' || r == '?' || r == '!' || r == '.' || r == ':' || r == ';' || r == '(' || r == ')' || r == '"' || r == 39
	}) {
		w := stem(raw)
		if w == "" || fillers[w] || fillers[raw] || seenWord[w] || (w[0] >= '0' && w[0] <= '9') {
			continue
		}
		seenWord[w] = true
		sig.Words = append(sig.Words, w)
	}
	sort.Strings(sig.Words)
	sort.Strings(sig.Numbers)
	sort.Strings(sig.Names)
	sort.Strings(sig.Times)
	sort.Strings(sig.Aspects)
	return sig
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Compatible reports whether two signatures describe the same conditions and,
// if not, the first condition that differs.
func Compatible(a, b Signature) (bool, string) {
	switch {
	case !same(a.Numbers, b.Numbers):
		return false, "numbers_differ"
	case a.Negated != b.Negated:
		return false, "negation_differs"
	case !same(a.Aspects, b.Aspects):
		return false, "aspect_differs"
	case !same(a.Names, b.Names):
		return false, "subject_differs"
	case !same(a.Times, b.Times):
		return false, "time_differs"
	case !same(a.Direction, b.Direction):
		return false, "direction_differs"
	case !same(a.Words, b.Words):
		return false, "wording_differs"
	}
	return true, ""
}

// Synonyms maps words an operator declared equivalent onto one spelling, so
// that "접속 대기" and "연결 대기" are read as the same condition. Only
// declared groups are merged; nothing is guessed.
type Synonyms struct {
	to     map[string]string
	digest string
}

// NewSynonyms builds the mapping. The first word of each group is the
// spelling the others are rewritten to. A word may belong to one group only.
func NewSynonyms(groups [][]string) (*Synonyms, error) {
	s := &Synonyms{to: map[string]string{}}
	var all []string
	for i, g := range groups {
		if len(g) < 2 {
			return nil, fmt.Errorf("synonym group %d needs at least two words", i+1)
		}
		head := stem(canon.Fold(g[0]))
		for _, w := range g {
			f := stem(canon.Fold(w))
			if f == "" || strings.ContainsAny(f, " \t") {
				return nil, fmt.Errorf("synonym group %d: %q must be one word", i+1, w)
			}
			if prev, dup := s.to[f]; dup && prev != head {
				return nil, fmt.Errorf("%q appears in two synonym groups", w)
			}
			s.to[f] = head
			all = append(all, f+"="+head)
		}
	}
	sort.Strings(all)
	if len(all) > 0 {
		s.digest = canon.Hex(all)[:12]
	}
	return s, nil
}

// Digest identifies the mapping; it is empty when there is none.
func (s *Synonyms) Digest() string {
	if s == nil {
		return ""
	}
	return s.digest
}

// Rewrite returns the folded text with every declared synonym replaced by
// its group's first word; particles attached to a word are kept.
func (s *Synonyms) Rewrite(text string) string {
	folded := canon.Fold(text)
	if s == nil || len(s.to) == 0 {
		return folded
	}
	words := strings.Split(folded, " ")
	for i, w := range words {
		core := strings.TrimRight(w, "?!.,:;)\"'")
		tail := w[len(core):]
		if to, ok := s.to[core]; ok {
			words[i] = to + tail
			continue
		}
		st := stem(core)
		if to, ok := s.to[st]; ok {
			words[i] = to + core[len(st):] + tail
		}
	}
	return strings.Join(words, " ")
}
