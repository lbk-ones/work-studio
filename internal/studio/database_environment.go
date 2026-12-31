package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gogf/gf/v2/database/gdb"
	"work-studio/internal/agentruntime"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

// The environment contains references only. No password, driver option,
// endpoint or Agent certificate is copied to the pipeline or release log.
type DatabaseEnvironment struct {
	ID              string `json:"id"`
	ProjectID       string `json:"projectId"`
	Name            string `json:"name"`
	Stage           string `json:"stage"`
	ProfileID       string `json:"profileId"`
	Engine          string `json:"engine"`
	Scope           string `json:"scope"`
	Revision        string `json:"revision"`
	Production      bool   `json:"production"`
	PipelineID      string `json:"pipelineId"`
	PipelineVersion int    `json:"pipelineVersion"`
	Approval        string `json:"approval,omitempty"` // input only
	Problem         string `json:"problem,omitempty"`  // derived
}

type DatabaseReleaseEvent struct {
	EnvironmentID string           `json:"environmentId"`
	ProjectID     string           `json:"projectId"`
	ExecutionID   string           `json:"executionId"`
	PipelineID    string           `json:"pipelineId"`
	Status        string           `json:"status"`
	Summary       string           `json:"summary"`
	ElapsedMS     int64            `json:"elapsedMs"`
	At            int64            `json:"at"`
	Revision      string           `json:"revision"`
	Kind          string           `json:"kind"`
	Metrics       map[string]int64 `json:"metrics,omitempty"`
}

var errEnvironmentChanged = errors.New("数据库环境或授权已变更，请刷新并重新核对")

const environmentJoin = `SELECT e.record AS saved,e.identity, d.record AS profile,d.secret, n.record AS node,
	pi.version AS current_version,pp.project_id AS pipeline_owner
	FROM database_environment e
	LEFT JOIN agent_database_profile d ON d.id=e.profile_id
	LEFT JOIN agent_node n ON n.id=d.agent_id
	LEFT JOIN pipeline pi ON pi.id=json_extract(e.record,'$.pipelineId')
	LEFT JOIN project_pipeline pp ON pp.pipeline_id=pi.id`

// Include the encrypted credential record in the identity. Replacing a
// password (or rotating an Agent identity) requires an explicit new grant.
// This digest remains in local storage and is never a caller-supplied token.
func environmentIdentity(row gdb.Record) (DatabaseProfile, string, error) {
	var profile DatabaseProfile
	if json.Unmarshal(row["profile"].Bytes(), &profile) != nil || !p.ValidID(profile.ID) {
		return profile, "", errors.New("已绑定的连接不可用，请重新选择")
	}
	binding := agentruntime.LocalDatabaseID
	if profile.AgentID != agentruntime.LocalDatabaseID {
		var node AgentNode
		if json.Unmarshal(row["node"].Bytes(), &node) != nil || node.ID != profile.AgentID || node.Management == agentRevoked {
			return profile, "", errors.New("关联的 Agent 不可用")
		}
		binding = databaseBinding(node)
	}
	key := fmt.Sprintf("%s|%t|%t|%s|%s", profile.passwordKey(binding), profile.ReadOnly, profile.Production, profile.JDKVersion, row["secret"].String())
	return profile, secretHash(key), nil
}

// Called inside the profile edit transaction. A -> B -> A must not
// resurrect a grant (or an already queued step) for target A. Keep a
// marked digest until the environment is explicitly reviewed and saved.
func invalidateDatabaseEnvironments(tx gdb.TX, profileID string) error {
	rows, err := tx.GetAll("SELECT id,identity FROM database_environment WHERE profile_id=?", profileID)
	if err != nil || len(rows) == 0 {
		return err
	}
	row, err := tx.GetOne(`SELECT d.record AS profile,d.secret,n.record AS node
		FROM agent_database_profile d LEFT JOIN agent_node n ON n.id=d.agent_id WHERE d.id=?`, profileID)
	if err != nil {
		return err
	}
	_, identity, err := environmentIdentity(row)
	if err != nil {
		return err
	}
	for _, env := range rows {
		if previous := env["identity"].String(); previous == identity || previous == "!"+identity {
			continue
		}
		if err := invalidateEnvironmentIdentity(tx, env["id"].String(), "!"+identity); err != nil {
			return err
		}
	}
	return nil
}

