package studio

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"

	"github.com/gogf/gf/v2/database/gdb"
)

func recoveryProfile(t testing.TB, s *Studio) string {
	t.Helper()
	profile, err := s.DatabaseSave(t.Context(), DatabaseSettings{Profile: DatabaseProfile{
		AgentID: agentruntime.LocalDatabaseID, Engine: "postgresql", DriverID: "postgresql@42.7.15",
		Name: p.ID(), Host: "localhost", Port: 5432, User: "local",
	}})
	if err != nil {
		t.Fatal(err)
	}
	return profile.ID
}

// Compare a cursor save with editing the same large document. Setup includes
// one real encrypted write but is deliberately outside the timed iterations.
func BenchmarkDatabaseRecovery(b *testing.B) {
	ctx := b.Context()
	s, err := Open(b.TempDir(), nil)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	options := SQLRecoveryOptions{DraftDays: 7, HistoryDays: 30, HistoryLimit: 100}
	for _, cursor := range []bool{true, false} {
		name := "SQL"
		if cursor {
			name = "Cursor"
		}
		b.Run(name, func(b *testing.B) {
			profile := recoveryProfile(b, s)
			body := strings.Repeat("SELECT 1;\n", (1<<20)/10)
			draft := SQLDraft{ID: p.ID(), Title: "work", SQL: &body}
			revision, err := s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Options: &options, ReplaceDrafts: true, Drafts: []SQLDraft{draft}})
			if err != nil {
				b.Fatal(err)
			}
			if cursor {
				draft.SQL = nil
			}
			b.ReportAllocs()
			for b.Loop() {
				draft.Left.Head++
				revision, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, ReplaceDrafts: true, Drafts: []SQLDraft{draft}})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Simulate 50 full histories without timing encryption or data generation.
// Every entry is live, so startup should only inspect the expiry index.
func BenchmarkDatabaseRecoveryExpiry(b *testing.B) {
	ctx := b.Context()
	s, err := Open(b.TempDir(), nil)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UnixMilli()
	for range 50 {
		_, err = s.db.Exec(ctx, `INSERT INTO database_recovery(profile_id,revision,draft_days,history_days,history_limit)
			VALUES(?,?,0,30,1000)`, recoveryProfile(b, s), p.ID())
		if err != nil {
			b.Fatal(err)
		}
	}
	_, err = s.db.Exec(ctx, `WITH RECURSIVE x(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM x WHERE i<1000)
		INSERT INTO database_recovery_history(profile_id,id,at,bytes,secret)
		SELECT r.profile_id,printf('%032d',x.i),?-x.i*100,1000,zeroblob(1700)
		FROM database_recovery r CROSS JOIN x`, now)
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
			return expireRecovery(tx, now)
		}); err != nil {
			b.Fatal(err)
		}
	}
	if n, err := s.db.Model("database_recovery_history").Count(); err != nil || n != 50000 {
		b.Fatal("unexpected number of retained entries", n, err)
	}
}

