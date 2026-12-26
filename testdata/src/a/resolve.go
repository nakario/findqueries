package a

func choose(flag bool) string {
	if flag {
		return "SELECT first"
	}
	return "SELECT second"
}

func multiple(n int) (int, string) {
	switch n {
	case 0:
		return 1, "SELECT third"
	case 1:
		return 2, "SELECT fourth"
	}
	panic(n)
}

func recursive(n int) string {
	if n == 0 {
		return "SELECT base"
	}
	return recursive(n - 1)
}

func TestControlFlow(flag bool, dynamic string) {
	db.Query(choose(flag)) // want "SELECT first" "SELECT second"
	_, q := multiple(1)
	db.Query(q) // want "SELECT third" "SELECT fourth"
	if flag {
		dynamic = "fixed"
	}
	db.Query("SELECT " + dynamic) // want "^SELECT fixed$"
	db.Query(recursive(2))        // want "^SELECT base$"
	for flag {
		dynamic += " AND x"
	}
	db.Query(dynamic) // want "^fixed$"
}

func prefix(q string) string { return "SELECT " + q }
func wrapper(q string)       { db.Query(q) } // want "^SELECT a$" "^SELECT b$"
func forward(q string)       { wrapper(prefix(q)) }
func pair(a, b string)       { db.Exec(a + b) } // want "^SELECT c$" "^DELETE d$"

func TestArguments(dynamic string) {
	forward("a")
	forward("b")
	forward(dynamic)
	pair("SELECT ", "c")
	pair("DELETE ", "d")
	db.Query(prefix("only"))           // want "^SELECT only$"
	db.Query(prefix(prefix("nested"))) // want "^SELECT SELECT nested$"
	db.Query(prefix(dynamic))
}

var global = "SELECT global"

type statement struct {
	label string
	sql   string
}

func (s *statement) run() {
	db.Query(s.sql) // want "^SELECT receiver$"
}

func TestStorage() {
	db.Query(global) // want "^SELECT global$"
	q := "SELECT captured"
	defer func() { db.Query(q) }()         // want "SELECT captured"
	db.Query(func() string { return q }()) // want "SELECT captured"
	s := statement{"label", "SELECT receiver"}
	s.run()
	db.Query(s.sql) // want "^SELECT receiver$"
	for _, st := range []statement{{"a", "SELECT row1"}, {"b", "SELECT row2"}} {
		db.Query(st.sql) // want "^SELECT row1$" "^SELECT row2$"
	}
}

var byName = map[string]string{"one": "SELECT one", "two": "SELECT two"}

func TestLookup(dynamic string) {
	q, ok := byName["two"]
	if ok {
		db.Query(q) // want "^SELECT two$"
	}
	m := map[string]string{"SELECT key": "unused"}
	for k := range m {
		db.Query(k) // want "^SELECT key$"
	}
	list := []string{"unused", "SELECT indexed", dynamic}
	db.Query(list[1]) // want "^SELECT indexed$"
	for _, query := range list {
		db.Query(query) // want "^unused$" "^SELECT indexed$"
	}
}

func TestTypes(flag bool) {
	var x any = "SELECT interface"
	db.Query(x.(string)) // want "^SELECT interface$"
	q, ok := x.(string)
	if ok {
		db.Query(q) // want "^SELECT interface$"
	}
	s := myString("SELECT named")
	if flag {
		s = "SELECT another"
	}
	db.Query(string(s)) // want "^SELECT named$" "^SELECT another$"
}
