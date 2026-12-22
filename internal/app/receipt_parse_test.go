package app

import "testing"

func TestParseReceiptAmounts(t *testing.T) {
	for _, tc := range []struct {
		name, text      string
		total, tax, tip float64
	}{
		{"thousands", "SHOPRITE\nSUBTOTAL 11,627.91\nVAT 7.5% 872.09\nTOTAL 12,500.00", 12500, 872.09, 0},
		{"naira_letter", "SHOPRITE\nTOTAL N12,500.00", 12500, 0, 0},
		{"naira_sign", "SHOPRITE\nTOTAL: ₦125,000.00", 125000, 0, 0},
		{"millions", "DEALER\nTOTAL 1,250,000.50", 1250000.50, 0, 0},
		{"european", "MARKT\nTOTAL 12.500,00", 12500, 0, 0},
		{"no_decimals", "MARKET\nTOTAL ₦12,500", 12500, 0, 0},
		{"plain", "X STORE\nTOTAL 45.20", 45.20, 0, 0},
		{"ungrouped", "X STORE\nTOTAL 12500.00", 12500, 0, 0},
		{"comma_decimal", "X STORE\nTOTAL 45,20", 45.20, 0, 0},
		{"change_after_total", "KFC\nTOTAL 45.20\nCASH PAID 50.00\nCHANGE DUE 4.80", 45.20, 0, 0},
		{"paid_after_total", "KFC\nTOTAL 45.20\nAMOUNT PAID 50.00\nCHANGE 4.80", 45.20, 0, 0},
		{"subtotal_after_total", "CAFE\nTOTAL 55.00\nSUB TOTAL 50.00\nTIP 5.00", 55, 0, 5},
		{"grand_total_wins", "HOTEL\nGRAND TOTAL 90,000.00\nROOM TOTAL 80,000.00", 90000, 0, 0},
		{"total_vat_is_not_total", "SHOP\nTOTAL 1,075.00\nTOTAL VAT 75.00", 1075, 75, 0},
		{"no_label", "KIOSK\nBread 1,200.00\nMilk 950.00\nCHANGE 5,000.00", 1200, 0, 0},
		{"weight_is_not_a_price", "KIOSK\nBeef 1.250 kg 30.00", 30, 0, 0},
		{"nothing", "THANK YOU", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := ParseReceiptText(tc.text)
			wantMoney(t, "total", p.TotalAmount, tc.total)
			wantMoney(t, "tax", p.TaxAmount, tc.tax)
			wantMoney(t, "tip", p.TipAmount, tc.tip)
		})
	}
}
