// Package taxes is the single source of truth for the Grand Exchange
// sell-tax rule set, its arithmetic, and its exemptions.
//
// All tax data and arithmetic live in this one package so the suggestion
// engine and the web P/L agree on all of it.
//
// GE tax rules (researched against the OSRS Wiki): as of 2025-05-29 the
// Grand Exchange sell tax is 2%. The wiki states the tax "applies
// individually to each item sold", is "capped at a maximum of 5 million
// coins per item", and "rounds down to the nearest whole number, so items
// sold for below 50 coins have a tax of less than one coin, and so have no
// tax obligation."
//
// So per unit sold at price p:
//
//	tax_per_unit = 0                                  if item exempt or p < 50
//	             = min(floor(p * 0.02), 5_000_000)     otherwise
//	lot_tax      = tax_per_unit * qty
//
// Flooring and the 5M cap are both PER UNIT, matching the wiki -- NOT per
// lot. Flooring the lot total instead (e.g. floor(price*qty*0.02)) gives a
// different, wrong answer whenever price*rate itself isn't an integer: at
// price=49, qty=1000, per-unit flooring gives floor(49*0.02)=0 tax per unit
// (49 is below the 50gp floor anyway, so genuinely 0), while flooring a lot
// total would floor(49*1000*0.02)=980, a nonzero answer for a transaction
// that should owe no tax at all. GeTax multiplies price by the float rate,
// then truncates toward zero with a plain int conversion (prices/quantities
// here are never negative, so truncation and floor agree) -- PER UNIT,
// before any multiplication by qty. Callers must never floor a lot total
// directly.
//
// Exemptions: a handful of item types are fully tax-exempt (bonds, low-tier
// arrows/darts, mind runes, cheap food, basic teleports/jewelry/tools). They
// are keyed by item id (not name) so overrides and config stay unambiguous.
// The price-floor rule already zeroes tax on most cheap items; truly exempt
// items must pay nothing even above 50gp. Rune/Amethyst darts are NOT
// exempt (only bronze/iron/steel darts are) and Fire rune is NOT exempt
// (only mind runes are) -- Fire rune trades at ~6gp so its floored 2% tax is
// 0 regardless.
package taxes

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
)

// EXEMPT_ITEMS maps item id -> canonical name (name is documentation /
// fallback only; exemption lookups use the id).
var EXEMPT_ITEMS = map[int]string{
	13190: "Old school bond",
	// Low-tier arrows
	882: "Bronze arrow",
	884: "Iron arrow",
	886: "Steel arrow",
	// Low-tier darts (rune/amethyst are NOT exempt)
	806: "Bronze dart",
	807: "Iron dart",
	808: "Steel dart",
	// Mind runes
	558: "Mind rune",
	// Cheap food
	363:  "Bass",
	2309: "Bread",   // not in local data
	1891: "Cake",    // not in local data
	2140: "Chicken", // not in local data
	347:  "Herring", // not in local data
	379:  "Lobster",
	355:  "Mackerel", // not in local data
	351:  "Pike",     // not in local data
	329:  "Salmon",
	315:  "Shrimps", // not in local data
	361:  "Tuna",
	// Teleports / jewelry
	8011: "Ardougne teleport", // not in local data
	8010: "Camelot teleport",  // not in local data
	8009: "Falador teleport",
	8008: "Lumbridge teleport", // not in local data
	8007: "Varrock teleport",   // not in local data
	3853: "Games necklace(8)",  // not in local data
	2552: "Ring of dueling(8)", // not in local data
	// Basic tools
	1755: "Chisel",
	2347: "Hammer", // not in local data
	1733: "Needle", // not in local data
	5341: "Rake",   // not in local data
	8794: "Saw",    // not in local data
	952:  "Spade",  // not in local data
	1735: "Shears", // not in local data
}

// DefaultExemptIDs is the set of item ids in EXEMPT_ITEMS, for O(1)
// membership checks. Go has no frozenset, so this is the idiomatic
// stand-in: a map to an empty struct.
var DefaultExemptIDs = func() map[int]struct{} {
	m := make(map[int]struct{}, len(EXEMPT_ITEMS))
	for id := range EXEMPT_ITEMS {
		m[id] = struct{}{}
	}
	return m
}()