// A revoked or retargeted Agent must also invalidate bindings that have
// no saved password. Look up only environment IDs, never decode credentials
// or unrelated connection records as part of normal Agent maintenance.
func invalidateAgentEnvironments(tx gdb.TX, agentID string) error {
	rows, err := tx.GetAll(`SELECT e.id FROM database_environment e WHERE EXISTS (
		SELECT 1 FROM agent_database_profile d WHERE d.id=e.profile_id AND d.agent_id=?)`, agentID)
	if err != nil {
		return err
	}
	for _, env := range rows {
		if err := invalidateEnvironmentIdentity(tx, env["id"].String(), ""); err != nil {
			return err
		}
	}
	return nil
}

func invalidateEnvironmentIdentity(tx gdb.TX, environmentID, identity string) error {
	revision := id()
	_, err := tx.Exec(`UPDATE database_environment SET identity=?,revision=?,
		record=json_set(record,'$.revision',?) WHERE id=?`, identity, revision, revision, environmentID)
	return err
}

func decodeEnvironment(row gdb.Record) (DatabaseEnvironment, error) {
	var e DatabaseEnvironment
	if row.IsEmpty() || json.Unmarshal(row["saved"].Bytes(), &e) != nil {
		return e, errEnvironmentChanged
	}
	e.Approval, e.Problem = "", ""
	profile, identity, err := environmentIdentity(row)
	switch {
	case err != nil:
		e.Problem = err.Error()
	case e.ProfileID != profile.ID || identity != row["identity"].String():
		e.Problem = "连接、凭据或 Agent 已变化，请重新核对并保存环境"
	case e.PipelineID != "" && (e.PipelineVersion <= 0 || row["current_version"].Int() != e.PipelineVersion ||
		row["pipeline_owner"].String() != "" && row["pipeline_owner"].String() != e.ProjectID):
		e.Problem = "流水线已更新、删除或改变归属，请重新授权"
	}
	return e, nil
}

