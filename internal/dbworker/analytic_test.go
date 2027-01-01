package dbworker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	p "work-studio/pkg/agentprotocol"
)

// The two catalogs have a database with the same name. The offline driver
// only accepts the correctly scoped SQL, including quoted identifiers.
func testCatalogDatabase(t *testing.T, cache string) {
	classes := t.TempDir()
	jar := filepath.Join(t.TempDir(), "analytic.jar")
	for _, args := range [][]string{
		{"javac", "--release", "17", "-proc:none", "-d", classes, filepath.Join("testdata", "AnalyticDriver.java")},
		{"jar", "--create", "--file", jar, "-C", classes, "."},
	} {
		cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
		cmd.Env = append(os.Environ(), javaEnv...)
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", args[0], err, log)
		}
	}
	for _, engine := range []string{"doris", "starrocks"} {
		t.Run(engine, func(t *testing.T) {
			parent, switchSQL := "internal", "SWITCH `lake``x`"
			if engine == "starrocks" {
				parent, switchSQL = "default_catalog", "SET CATALOG `lake``x`"
			}
			s, info, err := Open(t.Context(), Config{
				CacheDir: cache, Engine: engine, URL: "jdbc:fixture:" + engine,
				Class: "org.apache.arrow.fixture.AnalyticDriver", Jars: []string{jar},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if engine == "doris" {
				for _, sql := range []string{"SHOW FRONTENDS", "SHOW BACKENDS", "SHOW FULL PROCESSLIST", `SHOW PROC "/current_queries"`, `SHOW PROC "/statistic"`} {
					response := run(t, s, p.DBRequest{Action: "pooledRead", SQL: sql})
					if len(response.Rows) != 1 || *response.Rows[0][0] != sql || response.Schema != parent || response.Catalog != "sales" {
						t.Fatalf("unexpected inspection result: %+v", response)
					}
				}
			}
			levels := info.Metadata.Namespaces
			if info.Catalog != "sales" || info.Schema != parent || len(levels) != 2 ||
				levels[0].Field != "schema" || !levels[0].Selectable || levels[1].Field != "catalog" || !levels[1].Selectable {
				t.Fatalf("unexpected connection: %s/%s %+v", info.Schema, info.Catalog, levels)
			}
			only := func(q p.DBRequest) p.DBObject {
				t.Helper()
				got := run(t, s, q)
				if got.Catalog != "sales" || got.Schema != parent || len(got.Objects) != 1 || got.More {
					t.Fatalf("%s changed context or returned the wrong page: %+v", q.Action, got)
				}
				return got.Objects[0]
			}
			page := run(t, s, p.DBRequest{Action: "schemas", Limit: 1})
			if !page.More || len(page.Objects) != 1 || page.Objects[0].Name != parent {
				t.Fatalf("invalid catalog page: %+v", page)
			}
			external := only(p.DBRequest{Action: "schemas", Limit: 1, Offset: 1})
			if external.Name != "lake`x" || external.Schema != external.Name || external.Type != "CATALOG" {
				t.Fatalf("invalid external catalog: %+v", external)
			}
			db := only(p.DBRequest{Action: "catalogs", Schema: external.Schema, Search: "SALE"})
			obj := only(p.DBRequest{Action: "tables", Catalog: db.Catalog, Schema: db.Schema, Table: "orders"})
			if obj.Catalog != "sales" || obj.Schema != external.Name || obj.Type != "TABLE" || obj.Name != "orders" {
				t.Fatalf("invalid external table: %+v", obj)
			}
			if _, err := s.Call(t.Context(), p.DBRequest{Action: "tables", Schema: external.Schema}); err == nil {
				t.Error("inherited the default database across catalogs")
			}
			q := p.DBRequest{Action: "objects", Catalog: obj.Catalog, Schema: obj.Schema, ObjectType: "ROLE"}
			if role := only(q); role != (p.DBObject{Name: "reader", Type: "ROLE"}) {
				t.Errorf("role included local context or grants: %+v", role)
			}
			q.ObjectType = "FUNCTION"
			if result, err := s.Call(t.Context(), q); err == nil || result.SQLState != "0A000" {
				t.Error("expected external functions to be unsupported")
			}
			fn := only(p.DBRequest{Action: "objects", ObjectType: "FUNCTION", Catalog: "sales"})
			if fn.Schema != parent || fn.Name != "local_fn" || fn.SpecificName != "local_fn(int)" {
				t.Errorf("missing function catalog or signature: %+v", fn)
			}
			localDDL := p.DBRequest{Action: "ddl", ObjectType: fn.Type, Catalog: fn.Catalog, Schema: fn.Schema, Table: fn.Name, SpecificName: fn.SpecificName}
			if ddl := run(t, s, localDDL); !ddl.NativeDDL || !strings.Contains(ddl.DDL, "abs(a)") {
				t.Fatalf("missing local function: %+v", ddl)
			}
			if engine == "doris" {
				changed := p.DBRequest{Action: "ddl", ObjectType: "FUNCTION", Table: "changed", Catalog: "sales", SpecificName: "changed(int)"}
				if got := run(t, s, changed); got.NativeDDL || got.DDL != "" || !strings.Contains(got.Message, changed.SpecificName) {
					t.Fatalf("accepted a different overload from SHOW CREATE: %+v", got)
				}
				localDDL.Catalog = "archive"
				if details := run(t, s, localDDL); details.DDL != "" || !strings.Contains(details.Message, fn.SpecificName) {
					t.Fatalf("wrong definition for another database: %+v", details)
				}
				proc := only(p.DBRequest{Action: "objects", ObjectType: "PROCEDURE", Catalog: "sales"})
				if proc.Name != "sales_p" || proc.Schema != parent || proc.Catalog != "sales" {
					t.Fatalf("procedure from wrong database: %+v", proc)
				}
				ddl := run(t, s, p.DBRequest{Action: "ddl", Table: proc.Name, ObjectType: proc.Type, Catalog: proc.Catalog, Schema: proc.Schema})
				if !ddl.NativeDDL || ddl.DDL != "CREATE PROCEDURE sales_p() SELECT 1" {
					t.Fatalf("wrong procedure output: %+v", ddl)
				}
				archive := only(p.DBRequest{Action: "objects", ObjectType: "PROCEDURE", Catalog: "archive"})
				if archive.Name != "archive_p" || archive.Schema != parent || archive.Catalog != "archive" {
					t.Fatalf("procedure from wrong catalog: %+v", archive)
				}
			}
			// Even when browsing an external catalog, a global function
			// has no parent. The same-named local function must not win.
			globals := p.DBRequest{Action: "objects", ObjectType: "GLOBAL FUNCTION", Catalog: obj.Catalog, Schema: obj.Schema, Search: "LOCAL_FN", Limit: 1}
			first := run(t, s, globals)
			if len(first.Objects) != 1 || !first.More || first.Objects[0].SpecificName != "local_fn(bigint)" {
				t.Fatalf("missing first overload: %+v", first)
			}
			globals.Offset = 1
			global := only(globals)
			if global.Name != fn.Name || global.Catalog != "" || global.Schema != "" || global.Type != globals.ObjectType ||
				global.SpecificName != "local_fn(decimalv3(18,3), bigint)" || strings.Contains(global.Comment, "private") {
				t.Fatalf("wrong global identity: %+v", global)
			}
			create := p.DBRequest{Action: "ddl", ObjectType: global.Type, Table: global.Name, SpecificName: global.SpecificName}
			if ddl := run(t, s, create); !ddl.NativeDDL || !strings.HasPrefix(ddl.DDL, "CREATE GLOBAL ALIAS FUNCTION "+global.SpecificName) {
				t.Fatalf("missing global definition: %+v", ddl)
			}
			create.SpecificName = first.Objects[0].SpecificName
			if details := run(t, s, create); details.DDL != "" || !strings.Contains(details.Message, create.SpecificName) {
				t.Fatalf("signature lost when SHOW CREATE is unavailable: %+v", details)
			}
			for _, signature := range []string{"", "local_fn(int)", "local_fn(int); SELECT 1"} {
				create.SpecificName = signature
				if _, err := s.Call(t.Context(), create); err == nil {
					t.Errorf("accepted ambiguous or stale function signature %q", signature)
				}
			}
			q.Table, q.ObjectType, q.Action = obj.Name, obj.Type, "describe"
			if desc := run(t, s, q); len(desc.Columns) != 1 || desc.Columns[0].Name != "id" || len(desc.ForeignKeys) != 0 {
				t.Errorf("external table leaked local metadata: %+v", desc)
			}
			if engine == "starrocks" {
				legacy := p.DBRequest{Action: "describe", Table: "archive_link", Catalog: "sales"}
				if keys := run(t, s, legacy).ForeignKeys; len(keys) != 1 || keys[0].Schema != parent || keys[0].Catalog != "archive" {
					t.Errorf("legacy lookup lost the parent catalog of an internal reference: %+v", keys)
				}
			}
			q.Action = "ddl"
			if ddl := run(t, s, q); !ddl.NativeDDL || ddl.DDL != "CREATE TABLE orders (id INT)" {
				t.Errorf("unexpected DDL: %+v", ddl)
			}
			const target = "`lake``x`.`sales`.`orders`"
			q.Action, q.SQL, q.Limit = "browse", "SELECT * FROM "+target, 1
			if r := run(t, s, q); len(r.Rows) != 1 || *r.Rows[0][0] != "42" {
				t.Errorf("unexpected rows: %+v", r.Rows)
			}
			q.SQL = "SELECT * FROM `sales`.`orders`"
			if _, err := s.Call(t.Context(), q); err == nil {
				t.Error("browse accepted a different table")
			}
			if engine == "doris" {
				run(t, s, p.DBRequest{Action: "batch", SQL: "INSERT INTO " + target + " (`id`) VALUES (?)",
					ParamTypes: []string{"INT"}, Batch: [][]*string{{val("42")}}})
			}
			cfg := Config{CacheDir: cache, Engine: engine, URL: "jdbc:fixture:" + engine,
				Class: "org.apache.arrow.fixture.AnalyticDriver", Jars: []string{jar}, ReadOnly: true}
			ro, _, err := Open(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer ro.Close()
			if _, err := ro.Call(t.Context(), p.DBRequest{Action: "query", SQL: switchSQL}); err == nil {
				t.Fatal("read-only connection accepted arbitrary session SQL")
			}
			scope := p.DBRequest{Action: "setScope", Schema: external.Schema, Catalog: db.Catalog}
			if r := run(t, ro, scope); r.Schema != external.Schema || r.Catalog != "sales" || r.Metadata == nil || len(r.Metadata.Namespaces) != 2 {
				t.Fatalf("qualified switch did not refresh scope: %+v", r)
			}
			scope.Catalog = "no_op"
			if r, err := ro.Call(t.Context(), scope); err == nil || r.SQLState != "08006" {
				t.Fatal("accepted an unconfirmed database change")
			}
			if r := run(t, s, p.DBRequest{Action: "query", SQL: switchSQL}); r.Schema != external.Schema || r.Catalog != "" || r.Metadata == nil {
				t.Errorf("switch did not refresh namespace: %+v", r)
			}
		})
	}
}
