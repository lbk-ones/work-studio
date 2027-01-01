package desktop

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"work-studio/internal/studio"
	p "work-studio/pkg/agentprotocol"
)

// Exercise the desktop entry points with the actual vault, settings DB and
// loopback transport. No database connection, model or provider key is used.
func TestDatabaseAssistantDesktop(t *testing.T) {
	ctx := t.Context()
	core, err := studio.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer core.Close()
	svc := New(core, nil, nil, false, nil)
	var requests atomic.Int32
	posted := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" || r.Method != http.MethodPost || r.URL.Path != "/local/v1/chat/completions" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		posted <- string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"只读查询，按地区汇总。"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	cfg, err := svc.DatabaseAssistantSave(ctx, studio.DatabaseAssistantSettings{Endpoint: server.URL + "/local/v1/chat/completions", Model: "mock-local", Timeout: 8})
	if err != nil || cfg.HasKey {
		t.Fatal("unauthenticated local model", err)
	}
	var in studio.DatabaseAssistantInput
	// Extra fields are ignored by the DTO and cannot reach the model.
	if err = json.Unmarshal([]byte(`{"action":"explain","sql":"SELECT region, COUNT(*) FROM invoices GROUP BY region",
        "profile":{"user":"do-not-forward"},"history":["do-not-forward"],"rows":[["do-not-forward"]],
        "tables":[{"name":"invoices","comment":"do-not-forward","columns":[{"name":"region","default":"do-not-forward"}]}]}`), &in); err != nil {
		t.Fatal(err)
	}
	in.Revision = cfg.Revision
	first, err := svc.DatabaseAssistantPreview(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	svc.DatabaseAssistantCancel(first.ID)
	if _, err = svc.DatabaseAssistantSend(ctx, in, first.ID, true); err == nil {
		t.Fatal("cancelled approval accepted")
	}
	preview, err := svc.DatabaseAssistantPreview(ctx, in)
	if err != nil || strings.Contains(preview.Payload, "do-not-forward") || requests.Load() != 0 {
		t.Fatal("preview disclosure", err)
	}
	result, err := svc.DatabaseAssistantSend(ctx, in, preview.ID, true)
	if err != nil || result != "只读查询，按地区汇总。" || requests.Load() != 1 {
		t.Fatal("desktop completion", err)
	}
	if sent := <-posted; sent != preview.Payload {
		t.Fatal("outbound content differs from preview")
	}
	profile, err := svc.DatabaseSave(ctx, studio.DatabaseSettings{Profile: studio.DatabaseProfile{
		AgentID: "local", Engine: "postgresql", DriverID: "postgresql@42.7.15", Name: p.ID(), Host: "localhost", Port: 5432, User: "local",
	}})
	if err != nil {
		t.Fatal(err)
	}
	scope := studio.DatabaseAssistantScope{ProfileID: profile.ID, Engine: "postgresql", Schema: "do-not-forward", Revision: cfg.Revision}
	chat, err := svc.DatabaseAssistantChat(ctx, studio.DatabaseAssistantChatRequest{RequestID: p.ID(), Scope: scope, Input: in})
	if err != nil || !chat.Saved || chat.Turn.ContextTurns != 0 || requests.Load() != 2 {
		t.Fatal("single-step chat", err)
	}
	if sent := <-posted; strings.Contains(sent, "do-not-forward") || strings.Contains(sent, profile.ID) {
		t.Fatal("leaked local fields in chat")
	}
	history, err := svc.DatabaseAssistantThreads(ctx, scope)
	if err != nil || len(history) != 1 || history[0].ID != chat.ThreadID {
		t.Fatal("list conversations", err)
	}
	thread, err := svc.DatabaseAssistantOpenThread(ctx, scope, chat.ThreadID)
	if err != nil || len(thread.Turns) != 1 || thread.Turns[0].Answer != result {
		t.Fatal("read conversation", err)
	}
	if err = svc.DatabaseAssistantDeleteThread(ctx, scope, thread.ID, thread.Version); err != nil || requests.Load() != 2 {
		t.Fatal("history operations must stay local", err)
	}
	if err = svc.DatabaseAssistantClear(ctx, cfg.Revision); err != nil {
		t.Fatal(err)
	}
	after, err := svc.DatabaseAssistantConfig(ctx)
	if err != nil || after.Revision != "" || after.Endpoint != "" || after.Model != "" {
		t.Fatal("clear model settings", err)
	}
}
