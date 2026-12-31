package dbworker

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	p "work-studio/pkg/agentprotocol"
)

func testUnsupportedKeys(t *testing.T, cfg Config, classes string) {
	// classes is the isolated temporary test cache, never an Agent's store.
	cmd := exec.CommandContext(t.Context(), "javac", "--release", "17", "-proc:none", "-d", classes, filepath.Join("testdata", "KeylessDriver.java"))
	cmd.Env = append(os.Environ(), javaEnv...)
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile partial driver: %v %s", err, log)
	}
	cfg.Class = "KeylessDriver"
	s, _, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run(t, s, p.DBRequest{Action: "query", SQL: "CREATE TABLE T (ID INT PRIMARY KEY, V VARCHAR(40))"})
	desc := run(t, s, p.DBRequest{Action: "describe", Table: "T"})
	if len(desc.Columns) != 2 || !desc.Columns[0].PrimaryKey || len(desc.Indexes) == 0 || len(desc.ForeignKeys) != 0 || !strings.Contains(desc.Message, "外键") {
		t.Fatalf("optional FK support blocked other metadata: %+v", desc)
	}
	t.Run("savepoint-lost", func(t *testing.T) { testLostSavepoint(t, s) })
}

// Both constraints point to the same table, and the primary key is in the
// reverse of declaration order. SQLite also omits the referenced columns of
// the second constraint and returns no constraint names.
func testForeignKeys(t *testing.T, s *Session, info p.DBResponse, engine string) {
	query := func(sql string) { t.Helper(); run(t, s, p.DBRequest{Action: "query", SQL: sql}) }
	catalog, schema := info.Catalog, info.Schema
	parent, child, index, target := "\"ref\".\"parent\"", "\"child\"", "\"idx_child\"", "\"ref\".\"parent\""
	refCols := "(\"parent_b\", \"parent_a\")"
	if engine == "sqlite" {
		query("ATTACH DATABASE ':memory:' AS \"ref\"")
		catalog, schema = "ref", ""
		child = "\"ref\".\"child\""
		index = "\"ref\".\"idx_child\""
		target = "\"parent\""
		refCols = ""
	} else {
		query("CREATE SCHEMA \"ref\"")
	}
	query("CREATE TABLE " + parent + " (\"parent_a\" INT NOT NULL, \"parent_b\" INT NOT NULL, PRIMARY KEY (\"parent_b\", \"parent_a\"))")
	query("CREATE TABLE " + child + " (" +
		"\"child_a\" INT, \"child_b\" INT, \"other_a\" INT, \"other_b\" INT, " +
		"CONSTRAINT \"fk pair\" FOREIGN KEY (\"child_b\", \"child_a\") REFERENCES " + target + " (\"parent_b\", \"parent_a\") ON UPDATE CASCADE ON DELETE SET NULL, " +
		"CONSTRAINT \"fk pair 2\" FOREIGN KEY (\"other_b\", \"other_a\") REFERENCES " + target + " " + refCols + " ON UPDATE SET NULL ON DELETE CASCADE)")
	query("CREATE INDEX " + index + " ON \"child\" (\"other_a\", \"child_b\")")
	req := p.DBRequest{Action: "describe", Catalog: catalog, Schema: schema, Table: "child", ObjectType: "TABLE"}
	details := run(t, s, req)
	if len(details.Columns) != 4 || len(details.ForeignKeys) != 2 || !slices.ContainsFunc(details.Indexes, func(idx p.DBIndex) bool {
		return idx.Name == "idx_child" && slices.Equal(idx.Columns, []string{"other_a", "child_b"})
	}) {
		t.Fatalf("structure: %+v", details)
	}
	for _, key := range details.ForeignKeys {
		if key.Table != "parent" || key.Catalog != catalog || !slices.Equal(key.ReferencedColumns, []string{"parent_b", "parent_a"}) {
			t.Fatalf("wrong FK target: %+v", key)
		}
		if engine == "h2" && key.Schema != "ref" || engine == "sqlite" && key.Schema != "" {
			t.Fatalf("wrong target namespace: %+v", key)
		}
		switch key.OnUpdate {
		case "CASCADE":
			if key.OnDelete != "SET NULL" || !slices.Equal(key.Columns, []string{"child_b", "child_a"}) || engine == "h2" && key.Name != "fk pair" {
				t.Fatalf("wrong first key: %+v", key)
			}
		case "SET NULL":
			if key.OnDelete != "CASCADE" || !slices.Equal(key.Columns, []string{"other_b", "other_a"}) || engine == "h2" && key.Name != "fk pair 2" {
				t.Fatalf("wrong second key: %+v", key)
			}
		default:
			t.Fatalf("missing update rule: %+v", key)
		}
	}
	if engine == "h2" {
		if info.Metadata == nil || !info.Metadata.ExportedKeys {
			t.Fatal("H2 did not negotiate reverse foreign key lookup")
		}
		check := req
		check.Action = "importedKeys"
		if edges := run(t, s, check); len(edges.ForeignKeys) != 2 || len(edges.Columns)+len(edges.Indexes) != 0 {
			t.Fatalf("expected a lightweight outgoing lookup: %+v", edges)
		}
		check.Action, check.Table, check.Schema = "exportedKeys", "parent", "ref"
		inbound := run(t, s, check)
		if len(inbound.ForeignKeys) != 2 || inbound.Truncated || inbound.DDL != "" {
			t.Fatalf("reverse lookup: %+v", inbound)
		}
		for _, key := range inbound.ForeignKeys {
			if key.Table != "child" || key.Schema != schema || key.Catalog != catalog ||
				!slices.ContainsFunc(details.ForeignKeys, func(out p.DBForeignKey) bool {
					return out.Name == key.Name && out.OnDelete == key.OnDelete && out.OnUpdate == key.OnUpdate &&
						slices.Equal(out.Columns, key.Columns) && slices.Equal(out.ReferencedColumns, key.ReferencedColumns)
				}) {
				t.Fatalf("wrong reverse direction, column ordering or rules: %+v", key)
			}
		}
		check.Schema = schema
		if wrong := run(t, s, check); len(wrong.ForeignKeys) != 0 {
			t.Fatalf("unexpected cross-schema matches: %+v", wrong)
		}
		check.Table = ""
		if _, err := s.Call(t.Context(), check); err == nil {
			t.Error("accepted an unscoped lookup")
		}
		run(t, s, p.DBRequest{Action: "begin"})
		req.Action = "ddl"
		ddl := run(t, s, req)
		run(t, s, p.DBRequest{Action: "rollback"})
		if ddl.NativeDDL || !strings.Contains(ddl.DDL, "CONSTRAINT \"fk pair\" FOREIGN KEY (\"child_b\", \"child_a\") REFERENCES \"ref\".\"parent\" (\"parent_b\", \"parent_a\") ON UPDATE CASCADE ON DELETE SET NULL") {
			t.Fatalf("missing foreign key in reconstructed DDL: %s", ddl.DDL)
		}
	} else {
		if info.Metadata == nil || info.Metadata.ExportedKeys {
			t.Error("SQLite must not trigger an unbounded reverse scan")
		}
		check := req
		check.Action = "exportedKeys"
		if _, err := s.Call(t.Context(), check); err == nil {
			t.Error("accepted an unsupported lookup")
		}
		query("CREATE TABLE \"ref\".\"unresolved\" (\"value\" INT REFERENCES \"missing_parent\")")
		req.Table = "unresolved"
		details = run(t, s, req)
		if len(details.Columns) != 1 || len(details.ForeignKeys) != 1 || details.ForeignKeys[0].ReferencedColumns[0] != "" || details.ForeignKeys[0].OnUpdate != "NO ACTION" {
			t.Fatalf("missing implicit reference: %+v", details)
		}
	}
}
