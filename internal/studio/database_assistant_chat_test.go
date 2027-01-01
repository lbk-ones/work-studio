package studio

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func chatFixture(t *testing.T, s *Studio, url string) DatabaseAssistantChatRequest {
	t.Helper()
	cfg := assistantTestConfig(t, s, url)
	return DatabaseAssistantChatRequest{
		RequestID: id(),
		Scope: DatabaseAssistantScope{ProfileID: recoveryProfile(t, s), Engine: "postgresql",
			Catalog: "local_catalog_only", Schema: "local_schema_only", Revision: cfg.Revision},
		Input: DatabaseAssistantInput{Revision: cfg.Revision, Action: "chat", Question: "按月汇总订单", Dialect: "postgresql",
			Tables: []DatabaseAssistantTable{{Name: "order_summary", Columns: []DatabaseAssistantColumn{{Name: "monthly_amount", Type: "numeric"}}}}},
	}
}

func chatAnswer(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"SELECT 123 AS unique_reply"}}]}`)
}

func TestDatabaseAssistantChatContinuity(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	ctx := t.Context()
	bodies := make(chan string, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- string(body)
		chatAnswer(w)
	}))
	defer server.Close()
	req := chatFixture(t, s, server.URL)
	if thread, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, ""); err != nil || thread.ID != "" || len(bodies) != 0 {
		t.Fatal("new scope must be empty and offline", err)
	}
	one, err := s.DatabaseAssistantChat(ctx, req)
	if err != nil || !one.Saved || one.Retained != 1 || one.Turn.ContextTurns != 0 || one.Turn.Fields != 1 || one.Title != req.Input.Question || len(bodies) != 1 {
		t.Fatal("first turn", one, err)
	}
	first := <-bodies
	if !strings.Contains(first, "monthly_amount") || !strings.Contains(first, "postgresql") {
		t.Fatal("missing explicitly selected context")
	}
	row, err := s.db.GetOne(ctx, "SELECT * FROM database_assistant_thread WHERE id=?", one.ThreadID)
	if err != nil || row.IsEmpty() {
		t.Fatal("missing local conversation", err)
	}
	stored, _ := json.Marshal(row)
	for _, word := range []string{req.Input.Question, "monthly_amount", "order_summary", "unique_reply", req.Scope.Schema, req.Scope.Catalog, dummyAssistantKey} {
		if strings.Contains(string(stored), word) {
			t.Fatal("plaintext in local chat storage")
		}
	}
	s.Close()
	s, err = Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	thread, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, "")
	if err != nil || thread.ID != one.ThreadID || thread.Version != one.Version || !reflect.DeepEqual(thread.Tables, req.Input.Tables) || len(thread.Turns) != 1 || thread.Turns[0].Answer != one.Turn.Answer {
		t.Fatal("reopen lost context", err)
	}
	req.ThreadID, req.Version, req.RequestID = one.ThreadID, one.Version, id()
	req.Input = DatabaseAssistantInput{Revision: req.Scope.Revision, Action: "report", Question: "再按地区拆分", SQL: "SELECT region FROM sales"}
	two, err := s.DatabaseAssistantChat(ctx, req)
	if err != nil || !two.Saved || two.Turn.ContextTurns != 1 || two.Retained != 2 || one.ThreadID != two.ThreadID || one.Version == two.Version || len(bodies) != 1 {
		t.Fatal("follow-up", two, err)
	}
	next := <-bodies
	for _, word := range []string{req.Scope.Schema, req.Scope.Catalog, req.Scope.ProfileID, req.Scope.Revision, one.ThreadID, one.Version, dummyAssistantKey, "monthly_amount", "order_summary", "postgresql"} {
		if strings.Contains(next, word) {
			t.Fatal("sent stale metadata or local routing details")
		}
	}
	var wire assistantRequest
	if err := json.Unmarshal([]byte(next), &wire); err != nil || len(wire.Messages) != 4 {
		t.Fatal("chat wire", err)
	}
	m := wire.Messages
	if m[0].Role != "system" || m[1].Role != "user" || !strings.Contains(m[1].Content, one.Turn.Question) ||
		m[2].Role != "assistant" || m[2].Content != one.Turn.Answer || m[3].Role != "user" ||
		!strings.Contains(m[3].Content, req.Input.Question) || !strings.Contains(m[3].Content, req.Input.SQL) {
		t.Fatal("lost role delimiters or question")
	}
	if _, err := s.DatabaseAssistantChat(ctx, req); !errors.Is(err, errAssistantThread) || len(bodies) != 0 {
		t.Fatal("stale version contacted model", err)
	}
	items, err := s.DatabaseAssistantThreads(ctx, req.Scope)
	if err != nil || len(items) != 1 || items[0].Title != one.Title || items[0].Count != 2 || items[0].Version != two.Version {
		t.Fatal("history", items, err)
	}
	if err := s.DatabaseAssistantDeleteThread(ctx, req.Scope, one.ThreadID, one.Version); !errors.Is(err, errAssistantThread) {
		t.Fatal("stale delete", err)
	}
	if err := s.DatabaseAssistantDeleteThread(ctx, req.Scope, two.ThreadID, two.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, one.ThreadID); !errors.Is(err, errAssistantThread) {
		t.Fatal("deleted chat accessible")
	}
}

func TestDatabaseAssistantChatIsolation(t *testing.T) {
	s := assistantTestWorkspace(t)
	ctx := t.Context()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); chatAnswer(w) }))
	defer server.Close()
	req := chatFixture(t, s, server.URL)
	one, err := s.DatabaseAssistantChat(ctx, req)
	if err != nil || !one.Saved {
		t.Fatal(err)
	}
	check := func(scope DatabaseAssistantScope) {
		t.Helper()
		if items, err := s.DatabaseAssistantThreads(ctx, scope); err != nil || len(items) != 0 {
			t.Fatal("leaked title", err)
		}
		if _, err := s.DatabaseAssistantOpenThread(ctx, scope, one.ThreadID); !errors.Is(err, errAssistantThread) {
			t.Fatal("leaked conversation", err)
		}
		other := req
		other.Scope, other.Input.Revision, other.ThreadID, other.Version, other.RequestID = scope, scope.Revision, one.ThreadID, one.Version, id()
		if _, err := s.DatabaseAssistantChat(ctx, other); !errors.Is(err, errAssistantThread) {
			t.Fatal("sent other context", err)
		}
		if err := s.DatabaseAssistantDeleteThread(ctx, scope, one.ThreadID, one.Version); !errors.Is(err, errAssistantThread) {
			t.Fatal("deleted other conversation", err)
		}
	}
	other := req.Scope
	other.Schema = "different"
	check(other)
	other = req.Scope
	other.Catalog = ""
	check(other)
	other = req.Scope
	other.ProfileID = recoveryProfile(t, s)
	check(other)
	first, err := s.DatabaseAssistantConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.DatabaseAssistantSave(ctx, DatabaseAssistantSettings{Create: true, Revision: first.Revision, Name: "second", Endpoint: first.Endpoint, Model: first.Model, Timeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	other = req.Scope
	other.Revision = next.Revision
	check(other)
	if _, err := s.DatabaseAssistantChat(ctx, req); !errors.Is(err, errAssistantChanged) || calls.Load() != 1 {
		t.Fatal("stale model contacted", err)
	}
	back, err := s.DatabaseAssistantSwitch(ctx, next.Revision, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	req.Scope.Revision = back.Revision
	if got, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, ""); err != nil || got.ID != one.ThreadID {
		t.Fatal("lost conversation after switching back", err)
	}
	if _, err := s.DatabaseAssistantDelete(ctx, back.Revision); err != nil {
		t.Fatal(err)
	}
	if r, err := s.db.GetOne(ctx, "SELECT id FROM database_assistant_thread"); err != nil || !r.IsEmpty() {
		t.Fatal("removed model retained history", err)
	}
}

func TestDatabaseAssistantChatPayloadBounds(t *testing.T) {
	cfg := DatabaseAssistantSettings{Revision: id(), Model: "test", APIKey: dummyAssistantKey}
	in := DatabaseAssistantInput{Action: "chat", Question: "continue", Revision: cfg.Revision}
	var turns []DatabaseAssistantTurn
	for i := 0; i < 13; i++ {
		turns = append(turns, DatabaseAssistantTurn{Action: "chat", Question: fmt.Sprintf("q%d", i), Answer: fmt.Sprintf("a%d", i)})
	}
	body, n, err := assistantChatPayload(cfg, in, turns)
	var wire assistantRequest
	if err != nil || n != 8 || json.Unmarshal(body, &wire) != nil || len(wire.Messages) != 18 || wire.Messages[2].Content != "a5" || wire.Messages[16].Content != "a12" {
		t.Fatal("must keep most recent whole pairs", n, err)
	}
	for i := range turns {
		turns[i].Answer = strings.Repeat("\n", 6200)
	}
	in.SQL = strings.Repeat("\t", 11000)
	body, n, err = assistantChatPayload(cfg, in, turns)
	if err != nil || n == 0 || n >= 8 || len(body) > assistantBodyLimit || json.Unmarshal(body, &wire) != nil || len(wire.Messages) != 2*n+2 {
		t.Fatal("escaped payload limit", len(body), n, err)
	}
	turns[12].Answer = strings.Repeat("x", assistantHistoryBytes)
	if _, n, err := assistantChatPayload(cfg, in, turns); err != nil || n != 0 {
		t.Fatal("skipped a newer turn", n, err)
	}
	turns[12].Answer = dummyAssistantKey
	if _, _, err := assistantChatPayload(cfg, in, turns); !errors.Is(err, errAssistantSecret) {
		t.Fatal("would replay new model key")
	}
	in.SQL = "SELECT 1"
	for action := range assistantTasks {
		in.Action = action
		if _, _, err := assistantChatPayload(cfg, in, nil); err != nil {
			t.Fatal(action, err)
		}
	}
	in.Action = "unknown"
	if _, _, err := assistantChatPayload(cfg, in, nil); !errors.Is(err, errAssistantInput) {
		t.Fatal("unknown task accepted")
	}
	in.Action = "plan"
	in.Question = strings.Repeat("x", assistantDiagnosticLimit)
	if _, _, err := assistantChatPayload(cfg, in, nil); err != nil {
		t.Fatal("diagnostic text rejected", err)
	}
	in.Question += "x"
	if _, _, err := assistantChatPayload(cfg, in, nil); err == nil {
		t.Fatal("diagnostic size limit not enforced")
	}
}

func TestDatabaseAssistantChatCancellation(t *testing.T) {
	s := assistantTestWorkspace(t)
	ctx := t.Context()
	start, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			close(start)
			<-release
		}
		chatAnswer(w)
	}))
	defer server.Close()
	defer close(release)
	req := chatFixture(t, s, server.URL)
	first, err := s.DatabaseAssistantChat(ctx, req)
	if err != nil || !first.Saved {
		t.Fatal(err)
	}
	req.RequestID, req.ThreadID, req.Version = id(), first.ThreadID, first.Version
	done := make(chan error, 1)
	go func() { _, err := s.DatabaseAssistantChat(ctx, req); done <- err }()
	select {
	case <-start:
	case <-time.After(5 * time.Second):
		t.Fatal("pending chat did not start")
	}
	other := req
	other.RequestID = id()
	if _, err := s.DatabaseAssistantChat(ctx, other); !errors.Is(err, errAssistantBusy) {
		t.Fatal("concurrent write", err)
	}
	if err := s.DatabaseAssistantDeleteThread(ctx, req.Scope, req.ThreadID, req.Version); !errors.Is(err, errAssistantBusy) {
		t.Fatal("deleted pending conversation", err)
	}
	s.DatabaseAssistantCancel(req.RequestID)
	select {
	case err := <-done:
		if !errors.Is(err, errAssistantCancelled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation blocked")
	}
	if saved, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, req.ThreadID); err != nil || saved.Version != first.Version || len(saved.Turns) != 1 || calls.Load() != 2 {
		t.Fatal("canceled request mutated history", err)
	}
}

// Isolate local prompt construction from the network, database, and model.
func BenchmarkDatabaseAssistantChatPayload(b *testing.B) {
	cfg := DatabaseAssistantSettings{Revision: id(), Model: "local"}
	var history []DatabaseAssistantTurn
	for i := 0; i < assistantThreadTurns; i++ {
		history = append(history, DatabaseAssistantTurn{Action: "chat", Question: "统计上个月订单数", Answer: strings.Repeat("SELECT region, COUNT(*) FROM invoices GROUP BY region;\n", 32)})
	}
	for _, n := range []int{0, 32, assistantFieldLimit} {
		b.Run(fmt.Sprintf("columns_%d", n), func(b *testing.B) {
			in := DatabaseAssistantInput{Revision: cfg.Revision, Action: "report", Question: "按周统计，补齐缺少的日期", Dialect: "postgresql"}
			if n > 0 {
				columns := make([]DatabaseAssistantColumn, n)
				for j := range columns {
					columns[j] = DatabaseAssistantColumn{Name: fmt.Sprintf("field_%04d", j), Type: "BIGINT"}
				}
				in.Tables = []DatabaseAssistantTable{{Name: "invoices", Columns: columns}}
			}
			b.ReportAllocs()
			for b.Loop() {
				if body, used, err := assistantChatPayload(cfg, in, history); err != nil || len(body) > assistantBodyLimit || used != assistantHistoryPairs {
					b.Fatal("unexpected context", used, err)
				}
			}
		})
	}
}
