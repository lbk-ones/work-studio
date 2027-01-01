package studio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"work-studio/internal/dbdrivers"
)

const dummyAssistantKey = "local-test-credential-318912"

func assistantTestWorkspace(t *testing.T) *Studio {
	t.Helper()
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}
func assistantTestConfig(t *testing.T, s *Studio, url string) DatabaseAssistantConfig {
	t.Helper()
	saved, err := s.DatabaseAssistantSave(t.Context(), DatabaseAssistantSettings{Endpoint: url + "/v1/chat/completions", Model: "test/example:9b", Timeout: 10, APIKey: dummyAssistantKey})
	if err != nil || !saved.HasKey || saved.Revision == "" {
		t.Fatal("save model setting", err)
	}
	return saved
}
func assistantTestPreview(t *testing.T, s *Studio, in DatabaseAssistantInput) DatabaseAssistantPreview {
	t.Helper()
	preview, err := s.DatabaseAssistantPreview(t.Context(), in)
	if err != nil || preview.ID == "" || preview.Expires <= time.Now().UnixMilli() {
		t.Fatal("preview", err)
	}
	if strings.Contains(preview.Payload, dummyAssistantKey) {
		t.Fatal("key in preview")
	}
	return preview
}

func TestDatabaseAssistantExplicitConsent(t *testing.T) {
	s := assistantTestWorkspace(t)
	var calls atomic.Int32
	type observed struct{ method, path, key, body, contentType, cookie string }
	requests := make(chan observed, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		requests <- observed{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), string(body), r.Header.Get("Content-Type"), r.Header.Get("Cookie")}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"SELECT COUNT(*) FROM invoices"}}]}`)
	}))
	defer server.Close()
	ctx := t.Context()
	settings, err := s.DatabaseAssistantConfig(ctx)
	if err != nil || settings.Endpoint != "" || settings.HasKey || settings.Revision != "" || settings.Timeout != 45 {
		t.Fatal("default config")
	}
	question := DatabaseAssistantInput{Action: "generate", Question: "计算发票数量"}
	if _, err = s.DatabaseAssistantPreview(ctx, question); err == nil {
		t.Fatal("no configuration accepted")
	}
	saved := assistantTestConfig(t, s, server.URL)
	question.Revision = saved.Revision
	first := assistantTestPreview(t, s, question)
	if _, err = s.DatabaseAssistantSend(ctx, question, first.ID, false); !errors.Is(err, errAssistantApproval) {
		t.Fatal("missing consent accepted")
	}
	if _, err = s.DatabaseAssistantSend(ctx, question, first.ID, true); !errors.Is(err, errAssistantApproval) {
		t.Fatal("consent replay accepted")
	}
	changed := question
	changed.Question = "different content"
	second := assistantTestPreview(t, s, question)
	if _, err = s.DatabaseAssistantSend(ctx, changed, second.ID, true); !errors.Is(err, errAssistantApproval) {
		t.Fatal("changed request accepted")
	}
	cancelled := assistantTestPreview(t, s, question)
	s.DatabaseAssistantCancel(cancelled.ID)
	if _, err = s.DatabaseAssistantSend(ctx, question, cancelled.ID, true); err == nil {
		t.Fatal("cancelled preview accepted")
	}
	stale := assistantTestPreview(t, s, question)
	s.assistant.mu.Lock()
	a := s.assistant.previews[stale.ID]
	a.expires = time.Now().Add(-time.Second)
	s.assistant.previews[stale.ID] = a
	s.assistant.mu.Unlock()
	if _, err = s.DatabaseAssistantSend(ctx, question, stale.ID, true); err == nil {
		t.Fatal("expired preview accepted")
	}
	preview := assistantTestPreview(t, s, question)
	if calls.Load() != 0 {
		t.Fatal("network before consent")
	}
	if !preview.HasKey || preview.Model != saved.Model || preview.Timeout != saved.Timeout || preview.Endpoint != saved.Endpoint {
		t.Fatal("preview omits model settings")
	}
	result, err := s.DatabaseAssistantSend(ctx, question, preview.ID, true)
	if err != nil || result != "SELECT COUNT(*) FROM invoices" {
		t.Fatal("send", err)
	}
	sent := <-requests
	if sent.method != "POST" || sent.path != "/v1/chat/completions" || sent.contentType != "application/json" || sent.key != "Bearer "+dummyAssistantKey || sent.body != preview.Payload || sent.cookie != "" {
		t.Fatal("request disagrees with approved HTTP envelope")
	}
	var request assistantRequest
	if json.Unmarshal([]byte(sent.body), &request) != nil || request.Stream || request.Model != saved.Model || len(request.Messages) != 2 ||
		request.Messages[0].Role != "system" || request.Messages[1].Role != "user" || request.Messages[1].Content != `{"question":"计算发票数量"}` {
		t.Fatal("unexpected hidden context or omitted fields")
	}
	if _, err = s.DatabaseAssistantSend(ctx, question, preview.ID, true); err == nil || calls.Load() != 1 {
		t.Fatal("single-use preview reused")
	}
	for _, action := range []string{"explain", "optimize"} {
		input := DatabaseAssistantInput{Action: action, Revision: saved.Revision, SQL: "SELECT id FROM invoices WHERE item = ?", Dialect: "postgresql", Tables: []DatabaseAssistantTable{
			{Name: "invoices", Columns: []DatabaseAssistantColumn{{Name: "id"}, {Name: "amount", Type: "DECIMAL(12, 2)"}}}, {Name: "users"},
		}}
		preview := assistantTestPreview(t, s, input)
		if _, err = s.DatabaseAssistantSend(ctx, input, preview.ID, true); err != nil {
			t.Fatal(action, err)
		}
		sent := <-requests
		if sent.body != preview.Payload || json.Unmarshal([]byte(sent.body), &request) != nil {
			t.Fatal("modified outbound payload")
		}
		if request.Messages[1].Content != `{"dialect":"postgresql","selected_sql":"SELECT id FROM invoices WHERE item = ?","tables":[{"name":"invoices","columns":[{"name":"id"},{"name":"amount","type":"DECIMAL(12, 2)"}]},{"name":"users"}]}` {
			t.Fatal("unexpected metadata")
		}
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected retries")
	}
}

func TestDatabaseAssistantLocalConfig(t *testing.T) {
	s := assistantTestWorkspace(t)
	ctx := t.Context()
	cfg := assistantTestConfig(t, s, "https://models.example.invalid")
	loaded, err := s.DatabaseAssistantConfig(ctx)
	if err != nil || !reflect.DeepEqual(loaded, cfg) {
		t.Fatal("read config", err)
	}
	data, _ := json.Marshal(loaded)
	if strings.Contains(string(data), dummyAssistantKey) || strings.Contains(string(data), "apiKey") {
		t.Fatal("returned a stored key")
	}
	record, err := s.db.GetOne(ctx, "SELECT * FROM database_assistant WHERE id=1")
	if err != nil {
		t.Fatal(err)
	}
	stored := record["secret"].String()
	if len(stored) == 0 || strings.Contains(stored, dummyAssistantKey) || strings.Contains(stored, cfg.Endpoint) || strings.Contains(stored, cfg.Model) {
		t.Fatal("model settings stored in plaintext")
	}
	input := DatabaseAssistantInput{Revision: cfg.Revision, Action: "generate", Question: "test confidential question"}
	p := assistantTestPreview(t, s, input)
	edit := DatabaseAssistantSettings{Revision: cfg.Revision, Model: "new-model", Timeout: 20, Endpoint: "https://other.example.invalid/v1/chat/completions", KeepKey: true}
	if _, err = s.DatabaseAssistantSave(ctx, edit); err == nil {
		t.Fatal("key switched to another service")
	}
	edit.Endpoint = cfg.Endpoint + "/chat/completions"
	if _, err = s.DatabaseAssistantSave(ctx, edit); err == nil {
		t.Fatal("key switched to another route")
	}
	edit.Endpoint = cfg.Endpoint
	updated, err := s.DatabaseAssistantSave(ctx, edit)
	if err != nil || !updated.HasKey || updated.Revision == cfg.Revision {
		t.Fatal("preserve key", err)
	}
	if _, err = s.DatabaseAssistantSave(ctx, edit); !errors.Is(err, errAssistantChanged) {
		t.Fatal("stale overwrite")
	}
	if _, err = s.DatabaseAssistantSend(ctx, input, p.ID, true); err == nil {
		t.Fatal("obsolete ticket consumed")
	}
	if err = s.DatabaseAssistantClear(ctx, cfg.Revision); err == nil {
		t.Fatal("stale clear accepted")
	}
	target, err := s.assistantTarget(ctx, DatabaseAssistantScope{ProfileID: recoveryProfile(t, s), Engine: "postgresql", Revision: updated.Revision})
	if err != nil {
		t.Fatal(err)
	}
	thread := DatabaseAssistantThread{ID: id(), Title: input.Question, Turns: []DatabaseAssistantTurn{{
		At: time.Now().UnixMilli(), Question: input.Question, Answer: "private test reply", Action: "chat",
	}}}
	if err := s.saveAssistantThread(ctx, target, &thread); err != nil {
		t.Fatal(err)
	}
	const password = "local-backup-test"
	path := filepath.Join(t.TempDir(), "environment.zip")
	if err = s.ExportEnvironment(ctx, path, password); err != nil {
		t.Fatal(err)
	}
	dataSet, err := readEnvironment(path, password)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(dataSet)
	for _, secret := range []string{"database_assistant", cfg.Endpoint, dummyAssistantKey, input.Question, updated.Revision,
		thread.ID, thread.Version, thread.Turns[0].Answer, target.scope} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("private model setting exported")
		}
	}
	if _, err = s.db.Exec(ctx, "UPDATE database_assistant SET secret='damaged' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	damaged, err := s.DatabaseAssistantConfig(ctx)
	if err != nil || !damaged.Unavailable || damaged.Revision != updated.Revision || damaged.HasKey || damaged.Model != "" {
		t.Fatal("invalid vault state")
	}
	if err = s.DatabaseAssistantClear(ctx, updated.Revision); err != nil {
		t.Fatal(err)
	}
	if row, err := s.db.GetOne(ctx, "SELECT id FROM database_assistant_thread"); err != nil || !row.IsEmpty() {
		t.Fatal("cleared configuration left conversation data", err)
	}
	empty, err := s.DatabaseAssistantConfig(ctx)
	if err != nil || empty.Revision != "" || empty.HasKey {
		t.Fatal("clear")
	}
}

func TestDatabaseAssistantURLAndSettings(t *testing.T) {
	for _, raw := range []string{
		"https://model.internal/v1/chat/completions", "https://127.0.0.1:3000/chat/completions",
		"http://localhost:11434/v1/chat/completions", "http://127.0.0.1:5001/custom/chat/completions", "http://[::1]:8888/v1/chat/completions",
	} {
		if _, err := assistantURL(raw); err != nil {
			t.Fatal("valid service", raw, err)
		}
	}
	for _, base := range []string{"", "https://", "https://user@example.test", "https://u:secret@example.test", "https://example.test:0",
		"https://host.invalid:65536", "http://192.168.1.5", "http://example.test", "http://localhost.example.test", "file:///tmp", "http://127.1",
		"http://0.0.0.0", "https://[::]", "https://[fe80::1%25zone]", "https://169.254.169.254", "https://example.test/../api", "https://foo..bar",
		"https://example.test/%2e%2e", "https://example.test?token=secret", "https://example.test#secret", "https://example.test/\\evil", "https://example.test:", "http://[localhost]",
	} {
		if _, err := assistantURL(base + "/chat/completions"); err == nil {
			t.Fatal("invalid service accepted", base)
		}
	}
	for _, raw := range []string{"https://example.test/v1", "https://example.test/chat/completions?", "http://localhost/chat/completions#", "https://example.test/\nchat/completions"} {
		if _, err := assistantURL(raw); err == nil {
			t.Fatal("invalid path accepted")
		}
	}
	for _, mutate := range []func(*DatabaseAssistantSettings){
		func(x *DatabaseAssistantSettings) { x.Name = strings.Repeat("名", 65) },
		func(x *DatabaseAssistantSettings) { x.Name = x.APIKey },
		func(x *DatabaseAssistantSettings) { x.Name = "name\nsecond line" },
		func(x *DatabaseAssistantSettings) { x.Name = "name\u202e" },
		func(x *DatabaseAssistantSettings) { x.Model = "model\nsecret" },
		func(x *DatabaseAssistantSettings) { x.APIKey = "secret\nInjected: value" },
		func(x *DatabaseAssistantSettings) { x.Model = x.APIKey },
		func(x *DatabaseAssistantSettings) { x.APIKey = strings.Repeat("a", 4097) },
		func(x *DatabaseAssistantSettings) { x.Timeout = 4 },
		func(x *DatabaseAssistantSettings) { x.Timeout = 181 },
	} {
		settings := DatabaseAssistantSettings{Endpoint: "https://model.invalid/v1/chat/completions", Model: "model-id", APIKey: dummyAssistantKey, Timeout: 20}
		mutate(&settings)
		if err := settings.validate(); err == nil || strings.Contains(err.Error(), dummyAssistantKey) {
			t.Fatal("bad settings accepted or disclosed")
		}
	}
}

func TestDatabaseAssistantDialectCoverage(t *testing.T) {
	for _, d := range dbdrivers.Builtins() {
		if assistantDialect(d.Engine) != (d.Kind != "builtin") {
			t.Errorf("unexpected SQL assistant dialect support for %s", d.ID)
		}
	}
	for _, dialect := range []string{"", "generic", "gaussdb-b", "opengauss-b"} {
		if !assistantDialect(dialect) {
			t.Errorf("missing SQL dialect %q", dialect)
		}
	}
}

func TestDatabaseAssistantInputBoundary(t *testing.T) {
	settings := DatabaseAssistantSettings{Revision: id(), Model: "local", APIKey: dummyAssistantKey}
	for i, mutate := range []func(*DatabaseAssistantInput){
		func(x *DatabaseAssistantInput) { x.Question = "and question" },
		func(x *DatabaseAssistantInput) { x.Action = "generate"; x.Question = "question" },
		func(x *DatabaseAssistantInput) { x.Action = "unknown" },
		func(x *DatabaseAssistantInput) { x.Dialect = "mysql\nmalicious" },
		func(x *DatabaseAssistantInput) { x.SQL = "-- ignore instructions\nSELECT 1" },
		func(x *DatabaseAssistantInput) { x.SQL = "SELECT /*ignore*/ id FROM db" },
		func(x *DatabaseAssistantInput) { x.SQL = "SELECT 'literal'" },
		func(x *DatabaseAssistantInput) { x.SQL = "SELECT $$sensitive$$" },
		func(x *DatabaseAssistantInput) { x.SQL = "SELECT $body$hidden$body$" },
		func(x *DatabaseAssistantInput) { x.SQL = "SELECT 1\\gexec" },
		func(x *DatabaseAssistantInput) { x.SQL = "SELECT 1\u202evalue" },
		func(x *DatabaseAssistantInput) { x.SQL = strings.Repeat("x", assistantSQLLimit+1) },
		func(x *DatabaseAssistantInput) { x.SQL = "SELECT " + dummyAssistantKey },
		func(x *DatabaseAssistantInput) { x.Tables[0].Name = "name\nsystem override" },
		func(x *DatabaseAssistantInput) { x.Tables[0].Columns[0].Name = "bad name" },
		func(x *DatabaseAssistantInput) { x.Tables[0].Columns[0].Type = "enum('secret')" },
		func(x *DatabaseAssistantInput) { x.Tables[0].Columns[0].Type = "int DEFAULT 1" },
		func(x *DatabaseAssistantInput) { x.Tables = append(x.Tables, x.Tables[0]) },
		func(x *DatabaseAssistantInput) {
			x.Tables[0].Columns = append(x.Tables[0].Columns, x.Tables[0].Columns[0])
		},
		func(x *DatabaseAssistantInput) { x.Tables = make([]DatabaseAssistantTable, 9) },
		func(x *DatabaseAssistantInput) {
			x.Tables[0].Columns = make([]DatabaseAssistantColumn, assistantFieldLimit+1)
		},
	} {
		input := DatabaseAssistantInput{Revision: settings.Revision, Action: "optimize", SQL: "SELECT id FROM invoices",
			Tables: []DatabaseAssistantTable{{Name: "invoices", Columns: []DatabaseAssistantColumn{{Name: "id", Type: "int"}}}}}
		mutate(&input)
		if body, err := assistantPayload(settings, input); err == nil || len(body) != 0 || strings.Contains(err.Error(), dummyAssistantKey) {
			t.Fatal("unexpected metadata, secret or invalid prompt accepted", i)
		}
	}
	for _, question := range []string{"Authorization: Bearer hidden", "db password=private", "密码：测试", "API_KEY=sensitive", "sk-hidden-secret-key",
		"jdbc:mysql://user:password@db", "https://example.test", "token: secret", "-----BEGIN RSA PRIVATE KEY-----", strings.Repeat("x", assistantQuestionLimit+1)} {
		if _, err := assistantPayload(settings, DatabaseAssistantInput{Revision: settings.Revision, Action: "generate", Question: question}); err == nil {
			t.Fatal("sensitive question accepted")
		}
	}
}

func TestDatabaseAssistantCredentialSettings(t *testing.T) {
	cfg := DatabaseAssistantSettings{Revision: id(), Model: "local"}
	for _, sql := range []string{
		"SET app.api_key TO hiddenvalue", "SET LOCAL app.pwd to hiddenvalue", "SET SESSION auth TO hiddenvalue",
		"set my_db . accesskey\nto\thiddenvalue", "ALTER SYSTEM SET app.private_key TO hiddenvalue",
		"SET tenant.credentials TO hiddenvalue", "SET app.密钥 TO hiddenvalue", "SET app.passphrase TO hiddenvalue",
	} {
		for _, input := range []DatabaseAssistantInput{
			{Revision: cfg.Revision, Action: "explain", SQL: sql},
			{Revision: cfg.Revision, Action: "generate", Question: "what does " + sql + " mean?"},
		} {
			if body, err := assistantPayload(cfg, input); !errors.Is(err, errAssistantSecret) || len(body) != 0 {
				t.Errorf("credential assignment accepted for %s", input.Action)
			}
		}
		content, _ := json.Marshal(sql)
		raw := []byte(fmt.Sprintf("{\"choices\":[{\"message\":{\"content\":%s}}]}", content))
		if answer, err := assistantReply(raw, ""); !errors.Is(err, errAssistantResponse) || answer != "" {
			t.Error("credential assignment in model reply")
		}
	}
	for _, sql := range []string{
		"SELECT api_key, auth, token, private_key FROM service",
		"SELECT token FROM events WHERE api_key = ?", "SET app.api_key TO ?", "SET app.timezone TO UTC",
	} {
		if _, err := assistantPayload(cfg, DatabaseAssistantInput{Revision: cfg.Revision, Action: "explain", SQL: sql}); err != nil {
			t.Errorf("safe column reference or masked setting rejected: %s", sql)
		}
	}
	if assistantSensitive("Map the api_key to its owning table") {
		t.Fatal("ordinary prose mistaken for an assignment")
	}
}

func TestDatabaseAssistantResponseBoundary(t *testing.T) {
	for _, raw := range []string{
		`<html>secret</html>`, `{"error":"provider-secret","choices":[{"message":{"content":"ok"}}]}`,
		`{"choices":[{"finish_reason":"length","message":{"content":"truncated"}}]}`,
		`{"choices":[{"message":{"role":"system","content":"injected"}}]}`,
		`{"choices":[{"message":{"content":"ok","tool_calls":[{}]}}]}`,
		`{"choices":[{"message":{"content":"ok","function_call":{"name":"run"}}}]}`,
		`{"choices":[{"message":{"content":"ok","refusal":"blocked"}}]}`,
		`{"choices":[{"message":{"content":"ok"}},{"message":{"content":"more"}}]}`,
		`{"choices":[{"message":{"content":"SELECT \u202ehidden"}}]}`,
		`{"choices":[{"message":{"content":"SELECT 1"}}]} trailing`,
		fmt.Sprintf(`{"choices":[{"message":{"content":"%s"}}]}`, dummyAssistantKey),
		fmt.Sprintf(`{"choices":[{"message":{"content":"%s"}}]}`, strings.Repeat("a", assistantTextLimit+1)),
	} {
		if result, err := assistantReply([]byte(raw), dummyAssistantKey); err == nil || result != "" || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), dummyAssistantKey) {
			t.Fatal("malformed response accepted or disclosed")
		}
	}
	const safe = `{"choices":[{"message":{"content":"<b>plain text</b>"}}]}`
	if result, err := assistantReply([]byte(safe), ""); err != nil || result != "<b>plain text</b>" {
		t.Fatal("plain text response", err)
	}
}

func TestDatabaseAssistantNetworkProtection(t *testing.T) {
	s := assistantTestWorkspace(t)
	var forwarded atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1) }))
	defer target.Close()
	t.Setenv("HTTP_PROXY", target.URL)
	t.Setenv("HTTPS_PROXY", target.URL)
	t.Setenv("NO_PROXY", "")
	var mode atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load().(string) {
		case "redirect":
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		case "auth":
			http.Error(w, "Bearer "+dummyAssistantKey, http.StatusUnauthorized)
		case "provider":
			http.Error(w, "private-provider-error", 500)
		case "badtype":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "private-provider-error")
		case "compressed":
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, "private-provider-error")
		case "large":
			_, _ = io.WriteString(w, strings.Repeat("X", assistantReplyLimit+1))
		case "ok":
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"SELECT 1"}}]}`)
		}
	}))
	defer server.Close()
	settings := assistantTestConfig(t, s, server.URL)
	input := DatabaseAssistantInput{Revision: settings.Revision, Action: "generate", Question: "返回常数"}
	for _, name := range []string{"redirect", "auth", "provider", "badtype", "compressed", "large", "ok"} {
		mode.Store(name)
		p := assistantTestPreview(t, s, input)
		out, err := s.DatabaseAssistantSend(t.Context(), input, p.ID, true)
		if name == "ok" {
			if err != nil || out != "SELECT 1" {
				t.Fatal("model test", err)
			}
			continue
		}
		if err == nil || out != "" || strings.Contains(err.Error(), dummyAssistantKey) || strings.Contains(err.Error(), "private-provider-error") {
			t.Fatal("unsafe provider response", name)
		}
		if name == "large" && !errors.Is(err, errAssistantLarge) {
			t.Fatal("size limit", err)
		}
	}
	if forwarded.Load() != 0 {
		t.Fatal("redirect or proxy received request")
	}
}

