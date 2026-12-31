package studio

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"work-studio/internal/agentruntime"
	"work-studio/internal/agentwire"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"

	"github.com/gogf/gf/v2/database/gdb"
)

const databaseProfiles = "agent_database_profile"

type DatabaseProfile struct {
	ID                 string            `json:"id"`
	AgentID            string            `json:"agentId"`
	Name               string            `json:"name"`
	Engine             string            `json:"engine"`
	DriverID           string            `json:"driverId"`
	JDKVersion         string            `json:"jdkVersion,omitempty"`
	Host               string            `json:"host"`
	Database           string            `json:"database"`
	User               string            `json:"user"`
	Color              string            `json:"color"`
	Group              string            `json:"group"`
	Port               int               `json:"port"`
	SSL                bool              `json:"ssl"`
	TrustedCertificate string            `json:"trustedCertificate,omitempty"`
	ReadOnly           bool              `json:"readOnly"`
	Production         bool              `json:"production,omitempty"`
	HasPassword        bool              `json:"hasPassword"`
	Options            map[string]string `json:"options,omitempty"`
	Pool               p.DBPoolSettings  `json:"pool,omitzero"`
}

type DatabaseSettings struct {
	Profile          DatabaseProfile `json:"profile"`
	Password         string          `json:"password"`
	SentinelPassword string          `json:"sentinelPassword,omitempty"`
	ClearPassword    bool            `json:"clearPassword"`
}

func databaseBinding(node AgentNode) string {
	cert := ""
	if node.TLSCertificate != nil {
		cert = node.TLSCertificate.PEM
	}
	return secretHash(node.ID + "\x00" + node.Address + "\x00" + cert)
}

func (p DatabaseProfile) passwordKey(binding string) string {
	// Keep mutable labels, group, color and read-only preferences out of the identity.
	identity := []any{p.AgentID, p.Engine, p.DriverID, p.Host, p.Port, p.Database, p.User, p.SSL, p.TrustedCertificate, binding}
	// Keep the original binding for profiles saved before JDBC options existed.
	if len(p.Options) > 0 {
		identity = append(identity, p.Options)
	}
	data, _ := json.Marshal(identity)
	return "database:" + p.ID + ":" + secretHash(string(data))
}

func (v *DatabaseProfile) normalizeLabels() error {
	v.Name = strings.TrimSpace(v.Name)
	v.Group = strings.TrimSpace(v.Group)
	if v.Name == "" || len(v.Name) > 200 || len(v.Group) > 200 {
		return errors.New("请填写连接名称，连接名或分组不能超过 200 字节")
	}
	return nil
}

func (v *DatabaseProfile) normalize() error {
	if err := v.normalizeLabels(); err != nil {
		return err
	}
	v.Host = strings.TrimSpace(v.Host)
	v.Database = strings.TrimSpace(v.Database)
	v.User = strings.TrimSpace(v.User)
	if v.AgentID != agentruntime.LocalDatabaseID && !p.ValidID(v.AgentID) || v.ID != "" && !p.ValidID(v.ID) {
		return errors.New("请选择有效的数据库连接和连接方式")
	}
	if len(v.Color) > 32 {
		return errors.New("连接颜色不能超过 32 字节")
	}
	if v.Engine == "" || !p.ValidLabel(v.Engine) || v.DriverID == "" || len(v.DriverID) > 200 || len(v.User) > 512 || len(v.Database) > 1024 ||
		strings.ContainsAny(v.DriverID+v.User+v.Database, "\x00\r\n") {
		return errors.New("数据库类型、驱动、数据库名或用户名无效")
	}
	engine := dbdrivers.ProfileEngine(v.Engine, v.DriverID)
	if engine == "" {
		return errors.New("请选择有效的 JDBC 驱动")
	}
	if dbdrivers.DedicatedNative(engine) {
		host, err := agentwire.MiddlewareHost(v.Host)
		if err != nil {
			return err
		}
		v.Host = host
		v.ReadOnly = true
		if v.DriverID != engine+"@builtin" || v.JDKVersion != "" || len(v.Options) != 0 {
			return errors.New("请使用此产品的内置客户端")
		}
	}
	if v.JDKVersion != "" && (v.AgentID == agentruntime.LocalDatabaseID || dbdrivers.NativeEngine(engine) || !p.ValidToolVersion(v.JDKVersion)) {
		return errors.New("仅 Agent JDBC 连接可选择已安装的 JDK 工具链版本")
	}
	if dbdrivers.FileEngine(engine) {
		v.Host, v.Port, v.SSL = "", 0, false
		if v.Database == "" {
			return errors.New("请输入数据库文件名或 :memory:")
		}
	} else if v.Host == "" || len(v.Host) > 255 || strings.ContainsAny(v.Host, "\r\n\x00/?#@;\\ ") || v.Port < 1 || v.Port > 65535 {
		return errors.New("请填写可访问的数据库主机和 1 至 65535 的端口")
	}
	if dbdrivers.ClientEngine(engine) == "redis" {
		if _, err := dbdrivers.ParseRedisOptions(v.Database, v.Options); err != nil {
			return err
		}
	} else if err := dbdrivers.ValidateOptions(dbdrivers.Driver{Engine: engine}, v.Options); err != nil {
		return err
	}
	if err := v.Pool.Validate(); err != nil {
		return err
	}
	var err error
	v.TrustedCertificate, err = agentwire.DatabaseCertificate(v.TrustedCertificate, v.SSL, v.Host)
	return err
}

