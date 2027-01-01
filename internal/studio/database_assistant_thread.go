package studio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gogf/gf/v2/database/gdb"
)

const (
	assistantThreadLimit    = 24
	assistantThreadTurns    = 32
	assistantThreadBytes    = 384 << 10
	assistantThreadLifetime = 30 * 24 * time.Hour
)

var (
	errAssistantThread = errors.New("对话已更新、过期或被删除，请重新加载对话")
	errAssistantScope  = errors.New("当前数据库连接不可用，请重新打开连接")
	errAssistantRead   = errors.New("无法读取本机对话记录，请检查工作区或新建对话")
)

// This is local routing information only. None of it goes into assistantContext.
type DatabaseAssistantScope struct {
	ProfileID string `json:"profileId"`
	Engine    string `json:"engine"`
	Catalog   string `json:"catalog"`
	Schema    string `json:"schema"`
	Revision  string `json:"revision"`
}

type DatabaseAssistantTurn struct {
	At           int64    `json:"at"`
	Action       string   `json:"action"`
	Question     string   `json:"question"`
	SQL          string   `json:"sql"`
	Dialect      string   `json:"dialect"`
	TableNames   []string `json:"tableNames"`
	Fields       int      `json:"fields"`
	Answer       string   `json:"answer"`
	ContextTurns int      `json:"contextTurns"`
}

type DatabaseAssistantThread struct {
	ID      string                   `json:"id"`
	Version string                   `json:"version"`
	Title   string                   `json:"title"`
	Turns   []DatabaseAssistantTurn  `json:"turns"`
	Tables  []DatabaseAssistantTable `json:"tables"`
}

type DatabaseAssistantThreadInfo struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	Title     string `json:"title"`
	UpdatedAt int64  `json:"updatedAt"`
	Count     int    `json:"count"`
}

type assistantTarget struct {
	profile, model, scope string
	settings              DatabaseAssistantSettings
}

// A name, theme or timeout change keeps the thread. A different target,
// account, namespace or model must never silently receive its context.
func (s *Studio) assistantTarget(ctx context.Context, scope DatabaseAssistantScope) (assistantTarget, error) {
	var out assistantTarget
	if s.assistant.closed {
		return out, errAssistantClosed
	}
	if !validID(scope.ProfileID) || scope.Engine == "" || len(scope.Engine) > 80 ||
		len(scope.Catalog) > 2048 || len(scope.Schema) > 2048 {
		return out, errAssistantScope
	}
	models, err := s.readAssistantProfiles(ctx)
	if err != nil || len(models.Profiles) == 0 || models.Revision != scope.Revision {
		return out, errAssistantChanged
	}
	p := models.Profiles[models.Selected]
	row, err := s.db.GetOne(ctx, `SELECT d.record AS profile,d.secret,n.record AS node
		FROM agent_database_profile d LEFT JOIN agent_node n ON n.id=d.agent_id WHERE d.id=?`, scope.ProfileID)
	if err != nil || row.IsEmpty() {
		return out, errAssistantScope
	}
	_, identity, err := environmentIdentity(row)
	if err != nil {
		return out, errAssistantScope
	}
	parts, _ := json.Marshal([]string{scope.ProfileID, identity, scope.Engine, scope.Catalog, scope.Schema, p.ID, p.Endpoint, p.Model})
	out = assistantTarget{profile: scope.ProfileID, model: p.ID, scope: secretHash(string(parts)), settings: p.DatabaseAssistantSettings}
	out.settings.Revision = scope.Revision
	return out, nil
}

func (t assistantTarget) key(id, version string) string {
	return "assistant-thread:" + t.scope + ":" + id + ":" + version
}

func (s *Studio) DatabaseAssistantOpenThread(ctx context.Context, scope DatabaseAssistantScope, threadID string) (DatabaseAssistantThread, error) {
	s.assistant.mu.Lock()
	defer s.assistant.mu.Unlock()
	target, err := s.assistantTarget(ctx, scope)
	if err != nil {
		return DatabaseAssistantThread{}, err
	}
	return s.readAssistantThread(ctx, target, threadID)
}

func (s *Studio) readAssistantThread(ctx context.Context, target assistantTarget, threadID string) (DatabaseAssistantThread, error) {
	var empty DatabaseAssistantThread
	query := "SELECT id,version,secret FROM database_assistant_thread WHERE scope=? AND updated_at>?"
	args := []any{target.scope, time.Now().Add(-assistantThreadLifetime).UnixMilli()}
	if threadID != "" {
		if !validID(threadID) {
			return empty, errAssistantThread
		}
		query += " AND id=?"
		args = append(args, threadID)
	}
	row, err := s.db.GetOne(ctx, query+" ORDER BY updated_at DESC, rowid DESC LIMIT 1", args...)
	if err != nil {
		return empty, errAssistantRead
	}
	if row.IsEmpty() {
		if threadID != "" {
			return empty, errAssistantThread
		}
		return empty, nil
	}
	key, version := row["id"].String(), row["version"].String()
	if !validID(key) || !validID(version) || len(row["secret"].String()) > 2<<20 {
		return empty, errAssistantRead
	}
	plain, err := s.decodeDatabaseSecret(target.key(key, version), row["secret"].String())
	var thread DatabaseAssistantThread
	if err != nil || json.Unmarshal([]byte(plain), &thread) != nil || thread.ID != key || thread.Version != version ||
		len(thread.Turns) == 0 || len(thread.Turns) > assistantThreadTurns || assistantTables(thread.Tables) != nil {
		return empty, errAssistantRead
	}
	return thread, nil
}

