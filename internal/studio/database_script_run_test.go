package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"
)

func TestLargeScriptLexicalBoundaries(t *testing.T) {
	cases := []struct {
		engine, body string
		verbs        []string
		danger       []bool
		lines        []int
	}{
		{"mysql", "\ufeff  # comment;\r\n/*a;*/ INSERT INTO `t;t` VALUES ('a;''b', 1); -- ;\r\nDELETE FROM `t;t` WHERE v=\"z;z\";\r\nSELECT 2 # trailing;\n;",
			[]string{"INSERT", "DELETE", "SELECT"}, []bool{false, true, true}, []int{2, 3, 4}},
		{"postgresql", "-- head;\n/*a /* b ; */ c */ INSERT INTO \"x;y\" VALUES ($tag$z;--x;/*y*/$tag$,E'x\\';z', $$x;y$$);\rUPDATE t SET a='雪;'::text;\nCREATE UNIQUE INDEX ix ON t(a)",
			[]string{"INSERT", "UPDATE", "CREATE"}, []bool{false, true, true}, []int{2, 3, 4}},
		{"mysql", "INSERT INTO x VALUES('a') ON DUPLICATE KEY UPDATE a=1;\nREPLACE INTO x VALUES('a');\nTRUNCATE TABLE x; ;",
			[]string{"INSERT", "REPLACE", "TRUNCATE"}, []bool{true, true, true}, []int{1, 2, 3}},
		{"postgresql", "select 1-- ignored ;", []string{"SELECT"}, []bool{true}, []int{1}},
		{"postgresql", "INSERT INTO t SELECT id FROM data; INSERT INTO t VALUES ((SELECT 1)); INSERT INTO t VALUES ('SELECT');",
			[]string{"INSERT", "INSERT", "INSERT"}, []bool{true, true, false}, []int{1, 1, 1}},
	}
	for _, tc := range cases {
		var verbs []string
		var danger []bool
		var lines []int
		err := scanLargeSQL(strings.NewReader(tc.body), tc.engine, func(item scriptStatement) error {
			if item.number != len(verbs)+1 || !strings.HasPrefix(tc.body[item.offset:], item.text) {
				t.Fatalf("position: %+v", item)
			}
			verbs = append(verbs, item.verb)
			danger = append(danger, item.danger)
			lines = append(lines, item.line)
			return nil
		})
		if err != nil || !slices.Equal(verbs, tc.verbs) || !slices.Equal(danger, tc.danger) || !slices.Equal(lines, tc.lines) {
			t.Errorf("%s: %v %v %v %v", tc.engine, verbs, danger, lines, err)
		}
	}
}

func TestLargeScriptRejectsAmbiguousCommands(t *testing.T) {
	for _, bad := range []string{
		"", "-- only ;\n;", "/*", "SELECT 'x", "select a(1;", "select 1);", "select 'a\\'; DELETE FROM t; -- '",
		"USE x;", "DROP DATABASE prod", "DROP SCHEMA x", "INSERT INTO t VALUES (1);\nDELIMITER $$",
		"BEGIN;\nDELETE FROM t;\nCOMMIT;", "ROLLBACK", "commit;", "SAVEPOINT a", "start transaction", "SET sql_mode='X'",
		"INSERT INTO t SELECT * FROM v RETURNING id", "COPY t FROM STDIN;\n1\n\\.\n", "CREATE FUNCTION f() RETURNS INT", "call a()",
		"SOURCE local.sql", "select 'x' into table x", "SELECT 1 INTO OUTFILE 'x'", "SELECT 1;\n/*!50000 DELETE FROM t */;",
		"SELECT 1 /*M! DELETE FROM t */", "SELECT 1 /*T![abc] */", "SELECT 1;\n\\gexec", "select ?;", "SELECT :name",
		"SELECT 1 \n GO \n DELETE FROM t", "SELECT 1 //", "select 1\n/\n", "select @x", "SELECT '\x00';",
		"INSERT INTO t VALUES(1);\nINSERT INTO t VALUES(2)\nINSERT INTO t VALUES(3)", "select '\xff'",
		"SELECT '" + strings.Repeat("x", largeStatementLimit) + "';", "INSERT INTO t VALUES ('" + strings.Repeat("<", 500000) + "')",
	} {
		for _, engine := range []string{"mysql", "postgresql"} {
			if err := scanLargeSQL(strings.NewReader(bad), engine, func(scriptStatement) error { return nil }); err == nil {
				t.Errorf("accepted %s input %.60q", engine, bad)
			}
		}
	}
	for engine, bad := range map[string][]string{
		"mysql":      {"SELECT--bad\n1", "select /*a /* b */ c */ 1", "SELECT $$a;b$$", "SELECT 2::integer"},
		"postgresql": {"SELECT $one$a;$$", "SELECT `id` FROM t", "SELECT $1", "REPLACE INTO t VALUES(1)", "SELECT E'a\\'"},
	} {
		for _, body := range bad {
			if err := scanLargeSQL(strings.NewReader(body), engine, func(scriptStatement) error { return nil }); err == nil {
				t.Errorf("accepted %q", body)
			}
		}
	}
}

