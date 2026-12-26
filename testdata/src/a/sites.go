package a

import (
	"context"
	"database/sql"
	"sqlz"
)

type repo struct{ *sql.DB }

func (r *repo) privateMethod() {
	r.Query("SELECT private") // want "SELECT private"
}

func TestQuerySites(r *repo) {
	ctx := context.Background()
	exec := db.ExecContext
	exec(ctx, "SELECT bound") // want "SELECT bound"
	query := (*sql.DB).Query
	query(db, "SELECT expr")                        // want "SELECT expr"
	(*repo).QueryContext(r, ctx, "SELECT promoted") // want "SELECT promoted"
}

func TestInterfaceMethod() {
	exec := execer.Exec
	exec("SELECT interface") // want "SELECT interface"
}

type privateExecer interface {
	sqlz.Execer
	private()
}

func TestDispatch(e privateExecer, other func(string) error, flag bool) {
	e.Exec("SELECT invoked") // want "SELECT invoked"
	exec := dbz.Exec
	if flag {
		exec = txz.Exec
	}
	exec("SELECT chosen") // want "SELECT chosen"
	other("not SQL")
}

type dbtx interface {
	Query(string, ...any) (*sql.Rows, error)
	Begin() (*sql.Tx, error)
}

type unrelated interface {
	dbtx
	AdditionalMethod()
}

func (r *repo) dispatch(q dbtx, other unrelated) {
	q.Query("SELECT through interface") // want "^SELECT through interface$"
	run := q.Query
	run("SELECT through alias")        // want "^SELECT through alias$"
	dbtx.Query(q, "SELECT expression") // want "^SELECT expression$"
	other.Query("not SQL")
	otherRun := other.Query
	otherRun("not SQL")
}

func TestBuilderIndices() {
	label, query := dbz.Build("not SQL", "SELECT built")
	db.Query(query) // want "^SELECT built$"
	db.Query(label)
}
