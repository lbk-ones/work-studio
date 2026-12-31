package studio

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gogf/gf/v2/database/gdb"
)

// Only configuration is persistent. Tickets are short-lived and store a
// digest, never a copy of the question, selection, schema or reply.
type databaseAssistant struct {
	mu       sync.Mutex
	closed   bool
	previews map[string]assistantApproval
	running  map[string]context.CancelFunc
	wg       sync.WaitGroup
}
type assistantApproval struct {
	digest   [32]byte
	revision string
	expires  time.Time
}

type DatabaseAssistantConfig struct {
	Revision    string `json:"revision"`
	Endpoint    string `json:"endpoint"`
	Model       string `json:"model"`
	Timeout     int    `json:"timeout"`
	HasKey      bool   `json:"hasKey"`
	Unavailable bool   `json:"unavailable"`
}
type DatabaseAssistantSettings struct {
	Revision string `json:"revision"`
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
	Timeout  int    `json:"timeout"`
	APIKey   string `json:"apiKey"`
	KeepKey  bool   `json:"keepKey"`
}
type DatabaseAssistantInput struct {
	Revision string                   `json:"revision"`
	Action   string                   `json:"action"`
	Dialect  string                   `json:"dialect"`
	Question string                   `json:"question"`
	SQL      string                   `json:"sql"`
	Tables   []DatabaseAssistantTable `json:"tables"`
}
type DatabaseAssistantTable struct {
	Name    string                    `json:"name"`
	Columns []DatabaseAssistantColumn `json:"columns,omitempty"`
}
type DatabaseAssistantColumn struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}
type DatabaseAssistantPreview struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
	Timeout  int    `json:"timeout"`
	HasKey   bool   `json:"hasKey"`
	Payload  string `json:"payload"`
	Expires  int64  `json:"expires"`
}

const (
	assistantDefaultTimeout = 45
	assistantTicketTTL      = 5 * time.Minute
	assistantMaxTickets     = 32
	assistantMaxConcurrent  = 2
)

var (
	errAssistantConfig    = errors.New("无法读取模型设置，请检查本机密钥或重新保存")
	errAssistantStorage   = errors.New("无法保存模型设置，请检查本地存储")
	errAssistantChanged   = errors.New("模型设置已变化，请重新加载设置并预览")
	errAssistantApproval  = errors.New("未确认、内容已变化或预览已失效，请重新预览")
	errAssistantBusy      = errors.New("请先等待其他模型请求结束或取消请求")
	errAssistantCancelled = errors.New("模型请求已取消")
	errAssistantTimeout   = errors.New("模型请求超时")
	errAssistantClosed    = errors.New("应用正在关闭")
	assistantModel        = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$")
	assistantKey          = regexp.MustCompile("^[A-Za-z0-9._+/\x7e=:-]+$")
)

func (in DatabaseAssistantSettings) public() DatabaseAssistantConfig {
	return DatabaseAssistantConfig{Revision: in.Revision, Endpoint: in.Endpoint, Model: in.Model, Timeout: in.Timeout, HasKey: in.APIKey != ""}
}

func (in DatabaseAssistantSettings) validate() error {
	if _, err := assistantURL(in.Endpoint); err != nil {
		return err
	}
	if !assistantModel.MatchString(in.Model) || assistantSensitive(in.Model) {
		return errors.New("请填写有效的模型标识，最多 128 个字符")
	}
	if in.Timeout < 5 || in.Timeout > 180 {
		return errors.New("超时时间应为 5 到 180 秒")
	}
	if in.APIKey != "" {
		if len(in.APIKey) > 4096 || !assistantKey.MatchString(in.APIKey) {
			return errors.New("密钥格式无效，请填写 Bearer 密钥本身，不带前缀或空白")
		}
		if strings.Contains(in.Endpoint, in.APIKey) || strings.Contains(in.Model, in.APIKey) {
			return errors.New("请勿将密钥填入服务地址或模型标识")
		}
	}
	return nil
}

