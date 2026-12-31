package dbnative

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func TestNeo4jReadSyntax(t *testing.T) {
	for _, q := range []string{
		"MATCH (a)-[r]->(b) RETURN a,r,b",
		"OPTIONAL MATCH (n:`人员`) WHERE n.`城市`='武汉' RETURN n",
		"WITH 'DROP' AS s RETURN s",
		"UNWIND [1,2] AS x RETURN sum(x)",
		"RETURN (1 + 2) * 3, count(*) + 1",
		"WITH [2] AS x RETURN (x[0] - 1) * 3",
		"MATCH (a)-->(b)-->(c) RETURN a, b, c",
		"MATCH p=(a)<-[:LINK]-(b) WHERE (a.val > 2 AND b.tag IN ['#//','cd']) RETURN nodes(p),count(*)",
		"RETURN 'MERGE ; LOAD CSV' AS text;",
	} {
		if _, n, err := readCypher(q); err != nil || n != 0 {
			t.Error(q, n, err)
		}
	}
	if s, n, err := readCypher(" MATCH (n) RETURN n LIMIT 80;  "); s != "MATCH (n) RETURN n" || n != 80 || err != nil {
		t.Fatal(s, n, err)
	}
	for _, q := range []string{"", "MATCH (n)", "RETURN 1; RETURN 2", "MATCH (n) SET n.x=2 RETURN n",
		"CREATE (n) RETURN n", "RETURN n SKIP 5", "RETURN 1 LIMIT 0", "RETURN 1 LIMIT $x", "RETURN 1 LIMIT 3+1",
		"RETURN 1 UNION RETURN 2", "RETURN 'unclosed", "RETURN `unclosed", "RETURN f(1)", "RETURN apoc.load.json('file')",
		"MATCH (n) CALL (n) { RETURN n } RETURN n", "LOAD CSV FROM 'file' AS row RETURN row",
		"MATCH (a)-[:LINK]->+(b) RETURN a,b", "MATCH (a)<-[:LINK]-*(b) RETURN a,b",
		"MATCH (a)-[:LINK]-{1,8}(b) RETURN b", "MATCH ((a)-[:LINK]->(b))+ RETURN b",
		"MATCH ((a)-->(b) WHERE a.x > 1){1,} RETURN b",
		"RETURN 1 // comment", "RETURN 1 /*comment*/", "RETURN '\\u0060'", "MATCH (a)-[*]->(b) RETURN a", "RETURN (1", "RETURN 1)", strings.Repeat("a", 25000)} {
		if _, _, err := readCypher(q); err == nil {
			t.Errorf("unexpectedly accepted %q", q[:min(60, len(q))])
		}
	}
}
func TestNeo4jValidateRejectsExtraFields(t *testing.T) {
	var called atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		w.WriteHeader(400)
	}))
	defer server.Close()
	g, err := newNeo4j(server.Listener.Addr().String(), agentwire.DatabaseEndpoint{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	for _, req := range []p.DBRequest{{SQL: "nodes"}, {Table: "Person"}, {Params: []*string{new("test")}}, {Offset: 1}} {
		req.Action = "validate"
		if _, err := g.run(t.Context(), req, true); !errors.Is(err, errGraphArgs) || called.Load() {
			t.Fatal("validation must not accept queries or their parameters")
		}
	}
}

func TestNeo4jTransactionCleanup(t *testing.T) {
	for _, scenario := range []string{"limit", "depth", "width", "denied", "error", "bad-id", "malformed", "cancel", "redirect", "ok"} {
		t.Run(scenario, func(t *testing.T) {
			var started, finished, executed atomic.Int32
			entered := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if user, pw, ok := r.BasicAuth(); !ok || user != "test" || pw != "not-in-errors" {
					t.Error("authentication missing")
				}
				if r.Header.Get("Accept") != graphMedia {
					t.Error("expected typed response")
				}
				var req struct {
					Statement, AccessMode string
					MaxExecutionTime      int
					Parameters            map[string]string
				}
				if r.Method == "POST" && json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("invalid query body")
				}
				switch r.Method + " " + r.URL.Path {
				case "POST /db/neo4j/query/v2/tx":
					started.Add(1)
					if req.AccessMode != "READ" || req.MaxExecutionTime != graphTimeLimit || req.Statement != "" {
						t.Error("transaction must open with a read bound")
					}
					if scenario == "bad-id" {
						io.WriteString(w, `{"transaction":{"id":"../../other"}}`)
						return
					}
					if scenario == "redirect" {
						http.Redirect(w, r, "/secret", 307)
						return
					}
					io.WriteString(w, `{"transaction":{"id":"tx-1"}}`)
				case "POST /db/neo4j/query/v2/tx/tx-1":
					executed.Add(1)
					if !strings.HasSuffix(req.Statement, "SKIP 50 LIMIT 51") || strings.Contains(req.Statement, "marker_") || req.Parameters["chosen"] != "marker_'!" {
						t.Error("expected parameterized lookup with extra row")
					}
					switch scenario {
					case "limit":
						io.WriteString(w, strings.Repeat("x", graphBodyLimit+1))
					case "depth", "width":
						values := strings.Repeat("[", 60) + strings.Repeat("]", 60)
						if scenario == "width" {
							values = "[" + strings.Repeat("1,", 130000) + "2]"
						}
						io.WriteString(w, `{"data":{"fields":["n"],"values":[[{"$type":"List","_value":`+values+`}]]},"transaction":{"id":"tx-1"}}`)
					case "denied":
						http.Error(w, "not-in-errors", 403)
					case "error":
						w.WriteHeader(400)
						io.WriteString(w, `{"errors":[{"code":"Neo.ClientError.Statement.SyntaxError","message":"not-in-errors query (line 1, column 17)"}]}`)
					case "cancel":
						close(entered)
						select {
						case <-r.Context().Done():
						case <-time.After(3 * time.Second):
						}
					case "malformed":
						io.WriteString(w, `{"transaction":{"id":"other"}}`)
					default:
						io.WriteString(w, `{"data":{"fields":["n"],"values":[[{"$type":"Integer","_value":"9007199254740993"}]]},"transaction":{"id":"tx-1"}}`)
					}
				case "DELETE /db/neo4j/query/v2/tx/tx-1":
					finished.Add(1)
					w.WriteHeader(204)
				default:
					t.Error("unexpected route")
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			obj, err := newNeo4j(server.Listener.Addr().String(), agentwire.DatabaseEndpoint{User: "test", Password: "not-in-errors"}, server.Client().Transport.(*http.Transport).TLSClientConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer obj.close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "cancel" {
				go func() {
					select {
					case <-entered:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			query := p.DBRequest{Action: "nativeRead", SQL: "nodes", Table: "marker_'!", Offset: 50, Limit: 50}
			invalid := query
			invalid.Action = "query"
			if _, err := obj.run(ctx, invalid, false); err == nil || started.Load() != 0 {
				t.Fatal("invalid request reached Neo4j")
			}
			res, err := obj.run(ctx, query, true)
			if scenario == "ok" {
				if err != nil || len(res.Rows) != 1 || !strings.Contains(*res.Rows[0][0], "9007199254740993") {
					t.Fatal(err)
				}
			} else if err == nil || strings.Contains(err.Error(), "not-in-errors") {
				t.Fatal("error must be sanitized")
			}
			if scenario == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("not cancelled")
			}
			if scenario == "error" && !strings.Contains(err.Error(), "17") {
				t.Fatal("position missing")
			}
			if (scenario == "limit" || scenario == "depth" || scenario == "width") && !errors.Is(err, errGraphTooLarge) {
				t.Fatal("missing explicit size error")
			}
			var want int32 = 1
			if scenario == "bad-id" || scenario == "redirect" {
				want = 0
			}
			if started.Load() != 1 || executed.Load() != want || finished.Load() != want {
				t.Fatal("unreleased transaction or unexpected request", started.Load(), executed.Load(), finished.Load())
			}
		})
	}
}
