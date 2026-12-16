package planner

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/snclabs/splice-cache/internal/graph"
	"github.com/snclabs/splice-cache/internal/source"
)

func newParser() *Parser {
	return &Parser{Lex: NewLexicon(source.Demo()), Limits: graph.Limits{MaxNodes: 32, MaxDepth: 4}}
}

// shape renders a plan as "leaf,leaf,...|output-op(args)" for compact assertions.
func shape(p *graph.Plan) string {
	var leaves []string
	for _, n := range p.Nodes {
		if n.Op == "service_cost" {
			leaves = append(leaves, fmt.Sprintf("%s@%s x%d %dm", n.Str("service"), n.Str("region"), n.Int("count"), n.Int("minutes")))
		}
	}
	out := p.Find(p.Output)
	tail := out.Op
	if out.Op == "threshold_discount" {
		tail = fmt.Sprintf("discount(%d,%d%%)", out.Int("threshold"), out.Int("rate_pct"))
	}
	if out.Op != "subtract" && out.Op != "each_and_total" && out.Op != "each" {
		sort.Strings(leaves)
	}
	return strings.Join(leaves, ", ") + " | " + tail
}

func TestScenarioPlans(t *testing.T) {
	cases := []struct{ q, want string }{
		{"서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 각각 얼마고 합계는?", "alpha@seoul x1 6000m, beta@seoul x1 6000m | each_and_total"},
		{"서울 기준 감마랑 알파를 한 대씩 100시간 돌리면 어느 쪽이 얼마나 비싸?", "alpha@seoul x1 6000m, gamma@seoul x1 6000m | higher_and_delta"},
		{"서울에서 Beta 한 대와 Gamma 한 대를 각각 100시간 쓴 총액은?", "beta@seoul x1 6000m, gamma@seoul x1 6000m | sum"},
		{"서울에서 Beta 한 대는 100시간, Alpha 한 대는 150시간 쓴 합계는?", "alpha@seoul x1 9000m, beta@seoul x1 6000m | sum"},
		{"서울에서 Alpha 한 대를 100시간 쓰면 얼마야?", "alpha@seoul x1 6000m | service_cost"},
		{"서울에서 알파 1대를 6,000분 쓰면 얼마야?", "alpha@seoul x1 6000m | service_cost"},
		{"서울에서 Beta에서 Alpha를 뺀 금액은? 둘 다 한 대씩 100시간", "beta@seoul x1 6000m, alpha@seoul x1 6000m | subtract"},
		{"서울에서 Alpha에서 Beta를 빼면 얼마야? 각각 한 대 100시간", "alpha@seoul x1 6000m, beta@seoul x1 6000m | subtract"},
		{"서울에서 Alpha, Beta, Gamma를 한 대씩 100시간 쓰는데 Beta는 제외하고 합계는?", "alpha@seoul x1 6000m, gamma@seoul x1 6000m | sum"},
		{"Alpha는 서울, Beta는 도쿄에서 한 대씩 100시간 쓰면 합계는?", "alpha@seoul x1 6000m, beta@tokyo x1 6000m | sum"},
		{"서울에서 Alpha와 Beta를 각각 한 대, 두 대씩 100시간 쓰면 합계는?", "alpha@seoul x1 6000m, beta@seoul x2 6000m | sum"},
		{"서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 합계는? 합계 30,000원 이상이면 10% 할인 적용", "alpha@seoul x1 6000m, beta@seoul x1 6000m | discount(30000,10%)"},
		{"서울에서 Alpha, Beta, Gamma 한 대씩 100시간 비싼 순으로 순위 알려줘", "alpha@seoul x1 6000m, beta@seoul x1 6000m, gamma@seoul x1 6000m | rank"},
		{"How much is one Alpha and one Beta in Seoul for 100 hours each, and the total?", "alpha@seoul x1 6000m, beta@seoul x1 6000m | each_and_total"},
		{"In Seoul, which is more expensive: 2 Gamma instances or 3 Alpha instances for 90 minutes?", "alpha@seoul x3 90m, gamma@seoul x2 90m | higher_and_delta"},
		{"100시간 동안 서울에서 Alpha, 150시간 동안 Beta를 한 대씩 쓰면 합계는?", "alpha@seoul x1 6000m, beta@seoul x1 9000m | sum"},
		{"서울에서 Alpha를 이틀 쓰면 얼마야?", "alpha@seoul x1 2880m | service_cost"},
	}
	p := newParser()
	for _, c := range cases {
		r, err := p.Parse(c.q, nil)
		if err != nil {
			t.Errorf("%s\n  error: %v", c.q, err)
			continue
		}
		if r.Clarify != nil {
			t.Errorf("%s\n  unexpected clarification: %s", c.q, r.Clarify.Code)
			continue
		}
		if got := shape(r.Plan); got != c.want {
			t.Errorf("%s\n  got  %s\n  want %s", c.q, got, c.want)
		}
	}
}

