package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Schema is the shape of a database as an agent or a tool reads it: every table with its columns,
// keys, indexes and checks. It is what ReadSchema returns and encodes as JSON with the member names
// of its tags; the order of every list is fixed, so the same database gives the same bytes.
type Schema struct {
	// Tables are the ordinary and partitioned tables of the schemas on the connection's search_path
	// (excluding pg_catalog and pg_temp), ordered by schema then name. The tables of the modules
	// (migrations, sessions, jobs) are among them: a table is a table.
	Tables []SchemaTable `json:"tables"`
}

// SchemaTable is one table of a Schema.
type SchemaTable struct {
	// Schema is the Postgres schema the table is in, "public" for most applications.
	Schema string `json:"schema"`
	// Name is the table's name.
	Name string `json:"name"`
	// Columns are the table's columns in the order they were made. Never nil.
	Columns []SchemaColumn `json:"columns"`
	// PrimaryKey is the names of the primary key's columns in key order; empty, never nil, for a
	// table with no primary key.
	PrimaryKey []string `json:"primary_key"`
	// Unique are the table's unique constraints (not the primary key), by name. Never nil.
	Unique []SchemaUnique `json:"unique"`
	// ForeignKeys are the table's foreign keys, by name. Never nil.
	ForeignKeys []SchemaForeignKey `json:"foreign_keys"`
	// Indexes are every index of the table, the ones behind its keys included, by name. Never nil.
	Indexes []SchemaIndex `json:"indexes"`
	// Checks are the table's check constraints, by name. Never nil.
	Checks []SchemaCheck `json:"checks"`
}

// SchemaColumn is one column of a SchemaTable.
type SchemaColumn struct {
	// Name is the column's name.
	Name string `json:"name"`
	// Type is the type as Postgres prints it, such as "bigint", "text" or "character varying(40)".
	Type string `json:"type"`
	// Nullable is true when the column may hold NULL.
	Nullable bool `json:"nullable"`
	// Default is the default expression as Postgres prints it, such as "now()"; empty when the
	// column has none.
	Default string `json:"default"`
}

// SchemaUnique is a unique constraint.
type SchemaUnique struct {
	// Name is the constraint's name.
	Name string `json:"name"`
	// Columns are its columns in constraint order.
	Columns []string `json:"columns"`
}

// SchemaForeignKey is a foreign key.
type SchemaForeignKey struct {
	// Name is the constraint's name.
	Name string `json:"name"`
	// Columns are the referencing columns.
	Columns []string `json:"columns"`
	// RefSchema and RefTable name the table referred to.
	RefSchema string `json:"ref_schema"`
	RefTable  string `json:"ref_table"`
	// RefColumns are the referred columns, in the order matching Columns.
	RefColumns []string `json:"ref_columns"`
	// OnDelete and OnUpdate are the actions: "no action", "restrict", "cascade", "set null" or
	// "set default".
	OnDelete string `json:"on_delete"`
	OnUpdate string `json:"on_update"`
}

// SchemaIndex is an index.
type SchemaIndex struct {
	// Name is the index's name.
	Name string `json:"name"`
	// Unique is true for a unique index, the one behind a primary key or unique constraint too.
	Unique bool `json:"unique"`
	// Primary is true for the index behind the primary key.
	Primary bool `json:"primary"`
	// Columns are the plain columns the index covers; an expression is not listed here, and is in
	// Definition. Never nil.
	Columns []string `json:"columns"`
	// Definition is the CREATE INDEX statement as Postgres prints it.
	Definition string `json:"definition"`
}

// SchemaCheck is a check constraint.
type SchemaCheck struct {
	// Name is the constraint's name.
	Name string `json:"name"`
	// Definition is the constraint as Postgres prints it, such as "CHECK ((age >= 0))".
	Definition string `json:"definition"`
}

