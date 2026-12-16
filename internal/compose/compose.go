// Package compose combines node results into what the current question asked
// for. Totals, differences and rankings are always produced for this request;
// they are derived from independent results, never read back as one.
package compose

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/graph"
)

func invalidf(format string, a ...any) error { return fmt.Errorf("compose: "+format, a...) }

func moneyDeps(deps []*graph.Value) (string, error) {
	cur := ""
	for _, d := range deps {
		if d.Kind != graph.KindMoney {
			return "", invalidf("expected an amount, got %s", d.Kind)
		}
		if cur == "" {
			cur = d.Currency
		} else if cur != d.Currency {
			return "", invalidf("cannot combine %s with %s", cur, d.Currency)
		}
	}
	return cur, nil
}

func addChecked(a, b int64) (int64, error) {
	c := a + b
	if (c > a) != (b > 0) && b != 0 {
		return 0, invalidf("amount overflow")
	}
	return c, nil
}

func leafItems(deps []*graph.Value) []graph.Value {
	items := make([]graph.Value, len(deps))
	for i, d := range deps {
		items[i] = graph.Value{Kind: d.Kind, Label: d.Label, Amount: d.Amount, Currency: d.Currency, Fields: d.Fields}
	}
	return items
}

// Apply evaluates one aggregate node over the results of its dependencies.
func Apply(n *graph.Node, deps []*graph.Value) (graph.Value, error) {
	switch n.Op {
	case "sum", "each_and_total", "each", "rank":
		cur, err := moneyDeps(deps)
		if err != nil {
			return graph.Value{}, err
		}
		var total int64
		for _, d := range deps {
			if total, err = addChecked(total, d.Amount); err != nil {
				return graph.Value{}, err
			}
		}
		v := graph.Value{Label: n.Label, Currency: cur, Items: leafItems(deps)}
		switch n.Op {
		case "sum":
			v.Kind, v.Amount = graph.KindMoney, total
		case "each_and_total":
			v.Kind, v.Amount = graph.KindList, total
		case "each":
			v.Kind = graph.KindList
		case "rank":
			v.Kind = graph.KindList
			asc := n.Str("order") == "asc"
			sort.SliceStable(v.Items, func(i, j int) bool {
				if v.Items[i].Amount != v.Items[j].Amount {
					return (v.Items[i].Amount < v.Items[j].Amount) == asc
				}
				return v.Items[i].Label < v.Items[j].Label
			})
			v.Fields = map[string]any{"order": map[bool]string{true: "asc", false: "desc"}[asc]}
		}
		return v, nil
	case "higher_and_delta":
		cur, err := moneyDeps(deps)
		if err != nil {
			return graph.Value{}, err
		}
		hi, lo := deps[0], deps[1]
		if lo.Amount > hi.Amount {
			hi, lo = lo, hi
		}
		return graph.Value{Kind: graph.KindCompare, Label: hi.Label, Amount: hi.Amount - lo.Amount, Currency: cur, Items: leafItems(deps),
			Fields: map[string]any{"higher": hi.Label, "lower": lo.Label, "equal": hi.Amount == lo.Amount}}, nil
	case "subtract":
		cur, err := moneyDeps(deps)
		if err != nil {
			return graph.Value{}, err
		}
		return graph.Value{Kind: graph.KindMoney, Label: n.Label, Amount: deps[0].Amount - deps[1].Amount, Currency: cur, Items: leafItems(deps),
			Fields: map[string]any{"minuend": deps[0].Label, "subtrahend": deps[1].Label}}, nil
	case "threshold_discount":
		if _, err := moneyDeps(deps); err != nil {
			return graph.Value{}, err
		}
		before, threshold, rate := deps[0].Amount, n.Int("threshold"), n.Int("rate_pct")
		if rate < 0 || rate >= 100 || threshold < 0 {
			return graph.Value{}, invalidf("discount rule out of range")
		}
		after, applied := before, before >= threshold
		if applied {
			after = before - (before*rate+50)/100
		}
		return graph.Value{Kind: graph.KindMoney, Label: n.Label, Amount: after, Currency: deps[0].Currency, Items: deps[0].Items,
			Fields: map[string]any{"before": before, "applied": applied, "threshold": threshold, "rate_pct": rate}}, nil
	case "evidence_compare":
		v := graph.Value{Kind: graph.KindCompare, Label: n.Label, Fields: map[string]any{"topic": n.Str("topic"), "mode": n.Str("mode")}}
		for _, d := range deps {
			if d.Kind != graph.KindEvidence {
				return graph.Value{}, invalidf("expected evidence, got %s", d.Kind)
			}
			v.Items = append(v.Items, *d)
		}
		return v, nil
	}
	return graph.Value{}, invalidf("no aggregate named %q", n.Op)
}

