package studio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/gogf/gf/v2/database/gdb"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

type LargeScriptOptions struct {
	ProfileID string `json:"profileId"`
	BatchSize int    `json:"batchSize"`
	Timeout   int    `json:"timeout"`
}

type LargeScriptMarker struct {
	Number int    `json:"number"`
	Line   int    `json:"line"`
	Page   int    `json:"page"`
	Verb   string `json:"verb"`
	Danger bool   `json:"danger"`
}
type LargeScriptReview struct {
	Grant        string              `json:"grant"`
	Expiry       int64               `json:"expiry"`
	Engine       string              `json:"engine"`
	ProfileID    string              `json:"profileId"`
	ProfileName  string              `json:"profileName"`
	AgentID      string              `json:"agentId"`
	Host         string              `json:"host"`
	Port         int                 `json:"port"`
	Database     string              `json:"database"`
	BatchSize    int                 `json:"batchSize"`
	Timeout      int                 `json:"timeout"`
	Production   bool                `json:"production"`
	Digest       string              `json:"digest"`
	Total        int                 `json:"total"`
	Dangerous    int                 `json:"dangerous"`
	DDL          int                 `json:"ddl"`
	Counts       map[string]int      `json:"counts"`
	Markers      []LargeScriptMarker `json:"markers"`
	Confirmation string              `json:"confirmation"`
}
type LargeScriptApproval struct {
	Grant        string `json:"grant"`
	Reviewed     bool   `json:"reviewed"`
	Confirmation string `json:"confirmation"`
}

