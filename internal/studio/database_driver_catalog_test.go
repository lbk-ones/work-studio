package studio

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	"work-studio/internal/agentwire"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseDriverCatalogLegacyDecode(t *testing.T) {
	// The old Agent decodes its normal operation, ignoring the optional
	// product list. It needs no upgrade for existing products.
	msg, err := p.Message(p.DatabaseCall, "", agentwire.DatabaseRequest{Operation: "drivers", CatalogEngines: databaseCatalogEngines})
	if err != nil {
		t.Fatal(err)
	}
	type legacyRequest struct {
		Operation string `json:"operation"`
	}
	old, err := p.Decode[legacyRequest](msg)
	if err != nil || old.Operation != "drivers" {
		t.Fatalf("legacy Agent: %+v %v", old, err)
	}
	legacy, err := p.Message(p.DatabaseCall, "", old)
	if err != nil {
		t.Fatal(err)
	}
	current, err := p.Decode[agentwire.DatabaseRequest](legacy)
	if err != nil || current.Operation != "drivers" || current.CatalogEngines != "" {
		t.Fatalf("legacy desktop: %+v %v", current, err)
	}
}

func TestDatabaseDriverCatalogCompatibility(t *testing.T) {
	// The catalog verifies local files but never opens these fixture JARs.
	root := t.TempDir()
	dir := filepath.Join(root, "database", "drivers")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("catalog fixture")
	jar := fmt.Sprintf(`[{"file":"vendor.jar","sha256":"%x"}]`, sha256.Sum256(data))
	manifest := fmt.Sprintf(`[
		{"extends":"generic","version":"test","class":"demo.Driver","urlPrefix":"jdbc:demo://","port":5432,"jars":%[1]s},
		{"extends":"mysql@8.4.0","version":"test","jars":%[1]s},
		{"extends":"cockroachdb@42.7.15","version":"test","jars":%[1]s}
	]`, jar)
	for name, content := range map[string][]byte{"vendor.jar": data, "local.json": []byte(manifest)} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, id, _ := databaseTestAgentAt(t, agentruntime.DatabaseConfig{Enabled: true}, root)
	ctx := t.Context()
	check := func(drivers []dbdrivers.Driver, expected []string) {
		t.Helper()
		var ids []string
		for _, d := range drivers {
			ids = append(ids, d.ID)
			if d.Kind == "custom" && !d.Installed {
				t.Fatalf("missing local driver %s", d.ID)
			}
		}
		if !slices.Equal(ids, expected) {
			t.Fatalf("drivers: got %v, want %v", ids, expected)
		}
	}
	var builtin []string
	for _, d := range dbdrivers.Builtins() {
		builtin = append(builtin, d.ID)
	}
	for _, target := range []string{"", agentruntime.LocalDatabaseID} {
		catalog, err := s.DatabaseCatalog(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		check(catalog.Drivers, builtin)
	}
	all := append(builtin, "generic@test", "mysql@test", "cockroachdb@test")
	for _, tc := range []struct{ request, visible string }{
		{"", "generic mysql mariadb postgresql duckdb trino mongodb redis influxdb elasticsearch h2 sqlite oracle db2 sqlserver doris starrocks opengauss clickhouse hive iris dm kingbase gbase shenzhou vastbase oceanbase gaussdb tidb"},
		{"mysql,sql,opensearch,unknown,generic", "mysql opensearch generic"},
	} {
		result, err := s.databaseCall(ctx, id, "", "", agentwire.DatabaseRequest{Operation: "drivers", CatalogEngines: tc.request}, nil)
		if err != nil {
			t.Fatal(err)
		}
		visible := strings.Fields(tc.visible)
		expected := slices.DeleteFunc(slices.Clone(all), func(id string) bool {
			engine, _, _ := strings.Cut(id, "@")
			return !slices.Contains(visible, engine)
		})
		check(result.Drivers, expected)
	}
	if _, err := s.databaseCall(ctx, id, "", "", agentwire.DatabaseRequest{Operation: "drivers", CatalogEngines: strings.Repeat("x", 8193)}, nil); err == nil {
		t.Fatal("accepted oversized catalog request")
	}
	// A limited or invalid request must not change later catalog results.
	catalog, err := s.DatabaseCatalog(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	check(catalog.Drivers, all)
}
