package studio

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"work-studio/internal/dbfile"
	p "work-studio/pkg/agentprotocol"
)

// The driver may omit DECIMAL_DIGITS, return a sentinel precision for an
// unconstrained NUMERIC, or use a vendor alias for a zoned timestamp.
func TestDatabaseImportPrecisionServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	switch cfg.Engine {
	case "mysql", "postgresql", "highgo":
	default:
		t.Skip("requires a disposable MySQL, PostgreSQL or HighGo server")
	}
	d, _ := openNativeDatabase(t, cfg.Engine)
	table := "ws_digits_" + strings.ToLower(p.ID()[:10])
	columns := "qty DECIMAL(22,4), ts TIMESTAMP(0), tm TIME(3), "
	good := "900719925474099312340e-4,2025-03-21 14:15:16.000,14:15:16.123000,"
	bad := []string{"1.23456", "2025-03-21 14:15:16.123", "14:15:16.1234"}
	keys := []string{"qty", "ts", "tm", "dt"}
	if cfg.Engine == "mysql" {
		columns += "dt DATETIME(3), urn DECIMAL(19,2) UNSIGNED"
		keys = append(keys, "urn")
		good += "2025-03-21 14:15:16.123,12345e-2"
		bad = append(bad, "2025-03-21 14:15:16.1237", "1.234")
	} else {
		columns += "dt TIMESTAMPTZ(3), unbounded NUMERIC"
		keys = append(keys, "unbounded")
		good += "2025-03-21 14:15:16.123+05:45,0.1234567890123456789012345"
		bad = append(bad, "2025-03-21 14:15:16.1237+05:45")
	}
	d.create("CREATE TABLE "+table+" ("+columns+")", "DROP TABLE "+table)
	target := p.DBObject{Type: "TABLE", Name: table, Catalog: d.writable.Catalog, Schema: d.writable.Schema}
	imp := DatabaseImport{SessionID: d.writable.SessionID, Mode: "atomic", BatchSize: 3, Table: target, Mapping: keys}
	file := filepath.Join(t.TempDir(), "digits.csv")
	for i, invalid := range append(bad, "") {
		last := strings.Split(good, ",")
		if invalid != "" {
			last[i] = invalid
		}
		csv := strings.Join(keys, ",") + "\n" + strings.Repeat(good+"\n", 8) + strings.Join(last, ",")
		if err := os.WriteFile(file, []byte(csv), 0600); err != nil {
			t.Fatal(err)
		}
		src, view, err := PreviewDatabaseFile(file, dbfile.Options{Format: "csv", Header: true})
		if err != nil || len(view.Rows) != 8 {
			t.Fatal("preview", err)
		}
		result, err := d.s.DatabaseImport(t.Context(), src, imp, nil)
		if invalid != "" {
			if err == nil || !strings.Contains(err.Error(), "第 9 行") || !strings.Contains(err.Error(), keys[i]) || !strings.Contains(err.Error(), "已回滚") {
				t.Fatalf("%s did not reject lossy input and roll back: %v", keys[i], err)
			}
			d.check("SELECT COUNT(*) FROM "+table, "0")
			continue
		}
		if err != nil || result.Rows != 9 || result.InTransaction {
			t.Fatal("valid CSV import", result, err)
		}
		where := " WHERE qty=90071992547409931.2340 AND tm='14:15:16.123' AND ts='2025-03-21 14:15:16'"
		if cfg.Engine == "mysql" {
			where += " AND dt='2025-03-21 14:15:16.123' AND urn=123.45"
		} else {
			where += " AND dt='2025-03-21 14:15:16.123+05:45' AND unbounded=0.1234567890123456789012345"
		}
		d.check("SELECT COUNT(*) FROM "+table+where, "9")
	}
}
