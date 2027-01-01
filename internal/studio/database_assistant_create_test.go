package studio

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestDatabaseAssistantCreateTablePayload(t *testing.T) {
	cfg := DatabaseAssistantSettings{Revision: id(), Model: "example"}
	in := DatabaseAssistantInput{Revision: cfg.Revision, Action: "create_table", Dialect: "mysql",
		Question: "为订单创建主键，使用下列字段和类型",
		Tables:   []DatabaseAssistantTable{{Name: "orders", Columns: []DatabaseAssistantColumn{{Name: "id", Type: "BIGINT"}}}},
	}
	data, err := assistantPayload(cfg, in)
	if err != nil {
		t.Fatal(err)
	}
	var request assistantRequest
	if err = json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 2 || request.Messages[0].Content != assistantSystem+assistantCreateTable ||
		!strings.Contains(request.Messages[0].Content, "CREATE TABLE") {
		t.Fatal("expected the dedicated CREATE TABLE prompt")
	}
	var payload assistantContext
	if err = json.Unmarshal([]byte(request.Messages[1].Content), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Question != in.Question || payload.Dialect != in.Dialect || strings.Contains(request.Messages[1].Content, "selected_sql") ||
		len(payload.Tables) != 1 || len(payload.Tables[0].Columns) != 1 || payload.Tables[0].Columns[0] != in.Tables[0].Columns[0] {
		t.Fatal("unexpected table generation context")
	}
	in.SQL = "SELECT 1"
	if _, err = assistantPayload(cfg, in); !errors.Is(err, errAssistantInput) {
		t.Fatal("a selected query was allowed into a table generation request")
	}
	in.SQL, in.Question = "", " "
	if _, err = assistantPayload(cfg, in); !errors.Is(err, errAssistantInput) {
		t.Fatal("an empty create-table request was accepted")
	}
}

func TestDatabaseAssistantVendorTypes(t *testing.T) {
	for _, value := range []string{"INT64", "UInt64", "Float32", "LARGEINT", "DATEV2", "DATETIMEV2(3)", "Nullable(Decimal(12, 2))",
		"LowCardinality(String)", "Array(UInt32)", "RAW(16)", "TIMESTAMPTZ", "BINARY_DOUBLE"} {
		if !assistantColumnType(value) {
			t.Errorf("missing vendor type %q", value)
		}
	}
	for _, value := range []string{"enum('private')", "Nullable(Enum8('private' = 1))", "DateTime64(3, 'private')", "Array(INT) DEFAULT 1"} {
		if assistantColumnType(value) {
			t.Error("type with literals or extra expressions was accepted")
		}
	}
}

func TestDatabaseAssistantWideTableLimits(t *testing.T) {
	cfg := DatabaseAssistantSettings{Revision: id(), Model: "example"}
	in := DatabaseAssistantInput{Revision: cfg.Revision, Action: "generate", Question: "count",
		Tables: []DatabaseAssistantTable{{Name: "lines"}},
	}
	cols := make([]DatabaseAssistantColumn, assistantFieldLimit+1)
	for i := range cols {
		cols[i] = DatabaseAssistantColumn{Name: "f" + strconv.Itoa(i), Type: "INT"}
	}
	in.Tables[0].Columns = cols[:assistantFieldLimit]
	if _, err := assistantPayload(cfg, in); err != nil {
		t.Fatal(err)
	}
	in.Tables = append(in.Tables, DatabaseAssistantTable{Name: "details", Columns: cols[assistantFieldLimit:]})
	if _, err := assistantPayload(cfg, in); !errors.Is(err, errAssistantMetadata) {
		t.Fatal("field budget must apply across all selected tables")
	}
	in.Tables = in.Tables[:1]
	for i := range cols {
		cols[i].Name += strings.Repeat("x", 90)
	}
	if _, err := assistantPayload(cfg, in); err == nil || !strings.Contains(err.Error(), "80 KiB") {
		t.Fatal("wide tables still need to satisfy the byte limit")
	}
}
