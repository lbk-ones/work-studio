package dbnative

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func TestRabbitMQManagementReadOnly(t *testing.T) {
	var requests atomic.Int32
	const secret = "mock-password"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		user, password, ok := r.BasicAuth()
		if !ok || user != "monitor" || password != secret || r.Method != http.MethodGet || strings.Contains(r.URL.String(), secret) {
			t.Error("expected only authenticated management reads")
		}
		q := r.URL.Query()
		if q.Get("columns") == "" || strings.Contains(q.Get("columns"), "arguments") {
			t.Error("missing selected fields")
		}
		switch r.URL.EscapedPath() {
		case "/api/overview":
			fmt.Fprint(w, `{"rabbitmq_version":"4.2.9","cluster_name":"cluster","queue_totals":{"messages":666}}`)
		case "/api/vhosts/%2F":
			fmt.Fprint(w, `{"name":"/","messages":11,"messages_unacknowledged":2,"messages_ready":9,"message_stats":{"publish_details":{"rate":2.5}},"description":"private-value"}`)
		case "/api/queues/%2F":
			if q.Get("name") != "q?+" || q.Get("use_regex") != "false" || q.Get("page") != "1" || q.Get("page_size") != "1" || q.Get("pagination") != "true" {
				t.Error("missing server-side paging or name filter")
			}
			fmt.Fprint(w, `{"page":1,"total_count":20,"filtered_count":1,"items":[{"name":"q?+","vhost":"/","durable":false,"messages":5,"messages_ready":4,"messages_unacknowledged":1,"type":"classic","arguments":{"password":"private-value"}}]}`)
		case "/api/queues/%2F/team%2Fmy%20q%3F%23":
			fmt.Fprint(w, `{"name":"team/my q?#","vhost":"/","messages":10,"consumer_details":[{"arguments":{"secret":"private-value"}}],"memory":512,"message_bytes":700,"payload":"private-value"}`)
		case "/api/exchanges/%2F":
			fmt.Fprint(w, `{"page":1,"total_count":10,"filtered_count":10,"items":[{"name":"","vhost":"/","type":"direct","internal":false,"arguments":{"token":"private-value"}}]}`)
		case "/api/nodes":
			fmt.Fprint(w, `[{"name":"rabbit@node1","running":true},{"name":"rabbit@node2","running":false,"mem_alarm":true,"applications":[{"password":"private-value"}]}]`)
		default:
			t.Errorf("unexpected route %s", r.URL.EscapedPath())
		}
	}))
	defer srv.Close()
	a, err := newRabbitMQ(srv.Listener.Addr().String(), agentwire.DatabaseEndpoint{User: "monitor", Password: secret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	info, err := a.open(t.Context())
	if err != nil || !info.ReadOnly || info.Product != "RabbitMQ" || info.Catalog != "/" {
		t.Fatalf("open: %v", err)
	}
	if _, err = a.run(t.Context(), p.DBRequest{Action: "validate"}, true); err != nil {
		t.Fatal(err)
	}
	read := func(q p.DBRequest) p.DBResponse {
		t.Helper()
		q.Action = "nativeRead"
		res, err := a.run(t.Context(), q, false)
		if err != nil || len(res.Rows) != 1 || res.Cursor != "" {
			t.Fatalf("%s: %v", q.SQL, err)
		}
		encoded, _ := json.Marshal(res)
		if strings.Contains(string(encoded), "private-value") || strings.Contains(string(encoded), secret) {
			t.Fatal("sensitive data in response")
		}
		return res
	}
	summary := read(p.DBRequest{SQL: "summary"})
	if *summary.Rows[0][1] != "11" || *summary.Rows[0][4] != "2.5" {
		t.Fatal("summary scope or rate")
	}
	queues := read(p.DBRequest{SQL: "queues", Limit: 1, Search: "q?+"})
	if queues.More || *queues.Rows[0][3] != "5" || *queues.Rows[0][5] != "1" {
		t.Fatal("queue counters or filtering")
	}
	queue := read(p.DBRequest{SQL: "queue", Table: "team/my q?#"})
	if *queue.Rows[0][12] != "512" || *queue.Rows[0][13] != "700" {
		t.Fatal("detail counters")
	}
	exchanges := read(p.DBRequest{SQL: "exchanges", Limit: 1})
	if !exchanges.More || *exchanges.Rows[0][0] != "（默认交换器）" {
		t.Fatal("default exchange")
	}
	nodes := read(p.DBRequest{SQL: "nodes", Search: "NODE2"})
	if *nodes.Rows[0][1] != "false" || *nodes.Rows[0][5] != "true" || nodes.Message == "" {
		t.Fatal("node filter")
	}
	before := requests.Load()
	for _, bad := range []p.DBRequest{
		{Action: "query", SQL: "summary"}, {Action: "nativeRead", SQL: "queue"}, {Action: "nativeRead", SQL: "queue", Table: "../admin"},
		{Action: "nativeRead", SQL: "queue", Table: "x\\y"}, {Action: "nativeRead", SQL: "queues", Table: "unwanted"},
		{Action: "nativeRead", SQL: "/api/queues/%2F/q/get"}, {Action: "nativeRead", SQL: "nodes", Schema: "unexpected"},
		{Action: "nativeRead", SQL: "queue", Table: "name", Search: "q"}, {Action: "nativeRead", SQL: "messages"},
	} {
		if _, err := a.run(t.Context(), bad, false); err == nil {
			t.Fatal("invalid command accepted")
		}
	}
	if before != requests.Load() {
		t.Fatal("network request for an invalid command")
	}
}

func TestRabbitMQVhostMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/overview" {
			fmt.Fprint(w, `{"rabbitmq_version":"4.2.9"}`)
			return
		}
		if r.URL.EscapedPath() != "/api/vhosts/team%2Fa" {
			t.Error("bad vhost escaping")
		}
		fmt.Fprint(w, `{"name":"team/b"}`)
	}))
	defer srv.Close()
	endpoint := agentwire.DatabaseEndpoint{User: "monitor", Password: "secret", Database: "team/a"}
	a, err := newRabbitMQ(srv.Listener.Addr().String(), endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if _, err = a.open(t.Context()); err == nil {
		t.Fatal("connected despite mismatched vhost")
	}
	endpoint.Database = "a/../b"
	if _, err = newRabbitMQ(srv.Listener.Addr().String(), endpoint, nil); err == nil {
		t.Fatal("unsafe vhost")
	}
}