func (s *Studio) DatabaseEnvironments(ctx context.Context, projectID string) ([]DatabaseEnvironment, error) {
	if !validID(projectID) {
		return nil, errors.New("请选择项目")
	}
	rows, err := s.db.GetAll(ctx, environmentJoin+" WHERE e.project_id=? ORDER BY e.rowid", projectID)
	if err != nil {
		return nil, err
	}
	out := make([]DatabaseEnvironment, 0, len(rows))
	for _, row := range rows {
		e, err := decodeEnvironment(row)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func environmentName(v string, maxBytes int) bool {
	return v != "" && len(v) <= maxBytes && utf8.ValidString(v) && strings.IndexFunc(v, unicode.IsControl) < 0
}

func (s *Studio) DatabaseSaveEnvironment(ctx context.Context, e DatabaseEnvironment) (DatabaseEnvironment, error) {
	e.Name = strings.TrimSpace(e.Name)
	e.Scope = strings.TrimSpace(e.Scope)
	if !validID(e.ProjectID) || !p.ValidID(e.ProfileID) || !environmentName(e.Name, 96) || !environmentName(e.Scope, 256) {
		return DatabaseEnvironment{}, errors.New("请填写环境名称、已保存的连接和库或模式")
	}
	switch e.Stage {
	case "dev", "test", "staging", "production":
	default:
		return DatabaseEnvironment{}, errors.New("请选择环境类型")
	}
	if (e.PipelineID != "" && (!validID(e.PipelineID) || e.PipelineVersion < 1)) || (e.PipelineID == "" && e.PipelineVersion != 0) {
		return DatabaseEnvironment{}, errors.New("授权需要已保存的流水线及其当前版本")
	}
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		exists, err := tx.GetValue("SELECT 1 FROM project WHERE id=?", e.ProjectID)
		if err != nil {
			return err
		}
		if exists.Int() != 1 {
			return errors.New("项目已不可用")
		}
		row, err := tx.GetOne(`SELECT d.record AS profile,d.secret,n.record AS node
			FROM agent_database_profile d LEFT JOIN agent_node n ON n.id=d.agent_id WHERE d.id=?`, e.ProfileID)
		if err != nil {
			return err
		}
		if row.IsEmpty() {
			return errors.New("此连接已删除")
		}
		profile, identity, err := environmentIdentity(row)
		if err != nil {
			return err
		}
		e.Engine = dbdrivers.ProfileEngine(profile.Engine, profile.DriverID)
		if (e.Engine != "mysql" && e.Engine != "postgresql") || profile.Database == "" {
			return errors.New("环境仅支持已指定数据库的 MySQL 和 PostgreSQL 连接")
		}
		if e.Engine == "mysql" && e.Scope != profile.Database {
			return errors.New("MySQL 范围必须与连接的库名相同")
		}
		e.Production = e.Stage == "production" || profile.Production
		if e.PipelineID != "" {
			pipeline, err := tx.GetOne(`SELECT pi.version,pp.project_id FROM pipeline pi
				LEFT JOIN project_pipeline pp ON pp.pipeline_id=pi.id WHERE pi.id=?`, e.PipelineID)
			if err != nil {
				return err
			}
			if pipeline.IsEmpty() || pipeline["version"].Int() != e.PipelineVersion ||
				pipeline["project_id"].String() != "" && pipeline["project_id"].String() != e.ProjectID {
				return errors.New("请选择当前项目可用的最新流水线版本")
			}
			if e.Production && e.Approval != e.Name {
				return errors.New("授权生产环境时请完整输入环境名称")
			}
		}
		e.Approval, e.Problem = "", ""
		inserting := e.ID == ""
		prev := e.Revision
		if inserting {
			used, err := tx.GetValue("SELECT COUNT(*) FROM database_environment WHERE project_id=?", e.ProjectID)
			if err != nil {
				return err
			}
			if used.Int() >= 64 {
				return errors.New("每个项目最多配置 64 个数据库环境")
			}
			e.ID = id()
		} else if !validID(e.ID) || !validID(prev) {
			return errEnvironmentChanged
		}
		other, err := tx.GetValue("SELECT 1 FROM database_environment WHERE project_id=? AND name=? AND id<>?", e.ProjectID, e.Name, e.ID)
		if err != nil {
			return err
		}
		if other.Int() == 1 {
			return errors.New("此项目已有同名数据库环境")
		}
		e.Revision = id()
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if inserting {
			_, err = tx.Exec(`INSERT INTO database_environment(id,project_id,name,profile_id,identity,revision,record)
				VALUES(?,?,?,?,?,?,?)`, e.ID, e.ProjectID, e.Name, e.ProfileID, identity, e.Revision, string(data))
			return err
		}
		res, err := tx.Exec(`UPDATE database_environment SET name=?,profile_id=?,identity=?,revision=?,record=?
			WHERE id=? AND project_id=? AND revision=?`, e.Name, e.ProfileID, identity, e.Revision, string(data), e.ID, e.ProjectID, prev)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errEnvironmentChanged
		}
		return nil
	})
	if err != nil {
		return DatabaseEnvironment{}, err
	}
	return e, nil
}

func (s *Studio) DatabaseDeleteEnvironment(ctx context.Context, projectID, envID, revision string) error {
	res, err := s.db.Exec(ctx, "DELETE FROM database_environment WHERE id=? AND project_id=? AND revision=?", envID, projectID, revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errEnvironmentChanged
	}
	return nil
}

