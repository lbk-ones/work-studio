package studio

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDatabaseAssistantThreadUpgradeAndExpiration(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	var req DatabaseAssistantChatRequest
	var version int
	func() {
		s, err := Open(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		req = chatFixture(t, s, "http://127.0.0.1:11434")
		if err := s.DatabaseSaveNotes(ctx, req.Scope.ProfileID, "existing favorite"); err != nil {
			t.Fatal(err)
		}
		v, err := s.db.GetValue(ctx, "PRAGMA user_version")
		if err != nil {
			t.Fatal(err)
		}
		version = v.Int()
		// Simulate a current workspace that predates the additive chat table.
		if _, err := s.db.Exec(ctx, "DROP TABLE database_assistant_thread"); err != nil {
			t.Fatal(err)
		}
	}()
	var expiredID, activeID string
	func() {
		s, err := Open(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if v, err := s.db.GetValue(ctx, "PRAGMA user_version"); err != nil || v.Int() != version {
			t.Fatal("unexpected schema upgrade", err)
		}
		if notes, err := s.DatabaseNotes(req.Scope.ProfileID); err != nil || notes != "existing favorite" {
			t.Fatal("lost existing notes", err)
		}
		if cfg, err := s.DatabaseAssistantConfig(ctx); err != nil || cfg.Revision != req.Scope.Revision || !cfg.HasKey {
			t.Fatal("lost configuration", err)
		}
		target, err := s.assistantTarget(ctx, req.Scope)
		if err != nil {
			t.Fatal(err)
		}
		store := func(at time.Time) string {
			thread := DatabaseAssistantThread{ID: id(), Title: "local", Turns: []DatabaseAssistantTurn{{At: at.UnixMilli(), Action: "chat", Question: "hello", Answer: "world"}}}
			if err := s.saveAssistantThread(ctx, target, &thread); err != nil {
				t.Fatal(err)
			}
			return thread.ID
		}
		activeID = store(time.Now())
		expiredID = store(time.Now().Add(-assistantThreadLifetime - time.Hour))
		if _, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, expiredID); !errors.Is(err, errAssistantThread) {
			t.Fatal("expired history reopened", err)
		}
		if list, err := s.DatabaseAssistantThreads(ctx, req.Scope); err != nil || len(list) != 1 || list[0].ID != activeID {
			t.Fatal("expired history listed", err)
		}
	}()
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if r, err := s.db.GetOne(ctx, "SELECT id FROM database_assistant_thread WHERE id=?", expiredID); err != nil || !r.IsEmpty() {
		t.Fatal("expired conversation not cleaned up", err)
	}
	if thread, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, ""); err != nil || thread.ID != activeID {
		t.Fatal("lost current conversation", err)
	}
	if err := s.DatabaseRemove(req.Scope.ProfileID); err != nil {
		t.Fatal(err)
	}
	if r, err := s.db.GetOne(ctx, "SELECT id FROM database_assistant_thread"); err != nil || !r.IsEmpty() {
		t.Fatal("database profile removal retained conversations", err)
	}
}