// The list never loads the potentially large message bodies or schema.
func (s *Studio) DatabaseAssistantThreads(ctx context.Context, scope DatabaseAssistantScope) ([]DatabaseAssistantThreadInfo, error) {
	s.assistant.mu.Lock()
	defer s.assistant.mu.Unlock()
	target, err := s.assistantTarget(ctx, scope)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.GetAll(ctx, `SELECT id,version,title_secret,updated_at,turn_count FROM database_assistant_thread
		WHERE scope=? AND updated_at>? ORDER BY updated_at DESC,rowid DESC LIMIT ?`,
		target.scope, time.Now().Add(-assistantThreadLifetime).UnixMilli(), assistantThreadLimit)
	if err != nil {
		return nil, errAssistantRead
	}
	items := make([]DatabaseAssistantThreadInfo, 0, len(rows))
	for _, row := range rows {
		key, version := row["id"].String(), row["version"].String()
		title, err := s.decodeDatabaseSecret(target.key(key, version)+":title", row["title_secret"].String())
		if err != nil {
			title = "无法读取标题"
		}
		items = append(items, DatabaseAssistantThreadInfo{ID: key, Version: version, Title: title, UpdatedAt: row["updated_at"].Int64(), Count: row["turn_count"].Int()})
	}
	return items, nil
}

func (s *Studio) DatabaseAssistantDeleteThread(ctx context.Context, scope DatabaseAssistantScope, threadID, version string) error {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	if !validID(threadID) || !validID(version) {
		return errAssistantThread
	}
	if a.writing[threadID] {
		return errAssistantBusy
	}
	target, err := s.assistantTarget(ctx, scope)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(ctx, "DELETE FROM database_assistant_thread WHERE scope=? AND id=? AND version=?", target.scope, threadID, version)
	if err != nil {
		return errAssistantStorage
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errAssistantThread
	}
	return nil
}

func assistantTitle(turn DatabaseAssistantTurn) string {
	text := strings.Join(strings.Fields(turn.Question), " ")
	if text == "" {
		text = strings.Join(strings.Fields(turn.SQL), " ")
		if text == "" {
			text = strings.Join(turn.TableNames, "、")
		}
	}
	title := []rune(text)
	if len(title) > 40 {
		text = string(title[:40]) + "…"
	}
	return text
}

// Keep a bounded transcript and only one copy of the latest approved schema.
func (s *Studio) saveAssistantThread(ctx context.Context, target assistantTarget, thread *DatabaseAssistantThread) error {
	prev := thread.Version
	thread.Version = id()
	last := len(thread.Turns) - 1
	size := 0
	for i := last; i >= 0; i-- {
		t := thread.Turns[i]
		size += len(t.Question) + len(t.SQL) + len(t.Answer)
		if size > assistantThreadBytes || last-i >= assistantThreadTurns {
			thread.Turns = thread.Turns[i+1:]
			break
		}
	}
	key := target.key(thread.ID, thread.Version)
	title, err := s.encodeDatabaseSecret(key+":title", thread.Title)
	if err != nil {
		return errAssistantStorage
	}
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(thread); err != nil {
		return errAssistantStorage
	}
	defer clear(raw.Bytes())
	secret, err := s.encodeDatabaseSecret(key, raw.String())
	if err != nil || len(secret) > 2<<20 {
		return errAssistantStorage
	}
	at := thread.Turns[len(thread.Turns)-1].At
	return s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		if prev == "" {
			if _, err := tx.Exec(`INSERT INTO database_assistant_thread(id,profile_id,model_id,scope,version,updated_at,turn_count,title_secret,secret)
				VALUES(?,?,?,?,?,?,?,?,?)`, thread.ID, target.profile, target.model, target.scope, thread.Version, at, len(thread.Turns), title, secret); err != nil {
				return errAssistantStorage
			}
		} else {
			res, err := tx.Exec(`UPDATE database_assistant_thread SET version=?,updated_at=?,turn_count=?,title_secret=?,secret=?
				WHERE id=? AND scope=? AND version=?`, thread.Version, at, len(thread.Turns), title, secret, thread.ID, target.scope, prev)
			if err != nil {
				return errAssistantStorage
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return errAssistantThread
			}
		}
		_, err := tx.Exec(`DELETE FROM database_assistant_thread WHERE id IN (
			SELECT id FROM database_assistant_thread WHERE profile_id=? ORDER BY updated_at DESC,rowid DESC LIMIT -1 OFFSET ?)`,
			target.profile, assistantThreadLimit)
		return err
	})
}
