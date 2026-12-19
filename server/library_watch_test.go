package main

import (
	"database/sql"
	"testing"
	"time"
)

// watchFixture: a library being followed, as the server does, with short
// waits. CalibreFast's own connection is db.
func watchFixture(t *testing.T) *sql.DB {
	t.Helper()
	db := snapshotFixture(t)
	db.SetMaxOpenConns(1) // as initCalibreDB: data_version is per connection
	origSettle, origMax := libraryWatchSettle, libraryWatchMaxWait
	libraryWatchSettle, libraryWatchMaxWait = 20*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { libraryWatchSettle, libraryWatchMaxWait = origSettle, origMax })
	return db
}

func startTestWatch(t *testing.T) {
	t.Helper()
	if err := trackLibraryChanges(); err != nil {
		t.Fatal(err)
	}
	if err := writeLibraryPages(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { runLibraryWatch(stop); close(done) }()
	t.Cleanup(func() { close(stop); <-done })
	time.Sleep(50 * time.Millisecond) // the watch is set up
}

// otherWriter is another program's connection to metadata.db (Calibre).
func otherWriter(t *testing.T) *sql.DB {
	t.Helper()
	other, err := sql.Open("sqlite3", dbPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	return other
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A commit by another program is noticed from the system's report of the
// write, and the catalog read again: edits, removals and additions show,
// and Shuffle keeps its order for the books that stayed.
func TestLibraryWatchFollowsOtherWriters(t *testing.T) {
	db := watchFixture(t)
	dune := addTestBook(t, db, "Dune", []string{"Frank Herbert"}, nil, "")
	emma := addTestBook(t, db, "Emma", []string{"Jane Austen"}, nil, "")
	addTestBook(t, db, "Ubik", []string{"Philip K. Dick"}, nil, "")
	startTestWatch(t)
	before := libraryReloads.Load()
	var oldShuffle []string
	c := currentCatalog()
	for _, i := range c.shuffle {
		if u := c.books[i].UUID; u != emma {
			oldShuffle = append(oldShuffle, u)
		}
	}

	other := otherWriter(t)
	if _, err := other.Exec(`UPDATE books SET title = 'Dune Messiah' WHERE uuid = ?`, dune); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(`DELETE FROM books WHERE uuid = ?`, emma); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the outside edit in the catalog", func() bool {
		b, _ := currentCatalog().lookup(dune)
		return b.Title == "Dune Messiah"
	})
	if n := libraryReloads.Load() - before; n < 1 {
		t.Fatalf("reloads: %d", n)
	}
	c = currentCatalog()
	if _, ok := c.lookup(emma); ok {
		t.Error("a book removed by another program is still in the catalog")
	}
	if p, _ := resolveBookPath(dune); p == "" {
		t.Error("no path for a book still there")
	}
	var shuffle []string
	for _, i := range c.shuffle {
		shuffle = append(shuffle, c.books[i].UUID)
	}
	if len(shuffle) != len(oldShuffle) {
		t.Fatalf("shuffle %v, want %v", shuffle, oldShuffle)
	}
	for i := range shuffle {
		if shuffle[i] != oldShuffle[i] {
			t.Fatalf("shuffle order changed: %v, was %v", shuffle, oldShuffle)
		}
	}
}

// CalibreFast's own writes already update the catalog as they're made:
// their reports from the system cost a check, not a read of the library.
func TestLibraryWatchIgnoresOwnWrites(t *testing.T) {
	db := watchFixture(t)
	dune := addTestBook(t, db, "Dune", []string{"Frank Herbert"}, nil, "")
	startTestWatch(t)
	before := libraryReloads.Load()
	mustExec(t, db, `UPDATE books SET title = 'Dune Messiah' WHERE uuid = ?`, dune)
	catalogChanged(dune)
	if err := catalogFlush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // past a settle and a max wait
	if n := libraryReloads.Load() - before; n != 0 {
		t.Errorf("our own write read the library %d times", n)
	}
}

// The reload counts what changed: an addition by another program is
// reported as changed (for favorites' news), not missed.
func TestDiffCatalogs(t *testing.T) {
	db := snapshotFixture(t)
	dune := addTestBook(t, db, "Dune", []string{"Frank Herbert"}, nil, "")
	emma := addTestBook(t, db, "Emma", []string{"Jane Austen"}, nil, "")
	old, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	ubik := addTestBook(t, db, "Ubik", []string{"Philip K. Dick"}, nil, "")
	mustExec(t, db, `DELETE FROM books WHERE uuid = ?`, emma)
	next, err := buildCatalog(db)
	if err != nil {
		t.Fatal(err)
	}
	changed, removed := diffCatalogs(old, next)
	if len(changed) != 1 || changed[0] != ubik {
		t.Errorf("changed %v, want [%s] (not %s)", changed, ubik, dune)
	}
	if len(removed) != 1 || removed[0] != emma {
		t.Errorf("removed %v, want [%s]", removed, emma)
	}
}
