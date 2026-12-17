package pg

import (
	"strings"
	"testing"
	"time"
)

// docs is a table made in the test's own transaction, with the trigger an updated field asks for.
const docsTable = `
CREATE TABLE docs (
	id         bigserial PRIMARY KEY,
	title      text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at := clock_timestamp(); RETURN NEW; END $$;
CREATE TRIGGER docs_updated_at BEFORE UPDATE ON docs FOR EACH ROW EXECUTE FUNCTION set_updated_at();
`

type Doc struct {
	ID        int64 `db:",default"`
	Title     string
	CreatedAt time.Time `db:",default"`
	UpdatedAt time.Time `db:",updated"`
}

func TestAnUpdatedFieldIsNeverWrittenAndTheDatabaseSetsItOnInsertUpdateAndADeclaredStatement(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, docsTable); err != nil {
		t.Fatal(err)
	}
	docs := NewTable[Doc]("docs")
	rename := NewStatement(`UPDATE docs SET title = $1, updated_at = '2000-01-01' WHERE id = $2`)
	byID := NewQuery[Doc](`SELECT id, title, created_at, updated_at FROM docs WHERE id = $1`)
	var err error
	withOnly(t, []declared{docs, rename, byID}, func() { err = checkDecls(ctx, db) })
	if err != nil {
		t.Fatalf("Check refused a table with the default and the trigger: %v", err)
	}
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	d, err := docs.Insert(ctx, db, Doc{Title: "a", UpdatedAt: old})
	if err != nil {
		t.Fatal(err)
	}
	if d.UpdatedAt.IsZero() || d.UpdatedAt.Equal(old) {
		t.Fatalf("Insert wrote the field or did not read it back: updated_at = %v", d.UpdatedAt)
	}
	inserted := d.UpdatedAt
	d.Title, d.UpdatedAt = "b", old
	u, err := docs.Update(ctx, db, d)
	if err != nil {
		t.Fatal(err)
	}
	if u.Title != "b" || !u.UpdatedAt.After(inserted) {
		t.Fatalf("Update = %+v; want the title written and updated_at moved past %v by the trigger, not %v", u, inserted, old)
	}
	if err := rename.ExecOne(ctx, db, "c", d.ID); err != nil {
		t.Fatal(err)
	}
	r, err := byID.One(ctx, db, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "c" || !r.UpdatedAt.After(u.UpdatedAt) {
		t.Fatalf("a declared Statement's update = %+v; want updated_at set by the trigger past %v, whatever the statement wrote", r, u.UpdatedAt)
	}
}

type docNoDefault struct {
	ID        int64 `db:",default"`
	Title     string
	UpdatedAt time.Time `db:",updated"`
}

