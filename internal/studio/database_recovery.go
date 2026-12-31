package studio

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	p "work-studio/pkg/agentprotocol"

	"github.com/gogf/gf/v2/database/gdb"
)

// SQLRecoveryOptions belong to one saved connection on this desktop. Zero
// days disables a category and deletes its encrypted copies immediately.
type SQLRecoveryOptions struct {
	DraftDays    int `json:"draftDays"`
	HistoryDays  int `json:"historyDays"`
	HistoryLimit int `json:"historyLimit"`
}

type SQLPanePosition struct {
	Anchor int `json:"anchor"`
	Head   int `json:"head"`
	Top    int `json:"top"`
	Left   int `json:"left"`
}

// SQLDraft intentionally cannot include credentials, results, execution lane,
// transaction, connection settings or a saved script's original document.
// SQL is nil in a delta when the text has not changed since the last save.
type SQLDraft struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Scope       string          `json:"scope"`
	ScriptID    string          `json:"scriptId,omitempty"`
	Revision    string          `json:"revision,omitempty"`
	Closed      bool            `json:"closed"`
	Active      bool            `json:"active"`
	Split       bool            `json:"split"`
	Ratio       int             `json:"ratio"`
	ActiveRight bool            `json:"activeRight"`
	Left        SQLPanePosition `json:"left"`
	Right       SQLPanePosition `json:"right"`
	SQL         *string         `json:"sql,omitempty"`
}

type SQLHistoryEntry struct {
	ID       string `json:"id"`
	Time     int64  `json:"time"`
	SQL      string `json:"sql"`
	Scope    string `json:"scope"`
	Mode     string `json:"mode"`
	Duration int64  `json:"duration"`
	Failed   bool   `json:"failed"`
}

type SQLRecovery struct {
	Revision string             `json:"revision"`
	Options  SQLRecoveryOptions `json:"options"`
	Drafts   []SQLDraft         `json:"drafts"`
}

type SQLRecoveryChange struct {
	Revision      string              `json:"revision"`
	Options       *SQLRecoveryOptions `json:"options,omitempty"`
	ReplaceDrafts bool                `json:"replaceDrafts"`
	Drafts        []SQLDraft          `json:"drafts,omitempty"`
	History       []SQLHistoryEntry   `json:"history,omitempty"`
	ClearHistory  bool                `json:"clearHistory"`
}

const (
	maxDraftBytes   = 8 << 20
	maxHistoryBytes = 2 << 20
	maxHistorySQL   = 256 << 10
	maxDraftCount   = 64
	sqlDayMS        = 24 * 60 * 60 * 1000
)

// Shared names, different boundaries: recovery excludes standalone words.
// The assistant also checks SQL setting assignments without vetoing all
// references to a column with one of these names. Keep the recovery marker
// prefilter below and the local editor's recovery.ts in sync with this list.
const databaseCredentialWords = `password|passwd|pwd|secret|token|authorization|access[_-]?key|api[_-]?key|auth|requirepass|masterauth|credentials?|private[_-]?key|bearer`

// Defense in depth. SQL text can contain arbitrary application secrets, so
// recovery is never enabled by default, and the editor also warns the user.
var recoverySensitive = regexp.MustCompile(`(?i)(?:\b(?:` + databaseCredentialWords + `|identified\s+by)\b|://[^\s/@]+:[^\s/@]+@)`)

func (o SQLRecoveryOptions) valid() bool {
	days := func(n int) bool { return n == 0 || n == 1 || n == 7 || n == 30 || n == 90 }
	return days(o.DraftDays) && days(o.HistoryDays) && (o.HistoryLimit == 100 || o.HistoryLimit == 500 || o.HistoryLimit == 1000)
}

func recoveryText(text string, limit int) bool {
	if len(text) > limit || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return false
	}
	if len(text) > 4096 {
		// A full, case-insensitive word-boundary expression is expensive on
		// large batches. Skip it only if none of its markers could occur.
		// Go regexp folds Kelvin sign into K while ToUpper preserves it.
		upper := strings.ToUpper(text)
		for _, marker := range []string{"PASS", "PWD", "SECRET", "TOKEN", "AUTH", "ACCESS", "API", "CREDENTIAL", "PRIVATE", "IDENTIFIED", "BEARER", "://", "K"} {
			if strings.Contains(upper, marker) {
				return !recoverySensitive.MatchString(text)
			}
		}
		return true
	}
	return !recoverySensitive.MatchString(text)
}

