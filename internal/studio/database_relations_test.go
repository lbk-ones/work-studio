package studio

import (
	"os"
	"slices"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// Exercise both metadata lanes with real JDBC and a file owned by the test.
// Include a self reference and a namesake table outside the requested schema.
func TestDatabaseRelationLookups(t *testing.T) {
	if os.Getenv("WORK_STUDIO_DATABASE_E2E") != "1" {
		t.Skip("set WORK_STUDIO_DATABASE_E2E=1 for local and Agent H2")
	}
	for _, mode := range []string{"local", "agent"} {
		t.Run(mode, func(t *testing.T) {
			var s *Studio
			id := agentruntime.LocalDatabaseID
			if mode == "local" {
				s, _ = localJDBCStudio(t)
			} else {
				s, id, _ = databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, FileAccess: true})
			}
			_, conn := connectTestDatabase(t, s, id, databaseServerSpec{Engine: "h2", Database: "relations", User: "sa", Password: p.ID()})
			if conn.Metadata == nil || !conn.Metadata.ExportedKeys {
				t.Fatal("missing reverse lookup capability")
			}
			run := func(q p.DBRequest) p.DBResponse {
				t.Helper()
				r, err := s.DatabaseRun(t.Context(), conn.SessionID, q)
				if err != nil {
					t.Fatal(q.Action, err)
				}
				return r
			}
			for _, sql := range []string{
				`CREATE SCHEMA "a.b"`,
				`CREATE TABLE "a.b".P (A INT, B INT, PRIMARY KEY(B,A))`,
				`CREATE TABLE PUBLIC.P (ID INT PRIMARY KEY, PARENT_ID INT REFERENCES PUBLIC.P(ID))`,
				`CREATE TABLE PUBLIC."C<&" (X INT, Y INT, CONSTRAINT "fk<&" FOREIGN KEY(Y,X) REFERENCES "a.b".P(B,A) ON DELETE CASCADE)`,
			} {
				run(p.DBRequest{Action: "query", SQL: sql})
			}
			req := p.DBRequest{Action: "exportedKeys", Table: "P", ObjectType: "TABLE", Schema: "a.b", Catalog: conn.Catalog, Lane: "meta"}
			keys := run(req).ForeignKeys
			if len(keys) != 1 || keys[0].Name != "fk<&" || keys[0].Table != "C<&" || keys[0].Schema != "PUBLIC" ||
				!slices.Equal(keys[0].Columns, []string{"Y", "X"}) || !slices.Equal(keys[0].ReferencedColumns, []string{"B", "A"}) || keys[0].OnDelete != "CASCADE" {
				t.Fatalf("cross-schema keys: %+v", keys)
			}
			req.Schema = "PUBLIC"
			if keys = run(req).ForeignKeys; len(keys) != 1 || keys[0].Table != "P" || keys[0].Schema != "PUBLIC" {
				t.Fatalf("self reference: %+v", keys)
			}
			req.Table, req.Action = "C<&", "importedKeys"
			if keys = run(req).ForeignKeys; len(keys) != 1 || keys[0].Table != "P" || keys[0].Schema != "a.b" {
				t.Fatalf("outgoing: %+v", keys)
			}
			req.Action = "ddl"
			if res := run(req); !res.NativeDDL || !strings.Contains(res.DDL, "fk<&") {
				t.Fatalf("lost original DDL: %s", res.DDL)
			}
		})
	}
}