// Money formats an amount with digit grouping.
func Money(amount int64, currency, lang string) string {
	s := strconv.FormatInt(amount, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	out := b.String()
	if neg {
		out = "-" + out
	}
	if lang == "ko" && currency == "KRW" {
		return out + "원"
	}
	return currency + " " + out
}

// Duration formats minutes.
func Duration(minutes int64, lang string) string {
	h, m := minutes/60, minutes%60
	if lang == "ko" {
		switch {
		case m == 0:
			return fmt.Sprintf("%d시간", h)
		case h == 0:
			return fmt.Sprintf("%d분", m)
		}
		return fmt.Sprintf("%d시간 %d분", h, m)
	}
	switch {
	case m == 0:
		return fmt.Sprintf("%d h", h)
	case h == 0:
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", h, m)
}

// Names resolves display details that depend on the catalog.
type Names struct {
	// Reading returns the Korean reading of a label, used to pick particles.
	Reading func(label string) string
	// Region returns the display name of a region id in a language.
	Region func(id, lang string) string
}

func particle(label string, names Names, withFinal, without string) string {
	reading := label
	if names.Reading != nil {
		if ko := names.Reading(label); ko != "" {
			reading = ko
		}
	}
	if final, known := canon.HasFinalConsonant(reading); known && final {
		return label + withFinal
	}
	return label + without
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func num(m map[string]any, k string) int64 {
	switch x := m[k].(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case int:
		return int64(x)
	}
	return 0
}
func flag(m map[string]any, k string) bool { b, _ := m[k].(bool); return b }

func itemsData(items []graph.Value) []map[string]any {
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i] = map[string]any{"label": it.Label, "amount": it.Amount}
	}
	return out
}

func listText(items []graph.Value, lang string) string {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = it.Label + " " + Money(it.Amount, it.Currency, lang)
	}
	return strings.Join(parts, ", ")
}

func table(items []graph.Value, total *int64, currency, lang string) string {
	head, totalLabel := "| Item | Amount |", "Total"
	if lang == "ko" {
		head, totalLabel = "| 항목 | 금액 |", "합계"
	}
	var b strings.Builder
	b.WriteString(head + "\n|---|---:|\n")
	for _, it := range items {
		fmt.Fprintf(&b, "| %s | %s |\n", it.Label, Money(it.Amount, it.Currency, lang))
	}
	if total != nil {
		fmt.Fprintf(&b, "| **%s** | **%s** |\n", totalLabel, Money(*total, currency, lang))
	}
	return strings.TrimRight(b.String(), "\n")
}

