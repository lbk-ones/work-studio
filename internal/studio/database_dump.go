package studio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/gogf/gf/v2/database/gdb"

	"work-studio/internal/agentruntime"
	"work-studio/internal/dbdrivers"
	"work-studio/internal/process"
	p "work-studio/pkg/agentprotocol"
)

// The caller holds the transfer slot and only publishes the file on success.
// A dump opens an independent connection. Never forward an Agent credential
// or a webview-supplied host, program, password or client option to a local CLI.
func (s *Studio) dumpDatabaseTables(ctx context.Context, t *databaseTransfer, tables []p.DBObject, folder bool, file *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(tables) == 0 || (!folder && len(tables) != 1) {
		return errors.New("请选择要导出的表")
	}
	for _, table := range tables {
		if err := ctx.Err(); err != nil {
			return err
		}
		if table.Catalog != tables[0].Catalog || table.Schema != tables[0].Schema {
			return errors.New("同一次导出的表必须属于同一数据库和模式")
		}
		if table.Name == "" || strings.ContainsAny(table.Name+table.Schema+table.Catalog, "\x00\r\n") {
			return errors.New("官方导出工具不支持该对象名，请使用 INSERT 导出")
		}
	}
	g := s.agents
	g.mu.Lock()
	agentID, _, session := g.findDatabase(t.progress.SessionID)
	local := session != nil && session == t.session && agentID == agentruntime.LocalDatabaseID
	id, engine := t.session.profileID, t.session.engine
	g.mu.Unlock()
	if !local || id == "" {
		return errors.New("官方工具仅支持本机直连，请使用 INSERT 导出")
	}
	var profile DatabaseProfile
	var password string
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		var err error
		profile, password, _, err = s.databaseSettings(tx, DatabaseSettings{Profile: DatabaseProfile{ID: id}}, true)
		return err
	})
	if err != nil {
		return err
	}
	if profile.AgentID != agentruntime.LocalDatabaseID || dbdrivers.ProfileEngine(profile.Engine, profile.DriverID) != engine {
		return errDatabaseGone
	}
	var ca string
	if profile.TrustedCertificate != "" {
		cert, err := os.CreateTemp("", "work-studio-dump-ca-*.pem")
		if err != nil {
			return err
		}
		ca = cert.Name()
		defer os.Remove(ca)
		_, err = cert.WriteString(profile.TrustedCertificate)
		closeErr := cert.Close()
		if err != nil || closeErr != nil {
			return errors.New("写入导出工具的临时 CA 证书失败")
		}
	}
	base, err := databaseDumpCommand(s.root, engine, profile, tables[0], password, ca)
	if err != nil {
		return err
	}
	path, err := exec.LookPath(base.name)
	if err != nil || !filepath.IsAbs(path) || (runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(path), ".exe")) {
		return fmt.Errorf("未找到 %s 可执行程序，请安装官方工具并加入本机 PATH，或使用 INSERT 导出", base.name)
	}
	for len(tables) != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		cmd, n := base.batch(path, tables, folder)
		if n == 0 {
			return fmt.Errorf("表 %q 的导出参数过长，请使用 INSERT 导出", tables[0].Name)
		}
		t.progress.Table = tables[0].Name
		t.update(0, false)
		if engine == "sqlite" {
			err = dumpSQLite(ctx, path, cmd.args, tables[0].Name, file)
		} else {
			err = cmd.run(ctx, path, file)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if n == 1 {
				return fmt.Errorf("导出表 %q 失败，%w", tables[0].Name, err)
			}
			return fmt.Errorf("导出 %q 等 %d 张表失败，%w", tables[0].Name, n, err)
		}
		t.progress.Tables += n
		t.progress.Table = tables[n-1].Name
		tables = tables[n:]
		if len(tables) > 0 {
			if _, err := file.WriteString("\n"); err != nil {
				return err
			}
		}
	}
	return nil
}

type dumpCommand struct {
	name  string
	args  []string
	env   []string
	input io.Reader
}

