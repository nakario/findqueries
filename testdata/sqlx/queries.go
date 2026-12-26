package queries

import (
	"context"

	"github.com/jmoiron/sqlx"
)

func queries(db *sqlx.DB, tx *sqlx.Tx, conn *sqlx.Conn, ctx context.Context) {
	db.Query(db.Rebind("SELECT rebind")) // want "^SELECT rebind$"
	rebind := tx.Rebind
	tx.Queryx(rebind("SELECT bound"))                      // want "^SELECT bound$"
	tx.Exec(sqlx.Rebind(sqlx.DOLLAR, "DELETE FROM users")) // want "^DELETE FROM users$"
	q, args, _ := sqlx.In("SELECT in", 1)
	db.Queryx(q, args...) // want "^SELECT in$"
	named, _, _ := db.BindNamed("SELECT named", nil)
	db.PrepareNamed(named)                              // want "^SELECT named$"
	conn.QueryxContext(ctx, conn.Rebind("SELECT conn")) // want "^SELECT conn$"
	sqlx.Preparex(db, "SELECT prepare")                 // want "^SELECT prepare$"
}
