package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gogf/gf/v2/database/gdb"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

const (
	backupSetting    = "database_backups_v1"
	backupDirectory  = "database-backups"
	backupTableLimit = 500
)

type DatabaseBackupRequest struct {
	Action        string   `json:"action"`
	ProfileID     string   `json:"profileId"`
	Scope         string   `json:"scope"`
	Tables        []string `json:"tables"`
	ArchiveID     string   `json:"archiveId"`
	CreateMissing bool     `json:"createMissing"`
	ReviewID      string   `json:"reviewId"`
	Confirmation  string   `json:"confirmation"`
}
type DatabaseBackupSchedule struct {
	ID        string   `json:"id"`
	ProfileID string   `json:"profileId"`
	Name      string   `json:"name"`
	Scope     string   `json:"scope"`
	Tables    []string `json:"tables"`
	At        string   `json:"at"`
	Keep      int      `json:"keep"`
	Next      int64    `json:"next"`
}
type DatabaseBackupRecord struct {
	ID         string `json:"id"`
	Action     string `json:"action"`
	ArchiveID  string `json:"archiveId"`
	ScheduleID string `json:"scheduleId"`
	ProfileID  string `json:"profileId"`
	Name       string `json:"name"`
	Engine     string `json:"engine"`
	Scope      string `json:"scope"`
	Started    int64  `json:"started"`
	Finished   int64  `json:"finished"`
	Status     string `json:"status"`
	Message    string `json:"message"`
	Phase      string `json:"phase"`
	Table      string `json:"table"`
	Tables     int    `json:"tables"`
	Total      int    `json:"total"`
	Rows       int64  `json:"rows"`
	Bytes      int64  `json:"bytes"`
	SHA256     string `json:"sha256"`
	Available  bool   `json:"available"`
}
type DatabaseBackupReview struct {
	ID           string   `json:"id"`
	PreviewID    string   `json:"previewId"`
	ArchiveID    string   `json:"archiveId"`
	ProfileID    string   `json:"profileId"`
	Scope        string   `json:"scope"`
	Database     string   `json:"database"`
	Production   bool     `json:"production"`
	Confirmation string   `json:"confirmation"`
	Expires      int64    `json:"expires"`
	Tables       []string `json:"tables"`
	Rows         int64    `json:"rows"`
	DDL          []string `json:"ddl"`
	Warning      string   `json:"warning"`
}
type DatabaseBackupState struct {
	Records   []DatabaseBackupRecord   `json:"records"`
	Schedules []DatabaseBackupSchedule `json:"schedules"`
	Review    *DatabaseBackupReview    `json:"review"`
	Directory string                   `json:"directory"`
	Problem   string                   `json:"problem"`
}
type savedBackupSchedule struct {
	DatabaseBackupSchedule
	Binding string
}
type backupData struct {
	Schedules []savedBackupSchedule
	Records   []DatabaseBackupRecord
}
type backupReview struct {
	DatabaseBackupReview
	binding, fingerprint string
	create               bool
}
type databaseBackups struct {
	studio  *Studio
	ctx     context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup
	mu      sync.Mutex
	busy    atomic.Bool
	wake    chan struct{}
	problem string
	data    backupData
	current *backupTask
	review  *backupReview
}
type backupTask struct {
	manager        *databaseBackups
	portable       *backupPortable
	ctx            context.Context
	cancel         context.CancelFunc
	request        DatabaseBackupRequest
	binding        string
	archive        DatabaseBackupRecord
	review         *backupReview
	record         DatabaseBackupRecord
	lastReport     time.Time
	commitStarted  bool
	committed      bool
	nonAtomic      bool
	rollbackFailed bool
}

func (r DatabaseBackupRecord) isArchive() bool {
	return r.Action == "backup" || r.Action == "import"
}

