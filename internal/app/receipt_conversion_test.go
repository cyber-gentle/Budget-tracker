package app

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
)

func TestReceiptConversionIsAtomic(t *testing.T) {
	newReceipt := func(t *testing.T, app *App) (*Receipt, string) {
		t.Helper()
		receipt, err := app.DB.CreateReceipt("alice", "/uploads/receipts/x.jpg", "x.jpg", "Shop", 100, 0, 0, nil, "food", "")
		if err != nil {
			t.Fatal(err)
		}
		return receipt, fmt.Sprintf("/api/receipts/%d/convert", receipt.ID)
	}
	assertState := func(t *testing.T, app *App, receiptID, wantTransactions int) {
		t.Helper()
		txns, err := app.DB.GetTransactions("alice")
		if err != nil {
			t.Fatal(err)
		}
		if len(txns) != wantTransactions {
			t.Fatalf("transaction count = %d, want %d", len(txns), wantTransactions)
		}
		receipt, err := app.DB.GetReceiptByID(receiptID, "alice")
		if err != nil {
			t.Fatal(err)
		}
		if wantTransactions == 1 {
			if receipt.Status != "linked" || receipt.TransactionID != txns[0].ID || txns[0].ReceiptURL != receipt.FilePath {
				t.Fatalf("receipt and transaction not linked: %+v / %+v", receipt, txns[0])
			}
		} else if receipt.Status != "scanned" || receipt.TransactionID != 0 {
			t.Fatalf("receipt unexpectedly linked: %+v", receipt)
		}
	}

	t.Run("parallel submissions post once", func(t *testing.T) {
		app := receiptTestApp(t)
		receipt, path := newReceipt(t, app)
		const workers = 8
		start := make(chan struct{})
		statuses := make(chan int, workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				<-start
				w := receiptRequest(app, http.MethodPost, path, "alice", "application/json", []byte(`{}`))
				statuses <- w.Code
			})
		}
		close(start)
		wg.Wait()
		close(statuses)
		counts := map[int]int{}
		for status := range statuses {
			counts[status]++
		}
		if counts[http.StatusOK] != 1 || counts[http.StatusConflict] != workers-1 {
			t.Fatalf("status counts = %v, want one success and %d conflicts", counts, workers-1)
		}
		assertState(t, app, receipt.ID, 1)
	})

	t.Run("link failure rolls back insert", func(t *testing.T) {
		app := receiptTestApp(t)
		receipt, path := newReceipt(t, app)
		if _, err := app.DB.db.Exec(`CREATE TRIGGER fail_receipt_link BEFORE UPDATE OF transaction_id ON receipts
			BEGIN SELECT RAISE(ABORT, 'test link failure'); END`); err != nil {
			t.Fatal(err)
		}
		w := receiptRequest(app, http.MethodPost, path, "alice", "application/json", []byte(`{}`))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("failed link status = %d: %s", w.Code, w.Body)
		}
		assertState(t, app, receipt.ID, 0)
		if _, err := app.DB.db.Exec(`DROP TRIGGER fail_receipt_link`); err != nil {
			t.Fatal(err)
		}
		w = receiptRequest(app, http.MethodPost, path, "alice", "application/json", []byte(`{}`))
		if w.Code != http.StatusOK {
			t.Fatalf("retry status = %d: %s", w.Code, w.Body)
		}
		assertState(t, app, receipt.ID, 1)
	})

	t.Run("reject malformed request without posting", func(t *testing.T) {
		app := receiptTestApp(t)
		receipt, path := newReceipt(t, app)
		for _, body := range []string{``, `{"amount":`, `null`, `{} {}`} {
			w := receiptRequest(app, http.MethodPost, path, "alice", "application/json", []byte(body))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("payload %q got %d: %s", body, w.Code, w.Body)
			}
		}
		assertState(t, app, receipt.ID, 0)
	})
}