func (s *Studio) DatabaseProfiles() ([]DatabaseProfile, error) {
	return listJSON[DatabaseProfile](s.db.Model(databaseProfiles).Order("json_extract(record,'$.group'),json_extract(record,'$.name'),id"), "record")
}

// Labels can change on a live profile. Never take connection settings from
// the caller or touch the endpoint-bound secret for this operation.
func (s *Studio) DatabaseRename(ctx context.Context, id, name, group string) (DatabaseProfile, error) {
	var saved DatabaseProfile
	release, err := s.reserveDatabaseProfile(id, false)
	if err != nil {
		return saved, err
	}
	defer release()
	err = s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		v, err := readJSON[DatabaseProfile](tx.Model(databaseProfiles).Where("id", id), "record")
		if err != nil {
			return err
		}
		v.Name, v.Group = name, group
		if err = v.normalizeLabels(); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE agent_database_profile SET record=json_set(record, '$.name', ?, '$.group', ?) WHERE id=?`, v.Name, v.Group, id)
		saved = v
		return err
	})
	return saved, err
}

func (s *Studio) encodeDatabaseSecret(key, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	data := []byte(value)
	defer clear(data)
	ciphertext, err := s.sealSecret(key, data)
	if err != nil {
		return "", fmt.Errorf("无法加密数据库凭据或 SQL 内容: %w", err)
	}
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

func (s *Studio) decodeDatabaseSecret(key, secret string) (string, error) {
	if secret == "" {
		return "", nil
	}
	ciphertext, err := base64.StdEncoding.DecodeString(secret)
	if err != nil {
		return "", err
	}
	data, err := s.openSecret(key, ciphertext)
	if err != nil {
		return "", err
	}
	defer clear(data)
	return string(data), nil
}

// Read existing credentials and the Agent identity in one snapshot. Passwords
// are only decrypted for the exact endpoint to which they were originally bound.
func (s *Studio) databaseSettings(tx gdb.TX, input DatabaseSettings, load bool) (DatabaseProfile, string, string, error) {
	v := input.Profile
	password := input.Password
	oldSecret := ""
	if v.ID != "" {
		row, err := tx.Model(databaseProfiles).Where("id", v.ID).One()
		if err != nil {
			return v, "", "", err
		}
		if row.IsEmpty() {
			return v, "", "", errors.New("数据库连接已删除，请刷新列表")
		}
		if load {
			if err := json.Unmarshal(row["record"].Bytes(), &v); err != nil {
				return v, "", "", err
			}
		}
		oldSecret = row["secret"].String()
	}
	if err := v.normalize(); err != nil {
		return v, "", "", err
	}
	if len(password) > 8192 || strings.IndexByte(password, 0) >= 0 || input.ClearPassword && password != "" {
		return v, "", "", errors.New("数据库密码格式无效")
	}
	binding := agentruntime.LocalDatabaseID
	if v.AgentID != agentruntime.LocalDatabaseID {
		node, err := readJSON[AgentNode](tx.Model("agent_node").Where("id", v.AgentID), "record")
		if err != nil || node.Management == agentRevoked {
			return v, "", "", errors.New("Agent 不存在或已移除，请重新选择")
		}
		binding = databaseBinding(node)
	}
	// Sentinel authentication is opt-in. Store both passwords in the same
	// endpoint-bound encrypted record. Legacy single secrets stay unchanged.
	auth := v.Options["sentinelAuth"] == "true"
	if input.SentinelPassword != "" && (!auth || input.ClearPassword || len(input.SentinelPassword) > 8192 || strings.ContainsRune(input.SentinelPassword, 0)) {
		return v, "", "", errors.New("Sentinel 密码格式无效")
	}
	if auth && (password != "" || input.SentinelPassword != "") {
		if input.SentinelPassword == "" {
			return v, "", "", errors.New("修改认证信息时请同时填写 Sentinel 密码")
		}
		data, err := json.Marshal([2]string{password, input.SentinelPassword})
		if err != nil {
			return v, "", "", err
		}
		password = string(data)
	}
	if !input.ClearPassword && password == "" && oldSecret != "" {
		var err error
		password, err = s.decodeDatabaseSecret(v.passwordKey(binding), oldSecret)
		if err != nil {
			return v, "", "", errors.New("数据库目标、驱动、连接方式或证书已变更，或无法解密原密码。请重新输入或清除密码")
		}
	}
	if auth && password == "" {
		return v, "", "", errors.New("请填写 Sentinel 密码或关闭 Sentinel 认证")
	}
	v.HasPassword = password != ""
	return v, password, binding, nil
}

func (s *Studio) DatabaseSave(ctx context.Context, input DatabaseSettings) (DatabaseProfile, error) {
	var saved DatabaseProfile
	if input.Profile.ID != "" {
		release, err := s.reserveDatabaseProfile(input.Profile.ID, true)
		if err != nil {
			return saved, err
		}
		defer release()
	}
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		v, password, binding, err := s.databaseSettings(tx, input, false)
		if err != nil {
			return err
		}
		if v.ID == "" {
			v.ID = p.ID()
		}
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		// Preserve encrypted favorites on edits. REPLACE would delete them.
		var nodeID any = v.AgentID
		if v.AgentID == agentruntime.LocalDatabaseID {
			nodeID = nil
		}
		// databaseSettings has already opened the old secret against the
		// complete endpoint binding in this transaction. Preserve its exact
		// ciphertext on unrelated edits: it is part of environment grants.
		if input.Profile.ID != "" && !input.ClearPassword && input.Password == "" && input.SentinelPassword == "" {
			_, err = tx.Exec(`UPDATE agent_database_profile SET agent_id=?,record=? WHERE id=?`, nodeID, string(data), v.ID)
			if err == nil {
				err = invalidateDatabaseEnvironments(tx, v.ID)
			}
			saved = v
			return err
		}
		secret, err := s.encodeDatabaseSecret(v.passwordKey(binding), password)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO agent_database_profile(id,agent_id,record,secret) VALUES(?,?,?,?)
            ON CONFLICT(id) DO UPDATE SET agent_id=excluded.agent_id,record=excluded.record,secret=excluded.secret`,
			v.ID, nodeID, string(data), secret)
		if err == nil && input.Profile.ID != "" {
			err = invalidateDatabaseEnvironments(tx, v.ID)
		}
		saved = v
		return err
	})
	return saved, err
}

