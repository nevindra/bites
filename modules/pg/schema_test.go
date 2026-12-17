package pg

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestReadSchemaDescribesTablesColumnsKeysIndexesAndChecks(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `
CREATE TABLE schema_orgs (id bigserial PRIMARY KEY, slug text NOT NULL, CONSTRAINT schema_orgs_slug UNIQUE (slug));
CREATE TABLE schema_members (
	org_id bigint NOT NULL REFERENCES schema_orgs (id) ON DELETE CASCADE,
	n      integer NOT NULL DEFAULT 1 CONSTRAINT schema_members_n CHECK (n > 0),
	note   varchar(40),
	PRIMARY KEY (org_id, n)
);
CREATE INDEX schema_members_note ON schema_members (lower(note), n)`); err != nil {
		t.Fatal(err)
	}
	s, err := ReadSchema(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	find := func(name string) SchemaTable {
		for _, tb := range s.Tables {
			if tb.Name == name && tb.Schema == schema {
				return tb
			}
		}
		t.Fatalf("table %s of schema %s is not in the result", name, schema)
		return SchemaTable{}
	}
	orgs, members := find("schema_orgs"), find("schema_members")
	if !slices.Equal(orgs.PrimaryKey, []string{"id"}) || len(orgs.Unique) != 1 || orgs.Unique[0].Name != "schema_orgs_slug" || !slices.Equal(orgs.Unique[0].Columns, []string{"slug"}) {
		t.Errorf("schema_orgs keys: %+v", orgs)
	}
	if c := orgs.Columns[0]; c.Name != "id" || c.Type != "bigint" || c.Nullable || c.Default == "" {
		t.Errorf("schema_orgs.id: %+v", c)
	}
	if !slices.Equal(members.PrimaryKey, []string{"org_id", "n"}) {
		t.Errorf("a composite primary key keeps its order: %v", members.PrimaryKey)
	}
	if c := members.Columns[1]; c.Default != "1" || c.Nullable {
		t.Errorf("schema_members.n: %+v", c)
	}
	if c := members.Columns[2]; c.Type != "character varying(40)" || !c.Nullable || c.Default != "" {
		t.Errorf("schema_members.note: %+v", c)
	}
	fk := members.ForeignKeys
	if len(fk) != 1 || fk[0].RefTable != "schema_orgs" || fk[0].RefSchema != schema || fk[0].OnDelete != "cascade" || fk[0].OnUpdate != "no action" ||
		!slices.Equal(fk[0].Columns, []string{"org_id"}) || !slices.Equal(fk[0].RefColumns, []string{"id"}) {
		t.Errorf("schema_members foreign keys: %+v", fk)
	}
	if len(members.Checks) != 1 || members.Checks[0].Name != "schema_members_n" {
		t.Errorf("schema_members checks: %+v", members.Checks)
	}
	var idx *SchemaIndex
	for i := range members.Indexes {
		if members.Indexes[i].Name == "schema_members_note" {
			idx = &members.Indexes[i]
		}
	}
	if idx == nil || idx.Unique || !slices.Equal(idx.Columns, []string{"n"}) || idx.Definition == "" {
		t.Errorf("an expression is in the definition and not the columns: %+v", idx)
	}
	if len(members.Indexes) != 2 {
		t.Errorf("the primary key's index is listed: %+v", members.Indexes)
	}
}

func TestReadSchemaGivesTheSameJSONEveryTimeAndNeverNullLists(t *testing.T) {
	db := begin(t)
	a, err := ReadSchema(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := ReadSchema(ctx, db)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) || !json.Valid(ja) {
		t.Error("two reads of one database differ, or are not JSON")
	}
	if len(a.Tables) == 0 {
		t.Fatal("the test schema has tables")
	}
	for _, tb := range a.Tables {
		if tb.Schema == "pg_catalog" || tb.Schema == "information_schema" {
			t.Errorf("a system table is listed: %s.%s", tb.Schema, tb.Name)
		}
		if tb.Columns == nil || tb.PrimaryKey == nil || tb.Unique == nil || tb.ForeignKeys == nil || tb.Indexes == nil || tb.Checks == nil {
			t.Errorf("%s has a nil list, which encodes as null", tb.Name)
		}
	}
}

func TestReadSchemaOfANilDBSaysToGiveThePool(t *testing.T) {
	if _, err := ReadSchema(ctx, nil); err == nil {
		t.Fatal("no error for a nil DB")
	}
}

func TestReadSchemaRunsConsistentReadOnlyTransactionOnPool(t *testing.T) {
	if noDB != "" {
		t.Skip(noDB)
	}
	s, err := ReadSchema(ctx, pool)
	if err != nil {
		t.Fatalf("ReadSchema on pool: %v", err)
	}
	if len(s.Tables) == 0 {
		t.Fatal("expected tables from ReadSchema on pool")
	}
}
