package app

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"os"
	"testing"
)

// Uploads must work on a read-only disk, stay private and go away on delete.
func TestReceiptFilesLiveInDatabase(t *testing.T) {
	app := receiptTestApp(t)
	content := append([]byte{0xff, 0xd8, 0xff, 0x00, 0x27}, bytes.Repeat([]byte{0, 1, 254, 255}, 500)...)

	// The app's folder can't be written to, as on serverless hosts.
	if err := os.Chmod(".", 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(".", 0700) })

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "shop.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	mw.Close()
	w := receiptRequest(app, "POST", "/api/receipts/scan", "alice", mw.FormDataContentType(), body.Bytes())
	if w.Code != 201 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	var out struct{ Receipt Receipt }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	path := out.Receipt.FilePath

	w = receiptRequest(app, "GET", path, "alice", "", nil)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), content) {
		t.Fatalf("download: %d, %d bytes, want %d", w.Code, w.Body.Len(), len(content))
	}
	if ct, cc := w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"); ct != "image/png" || cc != "private, no-store" {
		t.Errorf("headers: %q %q", ct, cc)
	}
	if w := receiptRequest(app, "GET", path, "bob", "", nil); w.Code != 404 {
		t.Errorf("another user got %d", w.Code)
	}
	if err := app.DB.DeleteReceipt(out.Receipt.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	if w := receiptRequest(app, "GET", path, "alice", "", nil); w.Code != 200 {
		t.Errorf("another user's delete removed the file: %d", w.Code)
	}
	if err := app.DB.DeleteReceipt(out.Receipt.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := app.DB.db.QueryRow("SELECT COUNT(*) FROM receipt_files").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d files left after delete (%v)", n, err)
	}
}