// Serialize open/edit/remove for one profile without holding a global lock
// during storage or network I/O. Unrelated profiles remain independent.
func (s *Studio) reserveDatabaseProfile(id string, edit bool) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.databaseProfileOps[id] {
		return nil, errors.New("正在打开或修改该数据库连接，请稍后重试")
	}
	if edit {
		g := s.agents
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.localDB != nil {
			for _, db := range g.localDB.databases {
				if db.profileID == id && !db.background {
					return nil, errors.New("请先断开该数据库连接")
				}
			}
		}
		for _, link := range g.sessions {
			for _, db := range link.databases {
				if db.profileID == id && !db.background {
					return nil, errors.New("请先断开该数据库连接")
				}
			}
		}
	}
	s.databaseProfileOps[id] = true
	return func() {
		s.mu.Lock()
		delete(s.databaseProfileOps, id)
		s.mu.Unlock()
	}, nil
}

func (s *Studio) DatabaseRemove(id string) error {
	release, err := s.reserveDatabaseProfile(id, true)
	if err != nil {
		return err
	}
	defer release()
	_, err = s.db.Model(databaseProfiles).Where("id", id).Delete()
	return err
}

func (s *Studio) DatabaseNotes(id string) (string, error) {
	value, err := s.db.Model(databaseProfiles).Where("id", id).Value("notes")
	if err != nil {
		return "", err
	}
	if value.IsNil() {
		return "", errRecordMissing
	}
	notes, err := s.decodeDatabaseSecret("database-notes:"+id, value.String())
	if err != nil {
		return "", errors.New("无法解密 SQL 收藏")
	}
	return notes, nil
}