func TestCheckRefusesAnUpdatedFieldWithNoDefaultOrNoTriggerAndGivesTheSQLOfTheTrigger(t *testing.T) {
	cases := []struct {
		name, ddl string
		want      []string
	}{
		{
			name: "no trigger",
			ddl:  `CREATE TABLE docs (id bigserial PRIMARY KEY, title text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now());`,
			want: []string{`docNoDefault.UpdatedAt is tagged updated, and docs has no BEFORE UPDATE row trigger that sets the column "updated_at"`, `CREATE TRIGGER docs_updated_at BEFORE UPDATE ON docs FOR EACH ROW EXECUTE FUNCTION set_updated_at();`},
		},
		{
			name: "no default",
			ddl: `CREATE TABLE docs (id bigserial PRIMARY KEY, title text NOT NULL, updated_at timestamptz);
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at := now(); RETURN NEW; END $$;
CREATE TRIGGER docs_updated_at BEFORE UPDATE ON docs FOR EACH ROW EXECUTE FUNCTION set_updated_at();`,
			want: []string{`docNoDefault.UpdatedAt is tagged updated, and the column "updated_at" of docs has no default`, `DEFAULT now()`},
		},
		{
			name: "an AFTER trigger",
			ddl: `CREATE TABLE docs (id bigserial PRIMARY KEY, title text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now());
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at := now(); RETURN NEW; END $$;
CREATE TRIGGER docs_updated_at AFTER UPDATE ON docs FOR EACH ROW EXECUTE FUNCTION set_updated_at();`,
			want: []string{`has no BEFORE UPDATE row trigger that sets the column "updated_at"`},
		},
		{
			name: "a trigger on some columns only",
			ddl: `CREATE TABLE docs (id bigserial PRIMARY KEY, title text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now());
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at := now(); RETURN NEW; END $$;
CREATE TRIGGER docs_updated_at BEFORE UPDATE OF title ON docs FOR EACH ROW EXECUTE FUNCTION set_updated_at();`,
			want: []string{`has no BEFORE UPDATE row trigger that sets the column "updated_at"`},
		},
		{
			name: "a trigger with a WHEN",
			ddl: `CREATE TABLE docs (id bigserial PRIMARY KEY, title text NOT NULL, updated_at timestamptz NOT NULL DEFAULT now());
CREATE FUNCTION set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at := now(); RETURN NEW; END $$;
CREATE TRIGGER docs_updated_at BEFORE UPDATE ON docs FOR EACH ROW WHEN (OLD.title IS DISTINCT FROM NEW.title) EXECUTE FUNCTION set_updated_at();`,
			want: []string{`has no BEFORE UPDATE row trigger that sets the column "updated_at"`},
		},
		{
			name: "a trigger that sets another column",
			ddl: `CREATE TABLE docs (id bigserial PRIMARY KEY, title text NOT NULL, changed_at timestamptz, updated_at timestamptz NOT NULL DEFAULT now());
CREATE FUNCTION set_changed_at() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.changed_at := now(); RETURN NEW; END $$;
CREATE TRIGGER docs_changed_at BEFORE UPDATE ON docs FOR EACH ROW EXECUTE FUNCTION set_changed_at();`,
			want: []string{`has no BEFORE UPDATE row trigger that sets the column "updated_at"`},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := begin(t)
			if _, err := db.Exec(ctx, c.ddl); err != nil {
				t.Fatal(err)
			}
			var err error
			withOnly(t, nil, func() {
				docs := NewTable[docNoDefault]("docs")
				err = checkDecls(ctx, db)
				_ = docs
			})
			mustContain(t, err, c.want...)
		})
	}
}

type updatedKey struct {
	ID int64 `db:",key,updated"`
}

type updatedDefault struct {
	ID int64
	At time.Time `db:",default,updated"`
}

func TestATagOfUpdatedWithKeyOrDefaultIsRefusedNamingTheField(t *testing.T) {
	for _, c := range []struct {
		name string
		make func()
		want string
	}{
		{"key", func() { NewTable[updatedKey]("x") }, "updatedKey.ID is tagged updated with key or default"},
		{"default", func() { NewTable[updatedDefault]("x") }, "updatedDefault.At is tagged updated with key or default"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				p := recover()
				err, _ := p.(error)
				if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "updated_test.go:") {
					t.Fatalf("NewTable panicked with %v; want an error naming the line and containing %q", p, c.want)
				}
			}()
			withOnly(t, nil, c.make)
		})
	}
}

func TestCheckAcceptsGenericUpdatedTriggerUsingTriggerArgs(t *testing.T) {
	db := begin(t)
	if _, err := db.Exec(ctx, `
CREATE TABLE gen_docs (
	id         bigserial PRIMARY KEY,
	title      text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE FUNCTION set_timestamp_arg() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	-- Generic function referencing TG_ARGV[0] rather than the column name directly.
	IF TG_ARGV[0] = 'updated_at' THEN
		NEW := jsonb_populate_record(NEW, jsonb_build_object(TG_ARGV[0], clock_timestamp()));
	END IF;
	RETURN NEW;
END $$;
CREATE FUNCTION set_timestamp_generic() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	NEW := jsonb_populate_record(NEW, jsonb_build_object(TG_ARGV[0], clock_timestamp()));
	RETURN NEW;
END $$;
CREATE TRIGGER gen_docs_upd BEFORE UPDATE ON gen_docs FOR EACH ROW EXECUTE FUNCTION set_timestamp_generic('updated_at');
`); err != nil {
		t.Fatal(err)
	}
	var err error
	withOnly(t, nil, func() {
		NewTable[Doc]("gen_docs")
		err = checkDecls(ctx, db)
	})
	if err != nil {
		t.Fatalf("Check refused generic updated trigger passing column via trigger args: %v", err)
	}
}