func TestDatabaseRecoveryPerProfileExpiry(t *testing.T) {
	ctx := t.Context()
	s := backupTestStudio(t)
	now := time.Now().UnixMilli()
	short, long := recoveryProfile(t, s), recoveryProfile(t, s)
	for profile, days := range map[string]int{short: 1, long: 7} {
		// Newest first. Insertion order must not decide which item expires.
		_, err := s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{
			Options: &SQLRecoveryOptions{HistoryDays: days, HistoryLimit: 100},
			History: []SQLHistoryEntry{
				{ID: p.ID(), Time: now, Mode: "statement", SQL: "SELECT 1"},
				{ID: p.ID(), Time: now - 1000, Mode: "statement", SQL: "SELECT 2"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		return expireRecovery(tx, now+sqlDayMS-1000)
	})
	if err != nil {
		t.Fatal(err)
	}
	for profile, count := range map[string]int{short: 1, long: 2} {
		rows, err := s.DatabaseRecoveredHistory(ctx, profile)
		if err != nil || len(rows) != count || rows[count-1].SQL != "SELECT 1" {
			t.Fatalf("wanted %d records ending with SELECT 1, got %v, %v", count, rows, err)
		}
	}
}

func TestDatabaseRecoveryLifecycle(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	s, err := Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	profile := recoveryProfile(t, s)
	other := recoveryProfile(t, s)
	state, err := s.DatabaseRecovery(ctx, profile)
	if err != nil || state.Options.HistoryDays != 0 || state.Options.DraftDays != 0 || len(state.Drafts) != 0 {
		t.Fatal("recovery should be opt-in", state, err)
	}
	text := "SELECT '未保存内容A';"
	draft := SQLDraft{ID: p.ID(), Title: "my private draft", Scope: "orders_test", Active: true, Split: true, ActiveRight: true, Ratio: 41,
		Left: SQLPanePosition{Head: 2, Anchor: 3}, Right: SQLPanePosition{Head: 9, Anchor: 9, Top: 380}, SQL: &text}
	entry := SQLHistoryEntry{ID: p.ID(), SQL: "select 'historical query';", Time: time.Now().UnixMilli(), Scope: "db / private", Mode: "script", Failed: true}
	change := SQLRecoveryChange{ReplaceDrafts: true, Drafts: []SQLDraft{draft}, History: []SQLHistoryEntry{entry}}
	if _, err = s.DatabaseSaveRecovery(ctx, profile, change); err == nil {
		t.Fatal("saved before opt-in")
	}
	options := SQLRecoveryOptions{DraftDays: 7, HistoryDays: 30, HistoryLimit: 100}
	change.Options = &options
	revision, err := s.DatabaseSaveRecovery(ctx, profile, change)
	if err != nil || !p.ValidID(revision) {
		t.Fatal(err)
	}
	if _, err = s.DatabaseSaveRecovery(ctx, profile, change); !errors.Is(err, errRecoveryChanged) {
		t.Fatal("stale update", err)
	}
	secret := func(table, field string) string {
		v, err := s.db.GetValue(ctx, "SELECT "+field+" FROM "+table+" WHERE profile_id=?", profile)
		if err != nil || v.String() == "" {
			t.Fatal(table, err)
		}
		for _, raw := range []string{text, draft.Title, draft.Scope, entry.SQL, entry.Scope} {
			if strings.Contains(v.String(), raw) {
				t.Fatal(table, "stored plaintext")
			}
		}
		return v.String()
	}
	body := secret("database_recovery_draft", "secret")
	secret("database_recovery", "layout_secret")
	secret("database_recovery_history", "secret")
	if _, err = s.decodeDatabaseSecret(recoveryKey("draft", other, draft.ID), body); err == nil {
		t.Fatal("cross-profile read")
	}
	draft.SQL = nil
	draft.Ratio = 62
	revision, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, ReplaceDrafts: true, Drafts: []SQLDraft{draft}})
	if err != nil {
		t.Fatal(err)
	}
	if body != secret("database_recovery_draft", "secret") {
		t.Fatal("rewrote unchanged SQL on cursor move")
	}
	s.Close()
	s, err = Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	state, err = s.DatabaseRecovery(ctx, profile)
	if err != nil || state.Revision != revision || state.Options != options || len(state.Drafts) != 1 || *state.Drafts[0].SQL != text ||
		state.Drafts[0].Ratio != 62 || state.Drafts[0].Right != draft.Right || !state.Drafts[0].Split || !state.Drafts[0].ActiveRight {
		t.Fatal(state, err)
	}
	history, err := s.DatabaseRecoveredHistory(ctx, profile)
	if err != nil || len(history) != 1 || history[0] != entry {
		t.Fatal(history, err)
	}
	if otherState, e := s.DatabaseRecovery(ctx, other); e != nil || len(otherState.Drafts) > 0 {
		t.Fatal("cross-profile draft")
	}
	if otherLogs, e := s.DatabaseRecoveredHistory(ctx, other); e != nil || len(otherLogs) > 0 {
		t.Fatal("cross-profile history")
	}
	empty := ""
	draft.SQL = &empty
	revision, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, ClearHistory: true, ReplaceDrafts: true, Drafts: []SQLDraft{draft}})
	if err != nil {
		t.Fatal(err)
	}
	if history, err = s.DatabaseRecoveredHistory(ctx, profile); err != nil || len(history) > 0 {
		t.Fatal(history, err)
	}
	if state, err = s.DatabaseRecovery(ctx, profile); err != nil || len(state.Drafts) != 1 || state.Drafts[0].SQL == nil || *state.Drafts[0].SQL != "" {
		t.Fatal(state, err)
	}
	options.HistoryDays, options.DraftDays = 0, 0
	if revision, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, Options: &options}); err != nil || revision != "" {
		t.Fatal(revision, err)
	}
	for _, name := range []string{"database_recovery", "database_recovery_draft", "database_recovery_history"} {
		if n, e := s.db.Model(name).Count(); e != nil || n != 0 {
			t.Fatal(name, n, e)
		}
	}
	options.DraftDays, options.HistoryDays = 1, 1
	if _, err = s.DatabaseSaveRecovery(ctx, profile, change); err != nil {
		t.Fatal(err)
	}
	if err = s.DatabaseRemove(profile); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DatabaseSaveRecovery(ctx, profile, change); err == nil {
		t.Fatal("late autosave revived removed profile")
	}
	for _, name := range []string{"database_recovery", "database_recovery_draft", "database_recovery_history"} {
		if n, e := s.db.Model(name).Count(); e != nil || n != 0 {
			t.Fatal(name, n, e)
		}
	}
}

