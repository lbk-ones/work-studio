package studio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

func TestDatabaseDumpArguments(t *testing.T) {
	const secret = "secret='a\n--password"
	const cert = "CA certificate.pem"
	profile := DatabaseProfile{Host: "[::1]", Port: 5432, User: "-alice", Database: "shop", SSL: true}
	table := p.DBObject{Type: "TABLE", Catalog: "shop", Schema: `a.b"c`, Name: `--arg*?[%_]."Q`}
	cmd, err := databaseDumpCommand("", "postgresql", profile, table, secret, cert)
	if err != nil {
		t.Fatal(err)
	}
	cmd, _ = cmd.batch("pg_dump", []p.DBObject{table}, false)
	if cmd.name != "pg_dump" || strings.Contains(strings.Join(cmd.args, " "), secret) {
		t.Fatal("incorrect program or credentials exposed on command line")
	}
	for _, arg := range []string{"--data-only", "--host=::1", "--port=5432", "--username=-alice", "--dbname=shop",
		"--no-password", "--strict-names", `--table-and-children="a.b""c"."--arg*?[%_].""Q"`} {
		if !slices.Contains(cmd.args, arg) {
			t.Errorf("missing %s", arg)
		}
	}
	if !slices.Contains(cmd.env, "PGPASSWORD="+secret) || !slices.Contains(cmd.env, "PGSSLMODE=verify-full") || !slices.Contains(cmd.env, "PGSSLROOTCERT="+cert) {
		t.Fatal("missing PostgreSQL password or TLS verification")
	}
	table.Catalog, table.Schema = "--another db", ""
	for _, tc := range []struct{ engine, name, verify string }{
		{"mysql", "mysqldump", "--ssl-mode=VERIFY_IDENTITY"},
		{"mariadb", "mariadb-dump", "--ssl-verify-server-cert"},
	} {
		cmd, err := databaseDumpCommand("", tc.engine, profile, table, secret, cert)
		if err != nil {
			t.Fatal(err)
		}
		cmd, _ = cmd.batch(tc.name, []p.DBObject{table}, false)
		if cmd.name != tc.name || cmd.args[0] != "--no-defaults" || !slices.Equal(cmd.args[len(cmd.args)-3:], []string{"--", table.Catalog, table.Name}) ||
			!slices.Contains(cmd.env, "MYSQL_PWD="+secret) || strings.Contains(strings.Join(cmd.args, " "), secret) {
			t.Fatal(tc.name, "incorrect target, option boundary or password handling")
		}
		for _, arg := range []string{tc.verify, "--ssl-ca=" + cert, "--protocol=tcp", "--skip-triggers", "--no-create-info", "--hex-blob"} {
			if !slices.Contains(cmd.args, arg) {
				t.Errorf("%s missing %s", tc.name, arg)
			}
		}
	}
}

func TestDatabaseDumpFolderBatches(t *testing.T) {
	profile := DatabaseProfile{Host: "localhost", Port: 5432, User: "alice", Database: "shop"}
	for _, engine := range []string{"postgresql", "mysql", "mariadb"} {
		t.Run(engine, func(t *testing.T) {
			tables := make([]p.DBObject, 1300)
			expected := make([]string, len(tables))
			for i := range tables {
				name := fmt.Sprintf(`--图书.%d" *_?\`, i)
				tables[i] = p.DBObject{Type: "TABLE", Catalog: "shop", Name: name}
				expected[i] = name
				if engine == "postgresql" {
					tables[i].Schema = `s".*`
					expected[i] = fmt.Sprintf(`--table="s"".*"."--图书.%d"" *_?\"`, i)
				}
			}
			base, err := databaseDumpCommand("", engine, profile, tables[0], "", "")
			if err != nil {
				t.Fatal(err)
			}
			var actual []string
			batches := 0
			for len(tables) != 0 {
				cmd, n := base.batch(base.name, tables, true)
				if n <= 0 || n > len(tables) || !slices.Equal(base.args, cmd.args[:len(base.args)]) {
					t.Fatal("invalid batch or connection arguments")
				}
				if size := len(strings.Join(cmd.args, " ")); size > 32766 {
					t.Fatalf("batch too large: %d", size)
				}
				actual = append(actual, cmd.args[len(base.args):]...)
				tables = tables[n:]
				batches++
			}
			if batches <= 1 || !slices.Equal(actual, expected) {
				t.Fatalf("unexpected targets in %d batches", batches)
			}
			single := p.DBObject{Name: "one", Schema: "public"}
			cmd, n := base.batch(base.name, []p.DBObject{single}, true)
			if n != 1 || engine == "postgresql" && cmd.args[len(cmd.args)-1] != `--table="public"."one"` {
				t.Fatal("a folder with one table must not expand children")
			}
			single.Name = strings.Repeat("a", 32767)
			if _, n := base.batch(base.name, []p.DBObject{single}, true); n != 0 {
				t.Fatal("oversized argument accepted")
			}
		})
	}
}