// GE sell-tax constants: code constants, not operator config knobs.
const (
	TaxRate       float64 = 0.02
	TaxCapPerItem int     = 5_000_000
	TaxMinPrice   int     = 50
)

// GeTax returns the GE tax owed on ONE unit sold at sellPrice, rounded
// down, capped, with exemptions applied by item id. exemptIDs may be nil,
// in which case DefaultExemptIDs is used.
//
// Flooring and the 5M cap are both PER UNIT, matching the wiki -- callers
// must multiply this by qty themselves for a lot total, never floor a lot
// total directly.
func GeTax(sellPrice, itemID int, taxRate float64, taxCap, taxMinPrice int, exemptIDs map[int]struct{}) int {
	if exemptIDs == nil {
		exemptIDs = DefaultExemptIDs
	}
	if _, exempt := exemptIDs[itemID]; exempt || sellPrice < taxMinPrice {
		return 0
	}
	tax := int(float64(sellPrice) * taxRate)
	if tax > taxCap {
		return taxCap
	}
	return tax
}

// GeTaxDefault calls GeTax with the package's default rate, cap, min price,
// and exemption set -- the equivalent of calling flip.tax.ge_tax with no
// keyword overrides.
func GeTaxDefault(sellPrice, itemID int) int {
	return GeTax(sellPrice, itemID, TaxRate, TaxCapPerItem, TaxMinPrice, DefaultExemptIDs)
}

// The rules GeTaxRule names: which part of the Tax rule set decided one
// unit's Tax.
const (
	// RuleExempt: the item is exempt, so no Tax at any price.
	RuleExempt = "exempt"
	// RuleBelowMinPrice: the price is under TaxMinPrice, so no Tax.
	RuleBelowMinPrice = "below-min-price"
	// RuleCapped: the rate's Tax exceeded TaxCapPerItem and was capped.
	RuleCapped = "capped"
	// RuleRounded: the rate's Tax, rounded down to a whole coin.
	RuleRounded = "rounded"
)

// GeTaxRule names the rule that decides GeTaxDefault(sellPrice, itemID),
// checked in GeTax's own order, so an audit can say why exact Tax differs
// from price times TaxRate.
func GeTaxRule(sellPrice, itemID int) string {
	if _, exempt := DefaultExemptIDs[itemID]; exempt {
		return RuleExempt
	}
	if sellPrice < TaxMinPrice {
		return RuleBelowMinPrice
	}
	if int(float64(sellPrice)*TaxRate) > TaxCapPerItem {
		return RuleCapped
	}
	return RuleRounded
}

// RuleSet is the Tax rule set in reportable form: the rate, the per-unit
// cap, the price below which no Tax is due, the exempt item IDs ascending,
// and a SHA-256 over all four, so a comparison can pin the rules its money
// was computed under.
type RuleSet struct {
	SHA256        string  `json:"sha256"`
	Rate          float64 `json:"rate"`
	CapPerItem    int     `json:"cap_per_item"`
	MinPrice      int     `json:"min_price"`
	ExemptItemIDs []int   `json:"exempt_item_ids"`
}

// Rules is the rule set GeTaxDefault applies.
func Rules() RuleSet {
	return ruleSet(TaxRate, TaxCapPerItem, TaxMinPrice, DefaultExemptIDs)
}

func ruleSet(rate float64, capPerItem, minPrice int, exempt map[int]struct{}) RuleSet {
	ids := make([]int, 0, len(exempt))
	for id := range exempt {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	h := sha256.New()
	fmt.Fprintf(h, "rate=%s cap=%d min=%d exempt=", strconv.FormatFloat(rate, 'g', -1, 64), capPerItem, minPrice)
	for _, id := range ids {
		fmt.Fprintf(h, "%d,", id)
	}
	return RuleSet{SHA256: hex.EncodeToString(h.Sum(nil)), Rate: rate, CapPerItem: capPerItem,
		MinPrice: minPrice, ExemptItemIDs: ids}
}