func checkEnvironmentLease(tx gdb.TX, expected DatabaseEnvironment) error {
	row, err := tx.GetOne(environmentJoin+" WHERE e.id=? AND e.project_id=?", expected.ID, expected.ProjectID)
	if err != nil {
		return err
	}
	current, err := decodeEnvironment(row)
	if err != nil || current.Problem != "" || current != expected {
		return errEnvironmentChanged
	}
	return nil
}

func (s *Studio) environment(ctx context.Context, projectID, envID string) (DatabaseEnvironment, error) {
	row, err := s.db.GetOne(ctx, environmentJoin+" WHERE e.id=? AND e.project_id=?", envID, projectID)
	if err != nil {
		return DatabaseEnvironment{}, err
	}
	e, err := decodeEnvironment(row)
	if err == nil && e.Problem != "" {
		return e, errors.New(e.Problem)
	}
	return e, err
}

func (s *Studio) databasePipelineEnvironment(ctx context.Context, projectID, envID, pipelineID string) (DatabaseEnvironment, error) {
	e, err := s.environment(ctx, projectID, envID)
	if err != nil {
		return DatabaseEnvironment{}, err
	}
	if e.PipelineID == "" || pipelineID != e.PipelineID || e.PipelineVersion < 1 {
		return DatabaseEnvironment{}, errors.New("项目环境未授权此流水线进行数据库校验")
	}
	return e, nil
}

func (s *Studio) openDatabasePipelineEnvironment(ctx context.Context, projectID, envID, pipelineID, revision string) (DatabaseEnvironment, p.DBResponse, error) {
	e, err := s.databasePipelineEnvironment(ctx, projectID, envID, pipelineID)
	if err != nil {
		return e, p.DBResponse{}, err
	}
	if revision != e.Revision {
		return e, p.DBResponse{}, errEnvironmentChanged
	}
	conn, err := s.openDatabaseProfile(ctx, e.ProfileID, databaseConnectOptions{inspection: true, environment: &e})
	return e, conn, err
}

func (s *Studio) recordDatabaseRelease(ctx context.Context, event DatabaseReleaseEvent) error {
	switch event.Kind {
	case "":
		event.Kind = "pipeline"
	case "pipeline", "check", "monitor":
	default:
		return errors.New("未知的数据库事件类型")
	}
	if len(event.Summary) > 2048 || !utf8.ValidString(event.Summary) {
		return errors.New("校验摘要无效")
	}
	return s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		v, err := tx.GetValue("SELECT revision FROM database_environment WHERE id=? AND project_id=?", event.EnvironmentID, event.ProjectID)
		if err != nil {
			return err
		}
		if v.String() == "" {
			return errEnvironmentChanged
		}
		if event.Revision == "" {
			event.Revision = v.String()
		}
		event.At = time.Now().UnixMilli()
		raw, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO database_release(environment_id,record) VALUES (?,?)", event.EnvironmentID, string(raw)); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM database_release WHERE environment_id=? AND id<(
			SELECT id FROM database_release WHERE environment_id=? ORDER BY id DESC LIMIT 1 OFFSET 199)`, event.EnvironmentID, event.EnvironmentID)
		return err
	})
}

func (s *Studio) DatabaseReleaseHistory(ctx context.Context, projectID, envID string) ([]DatabaseReleaseEvent, error) {
	rows, err := s.db.GetAll(ctx, `SELECT r.record FROM database_release r JOIN database_environment e ON e.id=r.environment_id
		WHERE e.project_id=? AND r.environment_id=? ORDER BY r.id DESC LIMIT 200`, projectID, envID)
	if err != nil {
		return nil, err
	}
	events := make([]DatabaseReleaseEvent, 0, len(rows))
	for _, row := range rows {
		var event DatabaseReleaseEvent
		if json.Unmarshal(row["record"].Bytes(), &event) != nil {
			return nil, errors.New("读取数据库事件失败")
		}
		events = append(events, event)
	}
	return events, nil
}