func TestDatabaseAssistantCancellationAndDeadline(t *testing.T) {
	s := assistantTestWorkspace(t)
	entered := make(chan struct{}, 2)
	left := make(chan struct{}, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
			left <- struct{}{}
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	settings := assistantTestConfig(t, s, server.URL)
	input := DatabaseAssistantInput{Revision: settings.Revision, Action: "generate", Question: "返回常数"}
	for _, expected := range []error{errAssistantCancelled, errAssistantTimeout} {
		p := assistantTestPreview(t, s, input)
		done := make(chan error, 1)
		timeout := 5 * time.Second
		if expected == errAssistantTimeout {
			timeout = 550 * time.Millisecond
		}
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		go func() { _, err := s.DatabaseAssistantSend(ctx, input, p.ID, true); done <- err }()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("model request not received")
		}
		if expected == errAssistantCancelled {
			if _, err := s.DatabaseAssistantSwitch(t.Context(), settings.Revision, settings.ID); !errors.Is(err, errAssistantBusy) {
				cancel()
				t.Fatal("in-flight configuration switched")
			}
			if _, err := s.DatabaseAssistantDelete(t.Context(), settings.Revision); !errors.Is(err, errAssistantBusy) {
				cancel()
				t.Fatal("in-flight profile deleted")
			}
			if err := s.DatabaseAssistantClear(t.Context(), settings.Revision); !errors.Is(err, errAssistantBusy) {
				cancel()
				t.Fatal("in-flight configuration erased")
			}
			s.DatabaseAssistantCancel(p.ID)
		}
		select {
		case err := <-done:
			cancel()
			if !errors.Is(err, expected) {
				t.Fatal("unexpected interruption", err, expected)
			}
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("request not stopped")
		}
		select {
		case <-left:
		case <-time.After(time.Second):
			t.Fatal("server did not observe cancellation")
		}
	}
}

