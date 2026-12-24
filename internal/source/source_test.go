package source

import "testing"

func TestDigestFollowsContentNotFormatting(t *testing.T) {
	a, err := NewRow("price/seoul/alpha", 1, []byte(`{"unit_price":120,"currency":"KRW","billing_minutes":60}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewRow("price/seoul/alpha", 7, []byte(`{ "billing_minutes": 60, "currency": "KRW", "unit_price": 120 }`))
	if a.Digest() == "" || a.Digest() != b.Digest() {
		t.Fatalf("same content, different digests: %q %q", a.Digest(), b.Digest())
	}
	c, _ := NewRow("price/seoul/alpha", 1, []byte(`{"unit_price":121,"currency":"KRW","billing_minutes":60}`))
	if c.Digest() == a.Digest() {
		t.Fatal("a changed price kept its digest")
	}
	// A missing billing period decodes to the default of one minute.
	d, _ := NewRow("price/seoul/alpha", 1, []byte(`{"unit_price":120,"currency":"KRW"}`))
	e, _ := NewRow("price/seoul/alpha", 1, []byte(`{"unit_price":120,"currency":"KRW","billing_minutes":1}`))
	if d.Digest() != e.Digest() {
		t.Fatal("defaults that decode to the same value must not count as a change")
	}
	if !a.SameContent(a.ID, []byte(`{"currency":"KRW","unit_price":120,"billing_minutes":60}`)) {
		t.Fatal("SameContent missed identical content")
	}
	if a.SameContent(a.ID, []byte(`{"currency":"KRW","unit_price":99,"billing_minutes":60}`)) {
		t.Fatal("SameContent accepted different content")
	}
	var nilRow *Row
	if nilRow.SameContent(a.ID, nil) {
		t.Fatal("a missing row is never the same content")
	}
}

func TestChangedRows(t *testing.T) {
	prev := Demo()
	next := Demo()
	if got := ChangedRows(prev, next); len(got) != 0 {
		t.Fatalf("identical catalogs reported changes: %v", got)
	}
	var priceID, docID string
	for id := range next.Rows {
		if priceID == "" && next.Rows[id].Price() != nil {
			priceID = id
		}
		if docID == "" && next.Rows[id].Doc() != nil {
			docID = id
		}
	}
	changed, _ := NewRow(priceID, 1, []byte(`{"unit_price":1,"currency":"KRW","billing_minutes":1}`))
	next.Rows[priceID] = changed
	delete(next.Rows, docID)
	got := ChangedRows(prev, next)
	if len(got) != 2 {
		t.Fatalf("want the edited and the removed row, got %v", got)
	}
}
