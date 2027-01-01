package studio

import (
	"strings"
	"testing"

	p "work-studio/pkg/agentprotocol"
)

// Trino returns all overloads from SHOW CREATE, in a different order
// from SHOW FUNCTIONS. Read each one over the read-only connection.
func TestTrinoRoutineDefinitions(t *testing.T) {
	if cfg := databaseServerFixture(t, "trino"); cfg.Database != "memory/default" {
		t.Skip("requires Trino's writable memory/default connector")
	}
	d, _ := openNativeDatabase(t, "trino")
	name := "ws_trino_" + p.ID()[:8]
	full := "memory.default." + name
	d.create("CREATE FUNCTION "+full+"(x bigint) RETURNS bigint RETURN x+1", "DROP FUNCTION "+full+"(bigint)")
	d.create("CREATE FUNCTION "+full+`(x integer, "order" decimal(12,3)) RETURNS double RETURN x+"order"`, "DROP FUNCTION "+full+"(integer, decimal(12,3))")
	req := p.DBRequest{Action: "objects", Catalog: "memory", Schema: "default", ObjectType: "FUNCTION", Search: name}
	objects := d.call(d.reader.SessionID, req).Objects
	expected := map[string]string{"(bigint)": "RETURNS bigint", "(integer, decimal(12,3))": "RETURNS double"}
	for _, obj := range objects {
		definition := d.call(d.reader.SessionID, p.DBRequest{Action: "ddl", Catalog: obj.Catalog,
			Schema: obj.Schema, ObjectType: obj.Type, Table: obj.Name, SpecificName: obj.SpecificName})
		want := expected[obj.SpecificName]
		if obj.Name != name || want == "" || !definition.NativeDDL || !strings.Contains(definition.DDL, want) {
			t.Fatalf("incorrect Trino overload for %s: %q", obj.SpecificName, definition.DDL)
		}
		delete(expected, obj.SpecificName)
	}
	if len(expected) != 0 {
		t.Fatalf("missing Trino overloads: %v", expected)
	}
}

// CockroachDB exposes routines via pg_proc but uses SHOW CREATE TRIGGER
// instead of pg_get_triggerdef. Check every object through the read-only peer.
func TestCockroachRoutineDefinitions(t *testing.T) {
	d, _ := openNativeDatabase(t, "cockroachdb")
	builtins := d.call(d.reader.SessionID, p.DBRequest{Action: "objects", Schema: "pg_catalog", ObjectType: "FUNCTION", Search: "lower"})
	found := false
	for _, obj := range builtins.Objects {
		if obj.Name != "lower" {
			continue
		}
		found = true
		detail := d.call(d.reader.SessionID, p.DBRequest{Action: "ddl", Schema: obj.Schema, Table: obj.Name, ObjectType: obj.Type, SpecificName: obj.SpecificName})
		if detail.NativeDDL || detail.DDL != "" || detail.Message == "" {
			t.Fatal("built-in should return its signature instead of executable SQL")
		}
	}
	if !found {
		t.Fatal("missing pg_catalog.lower")
	}
	table := "ws_cr_" + p.ID()[:8]
	fn, proc, trFn, trigger := table+"_f", table+"_p", table+"_tf", table+"_tr"
	d.create("CREATE TABLE "+table+" (v INT)", "DROP TABLE "+table)
	d.create("CREATE FUNCTION "+fn+"(a INT) RETURNS INT LANGUAGE SQL AS $$ SELECT a+1 $$", "DROP FUNCTION "+fn+"(INT)")
	d.create("CREATE FUNCTION "+fn+"(a STRING) RETURNS STRING LANGUAGE SQL AS $$ SELECT lower(a) $$", "DROP FUNCTION "+fn+"(STRING)")
	d.create("CREATE PROCEDURE "+proc+"() LANGUAGE SQL AS $$ INSERT INTO "+table+" VALUES (1) $$", "DROP PROCEDURE "+proc+"()")
	d.create("CREATE FUNCTION "+trFn+"() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$", "DROP FUNCTION "+trFn+"()")
	d.create("CREATE TRIGGER "+trigger+" BEFORE INSERT ON "+table+" FOR EACH ROW EXECUTE FUNCTION "+trFn+"()", "DROP TRIGGER "+trigger+" ON "+table)
	for kind, name := range map[string]string{"FUNCTION": fn, "PROCEDURE": proc, "TRIGGER": trigger} {
		req := p.DBRequest{Action: "objects", Catalog: d.reader.Catalog, Schema: d.reader.Schema, Search: name, ObjectType: kind}
		objects := d.call(d.reader.SessionID, req).Objects
		want := 1
		if kind == "FUNCTION" {
			want = 2
		}
		if len(objects) != want {
			t.Fatalf("%s list: %+v", kind, objects)
		}
		if kind == "TRIGGER" && objects[0].OwnerTable != table {
			t.Fatal("trigger lost table identity")
		}
		req.Action, req.Table, req.Search = "ddl", name, ""
		seen := map[string]bool{}
		for _, obj := range objects {
			req.OwnerTable, req.SpecificName = obj.OwnerTable, obj.SpecificName
			source := d.call(d.reader.SessionID, req)
			if !source.NativeDDL || !strings.Contains(source.DDL, name) || seen[source.DDL] {
				t.Fatalf("missing or duplicate %s definition", kind)
			}
			seen[source.DDL] = true
		}
	}
}
