package studio

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	p "work-studio/pkg/agentprotocol"
)

type migrationOperation struct {
	studio                     *Studio
	request                    DatabaseMigrationRequest
	source, target             *databaseTransfer
	stopTarget                 func() bool
	sourceCursor, targetCursor *compareCursor
	reader                     *migrationReader
	targetMeta                 p.DBResponse
	targetIdentity             migrationIdentity
	sourcePG                   string
	result                     DatabaseMigrationProgress
	report                     func(DatabaseMigrationProgress)
	start, last                time.Time
}

func (m *migrationOperation) publish(stage string, force bool) {
	m.result.Stage = stage
	m.result.ElapsedMS = time.Since(m.start).Milliseconds()
	if m.report != nil && (force || time.Since(m.last) >= 150*time.Millisecond) {
		m.last = time.Now()
		m.report(m.result)
	}
}

func (m *migrationOperation) close() {
	if m.target != nil {
		m.stopTarget()
		m.targetCursor.release()
		m.target.finish()
	}
	if m.source != nil {
		m.sourceCursor.release()
		m.source.finish()
	}
}

var errEnvironmentMigration = errors.New("项目环境只读检查连接不能用于数据传输，请在传输工具中独立选择连接")

func (s *Studio) migrationProfile(t *databaseTransfer, profileID string, writing bool) (DatabaseProfile, error) {
	g := s.agents
	g.mu.Lock()
	defer g.mu.Unlock()
	agent, link, h := g.findDatabase(t.progress.SessionID)
	if h != nil && h.environment != nil {
		return DatabaseProfile{}, errEnvironmentMigration
	}
	if h == nil || h != t.session || h.closing || !h.inspection || h.inspected == nil || h.profileID != profileID {
		return DatabaseProfile{}, errors.New("预览连接与所选配置不匹配，请使用专用只读检查连接")
	}
	profile := h.inspected.profile
	if profile.ID != profileID || profile.AgentID != agent {
		return DatabaseProfile{}, errors.New("所选数据库或 Agent 已变化")
	}
	if writing && (profile.ReadOnly || link.dbPolicy != nil && link.dbPolicy.ReadOnly) {
		return DatabaseProfile{}, errors.New("目标连接或 Agent 为只读模式，无法传输")
	}
	if (h.engine == "sqlite" || h.engine == "h2") && strings.EqualFold(profile.Database, ":memory:") {
		return DatabaseProfile{}, errors.New("独立连接不能共享内存数据库，请使用持久化文件")
	}
	return profile, nil
}

func (m *migrationOperation) reserve(ctx context.Context) error {
	s, req := m.studio, m.request
	if req.Source.SessionID == req.Target.SessionID || req.Source.SessionID == "" || req.Target.SessionID == "" {
		return errors.New("请选择两条独立的只读检查连接")
	}
	srcCtx, source, err := s.beginDatabaseTransfer(ctx, req.Source.SessionID, nil)
	if err != nil {
		return err
	}
	m.source = source
	m.sourceCursor = &compareCursor{ctx: srcCtx, read: s.DatabaseRun, table: req.Source, label: "源表"}
	dstCtx, target, err := s.beginDatabaseTransfer(srcCtx, req.Target.SessionID, nil)
	if err != nil {
		return err
	}
	m.target = target
	m.targetCursor = &compareCursor{ctx: dstCtx, read: s.DatabaseRun, table: req.Target, label: "目标表"}
	// The target inherits a source stop. Propagate a target stop back to
	// the source as well, including when it is blocked reading a page.
	m.stopTarget = context.AfterFunc(dstCtx, source.cancel)
	return nil
}