func TestDatabaseDumpRejectsAmbiguousTargets(t *testing.T) {
	s := &Studio{}
	for _, tables := range [][]p.DBObject{
		nil, {{Name: "a"}, {Name: "b\nc"}},
		{{Schema: "app", Name: "a"}, {Schema: "other", Name: "a"}},
		{{Catalog: "db1", Name: "a"}, {Catalog: "db2", Name: "a"}},
	} {
		if err := s.dumpDatabaseTables(t.Context(), nil, tables, true, nil); err == nil {
			t.Fatal("accepted invalid folder targets", tables)
		}
	}
	for _, tc := range []struct{ engine, db, catalog, schema, name string }{
		{"postgresql", "db", "other", "public", "books"},
		{"postgresql", "db", "db", "", "books"},
		{"postgresql", "host=elsewhere", "", "public", "books"},
		{"mysql", "db", "db", "different", "books"},
		{"sqlite", ":memory:", "main", "", "books"},
		{"sqlite", "db", "attached", "", "books"},
		{"sqlite", "../db", "main", "", "books"},
		{"generic", "db", "db", "", "books"},
	} {
		v := DatabaseProfile{Database: tc.db, Host: "localhost", Port: 1234, User: "test"}
		table := p.DBObject{Type: "TABLE", Catalog: tc.catalog, Schema: tc.schema, Name: tc.name}
		if _, err := databaseDumpCommand("", tc.engine, v, table, "", ""); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}

func TestDatabaseDumpToolFailure(t *testing.T) {
	if os.Getenv("WORK_STUDIO_DUMP_TEST") == "1" {
		fmt.Fprintln(os.Stderr, os.Getenv("PGPASSWORD"))
		os.Exit(2)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := dumpCommand{name: "pg_dump", args: []string{"-test.run=^TestDatabaseDumpToolFailure$"}, env: []string{"WORK_STUDIO_DUMP_TEST=1", "PGPASSWORD=tool-secret"}}
	if err := cmd.run(t.Context(), self, io.Discard); err == nil || strings.Contains(err.Error(), "tool-secret") || !strings.Contains(err.Error(), "pg_dump") {
		t.Fatal("missing or unsafe CLI error", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(cmd.run(ctx, self, io.Discard), context.Canceled) {
		t.Fatal("cancellation not propagated")
	}
}

func TestDatabaseDumpRemoteSessionRejected(t *testing.T) {
	handle := &databaseHandle{profileID: p.ID(), engine: "mysql"}
	s := &Studio{agents: &agentConnections{sessions: map[string]*agentSession{
		p.ID(): {databases: map[string]*databaseHandle{"session": handle}},
	}}}
	tr := &databaseTransfer{session: handle, progress: DatabaseFileProgress{SessionID: "session"}}
	err := s.dumpDatabaseTables(t.Context(), tr, []p.DBObject{{Name: "table"}}, false, nil)
	if err == nil || !strings.Contains(err.Error(), "本机直连") {
		t.Fatal(err)
	}
}

func TestDatabaseDumpLocalSQLite(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "database", "files", agentruntime.LocalDatabaseID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "book store.db")
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	table := p.DBObject{Type: "TABLE", Name: `b"oo%_ks`, Catalog: "main"}
	var cmd dumpCommand
	for _, name := range []string{db, filepath.Base(db)} {
		var err error
		cmd, err = databaseDumpCommand(root, "sqlite", DatabaseProfile{Database: name}, table, "", "")
		if err != nil || cmd.name != "sqlite3" || !slices.Contains(cmd.args, "-readonly") || cmd.args[len(cmd.args)-1] != db {
			t.Fatal(cmd, err)
		}
	}
	path, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Log("sqlite3 not found, command arguments checked")
		return
	}
	run := func(file, sql string) string {
		out, err := exec.CommandContext(t.Context(), path, "-batch", "-bail", "-init", os.DevNull, file, sql).CombinedOutput()
		if err != nil {
			t.Fatalf("sqlite3: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const ddl = `CREATE TABLE "b""oo%_ks"(id INTEGER, msg TEXT, x INTEGER AS (id*2));`
	run(db, ddl+`INSERT INTO "b""oo%_ks" VALUES(3,'a''b'); CREATE TABLE "b""ooTks"(id); INSERT INTO "b""ooTks" VALUES(1);`)
	f, err := os.CreateTemp(root, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = dumpSQLite(t.Context(), path, cmd.args, table.Name, f); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := run(":memory:", ddl+string(data)+`SELECT * FROM "b""oo%_ks";`); got != "3|a'b|6" {
		t.Fatalf("unexpected SQLite roundtrip: %q", got)
	}
}