// ReadSchema reads the shape of the database db reaches from Postgres's catalogs and returns it,
// for a tool that needs the tables and columns without a connection of its own: the generated
// application's schema command prints it as JSON. It reads the tables of the schemas on the
// connection's search_path, the ones the application's statements see, so another schema being
// made or dropped at the same time (another service, another test) neither shows nor fails it. It
// only reads, in four queries inside a read-only REPEATABLE READ transaction (or directly on db
// when db is already a transaction), so all four see one consistent snapshot, and returns the
// error of the first that fails. A nil db is an error saying to give the pool.
func ReadSchema(ctx context.Context, db DB) (Schema, error) {
	if db == nil {
		return Schema{}, errors.New("pg.ReadSchema: the DB is nil: give the pool")
	}
	q := db
	if _, inTx := db.(Tx); !inTx {
		if b, ok := db.(interface {
			BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
		}); ok {
			tx, err := b.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				return Schema{}, fmt.Errorf("pg.ReadSchema: begin: %w", err)
			}
			defer func() {
				c, cancel := cleanupCtx(ctx)
				defer cancel()
				tx.Rollback(c)
			}()
			q = tx
		}
	}
	byOID := map[int64]*SchemaTable{}
	var order []int64
	rows, err := q.Query(ctx, `
SELECT c.oid::int8, n.nspname, c.relname
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND n.nspname = ANY(current_schemas(false))
ORDER BY n.nspname, c.relname`)
	if err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: tables: %w", err)
	}
	for rows.Next() {
		var oid int64
		t := &SchemaTable{Columns: []SchemaColumn{}, PrimaryKey: []string{}, Unique: []SchemaUnique{}, ForeignKeys: []SchemaForeignKey{}, Indexes: []SchemaIndex{}, Checks: []SchemaCheck{}}
		if err := rows.Scan(&oid, &t.Schema, &t.Name); err != nil {
			rows.Close()
			return Schema{}, fmt.Errorf("pg.ReadSchema: tables: %w", err)
		}
		byOID[oid] = t
		order = append(order, oid)
	}
	if err := rows.Err(); err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: tables: %w", err)
	}

	rows, err = q.Query(ctx, `
SELECT a.attrelid::int8, a.attname::text, COALESCE(format_type(a.atttypid, a.atttypmod), ''), NOT a.attnotnull, COALESCE(pg_get_expr(d.adbin, d.adrelid), '')
FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attnum > 0 AND NOT a.attisdropped AND a.attrelid IN (SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p') AND n.nspname = ANY(current_schemas(false)))
ORDER BY a.attrelid, a.attnum`)
	if err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: columns: %w", err)
	}
	for rows.Next() {
		var oid int64
		var c SchemaColumn
		if err := rows.Scan(&oid, &c.Name, &c.Type, &c.Nullable, &c.Default); err != nil {
			rows.Close()
			return Schema{}, fmt.Errorf("pg.ReadSchema: columns: %w", err)
		}
		if t := byOID[oid]; t != nil {
			t.Columns = append(t.Columns, c)
		}
	}
	if err := rows.Err(); err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: columns: %w", err)
	}

	// Constraints: the columns of each come from its conkey and confkey, in constraint order.
	rows, err = q.Query(ctx, `
SELECT k.conrelid::int8, k.contype::text, k.conname::text,
  COALESCE((SELECT array_agg(a.attname::text ORDER BY u.ord) FROM unnest(k.conkey) WITH ORDINALITY u(attnum, ord) JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = u.attnum), '{}'::text[]),
  COALESCE(rn.nspname::text, ''), COALESCE(rc.relname::text, ''),
  COALESCE((SELECT array_agg(a.attname::text ORDER BY u.ord) FROM unnest(k.confkey) WITH ORDINALITY u(attnum, ord) JOIN pg_attribute a ON a.attrelid = k.confrelid AND a.attnum = u.attnum), '{}'::text[]),
  k.confdeltype::text, k.confupdtype::text, COALESCE(pg_get_constraintdef(k.oid), '')
FROM pg_constraint k
LEFT JOIN pg_class rc ON rc.oid = k.confrelid LEFT JOIN pg_namespace rn ON rn.oid = rc.relnamespace
WHERE k.contype IN ('p', 'u', 'f', 'c') AND k.conrelid IN (SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p') AND n.nspname = ANY(current_schemas(false)))
ORDER BY k.conrelid, k.conname`)
	if err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: constraints: %w", err)
	}
	for rows.Next() {
		var oid int64
		var kind, name, refSchema, refTable, onDel, onUpd, def string
		var cols, refCols []string
		if err := rows.Scan(&oid, &kind, &name, &cols, &refSchema, &refTable, &refCols, &onDel, &onUpd, &def); err != nil {
			rows.Close()
			return Schema{}, fmt.Errorf("pg.ReadSchema: constraints: %w", err)
		}
		t := byOID[oid]
		if t == nil {
			continue
		}
		switch kind {
		case "p":
			t.PrimaryKey = cols
		case "u":
			t.Unique = append(t.Unique, SchemaUnique{Name: name, Columns: cols})
		case "f":
			t.ForeignKeys = append(t.ForeignKeys, SchemaForeignKey{Name: name, Columns: cols, RefSchema: refSchema, RefTable: refTable, RefColumns: refCols, OnDelete: fkAction(onDel), OnUpdate: fkAction(onUpd)})
		case "c":
			t.Checks = append(t.Checks, SchemaCheck{Name: name, Definition: def})
		}
	}
	if err := rows.Err(); err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: constraints: %w", err)
	}

	rows, err = q.Query(ctx, `
SELECT i.indrelid::int8, ic.relname::text, i.indisunique, i.indisprimary, COALESCE(pg_get_indexdef(i.indexrelid), ''),
  COALESCE((SELECT array_agg(a.attname::text ORDER BY u.ord) FROM unnest(i.indkey::int2[]) WITH ORDINALITY u(attnum, ord) JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = u.attnum WHERE u.attnum > 0), '{}'::text[])
FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid
WHERE i.indrelid IN (SELECT c.oid FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p') AND n.nspname = ANY(current_schemas(false)))
ORDER BY i.indrelid, ic.relname`)
	if err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: indexes: %w", err)
	}
	for rows.Next() {
		var oid int64
		var x SchemaIndex
		if err := rows.Scan(&oid, &x.Name, &x.Unique, &x.Primary, &x.Definition, &x.Columns); err != nil {
			rows.Close()
			return Schema{}, fmt.Errorf("pg.ReadSchema: indexes: %w", err)
		}
		if t := byOID[oid]; t != nil {
			t.Indexes = append(t.Indexes, x)
		}
	}
	if err := rows.Err(); err != nil {
		return Schema{}, fmt.Errorf("pg.ReadSchema: indexes: %w", err)
	}

	s := Schema{Tables: make([]SchemaTable, 0, len(order))}
	for _, o := range order {
		s.Tables = append(s.Tables, *byOID[o])
	}
	return s, nil
}

// fkAction is the word of a pg_constraint action code.
func fkAction(c string) string {
	switch c {
	case "r":
		return "restrict"
	case "c":
		return "cascade"
	case "n":
		return "set null"
	case "d":
		return "set default"
	}
	return "no action"
}