func TestDatabaseAssistantThreadLimitsAndIntegrity(t *testing.T) {
	s := assistantTestWorkspace(t)
	ctx := t.Context()
	req := chatFixture(t, s, "http://127.0.0.1:11434")
	target, err := s.assistantTarget(ctx, req.Scope)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).UnixMilli()
	var first, last DatabaseAssistantThread
	for i := 0; i < assistantThreadLimit+1; i++ {
		thread := DatabaseAssistantThread{ID: id(), Title: fmt.Sprintf("thread %d", i), Turns: []DatabaseAssistantTurn{{At: base + int64(i), Action: "chat", Question: "question", Answer: "answer"}}}
		if err := s.saveAssistantThread(ctx, target, &thread); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = thread
		}
		last = thread
	}
	if _, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, first.ID); !errors.Is(err, errAssistantThread) {
		t.Fatal("oldest thread not evicted", err)
	}
	list, err := s.DatabaseAssistantThreads(ctx, req.Scope)
	if err != nil || len(list) != assistantThreadLimit || list[0].ID != last.ID {
		t.Fatal("history ordering", err)
	}
	for i := 0; i < assistantThreadTurns+4; i++ {
		last.Turns = append(last.Turns, DatabaseAssistantTurn{At: base + 100 + int64(i), Action: "chat", Question: fmt.Sprintf("turn %d", i), Answer: "answer"})
	}
	if err := s.saveAssistantThread(ctx, target, &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Turns) != assistantThreadTurns || last.Turns[0].Question != "turn 4" {
		t.Fatal("wrong turn suffix")
	}
	for i := range last.Turns {
		last.Turns[i].Answer = strings.Repeat("<", assistantTextLimit)
	}
	if err := s.saveAssistantThread(ctx, target, &last); err != nil {
		t.Fatal("HTML expansion exhausted encrypted record", err)
	}
	if len(last.Turns) != 5 {
		t.Fatal("history byte bound", len(last.Turns))
	}
	if loaded, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, ""); err != nil || len(loaded.Turns) != 5 || loaded.Version != last.Version {
		t.Fatal("lost recent turns", err)
	}
	// A corrupt body must fail closed without making valid titles inaccessible.
	if _, err := s.db.Exec(ctx, "UPDATE database_assistant_thread SET secret='invalid' WHERE id=?", last.ID); err != nil {
		t.Fatal(err)
	}
	if titles, err := s.DatabaseAssistantThreads(ctx, req.Scope); err != nil || titles[0].Title != last.Title {
		t.Fatal("listing unnecessarily decoded body", err)
	}
	if _, err := s.DatabaseAssistantOpenThread(ctx, req.Scope, ""); !errors.Is(err, errAssistantRead) {
		t.Fatal("read corrupt record", err)
	}
	if err := s.DatabaseAssistantDeleteThread(ctx, req.Scope, last.ID, last.Version); err != nil {
		t.Fatal("cannot delete corrupt record", err)
	}
}

func TestDatabaseAssistantChatFailureAndNoReplay(t *testing.T) {
	s := assistantTestWorkspace(t)
	ctx := t.Context()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "untrusted provider output", http.StatusTooManyRequests)
			return
		}
		chatAnswer(w)
	}))
	defer server.Close()
	req := chatFixture(t, s, server.URL)
	safe := req.Input
	req.Input.Question = "password=placeholder-for-test"
	if _, err := s.DatabaseAssistantChat(ctx, req); !errors.Is(err, errAssistantSecret) || calls.Load() != 0 {
		t.Fatal("forwarded credentials", err)
	}
	req.Input = safe
	if _, err := s.DatabaseAssistantChat(ctx, req); err == nil || strings.Contains(err.Error(), "untrusted") || calls.Load() != 1 {
		t.Fatal("failed response leaked or retried", err)
	}
	if list, err := s.DatabaseAssistantThreads(ctx, req.Scope); err != nil || len(list) != 0 {
		t.Fatal("failed response stored", err)
	}
	if _, err := s.db.Exec(ctx, `CREATE TRIGGER chat_test_failure BEFORE INSERT ON database_assistant_thread BEGIN SELECT RAISE(ABORT, 'storage unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	req.RequestID = id()
	res, err := s.DatabaseAssistantChat(ctx, req)
	if err != nil || res.Saved || res.Turn.Answer == "" || res.ThreadID != "" || calls.Load() != 2 {
		t.Fatal("local failure must keep the answer without retry", err)
	}
	if _, err := s.db.Exec(ctx, "DROP TRIGGER chat_test_failure"); err != nil {
		t.Fatal(err)
	}
	req.RequestID = id()
	res, err = s.DatabaseAssistantChat(ctx, req)
	if err != nil || !res.Saved || res.Retained != 1 || res.Turn.ContextTurns != 0 || calls.Load() != 3 {
		t.Fatal("save after recovery", err)
	}
}
