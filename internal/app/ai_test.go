package app

import (
	"testing"
	"time"
)

// Title-casing must not split multi-byte characters: the old code sliced the
// first byte of the word, producing invalid UTF-8 for descriptions containing
// accented or CJK characters.
func TestCapitalizeTitleKeepsRunesIntact(t *testing.T) {
	got := capitalizeTitle("café latte run")
	if want := "Café Latte Run"; got != want {
		t.Fatalf("capitalizeTitle = %q, want %q", got, want)
	}
	for _, r := range got {
		if r == 0xFFFD {
			t.Fatalf("capitalizeTitle produced a replacement rune: %q", got)
		}
	}
}

func TestCurrencyAmountParsing(t *testing.T) {
	for _, tc := range []struct {
		text   string
		amount float64
	}{
		{"Paid NGN 4500 for food", 4500}, {"Paid $2500 for food", 2500},
		{"Paid ₦15000 for food", 15000}, {"Paid ngn 4500.50 for food", 4500.5},
		{"Paid €12,345.67", 12345.67}, {"Paid £250", 250}, {"Paid 15k", 15000},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := parseWithLocalNLP(tc.text, nil, time.Now()).Amount; got != tc.amount {
				t.Fatalf("amount = %v, want %v", got, tc.amount)
			}
		})
	}
}
