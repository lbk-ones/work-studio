package studio

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"

	"github.com/coder/websocket"
)

// Use only a loopback test peer. A failed open is allowed to carry an
// invalid SessionID in its error response, but it cannot own that session.
func TestDatabasePipelineFailedOpenIsolation(t *testing.T) {
	f := newCheckFixture(t)
	s := f.s
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	peers := make(chan *websocket.Conn, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		peers <- peer
	}))
	defer server.Close()
	ws, _, err := websocket.Dial(ctx, server.URL, &websocket.DialOptions{HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	peer := <-peers
	defer peer.CloseNow()
	node := AgentNode{ID: p.ID(), Name: "Test", Address: server.URL, Management: agentDisabled}
	if err := writeAgentNode(s.db, node); err != nil {
		t.Fatal(err)
	}
	f.profile.AgentID = node.ID
	if _, err := s.DatabaseSave(ctx, DatabaseSettings{Profile: f.profile, ClearPassword: true}); err != nil {
		t.Fatal(err)
	}
	items, err := s.DatabaseEnvironments(ctx, f.project.ID)
	if err != nil || len(items) != 1 {
		t.Fatal("environment", err)
	}
	f.env = items[0]
	step := f.authorized(t).Steps[0]
	spec, err := checkPlanRequirements(step.Settings)
	if err != nil {
		t.Fatal(err)
	}
	client := agentwire.NewClient(server.URL, node.ID, "", nil, tls.Certificate{})
	defer client.Close()
	editor := p.ID()
	link := &agentSession{ctx: ctx, conn: ws, ready: true, client: client, dbPolicy: &p.DatabasePolicy{Enabled: true}, dbBinding: databaseBinding(node),
		databases: map[string]*databaseHandle{editor: {active: make(map[string]*databasePending)}}}
	link.last.Store(time.Now().Unix())
	g := s.agents
	g.mu.Lock()
	g.sessions[node.ID] = link
	g.mu.Unlock()
	defer func() { g.mu.Lock(); delete(g.sessions, node.ID); g.mu.Unlock() }()
	done := make(chan error, 1)
	go func() { done <- s.runDatabaseCheck(ctx, spec, step.Settings, f.pipe, &DatabaseCheckResult{}) }()
	msg, err := agentwire.Read(ctx, peer)
	req, decodeErr := p.Decode[agentwire.DatabaseRequest](msg)
	if err != nil || decodeErr != nil || msg.Type != p.DatabaseCall || req.Operation != "open" || req.SessionID == editor || req.Endpoint == nil || !req.Endpoint.ReadOnly {
		t.Fatal("expected independent read-only open", err, decodeErr)
	}
	response, err := p.Message(p.DatabaseReply, msg.CorrelationID, agentwire.DatabaseResult{Response: p.DBResponse{SessionID: editor, Error: "test failure"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.databaseEvent(link, response); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if !errors.Is(err, errCheckQuery) {
			t.Fatal("failed check", err)
		}
	case <-ctx.Done():
		t.Fatal("failed open did not finish")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(link.databases) != 1 || link.databases[editor] == nil || link.databases[editor].closing || len(link.dbPending) != 0 {
		t.Fatal("failed Agent reply affected another session")
	}
}
