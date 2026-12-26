package findqueries_test

import (
	"path/filepath"
	"testing"

	"github.com/nakario/findqueries"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAnalyzer(t *testing.T) {
	testdata := analysistest.TestData()
	a := findqueries.Analyzer
	setFlag := func(name, value string) {
		t.Helper()
		prev := a.Flags.Lookup(name).Value.String()
		if err := a.Flags.Set(name, value); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { a.Flags.Set(name, prev) })
	}
	setFlag("silent", "true")

	// Use module mode here so we exercise the shipped configuration
	// against the actual sqlx dependency instead of a stub.
	analysistest.Run(t, filepath.Dir(testdata), a, "./testdata/sqlx")

	setFlag("queriers", filepath.Join(testdata, "queriers.json"))
	setFlag("builders", filepath.Join(testdata, "builders.json"))
	analysistest.Run(t, testdata, a, "a")
}