// Keep as many tables as possible in one transaction. A Windows command line
// fits 32767 UTF-16 units including NUL. Twice the UTF-8 length plus quotes
// and a space bounds the escaped size even for trailing slashes and quotes.
func (cmd dumpCommand) batch(path string, tables []p.DBObject, folder bool) (dumpCommand, int) {
	if cmd.name == "sqlite3" {
		return cmd, 1
	}
	cost := func(arg string) int { return len(arg)*2 + 3 }
	remaining := 32766 - cost(path)
	for _, arg := range cmd.args {
		remaining -= cost(arg)
	}
	for i, table := range tables {
		arg := table.Name
		if cmd.name == "pg_dump" {
			// The folder already lists each inheritance child and partition in
			// this schema. Expanding them here would duplicate data across
			// batches and could include a child from an unselected schema.
			pattern, _ := databaseTargetName("postgresql", "", table)
			if folder {
				arg = "--table=" + pattern
			} else {
				arg = "--table-and-children=" + pattern
			}
		}
		if remaining < cost(arg) {
			return cmd, i
		}
		remaining -= cost(arg)
		cmd.args = append(cmd.args, arg)
	}
	return cmd, len(tables)
}

func (cmd dumpCommand) run(ctx context.Context, path string, out io.Writer) error {
	// A CLI diagnostic can contain connection details or data. Do not include
	// stderr, the environment or the command line in the desktop error.
	err := process.RunWithInput(ctx, path, "", cmd.args, cmd.env, cmd.input, out, io.Discard)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if cmd.name == "pg_dump" {
			return errors.New("pg_dump 导出失败，请使用 16 或更高且兼容服务器的版本，并检查连接、证书和表权限")
		}
		return fmt.Errorf("%s 导出失败，请检查工具版本、连接、证书和表权限", cmd.name)
	}
	return nil
}

func databaseDumpCommand(root, engine string, v DatabaseProfile, table p.DBObject, password, ca string) (dumpCommand, error) {
	var cmd dumpCommand
	if engine == "sqlite" {
		if v.Database == ":memory:" || (table.Catalog != "" && table.Catalog != "main") || table.Schema != "" || password != "" {
			return cmd, errors.New("sqlite3 仅支持未加密文件的 main 库，请使用 INSERT 导出其他表")
		}
		path, err := sqliteDumpFile(root, v.Database)
		if err != nil {
			return cmd, err
		}
		return dumpCommand{name: "sqlite3", args: []string{"-batch", "-bail", "-readonly", "-init", os.DevNull, path}}, nil
	}
	if engine != "mysql" && engine != "mariadb" && engine != "postgresql" {
		return cmd, errors.New("当前数据库没有可用的官方导出工具，请使用 INSERT 导出")
	}
	// Apply the same endpoint validation as JDBC. In particular pg_dump
	// accepts a connection string in place of a database name.
	if _, err := dbdrivers.JDBCURL(dbdrivers.Driver{Engine: engine}, v.Host, v.Port, v.Database, v.SSL); err != nil {
		return cmd, err
	}
	if v.User == "" {
		return cmd, errors.New("官方导出工具需要明确的数据库用户名")
	}
	host := strings.Trim(v.Host, "[]")
	port := strconv.Itoa(v.Port)
	if engine == "postgresql" {
		if table.Schema == "" || v.Database == "" || (table.Catalog != "" && table.Catalog != v.Database) {
			return cmd, errors.New("pg_dump 需要当前数据库中带模式名的表")
		}
		cmd.name = "pg_dump"
		cmd.args = []string{"--data-only", "--no-password", "--strict-names",
			"--host=" + host, "--port=" + port, "--username=" + v.User, "--dbname=" + v.Database}
		// Service-file options take precedence over environment variables.
		// Fail closed if a PGSERVICE inherited from the desktop would replace
		// the target address, credentials or TLS policy.
		cmd.env = []string{"PGPASSWORD=" + password, "PGPASSFILE=" + os.DevNull, "PGHOSTADDR=", "PGGSSENCMODE=disable",
			"PGSERVICEFILE=" + os.DevNull, "PGSYSCONFDIR=" + os.DevNull}
		if v.SSL {
			if ca == "" {
				ca = "system"
			}
			cmd.env = append(cmd.env, "PGSSLMODE=verify-full", "PGSSLROOTCERT="+ca)
		} else {
			cmd.env = append(cmd.env, "PGSSLMODE=disable")
		}
		return cmd, nil
	}
	db := table.Catalog
	if db == "" {
		db = v.Database
	}
	if db == "" || table.Schema != "" {
		return cmd, errors.New("请选择带数据库名的 MySQL 或 MariaDB 表")
	}
	cmd.name = "mysqldump"
	cmd.args = []string{"--no-defaults", "--protocol=tcp", "--host=" + host, "--port=" + port, "--user=" + v.User,
		"--single-transaction", "--quick", "--skip-lock-tables", "--skip-add-locks", "--skip-disable-keys",
		"--no-create-info", "--skip-triggers", "--hex-blob", "--default-character-set=utf8mb4"}
	cmd.env = []string{"MYSQL_PWD=" + password, "MYSQL_TEST_LOGIN_FILE=" + os.DevNull}
	if engine == "mysql" {
		cmd.args = append(cmd.args, "--set-gtid-purged=OFF", "--no-tablespaces")
		if v.SSL {
			cmd.args = append(cmd.args, "--ssl-mode=VERIFY_IDENTITY")
		} else {
			cmd.args = append(cmd.args, "--ssl-mode=DISABLED")
		}
	} else {
		cmd.name = "mariadb-dump"
		if v.SSL {
			cmd.args = append(cmd.args, "--ssl", "--ssl-verify-server-cert")
		} else {
			cmd.args = append(cmd.args, "--skip-ssl")
		}
	}
	if v.SSL && ca != "" {
		cmd.args = append(cmd.args, "--ssl-ca="+ca)
	}
	cmd.args = append(cmd.args, "--", db)
	return cmd, nil
}

