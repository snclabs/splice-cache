package verify

import "testing"

func TestSynonymsRewrite(t *testing.T) {
	s, err := NewSynonyms([][]string{{"연결", "접속", "Connection"}, {"길어진", "늘어난"}})
	if err != nil {
		t.Fatal(err)
	}
	got := s.Rewrite("Alpha 접속 대기가 늘어난 원인을 알려줘")
	if got != "alpha 연결 대기가 길어진 원인을 알려줘" {
		t.Errorf("rewrite: %q", got)
	}
	if s.Rewrite("connection 대기?") != "연결 대기?" {
		t.Errorf("rewrite keeps punctuation: %q", s.Rewrite("connection 대기?"))
	}
	ok, why := Compatible(Extract(s.Rewrite("접속 대기가 늘어난 원인")), Extract(s.Rewrite("연결 대기가 길어진 원인")))
	if !ok {
		t.Errorf("declared equivalents still differ: %s", why)
	}
	if ok, _ := Compatible(Extract("접속 대기가 늘어난 원인"), Extract("연결 대기가 길어진 원인")); ok {
		t.Error("without synonyms the two wordings must not match")
	}
	if _, err := NewSynonyms([][]string{{"a", "b"}, {"b", "c"}}); err == nil {
		t.Error("a word in two groups was accepted")
	}
	if _, err := NewSynonyms([][]string{{"only"}}); err == nil {
		t.Error("a group of one was accepted")
	}
	empty, _ := NewSynonyms(nil)
	if empty.Digest() != "" || s.Digest() == "" {
		t.Error("digest")
	}
	var none *Synonyms
	if none.Rewrite("ABC 연결") != "abc 연결" {
		t.Error("a nil set must only fold")
	}
}

func TestSignatureConditions(t *testing.T) {
	cases := []struct {
		a, b string
		same bool
		why  string
	}{
		{"지난주 Alpha 오류의 원인", "지난주 Alpha 오류의 원인", true, ""},
		{"지난주 Alpha 오류의 원인", "지난주 Alpha 오류의 영향", false, "aspect_differs"},
		{"지난주 Alpha 오류의 원인", "이번 주 Alpha 오류의 원인", false, "time_differs"},
		{"Alpha 응답이 100ms 늦어진 원인", "Alpha 응답이 200ms 늦어진 원인", false, "numbers_differ"},
		{"Alpha 오류가 발생한 원인", "Alpha 오류가 발생하지 않은 원인", false, "negation_differs"},
		{"Alpha 오류의 원인", "Beta 오류의 원인", false, "subject_differs"},
		{"주문 서비스 응답이 느려진 원인", "결제 서비스 응답이 느려진 원인", false, "wording_differs"},
		{"대기 시간이 늘어난 원인", "대기 시간이 줄어든 원인", false, "direction_differs"},
	}
	for _, c := range cases {
		ok, why := Compatible(Extract(c.a), Extract(c.b))
		if ok != c.same || (!ok && why != c.why) {
			t.Errorf("%q vs %q: %v %s, want %v %s", c.a, c.b, ok, why, c.same, c.why)
		}
	}
}
