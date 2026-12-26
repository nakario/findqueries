package a

import "fmt"

func TestFormatQueries(dynamic string, flag bool, args []any) {
	table := "users"
	if flag {
		table = "staff"
	}
	db.Query(fmt.Sprintf("SELECT %d FROM %s", 1, table))        // want "SELECT 1 FROM users" "SELECT 1 FROM staff"
	db.Query(fmt.Sprintf("SELECT '100%%'"))                     // want "SELECT '100%'"
	db.Query(fmt.Sprint("SELECT ", 2, " FROM sales"))           // want "SELECT 2 FROM sales"
	db.Query(fmt.Sprintf("SELECT %v, %t", []any{1.5, true}...)) // want "^SELECT 1[.]5, true$"

	mutable := []any{"unused"}
	mutable[0] = dynamic
	db.Query(fmt.Sprintf("SELECT %s", mutable...))
	db.Query(fmt.Sprintf("SELECT %s", dynamic))
	db.Query(fmt.Sprintf("SELECT %s", args...))
	db.Query(fmt.Sprintf("SELECT %*d", 1000000, 1))
}
