package dbworker

import (
	"strings"
	"testing"

	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

func TestMySQLViewSourcesGate(t *testing.T) {
	for _, version := range []string{"8.0.13", "8.0.44-commercial", "8.4.13", "9.1.0", "10.3.0"} {
		if !supportsViewSources("mysql", version) {
			t.Errorf("supported MySQL version rejected: %s", version)
		}
	}
	for _, version := range []string{"", "5.7.20", "8.0", "8.0.12", "8.0.1bad", "MySQL unknown", "11.3.1-MariaDB", "8.4.0-TiDB-v9"} {
		if supportsViewSources("mysql", version) {
			t.Errorf("unsupported MySQL version accepted: %s", version)
		}
	}
	req := p.DBRequest{Action: "viewSources", ObjectType: "VIEW", Catalog: "db", Table: "v'iew", Lane: "meta"}
	for _, engine := range []string{"mariadb", "tidb", "starrocks", "doris", "postgresql", "generic"} {
		if supportsViewSources(engine, "8.4.13") || dbdrivers.ValidViewSources(engine, req) {
			t.Errorf("unexpected view lookup on %s", engine)
		}
	}
	if !dbdrivers.ValidViewSources("mysql", req) {
		t.Fatal("qualified metadata lookup rejected")
	}
	unavailable := &Session{engine: "mysql"}
	if _, err := unavailable.Call(t.Context(), req); err == nil {
		t.Fatal("accepted action without version negotiation")
	}
	available := &Session{engine: "mysql", viewSources: true}
	for _, change := range []func(*p.DBRequest){
		func(q *p.DBRequest) { q.SQL = "SELECT 1" },
		func(q *p.DBRequest) { q.Params = []*string{nil} },
		func(q *p.DBRequest) { q.Edits = []p.DBGridEdit{{SQL: "SELECT 1"}} },
		func(q *p.DBRequest) { q.Catalog = "" },
		func(q *p.DBRequest) { q.Table = strings.Repeat("x", 257) },
		func(q *p.DBRequest) { q.Schema = "other" },
		func(q *p.DBRequest) { q.Lane = "pin:1" },
		func(q *p.DBRequest) { q.Lane = "read:sample" },
		func(q *p.DBRequest) { q.ObjectType = "TABLE" },
		func(q *p.DBRequest) { q.Cursor = "cursor" },
		func(q *p.DBRequest) { q.Sticky = true },
		func(q *p.DBRequest) { q.Limit = 1 },
		func(q *p.DBRequest) { q.ExpectTransaction = true },
	} {
		bad := req
		change(&bad)
		if dbdrivers.ValidViewSources("mysql", bad) {
			t.Fatalf("unexpected fields allowed: %+v", bad)
		}
		if _, err := available.Call(t.Context(), bad); err == nil {
			t.Fatal("invalid request reached physical worker")
		}
	}
}