func backupBinding(v DatabaseProfile, binding string) string {
	return secretHash(fmt.Sprintf("%s|%t|%t|%s", v.passwordKey(binding), v.ReadOnly, v.Production, v.Name))
}
func (s *Studio) backupProfile(ctx context.Context, id string) (v DatabaseProfile, binding string, err error) {
	if !p.ValidID(id) {
		return v, "", errors.New("请选择已保存的连接")
	}
	err = s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		var e error
		v, _, binding, e = s.databaseSettings(tx, DatabaseSettings{Profile: DatabaseProfile{ID: id}}, true)
		return e
	})
	if err != nil {
		return v, "", errors.New("无法读取连接或凭据，请检查连接及 Agent 绑定")
	}
	engine := dbdrivers.ProfileEngine(v.Engine, v.DriverID)
	if engine != "mysql" && engine != "postgresql" {
		return v, "", errors.New("只支持 MySQL 和 PostgreSQL")
	}
	return v, backupBinding(v, binding), nil
}
func validBackupName(name string) bool {
	return name != "" && len(name) <= 512 && utf8.ValidString(name) && !strings.ContainsAny(name, "\x00\n\r")
}
func backupScope(scope string, tables []string) error {
	if !validBackupName(scope) || len(tables) > backupTableLimit {
		return errors.New("请选择数据库或模式，单次最多 500 张表")
	}
	seen := map[string]bool{}
	for _, t := range tables {
		if !validBackupName(t) || seen[t] {
			return errors.New("表名无效或重复")
		}
		seen[t] = true
	}
	return nil
}
func (s *Studio) startDatabaseBackups() {
	ctx, cancel := context.WithCancel(context.Background())
	m := &databaseBackups{studio: s, ctx: ctx, stop: cancel, wake: make(chan struct{}, 1)}
	s.backups = m
	text, err := s.db.GetValue(ctx, "SELECT value FROM app_setting WHERE key=?", backupSetting)
	if err == nil && text != nil && !text.IsNil() {
		var data string
		data, err = s.decodeDatabaseSecret(backupSetting, text.String())
		if err == nil {
			err = json.Unmarshal([]byte(data), &m.data)
		}
	}
	if err != nil {
		m.problem = "无法读取备份记录或金库密钥。已保留原始文件并停用任务。"
		m.data = backupData{}
		return
	}
	now := time.Now()
	dirty := false
	for i := range m.data.Records {
		r := &m.data.Records[i]
		if r.Status == "running" {
			r.Finished = now.UnixMilli()
			r.Status = "interrupted"
			r.Available = false
			r.Message = "应用上次退出时任务未完成。恢复任务请核对目标库和提交状态。"
			if r.isArchive() && p.ValidID(r.ID) {
				if root, err := s.backupRoot(false); err == nil {
					// A crash can leave the verified file published before the
					// success record is durable. Check only the bounded envelope
					// here. The user must run a full verification before use.
					if len(r.SHA256) == 64 && r.ArchiveID == r.ID && s.matchesBackupFile(root, r) {
						r.Available = true
						r.Message = "文件发布时应用退出。请先校验完整备份，校验通过后方可使用。"
					}
					name := r.ID + ".part"
					if s.ownsBackupFile(root, name, r.ID) {
						_ = root.Remove(name)
					}
					_ = root.Close()
				}
			}
			dirty = true
		}
	}
	for i := range m.data.Schedules {
		plan := &m.data.Schedules[i]
		if plan.Next <= now.UnixMilli() {
			plan.Next = nextDatabaseBackup(now, plan.At)
			dirty = true
		}
	}
	if dirty {
		m.saveLocked()
	}
	m.wg.Go(m.scheduler)
}
func (s *Studio) stopDatabaseBackups() {
	if s.backups == nil {
		return
	}
	m := s.backups
	m.mu.Lock()
	m.stop()
	m.mu.Unlock()
	m.wg.Wait()
}
func (s *Studio) backupBusy() bool { return s.backups != nil && s.backups.busy.Load() }
func (m *databaseBackups) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}
func (m *databaseBackups) saveLocked() error {
	if m.problem != "" {
		return errors.New(m.problem)
	}
	data, err := json.Marshal(m.data)
	if err == nil {
		err = m.studio.db.Transaction(context.Background(), func(_ context.Context, tx gdb.TX) error {
			protected, err := m.studio.encodeDatabaseSecret(backupSetting, string(data))
			if err != nil {
				return err
			}
			_, err = tx.Exec("INSERT INTO app_setting(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", backupSetting, protected)
			return err
		})
	}
	if err != nil {
		m.problem = "无法保存加密备份记录，请检查磁盘和金库。已暂停新任务。"
		return errors.New(m.problem)
	}
	return nil
}
func (s *Studio) DatabaseBackups() DatabaseBackupState {
	m := s.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	out := DatabaseBackupState{Problem: m.problem, Directory: filepath.Join(s.root, backupDirectory), Records: slices.Clone(m.data.Records)}
	for _, p := range m.data.Schedules {
		item := p.DatabaseBackupSchedule
		item.Tables = slices.Clone(item.Tables)
		out.Schedules = append(out.Schedules, item)
	}
	if m.review != nil && m.review.Expires > time.Now().UnixMilli() {
		review := m.review.DatabaseBackupReview
		review.Tables = slices.Clone(review.Tables)
		review.DDL = slices.Clone(review.DDL)
		out.Review = &review
	}
	return out
}

