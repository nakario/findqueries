# findqueries

`findqueries` finds SQL queries in Go source files and reports them as JSON.

It also reports the call graph of the specified package.

## Usage

Building the tool requires Go 1.23 or later.

```bash
$ go install github.com/nakario/findqueries/cmd/findqueries@latest
$ cd /path/to/your/package
$ findqueries . 1> queries.json
```

`findqueries` outputs json to stdout and outputs errors and found SQL queries to stderr.

```bash
$ cat queries.json | jq .
# {
#   "name": "main",
#   "queries": [
#     {
#       "query": "SELECT id FROM users",
#       "caller": "getID",
#       "expr": "db.Query(query)",
#       "pos": "/path/to/main.go:24:10"
#     }, ...
#   ],
#   "calls": [
#     {
#       "caller": "getID",
#       "callee": "(*database/sql.DB).Query"
#     }, ...
#   ]
# }
```

## What the analyzer follows

The analyzer starts at calls to the configured SQL methods and functions.
It follows the query argument through assignments, branches, function
arguments and returns, closures, package variables, struct fields, and
collections within the package. It also recognizes method values, method
expressions, and calls through compatible interfaces.

```go
func lookup(db *sql.DB, table string) {
    db.Query("SELECT id FROM " + table)
}

func load(db *sql.DB, dynamic string) {
    lookup(db, "users")
    lookup(db, "orders")
    lookup(db, dynamic)
}
```

The result contains both `SELECT id FROM users` and `SELECT id FROM orders`
at the `db.Query` call in `lookup`. The unknown argument does not suppress
the known queries or produce an incomplete query.

Simple uses of `fmt.Sprintf`, `fmt.Sprint`, `strings.Join`, `strings.TrimSpace`,
and straight-line `WriteString` calls on a local `strings.Builder` or
`bytes.Buffer` are supported. The formatter handles plain verbs with
known arguments. Width, precision, indexed arguments, and custom formatting
methods are unsupported.

Results are possible queries. Unknown indices, writes through aliases, and
branches may yield alternatives that cannot occur together at runtime.
The analyzer does not execute Go code or inspect the bodies of imported
functions. It bounds recursive searches and the size and number of generated
strings. Unresolved paths are reported on stderr.

Use `-queriers` and `-builders` to supply replacements for the default
[query functions](querier/queriers.json) and [query builders](querier/builders.json).
Indices are zero-based and exclude method receivers. A builder maps
`ret_index` to its original query argument at `arg_index`, so the output
shows the template before transformations such as SQL placeholder rebinding.

## Test this package

```bash
$ go mod download
$ go test ./...
```