func largeSQLSource(t *testing.T, body string) *LargeScriptSource {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data.SQL")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := NewLargeScriptSource(path)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func largeSQLTarget(engine string) databaseInspectionProfile {
	return databaseInspectionProfile{profile: DatabaseProfile{Engine: engine, ID: p.ID(), AgentID: "local", Host: "127.0.0.1", Database: "db", Name: "target"}, binding: "local"}
}
func largeSQLPlan(t *testing.T, source *LargeScriptSource, engine string, batch int) (*LargeScriptPlan, LargeScriptApproval) {
	t.Helper()
	target := largeSQLTarget(engine)
	plan, review, err := source.plan(t.Context(), target, LargeScriptOptions{ProfileID: target.profile.ID, BatchSize: batch, Timeout: 10}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return plan, LargeScriptApproval{Grant: review.Grant, Reviewed: true, Confirmation: review.Confirmation}
}

func TestLargeScriptReviewLimitsAndGrants(t *testing.T) {
	text := "/*" + strings.Repeat("A", largeScriptPageSize-3) + "汉字*/\n" + strings.Repeat("UPDATE t SET token='unlisted123';\n", 77)
	source := largeSQLSource(t, text)
	plan, approval := largeSQLPlan(t, source, "postgresql", 10)
	if source.Info().Pages != 2 || plan.review.Total != 77 || plan.review.Counts["UPDATE"] != 77 || plan.review.Dangerous != 77 ||
		len(plan.review.Markers) != 64 || plan.review.Markers[0].Page != 2 || plan.review.Confirmation == "" {
		t.Fatalf("bad review %+v", plan.review)
	}
	data, _ := json.Marshal(plan.review)
	if strings.Contains(string(data), "unlisted123") || strings.Contains(string(data), source.path) {
		t.Fatal("review contains script or path")
	}
	var rebuilt strings.Builder
	for _, page := range []int{1, 2} {
		value, err := source.View(t.Context(), page, plan)
		if err != nil || !utf8.ValidString(value.Text) {
			t.Fatalf("page %d: %v", page, err)
		}
		rebuilt.WriteString(value.Text)
	}
	if rebuilt.String() != text {
		t.Fatal("multibyte character lost between pages")
	}
	if _, err := source.View(t.Context(), 3, nil); err == nil {
		t.Fatal("read beyond file")
	}
	if err := plan.consume(approval); err != nil {
		t.Fatal(err)
	}
	if err := plan.consume(approval); err == nil {
		t.Fatal("grant replayed")
	}

	for _, mode := range []string{"wrong phrase", "expired", "wrong token", "unchecked"} {
		plan, approval = largeSQLPlan(t, source, "postgresql", 10)
		switch mode {
		case "wrong phrase":
			approval.Confirmation += "_"
		case "expired":
			plan.review.Expiry = time.Now().UnixMilli() - 1
		case "wrong token":
			approval.Grant = p.ID()
		case "unchecked":
			approval.Reviewed = false
		}
		if err := plan.consume(approval); err == nil {
			t.Errorf("approved %s", mode)
		}
	}

	target := largeSQLTarget("mysql")
	target.profile.Production = true
	src := largeSQLSource(t, "INSERT INTO t VALUES(1);")
	opts := LargeScriptOptions{ProfileID: target.profile.ID, Timeout: 10, BatchSize: 10}
	_, review, err := src.plan(t.Context(), target, opts, nil)
	if err != nil || !strings.HasPrefix(review.Confirmation, "生产执行 db ") {
		t.Fatal("production inserts require typed confirmation", err)
	}
	target.profile.ReadOnly = true
	if _, _, err := src.plan(t.Context(), target, opts, nil); err == nil {
		t.Fatal("read-only destination allowed")
	}
	target.profile.ReadOnly = false
	target.profile.Engine = "doris"
	if _, _, err := src.plan(t.Context(), target, opts, nil); err == nil {
		t.Fatal("non-MySQL protocol-compatible endpoint allowed")
	}
	if _, err := NewLargeScriptSource("relative.sql"); err == nil {
		t.Fatal("relative path allowed")
	}
	if _, err := NewLargeScriptSource(filepath.Join(t.TempDir(), "bad.csv")); err == nil {
		t.Fatal("non-SQL extension allowed")
	}
}

func TestLargeScriptReplacedBeforeFirstRead(t *testing.T) {
	source := largeSQLSource(t, "SELECT 1;")
	replaceDatabaseFileForTest(t, source.path, "SELECT 2;")
	if _, err := source.View(t.Context(), 1, nil); !errors.Is(err, errSQLFileChanged) {
		t.Errorf("accepted replaced script in preview: %v", err)
	}
	target := largeSQLTarget("postgresql")
	opts := LargeScriptOptions{ProfileID: target.profile.ID, Timeout: 10, BatchSize: 10}
	if _, _, err := source.plan(t.Context(), target, opts, nil); !errors.Is(err, errSQLFileChanged) {
		t.Errorf("accepted replaced script for review: %v", err)
	}
}

func TestLargeScriptLargeFileAndTampering(t *testing.T) {
	body := "-- " + strings.Repeat("x", 8<<20) + "\n" + strings.Repeat("INSERT INTO t VALUES (1);\n", 12000)
	source := largeSQLSource(t, body)
	plan, approval := largeSQLPlan(t, source, "mysql", 250)
	if plan.review.Total != 12000 || int64(len(body)) != source.info.Bytes || len(plan.hashes) != (len(body)+largeScriptBlock-1)/largeScriptBlock {
		t.Fatal("large input did not stream to completion")
	}
	// Simulate an in-place change with identical path, length and mtime.
	handle, err := os.OpenFile(source.path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handle.WriteAt([]byte("2"), int64(len(body)-4)); err != nil {
		t.Fatal(err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	original := source.original.ModTime()
	if err := os.Chtimes(source.path, original, original); err != nil {
		t.Fatal(err)
	}
	if _, err := source.View(t.Context(), source.info.Pages, plan); !errors.Is(err, errSQLFileChanged) {
		t.Errorf("unverified page: %v", err)
	}
	w := scriptWriter{plan: plan} // opening any writer in this test would panic
	if result := w.execute(t.Context(), approval); result.Status != "failed" || result.Message != errSQLFileChanged.Error() || result.Committed != 0 {
		t.Errorf("unexpected result %+v", result)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := source.View(ctx, 1, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled preview: %v", err)
	}
}

func TestLargeScriptExecution(t *testing.T) {
	for _, tc := range []struct {
		mode, engine, body           string
		steps                        string
		completed, committed, number int
		rollback, uncertain          bool
	}{
		{"packet", "postgresql", "INSERT INTO t VALUES(1); DELETE FROM t; INSERT INTO t VALUES(2);", "begin scriptBatch commit begin scriptBatch commit", 3, 3, 3, false, false},
		{"legacy", "mysql", "INSERT INTO t VALUES(1); DELETE FROM t;", "begin query query commit", 2, 2, 2, false, false},
		{"ddl", "mysql", "INSERT INTO t VALUES(1); CREATE INDEX ix ON t(x); SELECT * FROM t;", "begin scriptBatch commit query begin scriptBatch commit", 3, 3, 3, false, false},
		{"old-select", "mysql", "INSERT INTO t VALUES(1); SELECT * FROM t;", "", 0, 0, 0, false, false},
		{"pg-ddl", "postgresql", "CREATE TABLE t(id int);", "begin query commit", 1, 1, 1, false, false},
		{"batch-error", "postgresql", "INSERT INTO t VALUES(1); INSERT INTO t VALUES(2); DELETE FROM t;", "begin scriptBatch rollback", 1, 0, 2, true, false},
		{"bad-count", "postgresql", "INSERT INTO t VALUES(1); INSERT INTO t VALUES(2);", "begin scriptBatch rollback", 0, 0, 1, true, false},
		{"commit-lost", "postgresql", "INSERT INTO t VALUES(1);", "begin scriptBatch commit", 1, 0, 1, false, true},
		{"connection-lost", "mysql", "INSERT INTO t VALUES(1);", "begin scriptBatch", 0, 0, 1, false, true},
		{"ddl-lost", "mysql", "ALTER TABLE t ADD c int;", "query", 0, 0, 1, false, true},
		{"cancel", "mysql", "INSERT INTO t VALUES(1);", "begin scriptBatch rollback", 1, 0, 1, true, false},
		{"rollback-lost", "postgresql", "INSERT INTO t VALUES(1);", "begin scriptBatch rollback", 0, 0, 1, false, true},
		{"wrong-catalog", "mysql", "INSERT INTO t VALUES(1);", "", 0, 0, 0, false, false},
		{"no-pool", "mysql", "INSERT INTO t VALUES(1);", "", 0, 0, 0, false, false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			plan, approval := largeSQLPlan(t, largeSQLSource(t, tc.body), tc.engine, 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			closed := false
			writer := scriptWriter{plan: plan}
			writer.open = func(ctx context.Context, current *LargeScriptPlan) (context.Context, p.DBResponse, func(), error) {
				conn := p.DBResponse{SessionID: "private", Catalog: "db", Pooled: tc.mode != "no-pool", MaxConnections: 1, Metadata: &p.DBMetadata{ScriptBatch: tc.mode != "legacy" && tc.mode != "old-select"}}
				if tc.mode == "wrong-catalog" {
					conn.Catalog = "changed"
				}
				return ctx, conn, func() { closed = true }, nil
			}
			actions := []string{}
			tx := false
			writer.run = func(ctx context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
				if id != "private" || q.OperationID == "" || !q.Sticky || q.Timeout != 10 || q.Limit != 1 || ctx.Err() != nil {
					t.Fatal("invalid private request")
				}
				actions = append(actions, q.Action)
				r := p.DBResponse{SessionID: id, WorkerID: "one"}
				switch q.Action {
				case "begin":
					tx = true
				case "query":
					if tc.mode == "ddl-lost" {
						return p.DBResponse{}, errors.New("sensitive")
					}
					if strings.HasPrefix(q.SQL, "SELECT") {
						r.Cursor = "cur"
					}
				case "scriptBatch":
					if strings.HasPrefix(*q.Batch[0][0], "SELECT") && q.ObjectType != "SELECT" {
						t.Fatal("SELECT must discard results inside the worker")
					}
					if !tx || q.SQL != "" || len(q.Batch) > 2 {
						t.Fatal("sent auto-commit batch")
					}
					r.Affected = int64(len(q.Batch))
					switch tc.mode {
					case "batch-error", "rollback-lost":
						r.Affected--
						r.Error, r.SQLState = "sensitive raw SQL", "23505"
					case "bad-count":
						r.Affected = 0
					case "connection-lost":
						r.Lost = true
					case "cancel":
						cancel()
					}
				case "commit", "rollback":
					if tc.mode == q.Action+"-lost" {
						return p.DBResponse{}, errors.New("sensitive")
					}
					tx = false
				}
				r.InTransaction = tx
				return r, nil
			}
			result := writer.execute(ctx, approval)
			if !closed || strings.Join(actions, " ") != tc.steps || result.Completed != tc.completed || result.Committed != tc.committed ||
				result.Number != tc.number || result.RolledBack != tc.rollback || result.Uncertain != tc.uncertain || strings.Contains(result.Message, "sensitive") ||
				(result.Status == "completed") != (tc.committed > 0) || (tc.mode == "cancel") != (result.Status == "cancelled") {
				t.Errorf("actions %v outcome %+v", actions, result)
			}
		})
	}
}

func TestLargeScriptCheckBeforeConnecting(t *testing.T) {
	opts := LargeScriptOptions{BatchSize: 501, ProfileID: p.ID(), Timeout: 5}
	if _, _, err := new(Studio).CheckLargeScript(t.Context(), largeSQLSource(t, "SELECT 1;"), opts, nil); err == nil {
		t.Error("oversized batch allowed")
	}
	source := largeSQLSource(t, "INSERT INTO t VALUES(1);\nINSERT INTO t VALUES('secret');\nDELIMITER $$")
	target := largeSQLTarget("mysql")
	_, _, err := source.plan(t.Context(), target, LargeScriptOptions{ProfileID: target.profile.ID}, nil)
	if err == nil || !strings.Contains(err.Error(), "第 3 行") || strings.Contains(err.Error(), "secret") {
		t.Errorf("missing private diagnostic: %v", err)
	}
}

func TestLargeScriptTargetChanged(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	profile, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: DatabaseProfile{
		Name: "dev", Engine: "mysql", DriverID: "mysql@9.7.0", Host: "127.0.0.1", Port: 1, Database: "demo", AgentID: "local",
	}, Password: "private-test-password"})
	if err != nil {
		t.Fatal(err)
	}
	file := largeSQLSource(t, "INSERT INTO t VALUES('private-test-data');")
	plan, review, err := s.CheckLargeScript(ctx, file, LargeScriptOptions{ProfileID: profile.ID, BatchSize: 10, Timeout: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if review.Confirmation != "" || plan.target.matches(plan.target.profile, "changed-agent") {
		t.Fatal("incorrect route or review")
	}
	profile.Production = true
	if _, err = s.DatabaseSave(ctx, DatabaseSettings{Profile: profile}); err != nil {
		t.Fatal(err)
	}
	// A change to the production flag alone must reject the original review
	// before any driver starts, even though host, port and database match.
	if _, err = s.openDatabaseProfile(ctx, profile.ID, databaseConnectOptions{migrationTarget: &plan.target}); err == nil ||
		!strings.Contains(err.Error(), "已变更") {
		t.Fatalf("expected a profile mismatch, got %v", err)
	}
	result := s.ExecuteLargeScript(ctx, plan, LargeScriptApproval{Grant: review.Grant, Reviewed: true}, nil)
	if result.Status != "failed" || result.Number != 0 || result.Committed != 0 || strings.Contains(result.Message, "private-test") {
		t.Fatal(result)
	}
}

func TestLargeScriptFutureBlockChanged(t *testing.T) {
	body := "INSERT INTO t VALUES(1);\n-- " + strings.Repeat("x", largeScriptBlock) + "\nINSERT INTO t VALUES(2);"
	file := largeSQLSource(t, body)
	plan, approval := largeSQLPlan(t, file, "postgresql", 1)
	writer := scriptWriter{plan: plan}
	writer.open = func(ctx context.Context, _ *LargeScriptPlan) (context.Context, p.DBResponse, func(), error) {
		return ctx, p.DBResponse{SessionID: "private", Catalog: "db", Pooled: true, MaxConnections: 1}, func() {}, nil
	}
	var actions []string
	writer.run = func(_ context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
		actions = append(actions, q.Action)
		if q.Action == "commit" {
			f, err := os.OpenFile(file.path, os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.WriteAt([]byte("3"), int64(len(body)-3)); err != nil {
				t.Fatal(err)
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return p.DBResponse{SessionID: id, WorkerID: "w", InTransaction: q.Action != "commit"}, nil
	}
	result := writer.execute(t.Context(), approval)
	if result.Status != "failed" || result.Message != errSQLFileChanged.Error() || result.Committed != 1 ||
		!result.Partial || strings.Join(actions, " ") != "begin query commit" {
		t.Fatalf("actions %v result %+v", actions, result)
	}
}

func BenchmarkLargeScriptLexer(b *testing.B) {
	const statement = "INSERT INTO sample VALUES(1000,'普通文本;SQL',CURRENT_TIMESTAMP);\n"
	input := strings.Repeat(statement, 20000)
	b.ReportAllocs()
	b.SetBytes(int64(len(input)))
	for b.Loop() {
		if err := scanLargeSQL(strings.NewReader(input), "postgresql", func(item scriptStatement) error {
			if item.verb != "INSERT" {
				return fmt.Errorf("wrong verb %s", item.verb)
			}
			return nil
		}); err != nil {
			b.Fatal(err)
		}
	}
}