func (s *Studio) DatabaseBackupStart(ctx context.Context, req DatabaseBackupRequest) (string, error) {
	return s.backups.start(ctx, req, nil, nil)
}
func (m *databaseBackups) start(ctx context.Context, req DatabaseBackupRequest, plan *savedBackupSchedule, portable *backupPortable) (string, error) {
	if (req.Action == "export" || req.Action == "import") != (portable != nil) {
		return "", errors.New("便携备份必须通过系统文件选择器操作")
	}
	rec := DatabaseBackupRecord{ID: p.ID(), Action: req.Action, Scope: req.Scope, ArchiveID: req.ArchiveID, ProfileID: req.ProfileID,
		Started: time.Now().UnixMilli(), Status: "running", Phase: "准备任务"}
	var binding string
	if plan != nil {
		rec.Name, rec.ScheduleID, binding = plan.Name, plan.ID, plan.Binding
	} else if req.Action != "verify" && portable == nil {
		if err := backupScope(req.Scope, req.Tables); err != nil {
			return "", err
		}
		v, b, err := m.studio.backupProfile(ctx, req.ProfileID)
		if err != nil {
			return "", err
		}
		if (req.Action == "preview" || req.Action == "restore") && v.ReadOnly {
			return "", errors.New("只读连接不能用于恢复")
		}
		rec.Name, rec.Engine, binding = v.Name, dbdrivers.ProfileEngine(v.Engine, v.DriverID), b
	}
	m.studio.mu.Lock()
	if m.studio.closed || m.studio.restarting {
		m.studio.mu.Unlock()
		return "", errors.New("应用即将退出")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current != nil || m.ctx.Err() != nil {
		m.studio.mu.Unlock()
		return "", errors.New("已有任务运行或应用正在退出")
	}
	// Claim the restart guard before dropping the Studio lock.
	m.busy.Store(true)
	m.studio.mu.Unlock()
	defer func() {
		if m.current == nil {
			m.busy.Store(false)
		}
	}()
	if m.problem != "" {
		return "", errors.New(m.problem)
	}
	if plan != nil {
		at := slices.IndexFunc(m.data.Schedules, func(v savedBackupSchedule) bool { return v.ID == plan.ID && v.Next == plan.Next })
		if at < 0 {
			return "", errors.New("计划已改变")
		}
		m.data.Schedules[at].Next = nextDatabaseBackup(time.Now(), plan.At)
	}
	job := &backupTask{manager: m, binding: binding, portable: portable}
	switch req.Action {
	case "backup", "import":
		rec.ArchiveID = rec.ID
		if plan == nil {
			manual := 0
			for _, r := range m.data.Records {
				if r.Available && r.ScheduleID == "" {
					manual++
				}
			}
			if manual >= 200 {
				return "", errors.New("手动备份已达 200 份，请先清理旧包")
			}
		}
	case "verify", "preview", "restore", "export":
		at := slices.IndexFunc(m.data.Records, func(v DatabaseBackupRecord) bool {
			return v.isArchive() && v.Available && v.ID == req.ArchiveID &&
				(v.Status == "success" || req.Action == "verify" && (v.Status == "corrupt" || v.Status == "interrupted"))
		})
		if at < 0 {
			return "", errors.New("请选择已完成且可用的备份包")
		}
		job.archive = m.data.Records[at]
		if job.archive.Action == "import" && req.CreateMissing {
			return "", errors.New("导入的便携备份仅可恢复到已建立的同构空表")
		}
		if req.Action == "verify" || req.Action == "export" {
			rec.Name, rec.ProfileID, rec.Scope, rec.Engine = job.archive.Name, job.archive.ProfileID, job.archive.Scope, job.archive.Engine
		} else if rec.Engine != job.archive.Engine {
			return "", errors.New("必须恢复到相同数据库引擎")
		}
		if req.Action == "restore" {
			review := m.review
			if review == nil || req.ReviewID != review.ID || review.Expires <= time.Now().UnixMilli() ||
				req.ArchiveID != review.ArchiveID || req.ProfileID != review.ProfileID || req.Scope != review.Scope ||
				req.CreateMissing != review.create || review.binding != binding || req.Confirmation != review.Confirmation {
				return "", errors.New("恢复预检已失效或确认内容不正确，请重新核对目标")
			}
			job.review = review
		}
	default:
		return "", errors.New("未知备份操作")
	}
	m.review = nil
	req.Tables = slices.Clone(req.Tables)
	req.Confirmation = ""
	job.record, job.request = rec, req
	m.data.Records = append([]DatabaseBackupRecord{rec}, m.data.Records...)
	if err := m.saveLocked(); err != nil {
		m.data.Records = m.data.Records[1:]
		return "", err
	}
	job.ctx, job.cancel = context.WithTimeout(m.ctx, 6*time.Hour)
	m.current = job
	m.wg.Go(job.run)
	return rec.ID, nil
}
func (s *Studio) DatabaseBackupCancel(id string) error {
	m := s.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == nil || m.data.Records[0].ID != id {
		return errors.New("该任务已结束")
	}
	m.current.cancel()
	return nil
}
func (t *backupTask) report(force bool) {
	if !force && time.Since(t.lastReport) < 250*time.Millisecond {
		return
	}
	t.lastReport = time.Now()
	m := t.manager
	m.mu.Lock()
	m.data.Records[0] = t.record
	m.mu.Unlock()
}
func (t *backupTask) phase(text string) {
	t.record.Phase = text
	t.report(true)
}

// Persist a verified digest and counts before publishing the final name.
// Keep status running and availability false until the publication succeeds.
// A failed checkpoint cannot replace a usable archive or trigger retention.
func (t *backupTask) checkpointArchive(checked backupContents) error {
	r := &t.record
	r.SHA256 = checked.SHA256
	if !r.isArchive() || r.Status != "running" || r.Available || r.ID != r.ArchiveID ||
		checked.Manifest == nil || checked.Manifest.ID != r.ID || len(r.SHA256) != 64 || checked.matches(*r) != nil {
		return invalidBackup
	}
	m := t.manager
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := t.ctx.Err(); err != nil {
		return err
	}
	if m.current != t || len(m.data.Records) == 0 || m.data.Records[0].ID != r.ID {
		return invalidBackup
	}
	m.data.Records[0] = *r
	return m.saveLocked()
}

func (t *backupTask) run() {
	m := t.manager
	defer t.cancel()
	err := t.execute()
	r := &t.record
	r.Finished = time.Now().UnixMilli()
	if err == nil {
		r.Status = "success"
		if r.isArchive() {
			r.Available = true
		}
		if r.Message == "" {
			r.Message = "完成"
		}
	} else {
		r.Status = "failed"
		r.Message = err.Error()
		if t.ctx.Err() != nil {
			r.Status = "cancelled"
			r.Message = "已取消任务"
			if errors.Is(t.ctx.Err(), context.DeadlineExceeded) {
				r.Message = "任务超时，已停止"
			}
		}
		if r.Action == "restore" {
			if t.commitStarted && !t.committed || t.rollbackFailed {
				r.Status = "uncertain"
				r.Message += "。事务结果未知，请先核对目标数据，切勿直接重试"
			}
			if t.nonAtomic {
				r.Message += "。MySQL 建表可能已提交，目标端可能留有空表，请先检查"
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data.Records[0] = *r
	if r.Status == "success" && r.Action == "preview" {
		m.review = t.review
	}
	if t.archive.ID != "" {
		for i := range m.data.Records {
			original := &m.data.Records[i]
			if original.ID != t.archive.ID {
				continue
			}
			if r.Status == "failed" && errors.Is(err, invalidBackup) {
				original.Status = "corrupt"
				original.Message = "文件校验未通过。请检查备份包及金库密钥，重新校验后方可使用。"
			} else if r.Status == "success" && r.Action == "verify" && (original.Status == "corrupt" || original.Status == "interrupted") {
				original.Status = "success"
				original.Message = "已重新校验备份包"
			}
			break
		}
	}
	// Only prune historical task entries. Never detach a live archive.
	kept := 0
	m.data.Records = slices.DeleteFunc(m.data.Records, func(v DatabaseBackupRecord) bool {
		if v.Available {
			return false
		}
		kept++
		return kept > 250
	})
	// Never remove previous copies until the verified replacement and
	// its lookup record are both durable.
	if m.saveLocked() == nil && r.Available && r.ScheduleID != "" && m.retainLocked(r.ScheduleID) {
		m.saveLocked()
	}
	m.current = nil
	m.busy.Store(false)
	m.signal()
}

func (s *Studio) backupRoot(create bool) (*os.Root, error) {
	base, err := os.OpenRoot(s.root)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	if create {
		if err = base.Mkdir(backupDirectory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := base.Lstat(backupDirectory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("备份目录不可用")
	}
	return base.OpenRoot(backupDirectory)
}
func (m *databaseBackups) deleteArchiveLocked(r *DatabaseBackupRecord) error {
	if !r.Available || !r.isArchive() || !p.ValidID(r.ID) {
		return errors.New("该备份包不可用")
	}
	root, err := m.studio.backupRoot(false)
	if err != nil {
		return errors.New("无法打开备份目录")
	}
	defer root.Close()
	name := r.ID + ".wsbak"
	stat, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		r.Available = false
		return nil
	}
	if err != nil || !stat.Mode().IsRegular() || stat.Size() != r.Bytes ||
		!m.studio.ownsBackupFile(root, name, r.ID) || root.Remove(name) != nil {
		return errors.New("备份文件已变更或无法移除，请检查目录")
	}
	r.Available = false
	return nil
}
func (s *Studio) DatabaseBackupDelete(id string) error {
	m := s.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.problem != "" || m.current != nil {
		return errors.New("任务运行期间或记录不可用时无法删除备份")
	}
	for i := range m.data.Records {
		v := &m.data.Records[i]
		if v.ID == id {
			if err := m.deleteArchiveLocked(v); err != nil {
				return err
			}
			if m.review != nil && m.review.ArchiveID == id {
				m.review = nil
			}
			return m.saveLocked()
		}
	}
	return errors.New("未找到备份记录")
}
func (m *databaseBackups) retainLocked(id string) bool {
	at := slices.IndexFunc(m.data.Schedules, func(plan savedBackupSchedule) bool { return plan.ID == id })
	if at < 0 {
		return false
	}
	root, err := m.studio.backupRoot(false)
	if err != nil {
		return false
	}
	defer root.Close()
	changed := false
	keep := m.data.Schedules[at].Keep
	for i := range m.data.Records {
		record := &m.data.Records[i]
		if !record.Available || record.Status != "success" || record.ScheduleID != id {
			continue
		}
		if keep > 0 {
			// A missing or replaced file must not count towards the user's
			// minimum. Stop pruning immediately instead of losing a good copy.
			if !m.studio.matchesBackupFile(root, record) {
				m.data.Records[0].Message += "。保留的备份已变更或丢失，已跳过旧包清理，请检查文件"
				return true
			}
			keep--
			continue
		}
		changed = true
		if m.deleteArchiveLocked(record) != nil {
			m.data.Records[0].Message += "。旧备份未能清理，请检查文件"
			break
		}
	}
	return changed
}

func nextDatabaseBackup(now time.Time, at string) int64 {
	clock, err := time.Parse("15:04", at)
	if err != nil {
		return 0
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UnixMilli()
}
func (s *Studio) DatabaseBackupScheduleAdd(ctx context.Context, plan DatabaseBackupSchedule) error {
	if err := backupScope(plan.Scope, plan.Tables); err != nil {
		return err
	}
	plan.Next = nextDatabaseBackup(time.Now(), plan.At)
	if len(plan.At) != 5 || plan.Next == 0 || plan.Keep < 1 || plan.Keep > 30 {
		return errors.New("请指定每日时间及 1 至 30 份保留数量")
	}
	v, binding, err := s.backupProfile(ctx, plan.ProfileID)
	if err != nil {
		return err
	}
	plan.ID = p.ID()
	plan.Name = v.Name
	plan.Tables = slices.Clone(plan.Tables)
	m := s.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.problem != "" || m.ctx.Err() != nil {
		return errors.New("无法修改备份计划")
	}
	if len(m.data.Schedules) >= 20 {
		return errors.New("每日备份计划上限为 20 条")
	}
	return m.saveSchedulesLocked(append(slices.Clip(m.data.Schedules), savedBackupSchedule{plan, binding}))
}
func (s *Studio) DatabaseBackupScheduleRemove(id string) error {
	m := s.backups
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.problem != "" || m.ctx.Err() != nil {
		return errors.New("无法修改备份计划")
	}
	next := slices.DeleteFunc(slices.Clone(m.data.Schedules), func(v savedBackupSchedule) bool { return v.ID == id })
	return m.saveSchedulesLocked(next)
}

// The visible list must agree with the schedules that will run after a
// restart, especially when removing a schedule fails on a full disk.
func (m *databaseBackups) saveSchedulesLocked(next []savedBackupSchedule) error {
	previous := m.data.Schedules
	m.data.Schedules = next
	if err := m.saveLocked(); err != nil {
		m.data.Schedules = previous
		return err
	}
	m.signal()
	return nil
}
func (m *databaseBackups) scheduler() {
	for {
		m.mu.Lock()
		var first savedBackupSchedule
		if m.problem == "" && m.current == nil {
			for _, plan := range m.data.Schedules {
				if plan.Next > 0 && (first.ID == "" || first.Next > plan.Next) {
					first = plan
				}
			}
		}
		m.mu.Unlock()
		var wait <-chan time.Time
		if first.ID != "" {
			wait = time.After(time.Until(time.UnixMilli(first.Next)))
		}
		select {
		case <-m.ctx.Done():
			return
		case <-m.wake:
			continue
		case <-wait:
			_, err := m.start(m.ctx, DatabaseBackupRequest{Action: "backup", ProfileID: first.ProfileID, Scope: first.Scope, Tables: first.Tables}, &first, nil)
			if err != nil {
				select {
				case <-m.ctx.Done():
					return
				case <-m.wake:
				case <-time.After(time.Second):
				}
			}
		}
	}
}
