package studio

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"work-studio/internal/queryclock"
	p "work-studio/pkg/agentprotocol"
)

// Run against an explicitly selected disposable database. Measure the existing
// WSS and JDBC request path without UI work or connection establishment.
// This compares distributions, with no timing threshold on a shared machine.
func TestDatabasePanelLatency(t *testing.T) {
	warmup, samples := 15, 100
	switch os.Getenv("WORK_STUDIO_DATABASE_BENCH") {
	case "1":
	case "long":
		warmup, samples = 120, 1000
	default:
		t.Skip("set WORK_STUDIO_DATABASE_BENCH=1 to measure warm JDBC requests")
	}
	cfg := databaseServerFixture(t, "")
	if cfg.Engine != "mysql" && cfg.Engine != "postgresql" {
		t.Skip("requires a disposable MySQL or PostgreSQL database")
	}
	d, _ := openNativeDatabase(t, cfg.Engine)
	table := "ws_lat" + strings.ToLower(p.ID()[:10])
	d.create("CREATE TABLE "+table+" (id INTEGER PRIMARY KEY,tag VARCHAR(96),amount DECIMAL(22,4),ts TIMESTAMP(3),dt DATE)", "DROP TABLE "+table)
	const pageSize = 200
	vals := make([]string, 300)
	for i := range vals {
		vals[i] = fmt.Sprintf("(%d,'alpha-part-汉字-payload-for-select-0123456789-abcdef',9007199254740993.1234,'2025-03-21 14:15:16.123','2025-03-21')", i)
	}
	d.exec("INSERT INTO " + table + " VALUES " + strings.Join(vals, ","))
	cases := []struct {
		name  string
		req   p.DBRequest
		valid func(p.DBResponse) bool
	}{
		{"one", p.DBRequest{Action: "query", SQL: "SELECT 1", Limit: pageSize}, func(r p.DBResponse) bool { return cellAt(r, 0, 0) == "1" }},
		{"grid", p.DBRequest{Action: "query", SQL: "SELECT * FROM " + table + " ORDER BY id LIMIT 200", Limit: pageSize}, func(r p.DBResponse) bool {
			return len(r.Rows) == pageSize && cellAt(r, pageSize-1, 2) == "9007199254740993.1234"
		}},
		{"describe", p.DBRequest{
			Action: "describe", ObjectType: "TABLE", Table: table, Catalog: d.reader.Catalog, Schema: d.reader.Schema,
		}, func(r p.DBResponse) bool { return len(r.Columns) == 5 }},
	}
	for _, tc := range cases {
		times := make([]float64, samples)
		for j := -warmup; j < len(times); j++ {
			// On Windows a cached query can finish within a single system tick.
			start := queryclock.Now()
			r := d.call(d.reader.SessionID, tc.req)
			elapsed := float64(queryclock.Since(start).Microseconds()) / 1000
			if !r.ReadOnly || r.Truncated || r.More || r.Cursor != "" || !tc.valid(r) {
				t.Fatal("wrong response", tc.name, len(r.Rows), r.More, r.Truncated)
			}
			if j >= 0 {
				times[j] = elapsed
			}
		}
		sort.Float64s(times)
		t.Logf("%s %s p50=%.3fms p95=%.3fms", cfg.Engine, tc.name, times[samples/2-1], times[samples*95/100-1])
	}
}