// Scan incoming SQL before taking the single SQLite connection. Header-only
// updates never re-scan the potentially large unchanged bodies.
func (c SQLRecoveryChange) validateBodies() error {
	size := 0
	for _, d := range c.Drafts {
		if d.SQL != nil {
			size += len(*d.SQL)
			if size > maxDraftBytes || !recoveryText(*d.SQL, maxDraftBytes) {
				return errors.New("草稿超过 8 MiB 或含认证信息，无法自动保存")
			}
		}
	}
	size = 0
	for _, entry := range c.History {
		size += len(entry.SQL)
		if size > maxHistoryBytes || !recoveryText(entry.SQL, maxHistorySQL) || !recoveryText(entry.Scope, 4096) {
			return errors.New("历史记录过长或含认证信息")
		}
	}
	return nil
}

func recoveryKey(kind, profile, id string) string {
	return "database-recovery:" + kind + ":" + profile + ":" + id
}

func recoveryOptions(row gdb.Record) SQLRecoveryOptions {
	if row.IsEmpty() {
		return SQLRecoveryOptions{HistoryLimit: 100}
	}
	return SQLRecoveryOptions{
		DraftDays:    row["draft_days"].Int(),
		HistoryDays:  row["history_days"].Int(),
		HistoryLimit: row["history_limit"].Int(),
	}
}

func expireDrafts(tx gdb.TX, profile string) error {
	if _, err := tx.Exec("DELETE FROM database_recovery_draft WHERE profile_id=?", profile); err != nil {
		return err
	}
	_, err := tx.Exec("UPDATE database_recovery SET layout_secret='',draft_at=0 WHERE profile_id=?", profile)
	return err
}

// Recovery rows are pruned on startup and on use. This also expires copies for
// profiles that are never reconnected, without a timer or an Agent request.
func expireRecovery(tx gdb.TX, now int64) error {
	// Keep the small profile table in SQLite's outer loop. One range lookup
	// per profile avoids scanning every encrypted statement on each startup.
	if _, err := tx.Exec(`DELETE FROM database_recovery_history WHERE seq IN (
		SELECT h.seq FROM database_recovery r CROSS JOIN database_recovery_history h
		WHERE h.profile_id=r.profile_id AND h.at<=? - r.history_days * ?
	)`, now, sqlDayMS); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM database_recovery_draft WHERE profile_id IN
		(SELECT profile_id FROM database_recovery WHERE draft_at<=? - draft_days * ?)`, now, sqlDayMS); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE database_recovery SET layout_secret='',draft_at=0
		WHERE draft_at>0 AND draft_at<=? - draft_days * ?`, now, sqlDayMS)
	return err
}

var errRecoveryOpen = errors.New("无法读取加密的查询记录，原始副本已保留")
var errRecoveryChanged = errors.New("此连接的本地记录已更改，请重新打开工作区")

func (s *Studio) DatabaseRecovery(ctx context.Context, profile string) (SQLRecovery, error) {
	var saved SQLRecovery
	if !p.ValidID(profile) {
		return saved, errRecordMissing
	}
	var layout string
	var docs gdb.Result
	// Read a coherent snapshot. Do not hold the single SQLite connection
	// during decryption (especially on Windows with per-document DPAPI).
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		row, err := tx.GetOne("SELECT * FROM database_recovery WHERE profile_id=?", profile)
		if err != nil {
			return err
		}
		saved.Options = recoveryOptions(row)
		if row.IsEmpty() {
			return nil
		}
		saved.Revision = row["revision"].String()
		if saved.Options.DraftDays == 0 || row["draft_at"].Int64() == 0 {
			return nil
		}
		if row["draft_at"].Int64() <= time.Now().UnixMilli()-int64(saved.Options.DraftDays)*sqlDayMS {
			return expireDrafts(tx, profile)
		}
		layout = row["layout_secret"].String()
		docs, err = tx.GetAll("SELECT id,secret FROM database_recovery_draft WHERE profile_id=?", profile)
		return err
	})
	if err != nil || layout == "" {
		return saved, err
	}
	raw, err := s.decodeDatabaseSecret(recoveryKey("layout", profile, ""), layout)
	if err != nil || json.Unmarshal([]byte(raw), &saved.Drafts) != nil || len(saved.Drafts) != len(docs) || len(docs) > maxDraftCount {
		return SQLRecovery{}, errRecoveryOpen
	}
	texts := make(map[string]string, len(docs))
	for _, row := range docs {
		texts[row["id"].String()] = row["secret"].String()
	}
	for i := range saved.Drafts {
		d := &saved.Drafts[i]
		secret, ok := texts[d.ID]
		if !ok {
			return SQLRecovery{}, errRecoveryOpen
		}
		sql, err := s.decodeDatabaseSecret(recoveryKey("draft", profile, d.ID), secret)
		if err != nil {
			return SQLRecovery{}, errRecoveryOpen
		}
		d.SQL = &sql
		delete(texts, d.ID)
	}
	return saved, nil
}