func TestDatabaseRecoveryBoundsAndExpiry(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	s, err := Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	profile := recoveryProfile(t, s)
	options := SQLRecoveryOptions{DraftDays: 1, HistoryDays: 1, HistoryLimit: 100}
	sql := "SELECT 1"
	draft := SQLDraft{ID: p.ID(), SQL: &sql}
	invalid := SQLRecoveryOptions{DraftDays: -1, HistoryDays: 31, HistoryLimit: 10000}
	if _, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Options: &invalid}); err == nil {
		t.Fatal("invalid expiry days")
	}
	bad := []string{"CREATE USER x IDENTIFIED BY 'secret-text'", "AUTH p455w0rd", "ALTER USER test PASSword 'test'", "jdbc:tcp://username:pass@host", strings.Repeat("x", maxDraftBytes+1)}
	for _, word := range bad {
		if _, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Options: &options, ReplaceDrafts: true, Drafts: []SQLDraft{{ID: p.ID(), SQL: &word}}}); err == nil {
			t.Fatal("unsafe draft saved")
		}
	}
	revision, err := s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Options: &options, ReplaceDrafts: true, Drafts: []SQLDraft{draft}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	entries := make([]SQLHistoryEntry, 100)
	for i := range entries {
		entries[i] = SQLHistoryEntry{ID: p.ID(), SQL: fmt.Sprintf("SELECT %d", i), Mode: "statement", Time: now}
	}
	revision, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, History: entries})
	if err != nil {
		t.Fatal(err)
	}
	last := SQLHistoryEntry{ID: p.ID(), SQL: "SELECT 100", Mode: "explain", Time: now}
	revision, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, History: []SQLHistoryEntry{last}})
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.DatabaseRecoveredHistory(ctx, profile)
	if err != nil || len(history) != 100 || history[0] != last || history[99].ID != entries[1].ID {
		t.Fatal(len(history), err)
	}
	last.ID = p.ID()
	last.SQL = "SET PASSWORD 'sensitive'"
	if _, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, History: []SQLHistoryEntry{last}, ClearHistory: true, ReplaceDrafts: true}); err == nil {
		t.Fatal("unsafe history saved")
	}
	if state, e := s.DatabaseRecovery(ctx, profile); e != nil || len(state.Drafts) != 1 || state.Revision != revision {
		t.Fatal("failed save modified drafts", state, e)
	}
	if log, e := s.DatabaseRecoveredHistory(ctx, profile); e != nil || len(log) != 100 {
		t.Fatal("failed save cleared history", e)
	}
	for i := range 9 {
		last.ID = p.ID()
		last.SQL = "SELECT 1 /*" + strings.Repeat("a", 250<<10) + fmt.Sprint(i) + "*/"
		revision, err = s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, History: []SQLHistoryEntry{last}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if history, err = s.DatabaseRecoveredHistory(ctx, profile); err != nil || len(history) != 8 || history[0].ID != last.ID {
		t.Fatal(len(history), err)
	}
	if _, err = s.db.Exec(ctx, "UPDATE database_recovery_history SET at=1; UPDATE database_recovery SET draft_at=1"); err != nil {
		t.Fatal(err)
	}
	if history, err = s.DatabaseRecoveredHistory(ctx, profile); err != nil || len(history) != 0 {
		t.Fatal("expired history loaded", err)
	}
	s.Close()
	s, err = Open(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"database_recovery_draft", "database_recovery_history"} {
		if n, e := s.db.Model(name).Count(); e != nil || n != 0 {
			t.Fatal(name, n, e)
		}
	}
	if state, e := s.DatabaseRecovery(ctx, profile); e != nil || len(state.Drafts) > 0 || state.Options != options {
		t.Fatal("expired drafts", state, e)
	}
}