func (s *Studio) readAssistant(ctx context.Context) (DatabaseAssistantSettings, error) {
	record, err := s.db.GetOne(ctx, "SELECT revision,secret FROM database_assistant WHERE id=1")
	if err != nil {
		return DatabaseAssistantSettings{}, errAssistantConfig
	}
	if record.IsEmpty() {
		return DatabaseAssistantSettings{Timeout: assistantDefaultTimeout}, nil
	}
	revision := record["revision"].String()
	unavailable := DatabaseAssistantSettings{Revision: revision}
	stored := record["secret"].String()
	if !validID(revision) || len(stored) > 32768 {
		return unavailable, errAssistantConfig
	}
	sealed, err := base64.StdEncoding.DecodeString(stored)
	if err != nil {
		return unavailable, errAssistantConfig
	}
	plain, err := s.openSecret("database-assistant:"+revision, sealed)
	if err != nil {
		return unavailable, errAssistantConfig
	}
	defer clear(plain)
	var settings DatabaseAssistantSettings
	if json.Unmarshal(plain, &settings) != nil || settings.Revision != revision || settings.validate() != nil {
		return unavailable, errAssistantConfig
	}
	return settings, nil
}

func (s *Studio) DatabaseAssistantConfig(ctx context.Context) (DatabaseAssistantConfig, error) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return DatabaseAssistantConfig{}, errAssistantClosed
	}
	current, err := s.readAssistant(ctx)
	if err != nil && validID(current.Revision) {
		// The workspace may have been moved to a different machine. A user
		// can clear or replace this unreadable revision, never reuse its key.
		return DatabaseAssistantConfig{Revision: current.Revision, Timeout: assistantDefaultTimeout, Unavailable: true}, nil
	}
	return current.public(), err
}

func (s *Studio) DatabaseAssistantSave(ctx context.Context, in DatabaseAssistantSettings) (DatabaseAssistantConfig, error) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return DatabaseAssistantConfig{}, errAssistantClosed
	}
	if len(a.running) > 0 {
		return DatabaseAssistantConfig{}, errAssistantBusy
	}
	old, err := s.readAssistant(ctx)
	if err != nil && (!validID(old.Revision) || in.KeepKey) {
		return DatabaseAssistantConfig{}, errAssistantConfig
	}
	if old.Revision != in.Revision {
		return DatabaseAssistantConfig{}, errAssistantChanged
	}
	in.Endpoint = strings.TrimSpace(in.Endpoint)
	in.Model = strings.TrimSpace(in.Model)
	if in.KeepKey {
		if old.APIKey == "" || in.APIKey != "" || old.Endpoint != in.Endpoint {
			return DatabaseAssistantConfig{}, errors.New("变更服务地址后请重新输入密钥，或明确选择不使用密钥")
		}
		in.APIKey = old.APIKey
		in.KeepKey = false
	}
	if err := in.validate(); err != nil {
		return DatabaseAssistantConfig{}, err
	}
	in.Revision = id()
	err = s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		plain, err := json.Marshal(in)
		if err != nil {
			return errAssistantStorage
		}
		defer clear(plain)
		sealed, err := s.sealSecret("database-assistant:"+in.Revision, plain)
		if err != nil {
			return errAssistantStorage
		}
		res, err := tx.Exec(`INSERT INTO database_assistant(id,revision,secret)
            SELECT 1,?,? WHERE COALESCE((SELECT revision FROM database_assistant WHERE id=1),'')=?
            ON CONFLICT(id) DO UPDATE SET revision=excluded.revision,secret=excluded.secret`, in.Revision, base64.StdEncoding.EncodeToString(sealed), old.Revision)
		if err != nil {
			return errAssistantStorage
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errAssistantChanged
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errAssistantChanged) {
			return DatabaseAssistantConfig{}, errAssistantChanged
		}
		return DatabaseAssistantConfig{}, errAssistantStorage
	}
	clear(a.previews)
	return in.public(), nil
}

func (s *Studio) DatabaseAssistantClear(ctx context.Context, revision string) error {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return errAssistantClosed
	}
	if len(a.running) > 0 {
		return errAssistantBusy
	}
	if !validID(revision) {
		return errAssistantChanged
	}
	result, err := s.db.Exec(ctx, "DELETE FROM database_assistant WHERE id=1 AND revision=?", revision)
	if err != nil {
		return errAssistantStorage
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errAssistantChanged
	}
	clear(a.previews)
	return nil
}

