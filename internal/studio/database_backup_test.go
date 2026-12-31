package studio

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func backupTestStudio(t *testing.T) *Studio {
	t.Helper()
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestDatabaseBackupRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, mode := range []string{"idle", "rollback", "timeout"} {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			task := &backupTask{ctx: ctx}
			c := &backupConnection{task: task, session: "backup-only", transaction: mode != "idle"}
			rolledBack, closed := false, false
			run := func(ctx context.Context, id string, q p.DBRequest) (p.DBResponse, error) {
				if ctx.Err() != nil || id != "backup-only" || q.Action != "rollback" || rolledBack || closed {
					t.Fatal(mode, "unexpected rollback")
				}
				if mode == "timeout" {
					<-ctx.Done()
				}
				rolledBack = true
				return p.DBResponse{}, ctx.Err()
			}
			closeSession := func(ctx context.Context, id string) error {
				deadline, bounded := ctx.Deadline()
				if ctx.Err() != nil || !bounded || time.Until(deadline) <= 0 || id != "backup-only" || closed || rolledBack != c.transaction {
					t.Fatal(mode, "close must have its own time budget and follow any rollback")
				}
				closed = true
				return nil
			}
			c.release(run, closeSession)
			c.release(run, closeSession)
			if !closed || c.session != "" || task.rollbackFailed != (mode == "timeout") {
				t.Fatal(mode, "session leaked or uncertain outcome lost")
			}
		}
	})
}

func TestDatabaseBackupWidePages(t *testing.T) {
	const limit = 100000 / 1600
	first := p.DBRequest{Action: "export", Limit: limit}
	var reads int
	run := func(q p.DBRequest) (p.DBResponse, error) {
		reads++
		if q.Limit != limit || reads > 1 && (q.Action != "fetch" || q.Cursor != "wide") {
			t.Fatalf("page %d dropped the wide-table budget: %+v", reads, q)
		}
		out := p.DBResponse{Rows: make([][]*string, limit)}
		if reads < 3 {
			out.Cursor, out.More = "wide", true
		}
		return out, nil
	}
	if err := readBackupPages(first, run, func(p.DBResponse) error { return nil }); err != nil || reads != 3 {
		t.Fatal(reads, err)
	}
	oversized := func(p.DBRequest) (p.DBResponse, error) {
		return p.DBResponse{Rows: make([][]*string, limit+1)}, nil
	}
	if err := readBackupPages(first, oversized, func(p.DBResponse) error {
		t.Fatal("oversized page reached archive")
		return nil
	}); !errors.Is(err, backupIncomplete) {
		t.Fatal("oversized page was accepted", err)
	}
}

func testBackupPackage(t *testing.T, s *Studio, invalidCount bool) (DatabaseBackupRecord, []byte) {
	t.Helper()
	var buffer bytes.Buffer
	manifest := &backupManifest{ID: p.ID(), Scope: "sales", Engine: "mysql", Tables: []backupTable{
		{Name: "private_table", DDL: "CREATE TABLE private_table (private_field VARCHAR(80))",
			Engine: "InnoDB", Collation: "utf8mb4_bin",
			Columns: []backupColumn{{Name: "private_field", Position: 1, Type: "varchar(80)", Nullable: true}}},
	}}
	enc, err := s.newBackupEncoder(&buffer, manifest)
	if err != nil {
		t.Fatal(err)
	}
	var count backupCount
	for i := range 2 {
		value := "stored-" + string(rune('A'+i)) + "-sensitive-row"
		empty := ""
		rows := [][]*string{{&value}, {nil}, {&empty}}
		for _, row := range rows {
			count.add(row)
		}
		if err := enc.frame(backupFrame{Rows: rows}); err != nil {
			t.Fatal(err)
		}
	}
	if invalidCount {
		count.Rows++
	}
	if err := enc.frame(backupFrame{End: []backupCount{count}}); err != nil {
		t.Fatal(err)
	}
	return DatabaseBackupRecord{ID: manifest.ID, ArchiveID: manifest.ID, Action: "backup", Scope: manifest.Scope, Engine: manifest.Engine,
		Status: "success", Available: true, Total: 1, Tables: 1, Rows: 6, Bytes: enc.size}, buffer.Bytes()
}

