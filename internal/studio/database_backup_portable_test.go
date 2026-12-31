package studio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

const portableTestPassword = "Temporary-Only-Bundle-2026!"

func testPortableTransfer(t *testing.T, source, dest *Studio, original DatabaseBackupRecord) DatabaseBackupRecord {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "transfer.wsbp")
	id, err := source.DatabaseBackupExport(ctx, original.ID, path, portableTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	exported := awaitBackup(t, source, id)
	if exported.Status != "success" || exported.Available || exported.Rows != original.Rows || exported.SHA256 == "" {
		t.Fatal("portable export", exported.Status, exported.Message)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	if !bytes.HasPrefix(data, []byte(portableMagic)) || hex.EncodeToString(hash[:]) != exported.SHA256 || int64(len(data)) != exported.Bytes {
		t.Fatal("unexpected portable envelope or checksum")
	}
	for _, value := range []string{original.ID, original.Name, original.ProfileID, portableTestPassword, "private_field", "sensitive-row", "CREATE TABLE"} {
		if value != "" && bytes.Contains(data, []byte(value)) {
			t.Fatal("source information disclosed in portable envelope")
		}
	}
	if _, err = os.Stat(path + ".part"); err == nil {
		t.Fatal("unexpected plaintext scratch file")
	}
	damaged := filepath.Join(filepath.Dir(path), "damaged.wsbp")
	data[len(data)-1] ^= 1
	if err = os.WriteFile(damaged, data, 0600); err != nil {
		t.Fatal(err)
	}
	previous := dest.DatabaseBackups()
	for _, tc := range []struct{ path, password string }{{path, portableTestPassword + "Oops"}, {damaged, portableTestPassword}} {
		id, err = dest.DatabaseBackupImport(ctx, tc.path, tc.password)
		if err != nil {
			t.Fatal(err)
		}
		got := awaitBackup(t, dest, id)
		if got.Status != "failed" || got.Available || got.Message != invalidPortable.Error() {
			t.Fatal("portable failure", got.Status, got.Message)
		}
		for _, ext := range []string{".part", ".wsbak"} {
			if _, err = os.Stat(filepath.Join(previous.Directory, id+ext)); !os.IsNotExist(err) {
				t.Fatal("orphaned import", err)
			}
		}
	}
	id, err = dest.DatabaseBackupImport(ctx, path, portableTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	imported := awaitBackup(t, dest, id)
	if imported.Status != "success" || !imported.Available || imported.Action != "import" || imported.ID == original.ID ||
		imported.ID != imported.ArchiveID || imported.ProfileID != "" || imported.ScheduleID != "" || imported.Rows != original.Rows ||
		imported.Engine != original.Engine || imported.Total != original.Total || imported.Scope != original.Scope ||
		imported.SHA256 == original.SHA256 || imported.SHA256 == exported.SHA256 || len(dest.DatabaseBackups().Schedules) != len(previous.Schedules) {
		t.Fatal("portable import", imported.Status, imported.Message)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	id, err = dest.DatabaseBackupStart(ctx, DatabaseBackupRequest{Action: "verify", ArchiveID: imported.ID})
	if err != nil {
		t.Fatal(err)
	}
	if checked := awaitBackup(t, dest, id); checked.Status != "success" || checked.Rows != original.Rows {
		t.Fatal("local verification after portable removal", checked.Message)
	}
	result, _ := json.Marshal(dest.DatabaseBackups())
	if bytes.Contains(result, []byte(portableTestPassword)) || bytes.Contains(result, []byte("transfer.wsbp")) {
		t.Fatal("secret or external path in saved history")
	}
	t.Logf("portable transfer between independent workspaces, rows=%d, encrypted=%d bytes, wrong-password and damage checks passed", imported.Rows, exported.Bytes)
	return imported
}

func portableFixture(t *testing.T, s *Studio) DatabaseBackupRecord {
	t.Helper()
	rec, raw := testBackupPackage(t, s, false)
	rec.ProfileID = "private-profile"
	rec.Name = "private-connection"
	hash := sha256.Sum256(raw)
	rec.SHA256 = hex.EncodeToString(hash[:])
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
	err = m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return rec
}
func TestDatabaseBackupPortable(t *testing.T) {
	source, dest := backupTestStudio(t), backupTestStudio(t)
	archive := portableFixture(t, source)
	imported := testPortableTransfer(t, source, dest, archive)
	def, err := dest.DatabaseBackupDefinition(t.Context(), imported.ID, 0)
	if err != nil || len(def.Tables) != 1 || !strings.Contains(def.DDL, "private_field") {
		t.Fatal("imported definition", err)
	}
	target, err := dest.DatabaseSave(t.Context(), DatabaseSettings{Profile: DatabaseProfile{Name: "isolated", AgentID: agentruntime.LocalDatabaseID,
		Engine: "mysql", DriverID: "mysql@9.7.0", Host: "127.0.0.1", Port: 3306, Database: "sales"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"preview", "restore"} {
		_, err = dest.DatabaseBackupStart(t.Context(), DatabaseBackupRequest{Action: action, ProfileID: target.ID, Scope: "sales", ArchiveID: imported.ID, CreateMissing: true})
		if err == nil || !strings.Contains(err.Error(), "同构空表") {
			t.Fatal("portable auto-create was not blocked", err)
		}
	}
	if err = dest.DatabaseBackupDelete(imported.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = source.DatabaseBackupDefinition(t.Context(), archive.ID, 0); err != nil {
		t.Fatal("original was modified", err)
	}
}

func TestDatabaseBackupPortableAdmission(t *testing.T) {
	s := backupTestStudio(t)
	archive := portableFixture(t, s)
	path := filepath.Join(t.TempDir(), "target.wsbp")
	for _, secret := range []string{"", "weak-password", " abcdefghijklmnop7!", "abc\nd0123456AB7!", strings.Repeat("A0!", 10), strings.Repeat("A0!z", 100), "abcdefghijklmnopqrst"} {
		if _, err := s.DatabaseBackupExport(t.Context(), archive.ID, path, secret); err == nil {
			t.Fatal("weak or malformed password accepted")
		}
	}
	if !strongPortablePassword("独立工作区口令仅用于本机测试2026!") {
		t.Fatal("Unicode password rejected")
	}
	for _, name := range []string{"relative.wsbp", path + ".wsbak", path + ":stream.wsbp"} {
		if _, err := s.DatabaseBackupImport(t.Context(), name, portableTestPassword); err == nil {
			t.Fatal("bad extension or stream accepted")
		}
	}
	for _, action := range []string{"import", "export"} {
		if _, err := s.DatabaseBackupStart(t.Context(), DatabaseBackupRequest{Action: action, ArchiveID: archive.ID}); err == nil {
			t.Fatal("ordinary requests bypassed file picker")
		}
	}
	if s.backupBusy() || len(s.DatabaseBackups().Records) != 1 {
		t.Fatal("invalid request started task")
	}
	id, err := s.DatabaseBackupExport(t.Context(), archive.ID, path, portableTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DatabaseBackupCancel(id); err != nil {
		t.Fatal(err)
	}
	if r := awaitBackup(t, s, id); r.Status != "cancelled" || r.Available {
		t.Fatal("cancelled export reported complete")
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 0 {
		t.Fatal("cancel left a file")
	}
	if err = os.WriteFile(path, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err = s.DatabaseBackupExport(t.Context(), archive.ID, path, portableTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if r := awaitBackup(t, s, id); r.Status != "failed" || r.Available {
		t.Fatal("existing destination accepted")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "untouched" {
		t.Fatal("destination overwritten")
	}
}

func TestDatabaseBackupPortableLimits(t *testing.T) {
	if portableFrameBudget(bytes.Repeat([]byte("{}"), 20001)) || portableFrameBudget(bytes.Repeat([]byte("["), 13)) ||
		portableFrameBudget(make([]byte, portableBlockLimit+1)) || !portableFrameBudget([]byte(`{"value":"[[[escaped\"text]]]]]]"}`)) {
		t.Fatal("bad JSON complexity budget")
	}
	encoder := backupEncoder{portable: true, size: portableLimit}
	if err := encoder.block([]byte("limit")); !errors.Is(err, portableTooLarge) {
		t.Fatal("unbounded encrypted file")
	}
	encoder.size = 0
	encoder.index = portableFrames
	if err := encoder.frame(backupFrame{}); !errors.Is(err, portableTooLarge) {
		t.Fatal("unbounded frame count")
	}
	encoder.index = 0
	encoder.expanded = portableExpandedLimit
	if err := encoder.frame(backupFrame{}); !errors.Is(err, portableTooLarge) {
		t.Fatal("unbounded inflated size")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	out, err := createBackupOutput(root, "archive.wsbp", "archive.part")
	if err != nil {
		t.Fatal(err)
	}
	if err = root.WriteFile("archive.wsbp", []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = out.publish(t.Context()); err == nil {
		t.Fatal("raced destination overwritten")
	}
	out.close()
	if data, err := root.ReadFile("archive.wsbp"); err != nil || string(data) != "unrelated" {
		t.Fatal("raced destination modified")
	}
	tmp, err := createBackupOutput(root, "another.wsbp", "another.part")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = tmp.publish(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel not observed at publication")
	}
	tmp.close()
	for _, name := range []string{"archive.part", "another.part", "another.wsbp"} {
		if _, err := root.Lstat(name); !os.IsNotExist(err) {
			t.Fatal("unexpected file after aborted publication")
		}
	}
}

func TestDatabaseBackupPortableUntrusted(t *testing.T) {
	s := backupTestStudio(t)
	rec, raw := testBackupPackage(t, s, false)
	local, err := s.readBackup(t.Context(), bytes.NewReader(raw), rec.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	sanitized, err := portableSchema(local.Manifest, "")
	if err != nil {
		t.Fatal(err)
	}
	if sanitized.manifest.ID != portableID || sanitized.manifest.Version != "" || sanitized.manifest.Tables[0].DDL != "" {
		t.Fatal("local metadata leaked")
	}
	encoded, _ := json.Marshal(sanitized.manifest)
	for _, mutate := range []func(*backupManifest){
		func(m *backupManifest) { m.ID = p.ID() },
		func(m *backupManifest) { m.Scope = "sales; DROP schema test" },
		func(m *backupManifest) { m.Version = "unexpected" },
		func(m *backupManifest) { m.Tables[0].DDL = "DROP TABLE any_table" },
		func(m *backupManifest) { m.Tables[0].Name = "t_id --" },
		func(m *backupManifest) { m.Tables[0].Columns[0].Type = "TEXT); DROP DATABASE any_database" },
		func(m *backupManifest) { m.Tables[0].Columns[0].Extra = "ON UPDATE bad()" },
		func(m *backupManifest) { m.Tables[0].Columns[0].Generation = "1" },
		func(m *backupManifest) { m.Tables[0].Columns[0].Position = 7 },
		func(m *backupManifest) { m.Tables[0].AutoIncrement = 999999 },
		func(m *backupManifest) {
			m.Tables[0].Indexes = []backupIndex{{Name: "idx", Kind: "index", Method: "btree", Parts: []backupIndexPart{{Expression: "(malicious())"}}}}
		},
		func(m *backupManifest) {
			m.Tables[0].ForeignKeys = []backupForeign{{Name: "fk", Table: "private_table", Scope: m.Scope}}
		},
		func(m *backupManifest) { m.Tables = append(m.Tables, m.Tables[0]) },
	} {
		var m backupManifest
		if json.Unmarshal(encoded, &m) != nil {
			t.Fatal("fixture")
		}
		mutate(&m)
		if _, err := portableSchema(&m, p.ID()); !errors.Is(err, unsupportedPortable) {
			t.Fatal("unsafe metadata admitted")
		}
	}
	for _, tc := range []struct{ kind, value string }{{"integer", "1; SELECT 1"}, {"number", "1+1"}, {"timestamp", "0.000"}, {"bool", "2"}, {"unsigned", "-1"}, {"json", "{"}, {"hex", "aa0"}, {"hex", "GG"}, {"bits", "0102"}} {
		field := portableField{kind: tc.kind}
		if field.accepts(&tc.value) || field.accepts(nil) {
			t.Fatal("malformed portable numeric or binary admitted", tc.kind)
		}
	}
	sqlLike := "'; DROP TABLE notes; --"
	if err := sanitized.validateRows(backupFrame{Rows: [][]*string{{&sqlLike}}}); err != nil {
		t.Fatal("ordinary bound text lost", err)
	}
	// Even someone who knows the portable password cannot insert a DDL script
	// into a fresh local archive via a correctly authenticated envelope.
	sanitized.manifest.Tables[0].DDL = "DROP TABLE notes"
	env, err := newPortableEnvelope(nil, []byte(portableTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	var bundle bytes.Buffer
	writer, err := env.encoder(&bundle, sanitized.manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err = writer.frame(backupFrame{End: []backupCount{{}}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "untrusted.wsbp")
	if err = os.WriteFile(path, bundle.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := s.DatabaseBackupImport(t.Context(), path, portableTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if result := awaitBackup(t, s, id); result.Available || result.Message != unsupportedPortable.Error() {
		t.Fatal("DDL smuggling accepted")
	}
	if files, err := os.ReadDir(s.DatabaseBackups().Directory); err != nil || len(files) != 0 {
		t.Fatal("unsafe archive left a managed file")
	}
}
