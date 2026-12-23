package app

import (
	"sync"
	"testing"
)

// Opening a new account's first page asks for several things at once.
func TestDefaultCategoriesUnderConcurrentFirstLoad(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = db.GetCategories("ada") }()
	}
	wg.Wait()
	cats, err := db.GetCategories("ada")
	if err != nil {
		t.Fatal(err)
	}
	if len(cats) != len(defaultCategoryPresets) {
		t.Fatalf("%d categories, want %d", len(cats), len(defaultCategoryPresets))
	}
}
