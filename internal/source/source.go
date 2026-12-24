// Package source models the versioned inputs a computation reads: price rows,
// documents and anything else whose change must invalidate what was derived
// from it. Every row has its own revision so a change invalidates only what
// actually read that row.
package source

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/snclabs/splice-cache/internal/canon"
	"github.com/snclabs/splice-cache/internal/yamlite"
)

//go:embed demo_catalog.yaml
var demoYAML []byte

// Named is a catalog entity that questions refer to by alias.
type Named struct {
	ID      string
	Name    string
	NameKo  string
	Aliases []string
}

// Price is the payload of a price row.
type Price struct {
	UnitPrice      int64  `json:"unit_price"`
	Currency       string `json:"currency"`
	BillingMinutes int64  `json:"billing_minutes"`
}

// Doc is the payload of a document row.
type Doc struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

// Row is one versioned source.
type Row struct {
	ID   string          `json:"id"`
	Rev  int64           `json:"rev"`
	Data json.RawMessage `json:"data"`

	price  *Price
	doc    *Doc
	digest string
}

// NewRow builds a row and decodes its payload once.
func NewRow(id string, rev int64, data []byte) (*Row, error) {
	r := &Row{ID: id, Rev: rev, Data: append(json.RawMessage(nil), data...)}
	switch {
	case strings.HasPrefix(id, "price/"):
		var p Price
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("source %s: %w", id, err)
		}
		if p.UnitPrice < 0 || p.Currency == "" {
			return nil, fmt.Errorf("source %s: unit_price must be non-negative and currency set", id)
		}
		if p.BillingMinutes <= 0 {
			p.BillingMinutes = 1
		}
		r.price = &p
	case strings.HasPrefix(id, "doc/"):
		var d Doc
		if err := json.Unmarshal(data, &d); err != nil {
			return nil, fmt.Errorf("source %s: %w", id, err)
		}
		if strings.TrimSpace(d.Text) == "" {
			return nil, fmt.Errorf("source %s: text is empty", id)
		}
		r.doc = &d
	default:
		return nil, fmt.Errorf("source %s: unknown kind (expected price/... or doc/...)", id)
	}
	r.digest = r.contentDigest()
	return r, nil
}

// contentDigest fingerprints what the row says, not how it was written: the
// decoded payload is hashed, so formatting, key order and defaults that
// decode to the same values give the same digest.
func (r *Row) contentDigest() string {
	switch {
	case r.price != nil:
		return canon.Hex([]any{"price", r.price.UnitPrice, r.price.Currency, r.price.BillingMinutes})[:32]
	case r.doc != nil:
		return canon.Hex([]any{"doc", r.doc.Title, r.doc.Text})[:32]
	}
	return ""
}

// Digest is the content fingerprint of the row. Two rows with the same
// digest hold the same data; a row whose digest changed holds different data
// even if its revision number did not move.
func (r *Row) Digest() string { return r.digest }

// SameContent reports whether data decodes to the same content as the row.
// It is how a write of unchanged data is told apart from a real change.
func (r *Row) SameContent(id string, data []byte) bool {
	if r == nil {
		return false
	}
	other, err := NewRow(id, r.Rev, data)
	return err == nil && other.digest == r.digest
}

// Price returns the price payload, or nil for other kinds.
func (r *Row) Price() *Price { return r.price }

// Doc returns the document payload, or nil for other kinds.
func (r *Row) Doc() *Doc { return r.doc }

// PriceID names the price row of a service in a region.
func PriceID(region, service string) string { return "price/" + region + "/" + service }

// DocID names a document row.
func DocID(id string) string { return "doc/" + id }

// Catalog is the base data set: the vocabulary questions are read with and
// revision 1 of every source. Later revisions live in the store.
type Catalog struct {
	Version        int
	LexiconVersion int
	Currency       string
	Services       []Named
	Regions        []Named
	Docs           []Named
	Rows           map[string]*Row
}

// Demo returns the built-in demonstration catalog.
func Demo() *Catalog {
	c, err := Parse(demoYAML)
	if err != nil {
		panic("built-in catalog: " + err.Error())
	}
	return c
}

// Load reads a catalog file.
func Load(path string) (*Catalog, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func asList(v any) []any { l, _ := v.([]any); return l }
func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
func asStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return fmt.Sprint(x)
	}
	return ""
}
func asInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case float64:
		if x == float64(int64(x)) {
			return int64(x), true
		}
	}
	return 0, false
}