// History loads only on opening the history pane. Reconnecting never needs to
// decrypt historical queries or send them to the database server.
func (s *Studio) DatabaseRecoveredHistory(ctx context.Context, profile string) ([]SQLHistoryEntry, error) {
	if !p.ValidID(profile) {
		return nil, errRecordMissing
	}
	rows, err := s.db.GetAll(ctx, `SELECT h.id,h.secret FROM database_recovery_history h
		JOIN database_recovery r ON r.profile_id=h.profile_id
		WHERE h.profile_id=? AND r.history_days>0 AND h.at>? - r.history_days * ?
		ORDER BY h.seq DESC LIMIT 1000`, profile, time.Now().UnixMilli(), sqlDayMS)
	if err != nil {
		return nil, err
	}
	result := make([]SQLHistoryEntry, 0, len(rows))
	for _, row := range rows {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		id := row["id"].String()
		value, err := s.decodeDatabaseSecret(recoveryKey("history", profile, id), row["secret"].String())
		var entry SQLHistoryEntry
		if err != nil || json.Unmarshal([]byte(value), &entry) != nil || entry.ID != id {
			return nil, errRecoveryOpen
		}
		result = append(result, entry)
	}
	return result, nil
}

func (s *Studio) storeDrafts(tx gdb.TX, profile string, drafts []SQLDraft, now int64) error {
	if len(drafts) == 0 {
		return expireDrafts(tx, profile)
	}
	rows, err := tx.GetAll("SELECT id,bytes FROM database_recovery_draft WHERE profile_id=?", profile)
	if err != nil {
		return err
	}
	old := make(map[string]int, len(rows))
	for _, row := range rows {
		old[row["id"].String()] = row["bytes"].Int()
	}
	layout := make([]SQLDraft, len(drafts))
	seen := make(map[string]bool, len(drafts))
	size := 0
	for i, d := range drafts {
		if !p.ValidID(d.ID) || seen[d.ID] || !recoveryText(d.Title, 4096) || !recoveryText(d.Scope, 4096) ||
			(d.ScriptID != "" || d.Revision != "") && (!p.ValidID(d.ScriptID) || !p.ValidID(d.Revision)) {
			return errors.New("查询草稿格式无效或包含认证信息")
		}
		seen[d.ID] = true
		if d.SQL == nil {
			n, ok := old[d.ID]
			if !ok {
				return errRecoveryChanged
			}
			size += n
		} else {
			size += len(*d.SQL)
			if size > maxDraftBytes {
				return errors.New("单个连接的草稿总计最多 8 MiB")
			}
			secret, err := s.encodeDatabaseSecret(recoveryKey("draft", profile, d.ID), *d.SQL)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(`INSERT INTO database_recovery_draft(profile_id,id,bytes,secret) VALUES(?,?,?,?)
				ON CONFLICT(profile_id,id) DO UPDATE SET bytes=excluded.bytes,secret=excluded.secret`, profile, d.ID, len(*d.SQL), secret); err != nil {
				return err
			}
		}
		if size > maxDraftBytes {
			return errors.New("单个连接的草稿总计最多 8 MiB")
		}
		delete(old, d.ID)
		d.SQL = nil
		layout[i] = d
	}
	for id := range old {
		if _, err := tx.Exec("DELETE FROM database_recovery_draft WHERE profile_id=? AND id=?", profile, id); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(layout)
	if err != nil {
		return err
	}
	secret, err := s.encodeDatabaseSecret(recoveryKey("layout", profile, ""), string(raw))
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE database_recovery SET layout_secret=?,draft_at=? WHERE profile_id=?", secret, now, profile)
	return err
}

func (s *Studio) storeHistory(tx gdb.TX, profile string, options SQLRecoveryOptions, previousDays int, entries []SQLHistoryEntry, clear bool, now int64) error {
	if clear || options.HistoryDays == 0 {
		if _, err := tx.Exec("DELETE FROM database_recovery_history WHERE profile_id=?", profile); err != nil {
			return err
		}
	} else {
		// Extending the retention period cannot revive expired entries.
		// Remove these before applying the count and byte limits as older
		// statements may arrive after newer statements.
		expired := now - int64(min(previousDays, options.HistoryDays))*sqlDayMS
		if _, err := tx.Exec("DELETE FROM database_recovery_history WHERE profile_id=? AND at<=?", profile, expired); err != nil {
			return err
		}
	}
	if options.HistoryDays == 0 {
		return nil
	}
	cut := now - int64(options.HistoryDays)*sqlDayMS
	for _, entry := range entries {
		if !p.ValidID(entry.ID) || entry.Time <= cut || entry.Time > now+60000 || entry.Duration < 0 ||
			(entry.Mode != "statement" && entry.Mode != "script" && entry.Mode != "explain") {
			return errors.New("历史记录格式无效或过期")
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		secret, err := s.encodeDatabaseSecret(recoveryKey("history", profile, entry.ID), string(raw))
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO database_recovery_history(profile_id,id,at,bytes,secret)
			VALUES(?,?,?,?,?) ON CONFLICT(profile_id,id) DO NOTHING`, profile, entry.ID, entry.Time, len(entry.SQL), secret); err != nil {
			return err
		}
	}
	// Only scan a bounded, indexed range of IDs and byte counts. The secret
	// contents of older entries never have to be decrypted when appending.
	_, err := tx.Exec(`DELETE FROM database_recovery_history WHERE seq IN (
		SELECT seq FROM (
			SELECT seq,row_number() OVER w AS position,sum(bytes) OVER w AS total
			FROM database_recovery_history WHERE profile_id=?
			WINDOW w AS (ORDER BY seq DESC)
		) WHERE position>? OR total>?
	)`, profile, options.HistoryLimit, maxHistoryBytes)
	return err
}

func (s *Studio) DatabaseSaveRecovery(ctx context.Context, profile string, change SQLRecoveryChange) (string, error) {
	if !p.ValidID(profile) || len(change.Drafts) > maxDraftCount || len(change.History) > 100 ||
		change.Options != nil && !change.Options.valid() {
		return "", errors.New("无效的本地记录设置或记录数量超限")
	}
	if err := change.validateBodies(); err != nil {
		return "", err
	}
	var revision string
	err := s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		row, err := tx.GetOne("SELECT revision,draft_at,draft_days,history_days,history_limit FROM database_recovery WHERE profile_id=?", profile)
		if err != nil {
			return err
		}
		if row.IsEmpty() && change.Revision != "" || !row.IsEmpty() && row["revision"].String() != change.Revision {
			return errRecoveryChanged
		}
		previous := recoveryOptions(row)
		options := previous
		if change.Options != nil {
			options = *change.Options
		}
		if (change.ReplaceDrafts || len(change.Drafts) > 0) && options.DraftDays == 0 ||
			len(change.History) > 0 && options.HistoryDays == 0 || !change.ReplaceDrafts && len(change.Drafts) > 0 {
			return errors.New("此连接未启用对应的本地记录或缺少草稿布局")
		}
		if options.HistoryDays == 0 && options.DraftDays == 0 {
			_, err = tx.Exec("DELETE FROM database_recovery WHERE profile_id=?", profile)
			return err
		}
		// Only an explicit opt-in can create a row. The FK prevents a late
		// autosave from reviving the records of a deleted profile.
		revision = p.ID()
		_, err = tx.Exec(`INSERT INTO database_recovery(profile_id,revision,draft_days,history_days,history_limit)
			VALUES(?,?,?,?,?) ON CONFLICT(profile_id) DO UPDATE SET revision=excluded.revision,
			draft_days=excluded.draft_days,history_days=excluded.history_days,history_limit=excluded.history_limit`,
			profile, revision, options.DraftDays, options.HistoryDays, options.HistoryLimit)
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		if change.ReplaceDrafts {
			if err = s.storeDrafts(tx, profile, change.Drafts, now); err != nil {
				return err
			}
		} else if change.Options != nil && !row.IsEmpty() && (options.DraftDays == 0 ||
			row["draft_at"].Int64() > 0 && row["draft_at"].Int64() <= now-int64(min(previous.DraftDays, options.DraftDays))*sqlDayMS) {
			if err = expireDrafts(tx, profile); err != nil {
				return err
			}
		}
		if change.Options != nil || change.ClearHistory || len(change.History) > 0 {
			return s.storeHistory(tx, profile, options, previous.HistoryDays, change.History, change.ClearHistory, now)
		}
		return nil
	})
	return revision, err
}
