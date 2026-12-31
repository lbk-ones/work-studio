package studio

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// Run only with the same disposable fixture as TestDatabaseServer. The editor
// owns a different transaction throughout the file import. The import commits
// five complete groups, then stops on a duplicate key in its sixth DML group.
func TestDatabaseLargeScriptServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if (cfg.Engine != "mysql" && cfg.Engine != "postgresql") || cfg.ReadOnly || cfg.Probe != "" {
		t.Skip("requires disposable writable MySQL or PostgreSQL")
	}
	s, agentID, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, MaxSessions: 6})
	profile, editor := connectTestDatabase(t, s, agentID, cfg)
	if editor.Metadata == nil || !editor.Metadata.ScriptBatch {
		t.Fatal("missing scriptBatch capability")
	}
	name := "ws_script_" + p.ID()[:12]
	call := func(action, sql string) p.DBResponse {
		t.Helper()
		response, err := s.DatabaseRun(t.Context(), editor.SessionID, p.DBRequest{Action: action, SQL: sql, Timeout: 15, OperationID: p.ID()})
		if err != nil {
			t.Fatalf("editor %s: %v", action, err)
		}
		return response
	}
	ddl := "CREATE TABLE " + name + " (id INTEGER PRIMARY KEY,label VARCHAR(100))"
	if cfg.Engine == "mysql" {
		ddl += " ENGINE=InnoDB"
	}
	call("query", ddl)
	active := false
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if active {
			if _, err := s.DatabaseRun(ctx, editor.SessionID, p.DBRequest{Action: "rollback"}); err != nil {
				t.Errorf("editor rollback: %v", err)
			}
		}
		if _, err := s.DatabaseRun(ctx, editor.SessionID, p.DBRequest{Action: "query", SQL: "DROP TABLE " + name}); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}()
	runScript := func(ctx context.Context, body string, batch, timeout int, notify func(LargeScriptProgress)) LargeScriptProgress {
		t.Helper()
		path := filepath.Join(t.TempDir(), "large.sql")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		source, err := NewLargeScriptSource(path)
		if err != nil {
			t.Fatal(err)
		}
		plan, review, err := s.CheckLargeScript(ctx, source, LargeScriptOptions{ProfileID: profile.ID, BatchSize: batch, Timeout: timeout}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s.ExecuteLargeScript(ctx, plan, LargeScriptApproval{Grant: review.Grant, Reviewed: true, Confirmation: review.Confirmation}, notify)
	}
	execute := func(body string, batch int) LargeScriptProgress {
		return runScript(t.Context(), body, batch, 20, nil)
	}
	setup := execute(fmt.Sprintf("CREATE INDEX ix_%s ON %s (label); SELECT 1 UNION ALL SELECT 2; INSERT INTO %s VALUES (0, 'a;''b');", name, name, name), 50)
	if setup.Status != "completed" || setup.Committed != 3 || setup.Batches != 3 {
		t.Fatalf("setup: %+v", setup)
	}
	call("begin", "")
	active = true
	call("query", "INSERT INTO "+name+" VALUES (-1,'editor-only')")
	var script strings.Builder
	script.WriteString("-- " + strings.Repeat("x", 8<<20) + "\n")
	for n := 1; n <= 103; n++ {
		label := "'row;''value'"
		if cfg.Engine == "postgresql" {
			label = "$ws$row;value$ws$"
		}
		fmt.Fprintf(&script, "INSERT INTO %s VALUES (%d,%s);\n", name, n, label)
	}
	fmt.Fprintf(&script, "INSERT INTO %s VALUES (1,'conflict');\nDELETE FROM %s;\n", name, name)
	result := execute(script.String(), 20)
	t.Logf("import: %+v", result)
	if result.Status != "failed" || result.Uncertain || !result.Partial || !result.RolledBack || result.Batches != 5 ||
		result.Completed != 103 || result.Committed != 100 || result.Number != 104 || result.Line != 105 || !strings.Contains(result.Message, "SQLSTATE") {
		t.Fatalf("wrong import result: %+v", result)
	}
	if editorState := call("query", "SELECT id FROM "+name+" WHERE id=-1"); !editorState.InTransaction || len(editorState.Rows) != 1 {
		t.Fatal("editor transaction was disturbed")
	}
	call("rollback", "")
	active = false
	count := call("query", "SELECT COUNT(*), MIN(id), MAX(id) FROM "+name)
	if len(count.Rows) != 1 || *count.Rows[0][0] != "101" || *count.Rows[0][1] != "0" || *count.Rows[0][2] != "100" {
		t.Fatal("unexpected committed range")
	}
	script.Reset()
	for n := 101; n <= 5100; n++ {
		fmt.Fprintf(&script, "INSERT INTO %s VALUES (%d,'batch');\n", name, n)
	}
	success := execute(script.String(), 250)
	t.Logf("5000 inserts: %+v", success)
	if success.Status != "completed" || success.Batches != 20 || success.Committed != 5000 || success.Completed != 5000 || success.Uncertain {
		t.Fatal("incomplete bulk import")
	}
	if total := call("query", "SELECT COUNT(*) FROM "+name); *total.Rows[0][0] != "5101" {
		t.Fatal("bulk import was not committed exactly once")
	}
	// More than 5 MiB of results: no cursor, row or value may cross the
	// Agent boundary. The next operation must still use the same session.
	read := execute("SELECT repeat(label,220) FROM "+name+"; UPDATE "+name+" SET label='ok' WHERE id=0;", 2)
	if read.Status != "completed" || read.Committed != 2 || read.Batches != 2 {
		t.Fatalf("streamed read: %+v", read)
	}
	for run, status := range []string{"cancelled", "failed"} {
		// Hold the key needed by the fourth INSERT. Once the first two
		// commit, the next group writes one row and waits on the editor.
		call("begin", "")
		active = true
		call("query", "INSERT INTO "+name+" VALUES (-1,'owner')")
		base := 6000 + run*10
		script.Reset()
		for _, id := range []int{base, base + 1, base + 2, -1, base + 3} {
			fmt.Fprintf(&script, "INSERT INTO %s VALUES (%d,'control');\n", name, id)
		}
		ctx, cancel := context.WithCancel(t.Context())
		timeout := 1
		var timer *time.Timer
		if run == 0 {
			timeout = 10
		}
		stopped := runScript(ctx, script.String(), 2, timeout, func(p LargeScriptProgress) {
			if run == 0 && timer == nil && p.Committed == 2 {
				timer = time.AfterFunc(300*time.Millisecond, cancel)
			}
		})
		if timer != nil {
			timer.Stop()
		}
		cancel()
		t.Logf("lock %s: %+v", status, stopped)
		if stopped.Status != status || stopped.Committed != 2 || !stopped.Partial || stopped.Batches != 1 ||
			(!stopped.RolledBack && !stopped.Uncertain) || stopped.ElapsedMS > 15000 {
			t.Fatal("stop/timeout did not preserve the submitted prefix")
		}
		if owner := call("query", "SELECT id FROM "+name+" WHERE id=-1"); !owner.InTransaction || len(owner.Rows) != 1 {
			t.Fatal("script cancelled editor instead of its own lock wait")
		}
		call("rollback", "")
		active = false
		verify := call("query", fmt.Sprintf("SELECT COUNT(*), MAX(id) FROM %s WHERE id >= %d", name, base))
		if *verify.Rows[0][0] != "2" || *verify.Rows[0][1] != fmt.Sprint(base+1) {
			t.Fatal("uncommitted row leaked or remaining statements ran after stop")
		}
	}
}