func TestClarifications(t *testing.T) {
	cases := []struct{ q, code string }{
		{"서울에서 Alpha와 Beta를 한 대씩 합쳐서 100시간 쓰면 합계는?", "SHARED_QUANTITY"},
		{"서울에서 Alpha와 Beta를 총 100시간 쓰면 얼마야?", "SHARED_QUANTITY"},
		{"Alpha 한 대를 100시간 쓰면 얼마야?", "MISSING_REGION"},
		{"서울에서 Alpha 한 대 쓰면 얼마야?", "MISSING_DURATION"},
		{"서울에서 Alpha 한 대를 한 달 쓰면 얼마야?", "UNFIXED_DURATION"},
		{"방금 것에서 Beta만 빼고", "NO_PRIOR_CONTEXT"},
		{"서울에서 Alpha와 Beta와 Gamma를 한 대, 두 대씩 100시간", "QUANTITY_COUNT_MISMATCH"},
		{"서울에서 Alpha 한 대 100시간 합계에 할인 적용해줘", "INCOMPLETE_DISCOUNT"},
	}
	p := newParser()
	for _, c := range cases {
		r, err := p.Parse(c.q, nil)
		if err != nil {
			t.Errorf("%s: error %v", c.q, err)
			continue
		}
		if r.Clarify == nil {
			t.Errorf("%s: expected %s, got plan %s", c.q, c.code, shape(r.Plan))
			continue
		}
		if r.Clarify.Code != c.code {
			t.Errorf("%s: got %s, want %s", c.q, r.Clarify.Code, c.code)
		}
	}
}

func TestSingleEntityTotalIsNotShared(t *testing.T) {
	r, err := newParser().Parse("서울에서 Alpha 한 대를 총 100시간 쓰면 얼마야?", nil)
	if err != nil || r.Clarify != nil {
		t.Fatalf("err=%v clarify=%v", err, r.Clarify)
	}
	if got := shape(r.Plan); got != "alpha@seoul x1 6000m | service_cost" {
		t.Fatal(got)
	}
}

func TestFollowUps(t *testing.T) {
	p := newParser()
	first, err := p.Parse("서울에서 Alpha와 Beta를 한 대씩 각각 100시간 쓰면 합계는?", nil)
	if err != nil || first.Plan == nil {
		t.Fatal(err)
	}
	cases := []struct{ q, want string }{
		{"방금 것에서 Beta만 빼고", "alpha@seoul x1 6000m | service_cost"},
		{"방금 것에 Gamma도 추가해줘", "alpha@seoul x1 6000m, beta@seoul x1 6000m, gamma@seoul x1 6000m | sum"},
		{"그럼 150시간이면?", "alpha@seoul x1 9000m, beta@seoul x1 9000m | sum"},
		{"같은 조건으로 도쿄 기준이면?", "alpha@tokyo x1 6000m, beta@tokyo x1 6000m | sum"},
		{"아까 거에서 Alpha만 두 대로", "alpha@seoul x2 6000m, beta@seoul x1 6000m | sum"},
	}
	for _, c := range cases {
		r, err := p.Parse(c.q, first.State)
		if err != nil {
			t.Errorf("%s: %v", c.q, err)
			continue
		}
		if r.Clarify != nil {
			t.Errorf("%s: clarification %s", c.q, r.Clarify.Code)
			continue
		}
		if !r.FollowUp {
			t.Errorf("%s: not marked as follow-up", c.q)
		}
		if got := shape(r.Plan); got != c.want {
			t.Errorf("%s\n  got  %s\n  want %s", c.q, got, c.want)
		}
	}
}

func TestOutsideTheRules(t *testing.T) {
	p := newParser()
	for _, q := range []string{"오늘 날씨 어때?", "What is the capital of France?"} {
		if _, err := p.Parse(q, nil); err != ErrNotApplicable {
			t.Errorf("%s: want ErrNotApplicable, got %v", q, err)
		}
	}
}

func TestDocPlan(t *testing.T) {
	r, err := newParser().Parse("운영 노트 1과 운영 노트 2에서 지연의 원인을 비교해줘", nil)
	if err != nil || r.Plan == nil {
		t.Fatalf("err=%v", err)
	}
	if len(r.Plan.Nodes) != 3 || r.Plan.Find(r.Plan.Output).Op != "evidence_compare" {
		t.Fatalf("unexpected plan: %+v", r.Plan)
	}
	if topic := r.Plan.Nodes[0].Str("topic"); topic != "지연의 원인을" {
		t.Fatalf("topic=%q", topic)
	}
}