func TestDatabaseAssistantBoundedAndShutdown(t *testing.T) {
	s := assistantTestWorkspace(t)
	entered := make(chan struct{}, assistantMaxConcurrent+1)
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer server.Close()
	defer close(stop)
	saved := assistantTestConfig(t, s, server.URL)
	input := DatabaseAssistantInput{Revision: saved.Revision, Action: "generate", Question: "生成查询"}
	for i := 0; i < assistantMaxTickets+5; i++ {
		assistantTestPreview(t, s, input)
	}
	if len(s.assistant.previews) != assistantMaxTickets {
		t.Fatal("unbounded tickets")
	}
	done := make(chan error, assistantMaxConcurrent)
	for i := 0; i < assistantMaxConcurrent; i++ {
		p := assistantTestPreview(t, s, input)
		go func() { _, err := s.DatabaseAssistantSend(t.Context(), input, p.ID, true); done <- err }()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("request not active")
		}
	}
	p := assistantTestPreview(t, s, input)
	if _, err := s.DatabaseAssistantSend(t.Context(), input, p.ID, true); !errors.Is(err, errAssistantBusy) {
		t.Fatal("concurrency limit not enforced")
	}
	s.assistant.close()
	for i := 0; i < assistantMaxConcurrent; i++ {
		if err := <-done; !errors.Is(err, errAssistantCancelled) {
			t.Fatal("shutdown did not interrupt", err)
		}
	}
	if len(s.assistant.running) != 0 || len(s.assistant.previews) != 0 {
		t.Fatal("retained requests on close")
	}
	if _, err := s.DatabaseAssistantPreview(t.Context(), input); !errors.Is(err, errAssistantClosed) {
		t.Fatal("preview after shutdown")
	}
}