// Mirror the local JDBC file layout. A bare name is relative to the desktop's
// managed database directory, never the current process directory.
func sqliteDumpFile(root, name string) (string, error) {
	if !filepath.IsAbs(name) {
		if !filepath.IsLocal(name) || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\:") {
			return "", errors.New("无效的 SQLite 文件名")
		}
		for _, dir := range []string{"database", "files", agentruntime.LocalDatabaseID} {
			root = filepath.Join(root, dir)
			if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("SQLite 文件目录无效")
			}
		}
		name = filepath.Join(root, name)
	}
	if err := dbdrivers.ValidateFilePath(name); err != nil {
		return "", err
	}
	if info, err := os.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return "", errors.New("SQLite 数据库文件不存在或不是普通文件")
	}
	return name, nil
}

func dumpSQLite(ctx context.Context, path string, args []string, name string, file *os.File) error {
	// .dump uses a LIKE pattern. Instead select the exact table and let
	// sqlite3 format INSERT values, omitting generated and hidden columns.
	_, quote := databaseTargetName("sqlite", "", p.DBObject{})
	var schema bytes.Buffer
	cmd := dumpCommand{name: "sqlite3", args: append([]string{"-json"}, args...)}
	cmd.input = strings.NewReader("PRAGMA main.table_xinfo(" + quote(name) + ");\n")
	if err := cmd.run(ctx, path, &schema); err != nil {
		return err
	}
	var columns []struct {
		Name   string
		Hidden int
	}
	if err := json.Unmarshal(schema.Bytes(), &columns); err != nil {
		return errors.New("sqlite3 无法读取表结构，请检查表名及工具版本")
	}
	var fields []string
	for _, col := range columns {
		if col.Hidden == 0 {
			if strings.ContainsAny(col.Name, "\x00\r\n") {
				return errors.New("sqlite3 不支持该列名，请使用 INSERT 导出")
			}
			fields = append(fields, quote(col.Name))
		}
	}
	if len(fields) == 0 {
		return errors.New("SQLite 表没有可导出的列")
	}
	// A dot-command quoted argument uses C escapes, unlike SQL identifiers.
	dest := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `"`
	if strings.HasPrefix(name, "-") {
		dest = "--tablename " + dest
	}
	// The projection of a wide table may exceed the OS command-line limit.
	// Each command occupies one line. Identifiers containing line breaks are
	// rejected before writing them to the SQLite CLI's standard input.
	cmd.args = args
	cmd.input = strings.NewReader(".mode insert " + dest + "\nSELECT " + strings.Join(fields, ",") + " FROM main." + quote(name) + ";\n")
	return cmd.run(ctx, path, file)
}