func (m *migrationOperation) prepare(ctx context.Context, preview bool) (DatabaseMigrationPreview, error) {
	var empty DatabaseMigrationPreview
	if err := m.reserve(ctx); err != nil {
		return empty, err
	}
	s, req := m.studio, m.request
	source, target := m.source, m.target
	// beginDatabaseTransfer serializes access to this session. Each attempt
	// consumes the previous grant, even if validation or the first read fails.
	s.agents.mu.Lock()
	previous := target.session.migration
	target.session.migration = nil
	s.agents.mu.Unlock()
	left, err := s.migrationProfile(source, req.SourceProfileID, false)
	if err != nil {
		return empty, err
	}
	right, err := s.migrationProfile(target, req.TargetProfileID, true)
	if err != nil {
		return empty, err
	}
	from, to := source.session.engine, target.session.engine
	if err = migrationScope(from, req.Source); err != nil {
		return empty, err
	}
	if err = migrationScope(to, req.Target); err != nil {
		return empty, err
	}
	if from == to && migrationSameTarget(left, right, req, from) {
		return empty, errors.New("不能在同一张表或同一个嵌入式数据库文件之间传输")
	}
	if !preview {
		if !req.Confirmed || right.Production && req.ConfirmTable != req.Target.Table {
			return empty, errors.New("请核对目标表并确认传输，生产环境还须完整输入目标表名")
		}
		if previous == nil || previous.token != req.Token || time.Now().After(previous.expires) {
			return empty, errors.New("预览失效或已使用，请重新预览")
		}
	}
	m.publish("复核连接与表结构", true)
	src, err := m.sourceCursor.describe()
	if err != nil {
		return empty, err
	}
	dst, err := m.targetCursor.describe()
	if err != nil {
		return empty, err
	}
	if err = migrationPrecision(m.targetCursor.run, to, req.Target, dst.Columns); err != nil {
		return empty, err
	}
	plan, err := planDatabaseMigration(req, from, to, src.Columns, dst.Columns)
	if err != nil {
		return empty, err
	}
	sourceIdentity, err := migrationRelation(m.sourceCursor.run, from, req.Source, false, "")
	if err != nil {
		return empty, fmt.Errorf("源端检查失败：%w", err)
	}
	if from == "postgresql" && to == "postgresql" {
		m.sourcePG = sourceIdentity.ID
	}
	targetIdentity, err := migrationRelation(m.targetCursor.run, to, req.Target, true, m.sourcePG)
	if err != nil {
		return empty, fmt.Errorf("目标端检查失败：%w", err)
	}
	if from == to && (to == "postgresql" || to == "mysql") && sourceIdentity == targetIdentity {
		return empty, errors.New("两端实际指向同一张表")
	}
	m.targetMeta, m.targetIdentity = dst, targetIdentity
	if targetIdentity.PGParent {
		// ATTACH PARTITION can run concurrently with ROW EXCLUSIVE. Protect
		// the inspected routing tree, but keep regular tables on INSERT's
		// less restrictive lock. The statement only runs on the writer.
		name, _ := databaseTargetName("postgresql", "", req.Target.object())
		plan.lockSQL = "LOCK TABLE " + name + " IN SHARE UPDATE EXCLUSIVE MODE"
		plan.warnings = append(plan.warnings, "写入 PostgreSQL 分区父表时须有 SHARE UPDATE EXCLUSIVE 锁权限。每次提交前可能与分区变更和 VACUUM 相互等待。")
	}
	normalized := req
	normalized.Token, normalized.ConfirmTable, normalized.Confirmed = "", "", false
	fingerprint := migrationDigest(normalized, left, right, sourceIdentity, targetIdentity, src.Columns, src.Indexes, src.ForeignKeys, dst.Columns, dst.Indexes, dst.ForeignKeys)
	if fingerprint == "" || !preview && previous.plan != fingerprint {
		return empty, errors.New("连接、表结构、映射或事务设置已改变，请重新预览")
	}
	m.publish("核对源表样本", true)
	m.reader = &migrationReader{cursor: m.sourceCursor, plan: plan, metadata: src}
	out, sample, err := m.reader.sample(preview)
	if err != nil {
		return empty, err
	}
	if sample == "" || !preview && previous.sample != sample {
		return empty, errors.New("源表样本已改变，请重新预览")
	}
	if err = m.targetCursor.ctx.Err(); err != nil {
		return empty, err
	}
	if preview {
		out.Token, out.Production = p.ID(), right.Production
		var path []string
		for _, name := range []string{req.Target.Catalog, req.Target.Schema, req.Target.Table} {
			if name != "" {
				path = append(path, name)
			}
		}
		out.TargetName = right.Name + " · " + strings.Join(path, " / ")
		s.agents.mu.Lock()
		target.session.migration = &databaseMigrationGrant{token: out.Token, plan: fingerprint, sample: sample, expires: time.Now().Add(10 * time.Minute)}
		s.agents.mu.Unlock()
	}
	return out, nil
}

func (s *Studio) DatabaseMigrationPreview(ctx context.Context, req DatabaseMigrationRequest) (DatabaseMigrationPreview, error) {
	op := migrationOperation{studio: s, request: req, start: time.Now()}
	defer op.close()
	return op.prepare(ctx, true)
}

func (s *Studio) DatabaseMigrate(ctx context.Context, req DatabaseMigrationRequest, report func(DatabaseMigrationProgress)) (DatabaseMigrationProgress, error) {
	op := migrationOperation{studio: s, request: req, start: time.Now(), report: report,
		result: DatabaseMigrationProgress{SessionID: req.Source.SessionID, Status: "running", Outcome: "none"}}
	_, err := op.prepare(ctx, false)
	if err == nil {
		err = op.transfer()
	}
	disconnected := op.source != nil && op.source.link.Err() != nil || op.target != nil && op.target.link.Err() != nil
	op.close()
	switch {
	case err == nil:
		op.result.Status, op.result.Outcome = "completed", "committed"
	case errors.Is(err, context.Canceled) && !disconnected:
		op.result.Status = "cancelled"
		op.result.Message = strings.Replace(err.Error(), context.Canceled.Error(), "已取消传输", 1)
	default:
		op.result.Status, op.result.Message = "failed", err.Error()
		if disconnected {
			op.result.Message = "数据库连接已断开，请核对目标表。" + op.result.Message
		}
	}
	op.publish("已结束", true)
	return op.result, err
}
