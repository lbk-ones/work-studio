package studio

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
	p "work-studio/pkg/agentprotocol"
)

// This explicit fixture has three WorkStudio nodes and three relationships.
// Never insert, mutate or delete user data during a graph session.
func TestDatabaseGraphServer(t *testing.T) {
	cfg := databaseServerFixture(t, "")
	if cfg.Engine != "neo4j" {
		t.Skip("requires populated disposable Neo4j 5.26+")
	}
	s, node, _ := databaseTestAgent(t, agentruntime.DatabaseConfig{Enabled: true, AllowedHosts: []string{net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))}, MaxSessions: 3})
	cfg.ReadOnly = false
	for _, route := range []string{agentruntime.LocalDatabaseID, node} {
		t.Run(route, func(t *testing.T) {
			ctx := t.Context()
			profile, c := connectTestDatabase(t, s, route, cfg)
			if c.Product != "Neo4j" || !c.ReadOnly || !profile.ReadOnly || c.Catalog != "neo4j" {
				t.Fatal("expected a read-only graph session")
			}
			read := func(op, table, search, statement string, limit, offset int) p.DBResponse {
				t.Helper()
				q := p.DBRequest{Action: "nativeRead", SQL: op, Table: table, Search: search, Timeout: 12, Limit: limit, Offset: offset}
				if statement != "" {
					q.Params = []*string{&statement}
				}
				res, err := s.DatabaseRun(ctx, c.SessionID, q)
				if err != nil || res.Error != "" || !res.ReadOnly || res.Cursor != "" || res.Truncated || len(res.Rows) > limit {
					t.Fatalf("invalid %s: %v, %s", op, err, res.Error)
				}
				t.Logf("%s: %d rows in %d ms", op, len(res.Rows), res.ElapsedMS)
				return res
			}
			labels := read("labels", "", "Studio", "", 10, 0)
			if len(labels.Rows) != 1 || !strings.Contains(*labels.Rows[0][0], "WorkStudio") {
				t.Fatal("label search")
			}
			if types := read("relationships", "", "", "", 1, 0); !types.More || len(types.Rows) != 1 {
				t.Fatal("expected multiple relationship types")
			}
			read("constraints", "", "", "", 50, 0)
			if indexes := read("indexes", "", "", "", 50, 0); len(indexes.Columns) == 0 {
				t.Fatal("index metadata")
			}
			first := read("nodes", "WorkStudio", "", "", 2, 0)
			next := read("nodes", "WorkStudio", "", "", 2, 2)
			if !first.More || len(first.Rows) != 2 || next.More || len(next.Rows) != 1 {
				t.Fatal("node pagination")
			}
			var item struct {
				Type  string `json:"$type"`
				Value struct {
					ID string `json:"_element_id"`
				} `json:"_value"`
			}
			if err := json.Unmarshal([]byte(*first.Rows[0][0]), &item); err != nil || item.Type != "Node" || item.Value.ID == "" {
				t.Fatal("typed node")
			}
			neighbors := read("neighbors", item.Value.ID, "", "", 10, 0)
			if len(neighbors.Rows) != 2 || !strings.Contains(*neighbors.Rows[0][1], `"Relationship"`) {
				t.Fatal("single hop lookup")
			}
			if edges := read("edges", "LINK", "", "", 5, 0); len(edges.Rows) != 1 {
				t.Fatal("edge selection")
			}
			const query = "MATCH p=(a:WorkStudio)-[r]->(b:WorkStudio) RETURN p, a.name, 9007199254740993 AS precise ORDER BY a.name LIMIT 2;"
			result := read("cypher", "", "", query, 1, 0)
			if len(result.Rows) != 1 || !result.More || !strings.Contains(*result.Rows[0][0], `"Path"`) || !strings.Contains(*result.Rows[0][2], "9007199254740993") {
				t.Fatal("typed path, integer or page hint")
			}
			if more := read("cypher", "", "", query, 1, 1); more.More || len(more.Rows) != 1 {
				t.Fatal("query cap ignored")
			}
			denied := "MATCH (n) SET n.flag=true RETURN n"
			for _, q := range []p.DBRequest{{Action: "nativeRead", SQL: "cypher", Params: []*string{&denied}}, {Action: "query", SQL: denied}} {
				if _, err := s.DatabaseRun(ctx, c.SessionID, q); err == nil {
					t.Fatal("unexpected modification")
				}
			}
			if check := read("cypher", "", "", "MATCH (n:WorkStudio) RETURN count(n.flag)", 5, 0); !strings.Contains(*check.Rows[0][0], `"_value":"0"`) {
				t.Fatal("updated fixture")
			}
		})
	}
}
