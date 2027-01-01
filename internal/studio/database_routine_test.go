package studio

import (
	"strings"
	"testing"

	p "work-studio/pkg/agentprotocol"
)

// Round-trip native definitions, including two otherwise indistinguishable
// PostgreSQL functions and a MySQL SHOW CREATE header with a DEFINER.
func TestDatabaseRoutineDefinitions(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.ReadOnly || cfg.Probe != "" || cfg.Engine != "postgresql" && cfg.Engine != "mysql" && cfg.Engine != "mariadb" && cfg.Engine != "highgo" {
		t.Skip("requires writable MySQL, MariaDB, PostgreSQL or HighGo")
	}
	d, _ := openNativeDatabase(t, cfg.Engine)
	if cfg.Engine == "postgresql" {
		t.Run("database event trigger", func(t *testing.T) {
			// Drop the event trigger before exercising other DDL in the parent.
			d := &nativeDatabase{t, d.s, d.writable, d.reader}
			if cellAt(d.read("SELECT current_setting('is_superuser')"), 0, 0) != "on" {
				t.Skip("creating a PostgreSQL event trigger requires superuser")
			}
			name := "ws_event_" + p.ID()[:8]
			d.create("CREATE FUNCTION "+name+"_fn() RETURNS event_trigger LANGUAGE plpgsql AS $$ BEGIN RETURN; END; $$", "DROP FUNCTION "+name+"_fn()")
			d.create("CREATE EVENT TRIGGER "+name+" ON ddl_command_start WHEN TAG IN ('CREATE TABLE') EXECUTE FUNCTION "+name+"_fn()", "DROP EVENT TRIGGER "+name)
			req := p.DBRequest{Action: "objects", Catalog: d.reader.Catalog, Search: name, ObjectType: "EVENT TRIGGER"}
			items := d.call(d.reader.SessionID, req).Objects
			if len(items) != 1 || items[0].Name != name || items[0].Schema != "" || items[0].OwnerTable != "" || items[0].Catalog != d.reader.Catalog {
				t.Fatalf("wrong database event trigger scope: %+v", items)
			}
			req.Action, req.Table, req.Search = "ddl", name, ""
			info := d.call(d.reader.SessionID, req)
			if info.NativeDDL || info.DDL != "" || !strings.Contains(info.Message, "CREATE TABLE") ||
				!strings.Contains(info.Message, name+"_fn") || !strings.Contains(info.Message, "ddl_command_start") {
				t.Fatalf("expected read-only event trigger details: %q", info.Message)
			}
		})
	}
	table := "ws_ddl_" + p.ID()[:8]
	d.create("CREATE TABLE "+table+" (v INTEGER)", "DROP TABLE "+table)
	fn, proc, trg := table+"_f", table+"_p", table+"_tr"
	pg := cfg.Engine == "postgresql" || cfg.Engine == "highgo"
	if pg {
		d.create("CREATE FUNCTION "+fn+"(v INTEGER) RETURNS INTEGER LANGUAGE plpgsql AS $f$ BEGIN IF v=0 THEN RETURN 10; END IF; RETURN v+1; END; $f$", "DROP FUNCTION "+fn+"(integer)")
		d.create("CREATE FUNCTION "+fn+"(v TEXT) RETURNS TEXT LANGUAGE sql AS $$ SELECT v || ';ok' $$", "DROP FUNCTION "+fn+"(text)")
		d.create("CREATE PROCEDURE "+proc+"() LANGUAGE plpgsql AS $proc$ BEGIN INSERT INTO "+table+" VALUES (1); PERFORM 'a;b'; END; $proc$", "DROP PROCEDURE "+proc+"()")
		d.create("CREATE FUNCTION "+trg+"_fn() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN NEW.v:=NEW.v+1; RETURN NEW; END; $$", "DROP FUNCTION "+trg+"_fn()")
		d.create("CREATE TRIGGER "+trg+" BEFORE INSERT ON "+table+" FOR EACH ROW EXECUTE FUNCTION "+trg+"_fn()", "DROP TRIGGER "+trg+" ON "+table)
	} else {
		d.create("CREATE FUNCTION "+fn+"(v INTEGER) RETURNS INTEGER DETERMINISTIC BEGIN IF v=0 THEN RETURN 10; END IF; RETURN v+1; END", "DROP FUNCTION "+fn)
		d.create("CREATE PROCEDURE "+proc+"() BEGIN DECLARE a VARCHAR(8) DEFAULT 'a;b'; INSERT INTO "+table+" VALUES (1); END", "DROP PROCEDURE "+proc)
		d.create("CREATE TRIGGER "+trg+" BEFORE INSERT ON "+table+" FOR EACH ROW BEGIN SET NEW.v = NEW.v+1; END", "DROP TRIGGER "+trg)
	}
	for kind, name := range map[string]string{"FUNCTION": fn, "PROCEDURE": proc, "TRIGGER": trg} {
		req := p.DBRequest{Action: "objects", Catalog: d.reader.Catalog, Schema: d.reader.Schema, Search: name, ObjectType: kind}
		objects := d.call(d.reader.SessionID, req).Objects
		if len(objects) == 0 || pg && kind == "FUNCTION" && len(objects) != 2 {
			t.Fatalf("bad %s list: %+v", kind, objects)
		}
		req.Action, req.Table, req.Search = "ddl", name, ""
		if pg && kind == "FUNCTION" {
			if _, err := d.s.DatabaseRun(t.Context(), d.reader.SessionID, req); err == nil {
				t.Fatal("ambiguous function resolved without a signature")
			}
		}
		for _, o := range objects {
			req.SpecificName, req.OwnerTable = o.SpecificName, o.OwnerTable
			source := d.call(d.reader.SessionID, req)
			if !source.NativeDDL || !strings.Contains(source.DDL, name) {
				t.Fatalf("wrong %s: %q", kind, source.DDL)
			}
			if !pg {
				d.exec("DROP " + kind + " " + name)
			} else if kind == "TRIGGER" {
				d.exec("DROP TRIGGER " + name + " ON " + table)
			}
			d.exec(strings.Replace(source.DDL, "RETURN v+1", "RETURN v+3", 1))
		}
	}
	d.exec("CALL " + proc + "()")
	d.check("SELECT v FROM "+table, "2")
	d.check("SELECT "+fn+"(2)", "5")
	if pg {
		d.check("SELECT "+fn+"('x'::text)", "x;ok")
		for suffix, decl := range map[string]string{"_enum": "AS ENUM ('a','it''s')", "_row": "AS (s text,n integer)"} {
			name := table + suffix
			d.create("CREATE TYPE "+name+" "+decl, "DROP TYPE "+name)
			source := d.call(d.reader.SessionID, p.DBRequest{Action: "ddl", Schema: d.reader.Schema, Table: name, ObjectType: "TYPE"})
			if source.NativeDDL || !strings.Contains(source.DDL, name) {
				t.Fatalf("missing type definition %q", source.DDL)
			}
			d.exec("DROP TYPE " + name)
			d.exec(source.DDL)
		}
	}
	index := table + "_ix"
	d.exec("CREATE UNIQUE INDEX " + index + " ON " + table + " (v DESC)")
	indexDDL := d.call(d.reader.SessionID, p.DBRequest{Action: "ddl", Catalog: d.reader.Catalog, Schema: d.reader.Schema, Table: index, ObjectType: "INDEX", OwnerTable: table})
	if indexDDL.NativeDDL != pg || !strings.Contains(indexDDL.DDL, index) {
		t.Fatalf("wrong index source: %s", indexDDL.DDL)
	}
	if pg {
		d.exec("DROP INDEX " + index)
	} else {
		d.exec("DROP INDEX " + index + " ON " + table)
	}
	d.exec(indexDDL.DDL)
}