// Render writes the answer for the output node in the language of the question.
func Render(out *graph.Node, v *graph.Value, lang, format string, names Names) (string, map[string]any) {
	ko := lang == "ko"
	data := map[string]any{}
	if v.Currency != "" {
		data["currency"] = v.Currency
	}
	switch out.Op {
	case "service_cost":
		data["amount"], data["label"] = v.Amount, v.Label
		region, count, minutes := str(v.Fields, "region"), num(v.Fields, "count"), num(v.Fields, "minutes")
		if names.Region != nil {
			region = names.Region(region, lang)
		}
		if ko {
			return fmt.Sprintf("%s에서 %s %d대를 %s 사용하면 %s입니다.", region, v.Label, count, Duration(minutes, lang), Money(v.Amount, v.Currency, lang)), data
		}
		return fmt.Sprintf("%d × %s in %s for %s costs %s.", count, v.Label, region, Duration(minutes, lang), Money(v.Amount, v.Currency, lang)), data
	case "sum":
		data["total"], data["items"] = v.Amount, itemsData(v.Items)
		if format == "table" {
			return table(v.Items, &v.Amount, v.Currency, lang), data
		}
		if ko {
			return fmt.Sprintf("합계는 %s입니다.", Money(v.Amount, v.Currency, lang)), data
		}
		return fmt.Sprintf("The total is %s.", Money(v.Amount, v.Currency, lang)), data
	case "each_and_total":
		data["total"], data["items"] = v.Amount, itemsData(v.Items)
		if format == "table" {
			return table(v.Items, &v.Amount, v.Currency, lang), data
		}
		if ko {
			return fmt.Sprintf("%s이며 합계는 %s입니다.", listText(v.Items, lang), Money(v.Amount, v.Currency, lang)), data
		}
		return fmt.Sprintf("%s; the total is %s.", listText(v.Items, lang), Money(v.Amount, v.Currency, lang)), data
	case "each":
		data["items"] = itemsData(v.Items)
		if format == "table" {
			return table(v.Items, nil, v.Currency, lang), data
		}
		if ko {
			return listText(v.Items, lang) + "입니다.", data
		}
		return listText(v.Items, lang) + ".", data
	case "rank":
		ranking := make([]map[string]any, len(v.Items))
		parts := make([]string, len(v.Items))
		for i, it := range v.Items {
			ranking[i] = map[string]any{"rank": i + 1, "label": it.Label, "amount": it.Amount}
			if ko {
				parts[i] = fmt.Sprintf("%d위 %s %s", i+1, it.Label, Money(it.Amount, it.Currency, lang))
			} else {
				parts[i] = fmt.Sprintf("%d. %s %s", i+1, it.Label, Money(it.Amount, it.Currency, lang))
			}
		}
		data["ranking"], data["order"] = ranking, str(v.Fields, "order")
		if format == "table" {
			return table(v.Items, nil, v.Currency, lang), data
		}
		if ko {
			return strings.Join(parts, ", ") + "입니다.", data
		}
		return strings.Join(parts, ", ") + ".", data
	case "higher_and_delta":
		hi, lo := str(v.Fields, "higher"), str(v.Fields, "lower")
		data["difference"], data["higher"], data["lower"] = v.Amount, hi, lo
		if flag(v.Fields, "equal") {
			data["equal"] = true
			delete(data, "higher")
			delete(data, "lower")
			a, b := v.Items[0].Label, v.Items[1].Label
			if ko {
				return fmt.Sprintf("%s %s의 비용이 %s으로 같습니다.", particle(a, names, "과", "와"), b, Money(v.Items[0].Amount, v.Currency, lang)), data
			}
			return fmt.Sprintf("%s and %s cost the same: %s.", a, b, Money(v.Items[0].Amount, v.Currency, lang)), data
		}
		if ko {
			return fmt.Sprintf("%s %s보다 %s 더 비쌉니다.", particle(hi, names, "이", "가"), lo, Money(v.Amount, v.Currency, lang)), data
		}
		return fmt.Sprintf("%s costs %s more than %s.", hi, Money(v.Amount, v.Currency, lang), lo), data
	case "subtract":
		a, b := str(v.Fields, "minuend"), str(v.Fields, "subtrahend")
		data["difference"], data["minuend"], data["subtrahend"] = v.Amount, a, b
		if ko {
			return fmt.Sprintf("%s에서 %s 빼면 %s입니다.", a, particle(b, names, "을", "를"), Money(v.Amount, v.Currency, lang)), data
		}
		return fmt.Sprintf("%s minus %s is %s.", a, b, Money(v.Amount, v.Currency, lang)), data
	case "threshold_discount":
		before, applied := num(v.Fields, "before"), flag(v.Fields, "applied")
		threshold, rate := num(v.Fields, "threshold"), num(v.Fields, "rate_pct")
		data["total"], data["total_before"], data["discount_applied"] = v.Amount, before, applied
		data["threshold"], data["rate_pct"], data["items"] = threshold, rate, itemsData(v.Items)
		if ko {
			if applied {
				return fmt.Sprintf("합계 %s에 %d%% 할인이 적용되어 %s입니다.", Money(before, v.Currency, lang), rate, Money(v.Amount, v.Currency, lang)), data
			}
			return fmt.Sprintf("합계는 %s입니다. %s 미만이라 할인은 적용되지 않습니다.", Money(v.Amount, v.Currency, lang), Money(threshold, v.Currency, lang)), data
		}
		if applied {
			return fmt.Sprintf("The total of %s gets a %d%% discount: %s.", Money(before, v.Currency, lang), rate, Money(v.Amount, v.Currency, lang)), data
		}
		return fmt.Sprintf("The total is %s. It is below %s, so no discount applies.", Money(v.Amount, v.Currency, lang), Money(threshold, v.Currency, lang)), data
	case "evidence_compare", "doc_evidence":
		items := v.Items
		if out.Op == "doc_evidence" {
			items = []graph.Value{*v}
		}
		docs := make([]map[string]any, len(items))
		var b strings.Builder
		for i, it := range items {
			quotes := make([]map[string]any, len(it.Quotes))
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(it.Label + ":")
			if len(it.Quotes) == 0 {
				if ko {
					b.WriteString(" 관련 근거를 찾지 못했습니다.")
				} else {
					b.WriteString(" no supporting passage found.")
				}
			}
			var doc string
			var rev int64
			for j, q := range it.Quotes {
				quotes[j] = map[string]any{"index": q.Index, "text": q.Text}
				doc, rev = q.Doc, q.Rev
				fmt.Fprintf(&b, " \"%s\" [%s#%d]", q.Text, q.Doc, q.Index)
			}
			docs[i] = map[string]any{"label": it.Label, "doc": doc, "rev": rev, "quotes": quotes}
			if doc == "" {
				docs[i]["doc"] = str(it.Fields, "doc")
				docs[i]["rev"] = num(it.Fields, "rev")
			}
		}
		data["documents"] = docs
		if t := str(v.Fields, "topic"); t != "" {
			data["topic"] = t
		}
		return b.String(), data
	case "llm_answer", "synthesize":
		data["text"] = v.Text
		return v.Text, data
	}
	return v.Text, data
}
