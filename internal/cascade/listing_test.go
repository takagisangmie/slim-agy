package cascade

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func Test164ListingObservesOtherWriters(t *testing.T) {
	a := Store{Root: t.TempDir()}
	b := Store{Root: a.Root}
	for _, id := range []string{"one", "two", "one"} {
		time.Sleep(2 * time.Millisecond)
		if err := b.Append(id, "user", "hello"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			ids, err := a.List()
			if err != nil || len(ids) == 0 || ids[0] != id {
				t.Fatal(ids, err)
			}
		}
	}
	path := filepath.Join(a.Root, "one", "wal.jsonl")
	if err := os.WriteFile(path, []byte("invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.List(); err == nil {
		t.Fatal("served stale listing for changed WAL")
	}
}