func (s *Studio) DatabaseSaveNotes(ctx context.Context, id, notes string) error {
	if len(notes) > 256<<10 {
		return errors.New("单个连接的 SQL 收藏不能超过 256 KiB")
	}
	return s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		value, err := s.encodeDatabaseSecret("database-notes:"+id, notes)
		if err != nil {
			return err
		}
		res, err := tx.Exec("UPDATE agent_database_profile SET notes=? WHERE id=?", value, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errRecordMissing
		}
		return nil
	})
}

type databaseConnectOptions struct {
	environment     *DatabaseEnvironment
	migrationTarget *databaseInspectionProfile
	backupTarget    string
	test            bool
	inspection      bool
	monitorTarget   string
}

func (s *Studio) databaseConnect(ctx context.Context, input DatabaseSettings, opts databaseConnectOptions) (p.DBResponse, error) {
	var request agentwire.DatabaseRequest
	var profile DatabaseProfile
	var binding string
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		v, password, b, err := s.databaseSettings(tx, input, !opts.test)
		if err != nil {
			return err
		}
		profile, binding = v, b
		if opts.environment != nil {
			// Use the same transaction as credential resolution. A queued
			// operation cannot be redirected by re-saving either association.
			if !opts.inspection || opts.environment.ProfileID != v.ID {
				return errors.New("项目环境要求独立只读连接")
			}
			if err := checkEnvironmentLease(tx, *opts.environment); err != nil {
				return err
			}
		}
		var sentinelPassword string
		if v.Options["sentinelAuth"] == "true" {
			var pair [2]string
			if json.Unmarshal([]byte(password), &pair) != nil || pair[1] == "" {
				return errors.New("无法读取 Sentinel 认证信息，请重新填写")
			}
			password, sentinelPassword = pair[0], pair[1]
		}
		request = agentwire.DatabaseRequest{Operation: "open", SessionID: p.ID(), Endpoint: &agentwire.DatabaseEndpoint{
			JDKVersion: v.JDKVersion,
			Engine:     dbdrivers.ProfileEngine(v.Engine, v.DriverID), DriverID: v.DriverID, Host: v.Host, Port: v.Port, Database: v.Database, SSL: v.SSL,
			User: v.User, Password: password, SentinelPassword: sentinelPassword, ReadOnly: v.ReadOnly, TrustedCertificate: v.TrustedCertificate, Options: v.Options, Pool: v.Pool,
		}}
		if opts.test {
			request.Operation = "test"
		}
		if opts.migrationTarget != nil {
			if !opts.migrationTarget.matches(v, b) || v.ReadOnly {
				return errors.New("目标连接已变更或只读，请重新检查并预览")
			}
			request.Endpoint.Pool.MaxConnections = 1
			request.Endpoint.Pool.DisableReconnect = true
		}
		if opts.backupTarget != "" {
			if backupBinding(v, b) != opts.backupTarget || !opts.inspection && v.ReadOnly {
				return errors.New("备份或恢复的连接已改变或处于只读模式，请重新核对")
			}
			request.Endpoint.Pool.MaxConnections = 1
			request.Endpoint.Pool.DisableReconnect = true
		}
		if opts.inspection {
			if dbdrivers.NativeEngine(request.Endpoint.Engine) {
				return errors.New("该连接不支持关系表检查")
			}
			request.Endpoint.ReadOnly = true
			request.Endpoint.Pool.MaxConnections = 1
			request.Endpoint.Pool.DisableReconnect = true
		}
		if opts.monitorTarget != "" {
			// Load the credentials and verify the scheduled target in one snapshot.
			// A concurrent edit must never redirect a queued Redis probe to a different database.
			if dbdrivers.ClientEngine(v.Engine) != "redis" || redisMetricTarget(v, b) != opts.monitorTarget {
				return errors.New("Redis 连接已变更")
			}
			request.Endpoint.ReadOnly = true
			request.Endpoint.Background = true
		}
		return nil
	})
	if err != nil {
		return p.DBResponse{}, err
	}
	result, err := s.databaseCall(ctx, profile.AgentID, profile.ID, binding, request, nil)
	if (opts.migrationTarget != nil || opts.backupTarget != "" && !opts.inspection) && err == nil && (result.Response.SessionID != request.SessionID ||
		result.Response.ReadOnly || result.Response.InTransaction || result.Response.Lost || result.Response.ResetRequired) {
		// Never reserve or close a caller's editor using an echoed, stale ID.
		_ = s.DatabaseClose(context.Background(), request.SessionID)
		return p.DBResponse{}, errors.New("未能确认独立可写连接，请检查目标配置与 Agent 权限")
	}
	if opts.inspection && err == nil {
		if !result.Response.ReadOnly || request.SessionID != result.Response.SessionID {
			_ = s.DatabaseClose(context.Background(), request.SessionID)
			return p.DBResponse{}, errors.New("未能确认只读检查连接，请升级 Agent")
		}
		g := s.agents
		g.mu.Lock()
		defer g.mu.Unlock()
		_, _, handle := g.findDatabase(request.SessionID)
		if handle == nil || handle.closing {
			return p.DBResponse{}, errDatabaseGone
		}
		handle.bindInspection(profile, binding, opts)
	}
	return result.Response, err
}