func named(v any, what string) (Named, error) {
	m := asMap(v)
	n := Named{ID: canon.Fold(asStr(m["id"])), Name: asStr(m["name"]), NameKo: asStr(m["name_ko"])}
	if n.ID == "" {
		return n, fmt.Errorf("%s without id", what)
	}
	if strings.ContainsAny(n.ID, " /") {
		return n, fmt.Errorf("%s id %q must not contain spaces or slashes", what, n.ID)
	}
	if n.Name == "" {
		n.Name = asStr(m["title"])
	}
	if n.Name == "" {
		n.Name = n.ID
	}
	seen := map[string]bool{}
	for _, a := range append(asList(m["aliases"]), n.ID, n.Name, n.NameKo) {
		f := canon.Fold(asStr(a))
		if f != "" && !seen[f] {
			seen[f] = true
			n.Aliases = append(n.Aliases, f)
		}
	}
	return n, nil
}

// Parse decodes a catalog document.
func Parse(raw []byte) (*Catalog, error) {
	v, err := yamlite.Parse(raw)
	if err != nil {
		return nil, err
	}
	m := asMap(v)
	c := &Catalog{Version: 1, LexiconVersion: 1, Currency: "KRW", Rows: map[string]*Row{}}
	if n, ok := asInt(m["version"]); ok {
		c.Version = int(n)
	}
	if n, ok := asInt(m["lexicon_version"]); ok {
		c.LexiconVersion = int(n)
	}
	if s := asStr(m["currency"]); s != "" {
		c.Currency = strings.ToUpper(s)
	}
	for _, r := range asList(m["regions"]) {
		n, err := named(r, "region")
		if err != nil {
			return nil, err
		}
		c.Regions = append(c.Regions, n)
	}
	for _, s := range asList(m["services"]) {
		n, err := named(s, "service")
		if err != nil {
			return nil, err
		}
		c.Services = append(c.Services, n)
	}
	for _, p := range asList(m["prices"]) {
		pm := asMap(p)
		region, service := canon.Fold(asStr(pm["region"])), canon.Fold(asStr(pm["service"]))
		if c.Region(region) == nil || c.Service(service) == nil {
			return nil, fmt.Errorf("price row refers to unknown region %q or service %q", region, service)
		}
		unit, ok := asInt(pm["unit_price"])
		if !ok {
			return nil, fmt.Errorf("price %s/%s: unit_price must be a whole number of the smallest currency unit", region, service)
		}
		bill, _ := asInt(pm["billing_minutes"])
		cur := asStr(pm["currency"])
		if cur == "" {
			cur = c.Currency
		}
		data, _ := json.Marshal(Price{UnitPrice: unit, Currency: strings.ToUpper(cur), BillingMinutes: bill})
		row, err := NewRow(PriceID(region, service), 1, data)
		if err != nil {
			return nil, err
		}
		c.Rows[row.ID] = row
	}
	for _, d := range asList(m["documents"]) {
		n, err := named(d, "document")
		if err != nil {
			return nil, err
		}
		dm := asMap(d)
		data, _ := json.Marshal(Doc{Title: n.Name, Text: asStr(dm["text"])})
		row, err := NewRow(DocID(n.ID), 1, data)
		if err != nil {
			return nil, err
		}
		c.Rows[row.ID] = row
		c.Docs = append(c.Docs, n)
	}
	return c, nil
}

// Service finds a service by id.
func (c *Catalog) Service(id string) *Named { return find(c.Services, id) }

// Region finds a region by id.
func (c *Catalog) Region(id string) *Named { return find(c.Regions, id) }

func find(list []Named, id string) *Named {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

// ChangedRows lists the ids of rows whose content differs between two
// catalogs: added, removed, or holding different data. The order is sorted.
func ChangedRows(prev, next *Catalog) []string {
	var out []string
	for id, r := range next.Rows {
		if old := prev.Rows[id]; old == nil || old.digest != r.digest {
			out = append(out, id)
		}
	}
	for id := range prev.Rows {
		if next.Rows[id] == nil {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// DemoYAML returns the text of the built-in catalog, as a starting point for
// writing one's own.
func DemoYAML() []byte { return append([]byte(nil), demoYAML...) }