// No address lookup, network traffic or database inspection in this path.
func (s *Studio) DatabaseAssistantPreview(ctx context.Context, in DatabaseAssistantInput) (DatabaseAssistantPreview, error) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	var out DatabaseAssistantPreview
	if a.closed {
		return out, errAssistantClosed
	}
	settings, err := s.readAssistant(ctx)
	if err != nil {
		return out, err
	}
	body, err := assistantPayload(settings, in)
	if err != nil {
		return out, err
	}
	defer clear(body)
	if ctx.Err() != nil {
		return out, errAssistantCancelled
	}
	now := time.Now()
	if a.previews == nil {
		a.previews = make(map[string]assistantApproval)
	}
	var oldest string
	for key, p := range a.previews {
		if !p.expires.After(now) {
			delete(a.previews, key)
			continue
		}
		if oldest == "" || p.expires.Before(a.previews[oldest].expires) {
			oldest = key
		}
	}
	if len(a.previews) >= assistantMaxTickets {
		delete(a.previews, oldest)
	}
	ticket := id()
	expires := now.Add(assistantTicketTTL)
	a.previews[ticket] = assistantApproval{digest: sha256.Sum256(body), revision: settings.Revision, expires: expires}
	return DatabaseAssistantPreview{ID: ticket, Endpoint: settings.Endpoint, Model: settings.Model, Timeout: settings.Timeout, HasKey: settings.APIKey != "", Payload: string(body), Expires: expires.UnixMilli()}, nil
}

type assistantCall struct {
	ctx      context.Context
	cancel   context.CancelFunc
	settings DatabaseAssistantSettings
	body     []byte
}

func (s *Studio) beginAssistantCall(ctx context.Context, in DatabaseAssistantInput, ticket string, approved bool) (assistantCall, error) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	var call assistantCall
	if a.closed {
		return call, errAssistantClosed
	}
	preview, ok := a.previews[ticket]
	delete(a.previews, ticket)
	if !approved || !ok || !preview.expires.After(time.Now()) || preview.revision != in.Revision {
		return call, errAssistantApproval
	}
	if len(a.running) >= assistantMaxConcurrent {
		return call, errAssistantBusy
	}
	settings, err := s.readAssistant(ctx)
	if err != nil || settings.Revision != preview.revision {
		return call, errAssistantChanged
	}
	body, err := assistantPayload(settings, in)
	if err != nil || sha256.Sum256(body) != preview.digest || !preview.expires.After(time.Now()) {
		clear(body)
		return call, errAssistantApproval
	}
	call.settings, call.body = settings, body
	call.ctx, call.cancel = context.WithTimeout(ctx, time.Duration(settings.Timeout)*time.Second)
	if a.running == nil {
		a.running = make(map[string]context.CancelFunc)
	}
	a.running[ticket] = call.cancel
	a.wg.Add(1)
	return call, nil
}

func (s *Studio) DatabaseAssistantSend(ctx context.Context, in DatabaseAssistantInput, ticket string, approved bool) (string, error) {
	call, err := s.beginAssistantCall(ctx, in, ticket, approved)
	if err != nil {
		return "", err
	}
	a := &s.assistant
	defer a.wg.Done()
	defer call.cancel()
	defer clear(call.body)
	answer, err := call.complete()
	a.mu.Lock()
	delete(a.running, ticket)
	stopped := call.ctx.Err()
	a.mu.Unlock()
	if errors.Is(stopped, context.DeadlineExceeded) {
		return "", errAssistantTimeout
	}
	if stopped != nil {
		return "", errAssistantCancelled
	}
	return answer, err
}

func (s *Studio) DatabaseAssistantCancel(ticket string) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.previews, ticket)
	if cancel := a.running[ticket]; cancel != nil {
		cancel()
	}
}

func (a *databaseAssistant) close() {
	a.mu.Lock()
	a.closed = true
	clear(a.previews)
	for _, cancel := range a.running {
		cancel()
	}
	a.mu.Unlock()
	a.wg.Wait()
}
