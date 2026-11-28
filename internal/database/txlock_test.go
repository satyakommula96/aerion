package database

import (
	"path/filepath"
	"sync"
	"testing"
)

// Concurrent read-then-write transactions must wait on busy_timeout rather
// than fail. With deferred transactions (SQLite's default BEGIN), a
// transaction that has read and then tries to write after another writer
// committed gets SQLITE_BUSY immediately — busy_timeout is not consulted,
// because waiting can't make its stale snapshot writable. Body sync hit this
// ("database is locked (5) (SQLITE_BUSY)") with two folders saving at once.
func TestConcurrentWriteTransactionsDoNotFailBusy(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE counters (id INTEGER PRIMARY KEY, n INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO counters (id, n) VALUES (1, 0)`); err != nil {
		t.Fatal(err)
	}

	const workers, iterations = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*iterations)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				tx, err := db.Begin()
				if err != nil {
					errs <- err
					return
				}
				var n int
				if err := tx.QueryRow(`SELECT n FROM counters WHERE id = 1`).Scan(&n); err != nil {
					_ = tx.Rollback()
					errs <- err
					continue
				}
				if _, err := tx.Exec(`UPDATE counters SET n = ? WHERE id = 1`, n+1); err != nil {
					_ = tx.Rollback()
					errs <- err
					continue
				}
				if err := tx.Commit(); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)

	failures := 0
	var first error
	for err := range errs {
		if first == nil {
			first = err
		}
		failures++
	}
	if failures > 0 {
		t.Fatalf("%d of %d transactions failed; first: %v", failures, workers*iterations, first)
	}

	var n int
	if err := db.QueryRow(`SELECT n FROM counters WHERE id = 1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != workers*iterations {
		t.Fatalf("counter = %d, want %d (lost updates)", n, workers*iterations)
	}
}