type LargeScriptProgress struct {
	Token      string `json:"token"`
	Stage      string `json:"stage"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	Bytes      int64  `json:"bytes"`
	ReadBytes  int64  `json:"readBytes"`
	Total      int    `json:"total"`
	Number     int    `json:"number"`
	Line       int    `json:"line"`
	Page       int    `json:"page"`
	Completed  int    `json:"completed"`
	Committed  int    `json:"committed"`
	Batches    int    `json:"batches"`
	Uncertain  bool   `json:"uncertain"`
	Partial    bool   `json:"partial"`
	RolledBack bool   `json:"rolledBack"`
	ElapsedMS  int64  `json:"elapsedMs"`
}

// Plan state never crosses the desktop binding. A grant includes the exact
// saved profile and Agent route, commit policy, digest index and expiry.
type LargeScriptPlan struct {
	source *LargeScriptSource
	target databaseInspectionProfile
	review LargeScriptReview
	hashes []scriptDigest
	used   atomic.Bool
}

type scriptReporter struct {
	state       LargeScriptProgress
	notify      func(LargeScriptProgress)
	start, last time.Time
}

func (r *scriptReporter) emit(force bool) {
	if !force && time.Since(r.last) < 160*time.Millisecond {
		return
	}
	r.last = time.Now()
	r.state.ElapsedMS = time.Since(r.start).Milliseconds()
	if r.notify != nil {
		r.notify(r.state)
	}
}
func (r *scriptReporter) tick(pos int64) {
	r.state.ReadBytes = pos
	r.emit(false)
}

func (s *LargeScriptSource) View(ctx context.Context, page int, plan *LargeScriptPlan) (LargeScriptPage, error) {
	if plan != nil && plan.source == s {
		return s.page(ctx, page, plan.hashes)
	}
	return s.page(ctx, page, nil)
}

func (s *Studio) CheckLargeScript(ctx context.Context, src *LargeScriptSource, opts LargeScriptOptions, notify func(LargeScriptProgress)) (*LargeScriptPlan, LargeScriptReview, error) {
	var empty LargeScriptReview
	if src == nil || !p.ValidID(opts.ProfileID) {
		return nil, empty, errors.New("请选择文件和已保存的连接")
	}
	if opts.BatchSize < 1 || opts.BatchSize > 500 || opts.Timeout < 1 || opts.Timeout > 600 {
		return nil, empty, errors.New("每批应为 1 到 500 条，超时应为 1 到 600 秒")
	}
	var target databaseInspectionProfile
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		var err error
		target.profile, _, target.binding, err = s.databaseSettings(tx, DatabaseSettings{Profile: DatabaseProfile{ID: opts.ProfileID}}, true)
		return err
	})
	if err != nil {
		return nil, empty, errors.New("无法读取目标连接，请检查已保存配置和 Agent 绑定")
	}
	return src.plan(ctx, target, opts, notify)
}

func (s *LargeScriptSource) plan(ctx context.Context, target databaseInspectionProfile, opts LargeScriptOptions, notify func(LargeScriptProgress)) (*LargeScriptPlan, LargeScriptReview, error) {
	var empty LargeScriptReview
	v := target.profile
	engine := dbdrivers.ProfileEngine(v.Engine, v.DriverID)
	if v.ReadOnly || v.ID != opts.ProfileID || v.Database == "" || engine != "mysql" && engine != "postgresql" {
		return nil, empty, errors.New("请选择指定了目标数据库的 MySQL 或 PostgreSQL 可写连接")
	}
	file, err := s.open()
	if err != nil {
		return nil, empty, err
	}
	defer file.Close()
	reporter := scriptReporter{start: time.Now(), notify: notify,
		state: LargeScriptProgress{Token: s.info.Token, Bytes: s.info.Bytes, Stage: "预检文件", Status: "checking"}}
	reporter.emit(true)
	reader := verifiedScriptReader{ctx: ctx, file: file, size: s.info.Bytes, tick: reporter.tick}
	review := LargeScriptReview{ProfileID: v.ID, ProfileName: v.Name, Host: v.Host, Port: v.Port, AgentID: v.AgentID,
		Database: v.Database, Production: v.Production, Engine: engine, BatchSize: opts.BatchSize, Timeout: opts.Timeout, Counts: map[string]int{}}
	digest := sha256.New()
	err = scanLargeSQL(io.TeeReader(&reader, digest), engine, func(item scriptStatement) error {
		review.Total++
		review.Counts[item.verb]++
		if item.ddl {
			review.DDL++
		}
		if item.danger {
			review.Dangerous++
		}
		if review.Total <= 8 || (item.danger && len(review.Markers) < 64) {
			review.Markers = append(review.Markers, LargeScriptMarker{Number: item.number, Verb: item.verb, Line: item.line, Page: int(item.offset/largeScriptPageSize) + 1, Danger: item.danger})
		}
		reporter.state.Total = review.Total
		reporter.state.Line = item.line
		return ctx.Err()
	})
	if err != nil {
		return nil, empty, err
	}
	if stat, err := file.Stat(); err != nil || !s.same(stat) || reader.pos != s.info.Bytes {
		return nil, empty, errSQLFileChanged
	}
	review.Digest = hex.EncodeToString(digest.Sum(nil))
	review.Expiry = time.Now().Add(30 * time.Minute).UnixMilli()
	review.Grant = p.ID()
	if review.Production || review.Dangerous > 0 {
		prefix := "执行"
		if review.Production {
			prefix = "生产执行"
		}
		review.Confirmation = fmt.Sprintf("%s %s %s", prefix, v.Database, review.Digest[:8])
	}
	plan := &LargeScriptPlan{source: s, target: target, hashes: reader.hashes, review: review}
	reporter.state.Stage = "预检完成"
	reporter.emit(true)
	return plan, review, nil
}

func (p *LargeScriptPlan) consume(req LargeScriptApproval) error {
	if p == nil || p.review.Grant == "" || req.Grant != p.review.Grant || time.Now().UnixMilli() >= p.review.Expiry || p.used.Swap(true) {
		return errors.New("预检已失效或使用过，请重新预检")
	}
	if !req.Reviewed || req.Confirmation != p.review.Confirmation {
		return errors.New("请重新预检并确认执行范围和目标")
	}
	return nil
}
