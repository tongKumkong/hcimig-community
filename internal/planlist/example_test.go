package planlist

import (
	"os"
	"regexp"
	"testing"
)

// The example the documents point to reads cleanly, and every name in it
// is invented.
func TestExampleListInDocs(t *testing.T) {
	data, err := os.ReadFile("../../docs/example-list.csv")
	if err != nil {
		t.Fatal(err)
	}
	l, err := Parse(data, "example-list.csv", nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	a := Summarize(l.Rows)
	if l.Kind != KindCSV || len(l.Rows) != 7 || a.Machines != 6 || a.Templates != 1 || a.Problems != 0 || len(l.Unknown) != 0 || a.Planned != 6 {
		t.Fatalf("kind %s, %d rows, %+v, unknown columns %v, notes %v", l.Kind, len(l.Rows), a, l.Unknown, l.Notes)
	}
	by := map[string]*Row{}
	for i := range l.Rows {
		by[l.Rows[i].Name] = &l.Rows[i]
	}
	db, files, build := by["shop-db-01"], by["files-01"], by["build-07"]
	if db == nil || db.Wave != "w-shop" || db.Group != "shop" || db.Order != 1 || db.Destination != "hci-a" || db.Datastore != "ssd-pool" || db.NetworkMap["VM Network"] != "prod-10" ||
		db.WindowStart == nil || db.WindowEnd == nil || db.Verdict != Tested || db.Route != RouteAgentless || db.Owner != "B. Person" {
		t.Fatalf("shop-db-01: %+v", db)
	}
	if files == nil || files.Route != RouteAgent || files.Verdict != Untested || files.BIOSUUID == "" || len(files.Flags) != 1 {
		t.Fatalf("files-01: %+v", files)
	}
	if build == nil || build.Wave != "" || build.Destination != "" || build.Note != "not planned yet" || build.Verdict != Untested {
		t.Fatalf("build-07: %+v", build)
	}
	// No address and no name of a real place.
	if regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`).Match(data) {
		t.Fatal("the example has an address in it")
	}
}
