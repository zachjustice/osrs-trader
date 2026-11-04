package taxes

import (
	"encoding/json"
	"os"
	"testing"
)

// taxRow mirrors one row of testdata/ge_tax.json.
type taxRow struct {
	Price      int  `json:"price"`
	ItemID     int  `json:"item_id"`
	Qty        int  `json:"qty"`
	Exempt     bool `json:"exempt"`
	TaxPerUnit int  `json:"tax_per_unit"`
	LotTax     int  `json:"lot_tax"`
}

func TestGeTax(t *testing.T) {
	data, err := os.ReadFile("testdata/ge_tax.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	var rows []taxRow
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatalf("parsing fixture: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("fixture is empty")
	}

	for _, r := range rows {
		gotPerUnit := GeTaxDefault(r.Price, r.ItemID)
		if gotPerUnit != r.TaxPerUnit {
			t.Fatalf("GeTaxDefault(price=%d, item=%d) = %d, want %d (qty=%d)",
				r.Price, r.ItemID, gotPerUnit, r.TaxPerUnit, r.Qty)
		}

		// Exercise the explicit per-unit-vs-lot hazard the package doc
		// comment warns about: multiplying the per-unit tax by qty must
		// equal the fixture's lot_tax. The known trap case is price=49
		// (below the 50gp floor, so tax is genuinely 0) at a large qty --
		// flooring a LOT total instead of PER UNIT would wrongly produce a
		// nonzero lot tax there.
		gotLot := gotPerUnit * r.Qty
		if gotLot != r.LotTax {
			t.Fatalf("lot tax for price=%d, item=%d, qty=%d = %d, want %d",
				r.Price, r.ItemID, r.Qty, gotLot, r.LotTax)
		}

		_, isExempt := DefaultExemptIDs[r.ItemID]
		if isExempt != r.Exempt {
			t.Fatalf("exempt(%d) = %v, want %v", r.ItemID, isExempt, r.Exempt)
		}
	}
}

// TestGeTaxFlooringHazard pins the exact case the package doc comment
// flags: price=49, qty=1000. 49 is below the 50gp minimum-price threshold,
// so the correct answer is 0 tax owed on the whole lot. A buggy
// implementation that floors the LOT total (floor(49 * 1000 * 0.02) = 980)
// instead of flooring PER UNIT would get this wrong.
func TestGeTaxFlooringHazard(t *testing.T) {
	const price = 49
	const qty = 1000
	const itemID = 554 // ordinary, non-exempt item (Fire rune)

	perUnit := GeTaxDefault(price, itemID)
	if perUnit != 0 {
		t.Fatalf("GeTaxDefault(49, ...) = %d, want 0 (below the 50gp min-price floor)", perUnit)
	}
	if lot := perUnit * qty; lot != 0 {
		t.Fatalf("lot tax at price=49, qty=1000 = %d, want 0", lot)
	}
}

// TestGeTaxExemptionsAndFloor pins the literal boundary values for the
// exemption list and the 50gp minimum-price floor.
func TestGeTaxExemptionsAndFloor(t *testing.T) {
	cases := []struct {
		name   string
		price  int
		itemID int
		want   int
	}{
		{"bond exempt", 1_000, 13190, 0},
		{"mind rune exempt", 1_000, 558, 0},
		{"below min price", 49, 554, 0},
		{"floor(50*0.02)==1", 50, 554, 1},
		{"floor(1000*0.02)", 1_000, 554, 20},
		{"capped at 5M", 300_000_000, 554, 5_000_000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := GeTaxDefault(c.price, c.itemID)
			if got != c.want {
				t.Errorf("GeTaxDefault(%d, %d) = %d, want %d", c.price, c.itemID, got, c.want)
			}
		})
	}
}

func TestConstants(t *testing.T) {
	if TaxRate != 0.02 {
		t.Errorf("TaxRate = %v, want 0.02", TaxRate)
	}
	if TaxCapPerItem != 5_000_000 {
		t.Errorf("TaxCapPerItem = %v, want 5000000", TaxCapPerItem)
	}
	if TaxMinPrice != 50 {
		t.Errorf("TaxMinPrice = %v, want 50", TaxMinPrice)
	}
}

// TestGeTaxRuleNamesTheRuleThatSetTheTax: each literal case names the
// exact-Tax rule that decided the per-unit Tax, beside the Tax itself.
func TestGeTaxRuleNamesTheRuleThatSetTheTax(t *testing.T) {
	cases := []struct {
		price, itemID int
		tax           int
		rule          string
	}{
		{149, 554, 2, RuleRounded},                 // 2.98 floors to 2
		{100, 554, 2, RuleRounded},                 // exactly 2: the floor changes nothing
		{49, 554, 0, RuleBelowMinPrice},            // 0.98 would floor to 0 anyway, but the floor rule says so first
		{50, 554, 1, RuleRounded},                  // the threshold itself is taxed
		{1000, 558, 0, RuleExempt},                 // Mind rune
		{8_000_000, 13190, 0, RuleExempt},          // Old school bond, exempt above the cap too
		{250_000_000, 554, 5_000_000, RuleRounded}, // exactly at the cap: 2% is 5M
		{300_000_000, 554, 5_000_000, RuleCapped},  // 6M capped to 5M
	}
	for _, c := range cases {
		if got := GeTaxDefault(c.price, c.itemID); got != c.tax {
			t.Errorf("GeTaxDefault(%d, %d) = %d, want %d", c.price, c.itemID, got, c.tax)
		}
		if got := GeTaxRule(c.price, c.itemID); got != c.rule {
			t.Errorf("GeTaxRule(%d, %d) = %q, want %q", c.price, c.itemID, got, c.rule)
		}
	}
}

// TestRuleSetIdentifiesEveryRule: the rule set's hash moves with each rule
// and not with the exemption set's order.
func TestRuleSetIdentifiesEveryRule(t *testing.T) {
	base := ruleSet(0.02, 5_000_000, 50, map[int]struct{}{558: {}, 13190: {}})
	if base.SHA256 != ruleSet(0.02, 5_000_000, 50, map[int]struct{}{13190: {}, 558: {}}).SHA256 {
		t.Error("the exemption set's order changed the hash")
	}
	for name, other := range map[string]RuleSet{
		"rate":      ruleSet(0.01, 5_000_000, 50, map[int]struct{}{558: {}, 13190: {}}),
		"cap":       ruleSet(0.02, 4_000_000, 50, map[int]struct{}{558: {}, 13190: {}}),
		"minimum":   ruleSet(0.02, 5_000_000, 100, map[int]struct{}{558: {}, 13190: {}}),
		"exemption": ruleSet(0.02, 5_000_000, 50, map[int]struct{}{558: {}}),
	} {
		if other.SHA256 == base.SHA256 {
			t.Errorf("changing the %s left the rule set's hash unchanged", name)
		}
	}
	if got := Rules(); len(got.ExemptItemIDs) != len(EXEMPT_ITEMS) || got.Rate != TaxRate {
		t.Errorf("Rules() = %+v, want the package's rule set", got)
	}
}