func TestDatabaseBackupArchive(t *testing.T) {
	s := backupTestStudio(t)
	rec, raw := testBackupPackage(t, s, false)
	if int64(len(raw)) != rec.Bytes || bytes.Contains(raw, []byte("private_field")) || bytes.Contains(raw, []byte("sensitive-row")) {
		t.Fatal("plaintext leaked or wrong size")
	}
	pages := 0
	info, err := s.readBackup(t.Context(), bytes.NewReader(raw), rec.ID, func(frame backupFrame) error {
		pages++
		if len(frame.Rows) != 3 || frame.Rows[1][0] != nil || frame.Rows[2][0] == nil || *frame.Rows[2][0] != "" {
			t.Fatal("NULL/empty mismatch")
		}
		return nil
	})
	if err != nil || pages != 2 || info.Rows != 6 || len(info.SHA256) != 64 {
		t.Fatal(err, info.Rows, pages)
	}
	rec.SHA256 = info.SHA256
	if info.matches(rec) != nil {
		t.Fatal("record mismatch")
	}
	tampered := bytes.Clone(raw)
	tampered[len(raw)-12] ^= 0x04
	for _, data := range [][]byte{nil, raw[:len(raw)-2], append(bytes.Clone(raw), 0x42), tampered} {
		if _, err := s.readBackup(t.Context(), bytes.NewReader(data), rec.ID, nil); !errors.Is(err, invalidBackup) {
			t.Fatal("invalid archive accepted", err)
		}
	}
	if _, err := s.readBackup(t.Context(), bytes.NewReader(raw), p.ID(), nil); !errors.Is(err, invalidBackup) {
		t.Fatal("swapped ID accepted", err)
	}
	bad, malformed := testBackupPackage(t, s, true)
	if _, err := s.readBackup(t.Context(), bytes.NewReader(malformed), bad.ID, nil); !errors.Is(err, invalidBackup) {
		t.Fatal("bad footer accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_, err = s.readBackup(ctx, bytes.NewReader(raw), rec.ID, func(backupFrame) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancel ignored", err)
	}
}
func TestDatabaseBackupOffline(t *testing.T) {
	s := backupTestStudio(t)
	rec, raw := testBackupPackage(t, s, false)
	info, err := s.readBackup(t.Context(), bytes.NewReader(raw), rec.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec.SHA256 = info.SHA256
	root, err := s.backupRoot(true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err = root.WriteFile(rec.ID+".wsbak", raw, 0600); err != nil {
		t.Fatal(err)
	}
	m := s.backups
	m.mu.Lock()
	m.data.Records = []DatabaseBackupRecord{rec}
	m.mu.Unlock()
	def, err := s.DatabaseBackupDefinition(t.Context(), rec.ID, 0)
	if err != nil || len(def.Tables) != 1 || !strings.Contains(def.DDL, "private_field") {
		t.Fatal(err)
	}
	req := DatabaseBackupRequest{Action: "verify", ArchiveID: rec.ID}
	id, err := s.DatabaseBackupStart(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r := awaitBackup(t, s, id); r.Status != "success" || r.Rows != 6 {
		t.Fatal(r)
	}
	raw[len(raw)-3] ^= 4
	if err = root.WriteFile(rec.ID+".wsbak", raw, 0600); err != nil {
		t.Fatal(err)
	}
	id, err = s.DatabaseBackupStart(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r := awaitBackup(t, s, id); r.Status != "failed" || r.Available {
		t.Fatal(r)
	}
	if state := s.DatabaseBackups(); state.Records[len(state.Records)-1].Status != "corrupt" {
		t.Fatal("bad package still eligible for restore")
	}
	if _, err := s.DatabaseBackupDefinition(t.Context(), rec.ID, 0); err == nil {
		t.Fatal("bad package opened")
	}
	raw[len(raw)-3] ^= 4
	if err = root.WriteFile(rec.ID+".wsbak", raw, 0600); err != nil {
		t.Fatal(err)
	}
	id, err = s.DatabaseBackupStart(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r := awaitBackup(t, s, id); r.Status != "success" {
		t.Fatal(r)
	}
	if state := s.DatabaseBackups(); state.Records[len(state.Records)-1].Status != "success" {
		t.Fatal("successful revalidation ignored")
	}
	if err = s.DatabaseBackupDelete("../unsafe"); err == nil {
		t.Fatal("invalid path accepted")
	}
	// A different file at the same path must survive even if it has the
	// expected size and the user confirmed the original archive ID.
	replacement := bytes.Repeat([]byte{'x'}, len(raw))
	if err := root.WriteFile(rec.ID+".wsbak", replacement, 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.DatabaseBackupDelete(rec.ID); err == nil {
		t.Fatal("deleted unrelated replacement")
	}
	if got, err := root.ReadFile(rec.ID + ".wsbak"); err != nil || !bytes.Equal(got, replacement) {
		t.Fatal("replacement modified", err)
	}
	if err := root.WriteFile(rec.ID+".wsbak", raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.DatabaseBackupDelete(rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DatabaseBackupStart(t.Context(), req); err == nil {
		t.Fatal("deleted package still usable")
	}
}
func TestDatabaseBackupSchedule(t *testing.T) {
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
	v, err := s.DatabaseSave(t.Context(), DatabaseSettings{Profile: DatabaseProfile{Name: "backup-dev", Engine: "mysql", AgentID: agentruntime.LocalDatabaseID, DriverID: "mysql@9.7.0", Host: "127.0.0.1", Port: 3306, Database: "sales"}, Password: "not-a-real-credential"})
	if err != nil {
		t.Fatal(err)
	}
	plan := DatabaseBackupSchedule{ProfileID: v.ID, Scope: "sales", Tables: []string{"private_records"}, At: time.Now().Add(time.Hour).Format("15:04"), Keep: 2}
	if len(s.DatabaseBackups().Schedules) > 0 {
		t.Fatal("unexpected default schedule")
	}
	if err = s.DatabaseBackupScheduleAdd(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	stored, err := s.db.GetValue(t.Context(), "SELECT value FROM app_setting WHERE key=?", backupSetting)
	if err != nil || strings.Contains(stored.String(), "private_records") || strings.Contains(stored.String(), "not-a-real-credential") {
		t.Fatal("schedule not protected")
	}
	s.Close()
	s, err = Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	schedules := s.DatabaseBackups().Schedules
	if len(schedules) != 1 || schedules[0].At != plan.At || schedules[0].Next <= time.Now().UnixMilli() {
		t.Fatal("schedule did not survive restart", schedules)
	}
	if _, err = s.DatabaseRename(t.Context(), v.ID, "renamed", ""); err != nil {
		t.Fatal(err)
	}
	// Fire an already-due entry after changing the bound profile. The worker
	// must refuse the stale target before any JDBC or network connection.
	m := s.backups
	m.mu.Lock()
	m.data.Schedules[0].Next = time.Now().Add(-time.Second).UnixMilli()
	m.mu.Unlock()
	m.signal()
	deadline := time.Now().Add(4 * time.Second)
	for len(s.DatabaseBackups().Records) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	out := s.DatabaseBackups()
	if len(out.Records) != 1 {
		t.Fatal("scheduler did not run")
	}
	if r := awaitBackup(t, s, out.Records[0].ID); r.Status != "failed" || !strings.Contains(r.Message, "身份") {
		t.Fatal(r)
	}
	if err = s.DatabaseBackupScheduleRemove(schedules[0].ID); err != nil || len(s.DatabaseBackups().Schedules) != 0 {
		t.Fatal("schedule removal", err)
	}
	plan.At = "27:10"
	if s.DatabaseBackupScheduleAdd(t.Context(), plan) == nil {
		t.Fatal("invalid clock")
	}
	plan.At, plan.Keep = "01:11", 0
	if s.DatabaseBackupScheduleAdd(t.Context(), plan) == nil {
		t.Fatal("zero retention")
	}
}

func TestDatabaseBackupScheduleWriteFailure(t *testing.T) {
	for _, action := range []string{"add", "remove"} {
		t.Run(action, func(t *testing.T) {
			dir, ctx := t.TempDir(), t.Context()
			var original string
			func() {
				s, err := Open(dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				v, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: DatabaseProfile{
					Name: "local fixture", Engine: "mysql", AgentID: agentruntime.LocalDatabaseID, DriverID: "mysql@9.7.0", Host: "offline.invalid", Port: 3306, Database: "sales",
				}})
				if err != nil {
					t.Fatal(err)
				}
				plan := DatabaseBackupSchedule{ProfileID: v.ID, Scope: "sales", At: time.Now().Add(2 * time.Hour).Format("15:04"), Keep: 2}
				if err = s.DatabaseBackupScheduleAdd(ctx, plan); err != nil {
					t.Fatal(err)
				}
				original = s.DatabaseBackups().Schedules[0].ID
				if _, err = s.db.Exec(ctx, `CREATE TRIGGER simulate_full_disk BEFORE INSERT ON app_setting
					WHEN NEW.key='database_backups_v1' BEGIN SELECT RAISE(ABORT,'injected failure'); END`); err != nil {
					t.Fatal(err)
				}
				if action == "add" {
					err = s.DatabaseBackupScheduleAdd(ctx, plan)
				} else {
					err = s.DatabaseBackupScheduleRemove(original)
				}
				state := s.DatabaseBackups()
				if err == nil || state.Problem == "" {
					t.Fatal("failed write was not reported")
				}
				if len(state.Schedules) != 1 || state.Schedules[0].ID != original {
					t.Error("failed write changed visible schedules")
				}
			}()
			reopened, err := Open(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			state := reopened.DatabaseBackups()
			if state.Problem != "" || len(state.Schedules) != 1 || state.Schedules[0].ID != original {
				t.Fatal("durable schedules changed after a failed update")
			}
		})
	}
}
func TestDatabaseBackupRetention(t *testing.T) {
	s := backupTestStudio(t)
	root, err := s.backupRoot(true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	m := s.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	plan := savedBackupSchedule{DatabaseBackupSchedule: DatabaseBackupSchedule{ID: p.ID(), Keep: 2}}
	m.data.Schedules = []savedBackupSchedule{plan}
	ids := []string{plan.ID, "", p.ID(), plan.ID, plan.ID}
	for _, schedule := range ids {
		record, raw := testBackupPackage(t, s, false)
		record.ScheduleID = schedule
		if err = root.WriteFile(record.ID+".wsbak", raw, 0600); err != nil {
			t.Fatal(err)
		}
		m.data.Records = append(m.data.Records, record)
	}
	m.retainLocked(plan.ID)
	for i, r := range m.data.Records {
		_, err := os.Stat(filepath.Join(s.root, backupDirectory, r.ID+".wsbak"))
		if r.Available != (i < 4) || errors.Is(err, os.ErrNotExist) != (i == 4) {
			t.Fatal("retention crossed schedule or deleted newest", i, err)
		}
	}
	record, raw := testBackupPackage(t, s, false)
	record.ID = p.ID()
	record.ScheduleID = plan.ID
	if err = root.WriteFile(record.ID+".wsbak", raw, 0600); err != nil {
		t.Fatal(err)
	}
	m.data.Records = append(m.data.Records, record)
	m.retainLocked(plan.ID)
	if !m.data.Records[len(m.data.Records)-1].Available || !strings.Contains(m.data.Records[0].Message, "清理") {
		t.Fatal("automatic retention incorrectly deleted unrelated file")
	}
}

func TestDatabaseBackupRetentionRequiresAvailableCopies(t *testing.T) {
	s := backupTestStudio(t)
	root, err := s.backupRoot(true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	m := s.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	plan := savedBackupSchedule{DatabaseBackupSchedule: DatabaseBackupSchedule{ID: p.ID(), Keep: 2}}
	m.data.Schedules = []savedBackupSchedule{plan}
	for i := range 3 {
		record, raw := testBackupPackage(t, s, false)
		record.ScheduleID = plan.ID
		if i != 1 {
			if err := root.WriteFile(record.ID+".wsbak", raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		m.data.Records = append(m.data.Records, record)
	}
	m.retainLocked(plan.ID)
	oldest := m.data.Records[2]
	if !oldest.Available || !s.ownsBackupFile(root, oldest.ID+".wsbak", oldest.ID) {
		t.Fatal("missing newer copy caused the loss of the second good copy")
	}
}

func TestDatabaseBackupInterruptedPublish(t *testing.T) {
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
	root, err := s.backupRoot(true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var records []DatabaseBackupRecord
	for _, stage := range []string{"published", "imported", "before-publish", "replaced", "damaged", "old"} {
		r, raw := testBackupPackage(t, s, false)
		info, err := s.readBackup(t.Context(), bytes.NewReader(raw), r.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Status, r.Available, r.SHA256 = "running", false, info.SHA256
		if stage == "imported" {
			r.Action = "import"
		}
		switch stage {
		case "replaced":
			r.ID = p.ID()
			r.ArchiveID = r.ID
		case "damaged":
			raw[len(raw)-2] ^= 1
		case "old":
			r.SHA256 = ""
		}
		if stage != "before-publish" {
			if err := root.WriteFile(r.ID+".wsbak", raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		records = append(records, r)
	}
	m := s.backups
	m.mu.Lock()
	m.data.Records = records
	err = m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = nil
	reopened, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	resumed := reopened.DatabaseBackups().Records
	if len(resumed) != len(records) {
		t.Fatal("lost interrupted records")
	}
	for i, r := range resumed {
		// Only the bounded envelope is read at startup. The old format has
		// no trusted completion digest, even if a file happens to exist.
		if r.Status != "interrupted" || r.Available != (i == 0 || i == 1 || i == 4) {
			t.Fatalf("unsafe recovery for case %d: %+v", i, r)
		}
		if _, err := reopened.DatabaseBackupDefinition(t.Context(), r.ID, 0); err == nil {
			t.Fatal("unverified interrupted archive became usable")
		}
		id, err := reopened.DatabaseBackupStart(t.Context(), DatabaseBackupRequest{Action: "verify", ArchiveID: r.ID})
		if !r.Available {
			if err == nil {
				t.Fatal("untrusted archive selected")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		verified := awaitBackup(t, reopened, id)
		_, err = reopened.DatabaseBackupDefinition(t.Context(), r.ID, 0)
		if (verified.Status == "success") != (i != 4) || (err == nil) != (i != 4) {
			t.Fatal("full verification failed to gate interrupted archive", i, verified, err)
		}
	}
}

func TestDatabaseBackupInterrupted(t *testing.T) {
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
	dest, err := s.backupRoot(true)
	if err != nil {
		t.Fatal(err)
	}
	ours, raw := testBackupPackage(t, s, false)
	ours.Available, ours.Status = false, "running"
	foreign := ours
	foreign.ID = p.ID()
	for _, record := range []DatabaseBackupRecord{ours, foreign} {
		if err := dest.WriteFile(record.ID+".part", raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	dest.Close()
	m := s.backups
	m.mu.Lock()
	m.data.Records = []DatabaseBackupRecord{ours, foreign}
	err = m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	state := s.DatabaseBackups()
	if len(state.Records) != 2 || state.Records[0].Status != "interrupted" || state.Records[0].Available {
		t.Fatal("interrupted package reported complete")
	}
	if _, err := os.Stat(filepath.Join(state.Directory, ours.ID+".part")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("owned temporary file not cleaned up")
	}
	if _, err := os.Stat(filepath.Join(state.Directory, foreign.ID+".part")); err != nil {
		t.Fatal("cleanup removed a mismatched file")
	}
}

func TestDatabaseBackupConfirmation(t *testing.T) {
	s := backupTestStudio(t)
	profile := DatabaseProfile{Name: "prod", Production: true, Engine: "mysql", AgentID: agentruntime.LocalDatabaseID, DriverID: "mysql@9.7.0", Host: "127.0.0.1", Port: 3306, Database: "sales"}
	save := func(v DatabaseProfile) DatabaseProfile {
		t.Helper()
		stored, err := s.DatabaseSave(t.Context(), DatabaseSettings{Profile: v, Password: "not-a-real-credential"})
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	writer := save(profile)
	profile.Name, profile.ReadOnly = "ro", true
	reader := save(profile)
	_, binding, err := s.backupProfile(t.Context(), writer.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := testBackupPackage(t, s, false)
	m := s.backups
	review := DatabaseBackupReview{ID: p.ID(), ArchiveID: rec.ID, Scope: rec.Scope, ProfileID: writer.ID,
		Confirmation: "生产恢复 prod / sales", Production: true, Expires: time.Now().Add(time.Minute).UnixMilli()}
	m.mu.Lock()
	m.data.Records = []DatabaseBackupRecord{rec}
	m.review = &backupReview{DatabaseBackupReview: review, binding: binding}
	m.mu.Unlock()
	base := DatabaseBackupRequest{Action: "restore", ArchiveID: rec.ID, Scope: rec.Scope, ProfileID: writer.ID, Confirmation: review.Confirmation, ReviewID: review.ID}
	for _, mutate := range []func(*DatabaseBackupRequest){
		func(q *DatabaseBackupRequest) { q.Confirmation = "恢复 prod / sales" },
		func(q *DatabaseBackupRequest) { q.Confirmation += " " },
		func(q *DatabaseBackupRequest) { q.Scope = "other" },
		func(q *DatabaseBackupRequest) { q.ReviewID = p.ID() },
		func(q *DatabaseBackupRequest) { q.CreateMissing = true },
		func(q *DatabaseBackupRequest) { q.ProfileID = reader.ID },
		func(q *DatabaseBackupRequest) { q.ProfileID, q.Action = reader.ID, "preview" },
	} {
		req := base
		mutate(&req)
		if _, err = s.DatabaseBackupStart(t.Context(), req); err == nil {
			t.Fatal("confirmation or read-only bypass")
		}
	}
	writer.Host = "localhost"
	save(writer)
	if _, err = s.DatabaseBackupStart(t.Context(), base); err == nil {
		t.Fatal("stale connection accepted")
	}
	if s.backupBusy() || len(s.DatabaseBackups().Records) != 1 {
		t.Fatal("rejected requests started a job")
	}
}
func TestDatabaseBackupOrdering(t *testing.T) {
	parent := &backupTable{Name: "zparent"}
	child := &backupTable{Name: "achild", ForeignKeys: []backupForeign{{Scope: "s", Table: "zparent"}}}
	tables := map[string]*backupTable{parent.Name: parent, child.Name: child}
	sorted, err := backupOrder("s", tables)
	if err != nil || sorted[0].Name != parent.Name {
		t.Fatal(err)
	}
	parent.ForeignKeys = []backupForeign{{Scope: "s", Table: "achild"}}
	if _, err := backupOrder("s", tables); err == nil {
		t.Fatal("cyclic references accepted")
	}
	parent.ForeignKeys = []backupForeign{{Scope: "other", Table: "user"}}
	if _, err := backupOrder("s", tables); err == nil {
		t.Fatal("cross-schema reference accepted")
	}
}
func TestDatabaseBackupSQL(t *testing.T) {
	c := backupConnection{engine: "postgresql", scope: "archive", schema: "archive"}
	id := backupColumn{Name: "id", Type: "integer", Owner: "pg_catalog", Extra: "GENERATED ALWAYS AS IDENTITY", Sequence: &backupSequence{Next: 4}}
	t1 := backupTable{Name: "book\"s", Engine: "heap", Columns: []backupColumn{id, {Name: "raw_data", Type: "bytea", Owner: "pg_catalog"}},
		DDL: "DROP TABLE external;", Indexes: []backupIndex{{Name: "book_pkey", Method: "btree", Kind: "primary", Parts: []backupIndexPart{{Column: "id"}}}}}
	statements, err := c.createTable(t1)
	if err != nil || strings.Contains(statements[0], "DROP") || !strings.Contains(statements[0], `"archive"."book""s"`) {
		t.Fatal(statements, err)
	}
	q, err := c.statements(t1)
	if err != nil || !strings.Contains(q.insert.SQL, "OVERRIDING SYSTEM VALUE") || !strings.Contains(q.insert.SQL, "pg_catalog.decode(?") {
		t.Fatal(q, err)
	}
	bad := "0; DROP TABLE danger"
	t1.Columns[1].Default = &bad
	if _, err = c.createTable(t1); err == nil {
		t.Fatal("arbitrary default accepted")
	}
	t1.Columns[1].Type = "text); DROP TABLE danger; --"
	if _, err = c.statements(t1); err == nil {
		t.Fatal("arbitrary type accepted")
	}
}
