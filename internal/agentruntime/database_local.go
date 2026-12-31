package agentruntime

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"work-studio/internal/agentwire"
	"work-studio/internal/dbdrivers"
)

// LocalDatabaseID is a desktop-only selector. It cannot collide with a node ID.
const LocalDatabaseID = "local"

// Only the desktop file tool can set LocalQueryFile. Keep the existing
// DuckDB profile defaults intact, including their external access policy.
func localQueryOptions(owner string, e agentwire.DatabaseEndpoint) (map[string]string, error) {
	if owner != LocalDatabaseID || e.Engine != "duckdb" || e.Database != ":memory:" || !e.ReadOnly ||
		len(e.Options) != 0 || !strings.HasPrefix(e.DriverID, "duckdb@") {
		return nil, errors.New("文件快查仅支持本机内置 DuckDB 只读连接")
	}
	if err := dbdrivers.ValidateQueryFile(e.LocalQueryFile); err != nil {
		return nil, err
	}
	// The list syntax uses double quotes. Path validation excludes quotes
	// and backslash escapes, so a comma in a filename stays inside one entry.
	return map[string]string{
		"threads": "2", "memory_limit": "256MiB", "temp_directory": "",
		"autoinstall_known_extensions": "false", "enable_external_access": "false",
		"allowed_paths": `["` + filepath.ToSlash(e.LocalQueryFile) + `"]`,
	}, nil
}

// NewLocalDatabase runs only the driver manager and JDBC workers. No Agent,
// server, network relay or Agent configuration is created.
func NewLocalDatabase(ctx context.Context, root string, java func() (string, error), expired func(string)) (*DatabaseExecutor, error) {
	drivers, err := dbdrivers.New(root)
	if err != nil {
		return nil, err
	}
	policy := DatabaseConfig{Enabled: true, FileAccess: true, MaxSessions: DefaultDatabaseConnections, IdleMinutes: 30}
	return &DatabaseExecutor{
		ctx: ctx, owner: LocalDatabaseID, root: root, drivers: drivers, policy: policy,
		dbSlots: make(chan struct{}, policy.MaxSessions), dbDownloads: make(chan struct{}, 2),
		sessions: make(map[string]*databaseSession), expired: expired,
		java: func(_ string) (string, func(), error) {
			file, err := java()
			if err != nil {
				return "", nil, err
			}
			if real, err := filepath.EvalSymlinks(file); err == nil {
				file = real
			}
			if !databaseJDK("", file) {
				return "", nil, errors.New("请在本机工具链中配置 JDK 17 或更高版本，需包含 javac")
			}
			return file, func() {}, nil
		},
		target: func(e agentwire.DatabaseEndpoint) (string, error) { return localDatabaseTarget(root, e) },
	}, nil
}

func localDatabaseTarget(root string, e agentwire.DatabaseEndpoint) (string, error) {
	if !dbdrivers.FileEngine(e.Engine) || e.Database == ":memory:" {
		return e.Database, nil
	}
	if !filepath.IsAbs(e.Database) {
		return managedDatabaseFile(root, LocalDatabaseID, e, e.ReadOnly)
	}
	name := e.Database
	if e.Engine == "h2" {
		name = dbdrivers.H2BaseName(name)
	}
	// Validate before any filesystem access, including Windows network paths.
	if err := dbdrivers.ValidateFilePath(name); err != nil {
		return "", err
	}
	return checkDatabaseFile(name, e.Engine, e.ReadOnly)
}