func TestDatabaseRecoveryNoResurrection(t *testing.T) {
	ctx := t.Context()
	s := backupTestStudio(t)
	profile := recoveryProfile(t, s)
	options := SQLRecoveryOptions{DraftDays: 1, HistoryDays: 1, HistoryLimit: 100}
	sql := "SELECT 'expired'"
	draft := SQLDraft{ID: p.ID(), Title: "expired", SQL: &sql}
	entry := SQLHistoryEntry{ID: p.ID(), SQL: sql, Time: time.Now().UnixMilli(), Mode: "statement"}
	revision, err := s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{
		Options: &options, ReplaceDrafts: true, Drafts: []SQLDraft{draft}, History: []SQLHistoryEntry{entry},
	})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour).UnixMilli()
	if _, err := s.db.Exec(ctx, "UPDATE database_recovery SET draft_at=? WHERE profile_id=?", past, profile); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE database_recovery_history SET at=? WHERE profile_id=?", past, profile); err != nil {
		t.Fatal(err)
	}
	if history, err := s.DatabaseRecoveredHistory(ctx, profile); err != nil || len(history) != 0 {
		t.Fatal("expired entry visible before settings change", err)
	}
	options.DraftDays, options.HistoryDays = 90, 90
	updated, err := s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, Options: &options})
	if err != nil {
		t.Fatal(err)
	}
	if state, err := s.DatabaseRecovery(ctx, profile); err != nil || len(state.Drafts) != 0 || state.Revision != updated {
		t.Error("expired draft restored after extending retention", err)
	}
	if history, err := s.DatabaseRecoveredHistory(ctx, profile); err != nil || len(history) != 0 {
		t.Error("expired history restored after extending retention", err)
	}
	for _, table := range []string{"database_recovery_draft", "database_recovery_history"} {
		if n, err := s.db.Model(table).Where("profile_id", profile).Count(); err != nil || n != 0 {
			t.Error("expired data remained in storage", table, n, err)
		}
	}
}

func TestDatabaseRecoverySensitiveSQL(t *testing.T) {
	prefix := strings.Repeat("SELECT '中文';\n", 400)
	for _, item := range []string{"password", "passwd", "pwd", "secret", "token", "toKen", "paſſword", "authorization", "access-key", "api_key", "auth", "requirepass", "masterauth", "credentials", "privatekey", "identified\tby", "bearer", "://a:b@c"} {
		if recoveryText(prefix+item, maxDraftBytes) || recoveryText(strings.ToUpper(item), 4096) {
			t.Errorf("unexpected sensitive SQL accepted for %q", item)
		}
	}
}

func TestDatabaseRecoveryConcurrentRevision(t *testing.T) {
	s := backupTestStudio(t)
	ctx := t.Context()
	profile := recoveryProfile(t, s)
	options := SQLRecoveryOptions{DraftDays: 1, HistoryDays: 1, HistoryLimit: 100}
	revision, err := s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Options: &options})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		text, revision string
		err            error
	}
	start := make(chan struct{})
	done := make(chan result, 2)
	for _, sql := range []string{"SELECT 1", "SELECT 2"} {
		go func() {
			<-start
			draft := SQLDraft{ID: p.ID(), SQL: &sql}
			entry := SQLHistoryEntry{ID: p.ID(), SQL: sql, Time: time.Now().UnixMilli(), Mode: "statement"}
			next, err := s.DatabaseSaveRecovery(ctx, profile, SQLRecoveryChange{Revision: revision, ReplaceDrafts: true, Drafts: []SQLDraft{draft}, History: []SQLHistoryEntry{entry}})
			done <- result{sql, next, err}
		}()
	}
	close(start)
	win, lose := <-done, <-done
	if win.err != nil {
		win, lose = lose, win
	}
	if win.err != nil || !errors.Is(lose.err, errRecoveryChanged) {
		t.Fatal("expected one committed snapshot", win.err, lose.err)
	}
	got, err := s.DatabaseRecovery(ctx, profile)
	if err != nil || got.Revision != win.revision || len(got.Drafts) != 1 || got.Drafts[0].SQL == nil || *got.Drafts[0].SQL != win.text {
		t.Fatal("unexpected draft after concurrent saves", err)
	}
	entries, err := s.DatabaseRecoveredHistory(ctx, profile)
	if err != nil || len(entries) != 1 || entries[0].SQL != win.text {
		t.Fatal("stale history committed", err)
	}
}
