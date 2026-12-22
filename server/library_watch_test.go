package main

import "testing"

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
