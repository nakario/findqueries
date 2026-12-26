package a

import (
	"bytes"
	"strings"
)

func genericQuery[T ~string](q T) { db.Query(string(q)) } // want "^SELECT generic$"
func indirect(q string)           { db.Query(q) }         // want "^SELECT indirect$"
func other(q string)              {}

func TestCalls(flag bool) {
	genericQuery("SELECT generic")
	f := indirect
	h := prefix
	if flag {
		f = other
		h = func(s string) string { return "DELETE " + s }
	}
	f("SELECT indirect")
	db.Query(h("row")) // want "^SELECT row$" "^DELETE row$"
	head, tail := "SELECT 1", " FROM a"
	if flag {
		head, tail = "DELETE", " FROM b"
	}
	db.Query(head + tail) // want "^SELECT 1 FROM a$" "^DELETE FROM b$"
}

var queries = make(map[string]string)

func init() { queries["key"] = "SELECT init" }

func TestWrites() {
	db.Query(queries["key"]) // want "^SELECT init$"
	qs := make([]string, 1)
	qs[0] = "SELECT indexed write"
	db.Query(qs[0]) // want "^SELECT indexed write$"
	var q string
	func() { q = "SELECT captured write" }()
	db.Query(q) // want "^SELECT captured write$"
	var list []string
	list = append(list, "SELECT appended", "SELECT again")
	for _, q := range list {
		db.Query(q) // want "^SELECT appended$" "^SELECT again$"
	}
	ch := make(chan string, 1)
	ch <- "SELECT channel"
	if q, ok := <-ch; ok {
		db.Query(q) // want "^SELECT channel$"
	}
}

func TestStrings(dynamic string) {
	db.Query(string([]byte("SELECT bytes"))) // want "^SELECT bytes$"
	buf := []byte("unused")
	buf[0] = 'U'
	db.Query(string(buf))
	db.Query(strings.Join([]string{"SELECT", "joined"}, " ")) // want "^SELECT joined$"
	db.Query(strings.Join([]string{"SELECT", dynamic}, " "))
	text := "----SELECT sliced"
	db.Query(text[4:]) // want "^SELECT sliced$"
}

type runner interface {
	runQuery()
	getQuery() string
}

func (s statement) runQuery()        { db.Query(s.sql) } // want "^SELECT via interface$"
func (s statement) getQuery() string { return s.sql }
func runViaInterface(r runner) {
	r.runQuery()
	db.Query(r.getQuery()) // want "^SELECT via interface$"
}

func TestInterfaceValues(flag bool) {
	runViaInterface(statement{sql: "SELECT via interface"})
	var x any = map[bool]string{true: "ignored"}
	if flag {
		x = map[string]string{"k": "SELECT checked"}
	}
	if m, ok := x.(map[string]string); ok {
		db.Query(m["k"]) // want "^SELECT checked$"
	}
}

func TestStorageUpdates() {
	qs := []string{"unused"}
	qs[0] = "SELECT overwritten"
	db.Query(qs[0]) // want "^SELECT overwritten$"
	qs[0] = "unused again"
	m := map[string]string{"x": "previous"}
	m["x"] = "SELECT current"
	db.Query(m["x"]) // want "^SELECT current$"
}

func TestBuffer(dynamic string) {
	var b strings.Builder
	b.WriteString("SELECT ")
	b.WriteString("id FROM users")
	db.Query(b.String()) // want "^SELECT id FROM users$"
	b.WriteString(dynamic)
	db.Query(b.String())

	var buf bytes.Buffer
	buf.WriteString("  SELECT buffer  ")
	db.Exec(strings.TrimSpace(buf.String())) // want "^SELECT buffer$"
}

func TestSelect() {
	a, b := make(chan string, 1), make(chan string, 1)
	select {
	case a <- "SELECT channel A":
	case b <- "SELECT channel B":
	}
	select {
	case query := <-a:
		db.Query(query) // want "^SELECT channel A$"
	case query := <-b:
		db.Query(query) // want "^SELECT channel B$"
	}
}