// Called once, under agentConnections.mu, before exposing the handle.
func (h *databaseHandle) bindInspection(profile DatabaseProfile, binding string, opts databaseConnectOptions) {
	h.inspection = true
	if opts.environment != nil {
		h.environment = &databaseEnvironmentLease{DatabaseEnvironment: *opts.environment, catalog: profile.Database}
	} else if opts.backupTarget == "" {
		// Only a standalone DatabaseInspect can authorize migration.
		h.inspected = &databaseInspectionProfile{profile: profile, binding: binding}
	}
}

func (s *Studio) DatabaseTest(ctx context.Context, input DatabaseSettings) (p.DBResponse, error) {
	return s.databaseConnect(ctx, input, databaseConnectOptions{test: true})
}

func (s *Studio) DatabaseOpen(ctx context.Context, id string) (p.DBResponse, error) {
	return s.openDatabaseProfile(ctx, id, databaseConnectOptions{})
}

// DatabaseInspect uses its own read-only connection. A comparison must never
// share the editor's transaction, cursor state or cancellation scope.
func (s *Studio) DatabaseInspect(ctx context.Context, id string) (p.DBResponse, error) {
	return s.openDatabaseProfile(ctx, id, databaseConnectOptions{inspection: true})
}

func (s *Studio) databaseInspectionEngine(sessionID string) (string, error) {
	g := s.agents
	g.mu.Lock()
	defer g.mu.Unlock()
	_, _, h := g.findDatabase(sessionID)
	if h == nil || h.closing {
		return "", errDatabaseGone
	}
	if !h.inspection {
		return "", errors.New("请选择专用只读检查连接")
	}
	return h.engine, nil
}

func (s *Studio) openDatabaseProfile(ctx context.Context, id string, opts databaseConnectOptions) (p.DBResponse, error) {
	if !p.ValidID(id) {
		return p.DBResponse{}, errors.New("无效的数据库连接 ID")
	}
	release, err := s.reserveDatabaseProfile(id, false)
	if err != nil {
		return p.DBResponse{}, err
	}
	defer release()
	return s.databaseConnect(ctx, DatabaseSettings{Profile: DatabaseProfile{ID: id}}, opts)
}
