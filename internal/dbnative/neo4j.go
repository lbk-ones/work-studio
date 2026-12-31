package dbnative

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

const (
	graphMedia     = "application/vnd.neo4j.query"
	graphBodyLimit = 1536 << 10
	graphTimeLimit = 7
)

var (
	graphDatabase    = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$")
	graphTransaction = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
	graphPosition    = regexp.MustCompile(`\(line ([0-9]{1,6}), column ([0-9]{1,6})`)
	errGraphFormat   = errors.New("Neo4j Query API 返回格式异常，请核对版本和数据库")
	errGraphArgs     = errors.New("不支持的图查询参数")
	errGraphTooLarge = errors.New("图结果超过上限，请缩小匹配范围、列数或每页条数")
)

type neo4j struct {
	transport                *middlewareHTTP
	database, user, password string
}

func newNeo4j(addr string, e agentwire.DatabaseEndpoint, cfg *tls.Config) (adapter, error) {
	name := e.Database
	if name == "" {
		name = "neo4j"
	}
	if !graphDatabase.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") {
		return nil, errors.New("请输入有效的 Neo4j 数据库名")
	}
	if (e.User == "") != (e.Password == "") || strings.Contains(e.User, ":") || !middlewareText(e.User, 256) || !middlewareText(e.Password, 8192) {
		return nil, errors.New("Neo4j 用户名和密码需同时填写，或同时留空")
	}
	t, err := newMiddlewareHTTP(addr, cfg)
	if err != nil {
		return nil, errGraphArgs
	}
	return &neo4j{t, name, e.User, e.Password}, nil
}

func (g *neo4j) close() { g.transport.close() }

type graphResult struct {
	Data struct {
		Fields []string            `json:"fields"`
		Values [][]json.RawMessage `json:"values"`
	} `json:"data"`
	Counters struct {
		ContainsUpdates       bool `json:"containsUpdates"`
		ContainsSystemUpdates bool `json:"containsSystemUpdates"`
	} `json:"counters"`
	Errors      []struct{ Code, Message string } `json:"errors"`
	Transaction struct {
		ID string `json:"id"`
	} `json:"transaction"`
}

func (g *neo4j) send(ctx context.Context, method, tx string, payload any) (graphResult, error) {
	var out graphResult
	url := g.transport.base + "/db/" + g.database + "/query/v2/tx"
	if tx != "" {
		if !graphTransaction.MatchString(tx) {
			return out, errGraphFormat
		}
		url += "/" + tx
	}
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return out, errGraphArgs
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return out, errGraphArgs
	}
	if g.user != "" {
		req.SetBasicAuth(g.user, g.password)
	}
	req.Header.Set("Accept", graphMedia)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.transport.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, errors.New("Neo4j 请求失败，请检查 HTTP 端口、TLS、证书和服务状态")
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	switch {
	case code == 401 || code == 403:
		return out, errors.New("Neo4j 拒绝访问，请核对身份和读取权限")
	case code >= 300 && code < 400:
		return out, errors.New("Neo4j 要求重定向，请直接连接目标服务")
	case method == http.MethodDelete && (code == 404 || code >= 200 && code < 300):
		// A failed statement can already have rolled back the transaction.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return out, nil
	case code == 404:
		return out, errors.New("找不到数据库、只读事务或 Query API v2，请检查 Neo4j 版本和库名")
	case resp.ContentLength > graphBodyLimit:
		return out, errGraphTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, graphBodyLimit+1))
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if err != nil {
		return out, errors.New("Neo4j 读取响应中断")
	}
	if len(data) > graphBodyLimit {
		return out, errGraphTooLarge
	}
	if !boundedHTTPJSON(data, 48, 120000) {
		return out, errGraphTooLarge
	}
	if json.Unmarshal(data, &out) != nil {
		return out, errGraphFormat
	}
	// The server message can echo the entire query and credentials. Only
	// expose positions and a small set of stable error categories.
	if len(out.Errors) > 0 {
		problem := out.Errors[0]
		if strings.HasSuffix(problem.Code, ".SyntaxError") {
			if parts := graphPosition.FindStringSubmatch(problem.Message); len(parts) > 0 {
				return out, fmt.Errorf("Cypher 语法错误，定位到第 %s 行第 %s 列", parts[1], parts[2])
			}
			return out, errors.New("Cypher 语法错误")
		}
		if strings.Contains(problem.Code, "TimedOut") {
			return out, errors.New("图查询超时，请缩小匹配范围")
		}
		return out, errors.New("Neo4j 未能执行只读查询，请核对数据类型、语句、版本及读取权限")
	}
	if code < 200 || code >= 300 {
		return out, fmt.Errorf("Neo4j 请求失败，HTTP %d", code)
	}
	return out, nil
}

// Open the explicit transaction first. The ID is available for rollback
// even if the next response is cancelled, malformed or too large. There is
// no commit path. The cursor is a fresh, bounded query on each page.
func (g *neo4j) execute(ctx context.Context, statement string, params map[string]any) (res graphResult, err error) {
	opened, err := g.send(ctx, http.MethodPost, "", map[string]any{"accessMode": "READ", "maxExecutionTime": graphTimeLimit})
	if err != nil {
		return res, err
	}
	id := opened.Transaction.ID
	if !graphTransaction.MatchString(id) {
		return res, errGraphFormat
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if _, rollbackErr := g.send(clean, http.MethodDelete, id, nil); rollbackErr != nil && err == nil {
			err = errors.New("无法确认图查询的只读事务已释放，请检查服务状态")
		}
		// Rollback can create a fresh connection after a cancelled query
		// closed its socket. Do not keep it alive past the parent call.
		if ctx.Err() != nil {
			g.transport.close()
		}
	}()
	payload := map[string]any{"statement": statement, "includeCounters": true}
	if len(params) > 0 {
		payload["parameters"] = params
	}
	res, err = g.send(ctx, http.MethodPost, id, payload)
	if err != nil {
		return res, err
	}
	if res.Transaction.ID != id || res.Counters.ContainsSystemUpdates || res.Counters.ContainsUpdates || len(res.Data.Fields) == 0 {
		return res, errGraphFormat
	}
	return res, nil
}

func graphString(v json.RawMessage) string {
	var obj struct {
		Type string `json:"$type"`
		Text string `json:"_value"`
	}
	if json.Unmarshal(v, &obj) != nil || obj.Type != "String" {
		return ""
	}
	return obj.Text
}
func (g *neo4j) open(ctx context.Context) (p.DBResponse, error) {
	r, err := g.execute(ctx, "CALL dbms.components() YIELD name, versions, edition RETURN name, versions[0] AS version, edition LIMIT 1", nil)
	if err != nil {
		return p.DBResponse{}, err
	}
	if len(r.Data.Values) != 1 || len(r.Data.Values[0]) != 3 {
		return p.DBResponse{}, errGraphFormat
	}
	row := r.Data.Values[0]
	version, edition := graphString(row[1]), graphString(row[2])
	if !strings.HasPrefix(graphString(row[0]), "Neo4j") || version == "" || !middlewareText(version, 128) || !middlewareText(edition, 64) {
		return p.DBResponse{}, errGraphFormat
	}
	return information("Neo4j", strings.TrimSpace(version+" "+edition), g.database, "LABEL", "RELATIONSHIP TYPE"), nil
}

func (g *neo4j) run(ctx context.Context, q p.DBRequest, _ bool) (p.DBResponse, error) {
	if q.Action == "validate" {
		if _, err := middlewareQuery(q); err != nil {
			return p.DBResponse{}, errGraphArgs
		}
		_, err := g.execute(ctx, "RETURN 1 AS ok", nil)
		return p.DBResponse{}, err
	}
	if q.Action != "nativeRead" || q.Catalog != "" || q.Schema != "" || q.Cursor != "" || q.ObjectType != "" ||
		q.OwnerTable != "" || q.SpecificName != "" || q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 10000 ||
		q.ExpectTransaction || q.ExplainJSON || len(q.Batch)+len(q.ParamTypes)+len(q.Edits) != 0 ||
		!middlewareText(q.Table, 512) || !middlewareText(q.Search, 256) {
		return p.DBResponse{}, errGraphArgs
	}
	args := map[string]any{}
	var stmt string
	limit, more := q.Limit, true
	if q.SQL != "cypher" && len(q.Params) != 0 || q.SQL != "nodes" && q.SQL != "edges" && q.SQL != "neighbors" && q.Table != "" ||
		q.SQL != "labels" && q.SQL != "relationships" && q.Search != "" {
		return p.DBResponse{}, errGraphArgs
	}
	switch q.SQL {
	case "labels", "relationships":
		field, proc := "label", "db.labels"
		if q.SQL == "relationships" {
			field, proc = "relationshipType", "db.relationshipTypes"
		}
		stmt = "CALL " + proc + "() YIELD " + field
		if q.Search != "" {
			stmt += " WHERE toLower(" + field + ") CONTAINS toLower($needle)"
			args["needle"] = q.Search
		}
		stmt += " RETURN " + field + " AS name ORDER BY name"
	case "indexes":
		stmt = "SHOW INDEXES YIELD name, type, state, entityType, labelsOrTypes, properties RETURN name,type,state,entityType,labelsOrTypes,properties ORDER BY name"
	case "constraints":
		stmt = "SHOW CONSTRAINTS YIELD name, type, entityType, labelsOrTypes, properties RETURN name,type,entityType,labelsOrTypes,properties ORDER BY name"
	case "nodes":
		stmt = "MATCH (n)"
		if q.Table != "" {
			stmt += " WHERE $chosen IN labels(n)"
			args["chosen"] = q.Table
		}
		stmt += " RETURN n"
	case "edges":
		stmt = "MATCH (a)-[r]->(b)"
		if q.Table != "" {
			stmt += " WHERE type(r)=$chosen"
			args["chosen"] = q.Table
		}
		stmt += " RETURN a, r, b"
	case "neighbors":
		if q.Table == "" {
			return p.DBResponse{}, errGraphArgs
		}
		stmt = "MATCH (a)-[r]-(b) WHERE elementId(a)=$chosen RETURN a, r, b"
		args["chosen"] = q.Table
	case "cypher":
		if len(q.Params) != 1 || q.Params[0] == nil {
			return p.DBResponse{}, errGraphArgs
		}
		text, cap, err := readCypher(*q.Params[0])
		if err != nil {
			return p.DBResponse{}, err
		}
		stmt = text
		if cap > 0 && cap-q.Offset <= limit {
			limit = cap - q.Offset
			more = false
			if limit <= 0 {
				return p.DBResponse{}, errGraphArgs
			}
		}
	default:
		return p.DBResponse{}, errGraphArgs
	}
	fetch := limit
	if more {
		fetch++
	}
	// Only validated page numbers are added to the query text. Label names,
	// relationship names and node identifiers always remain parameters.
	stmt += "\nSKIP " + strconv.Itoa(q.Offset) + " LIMIT " + strconv.Itoa(fetch)
	result, err := g.execute(ctx, stmt, args)
	if err != nil {
		return p.DBResponse{}, err
	}
	if len(result.Data.Fields) > 128 || len(result.Data.Values) > fetch {
		return p.DBResponse{}, errGraphTooLarge
	}
	out := p.DBResponse{Affected: -1, More: more && len(result.Data.Values) > limit}
	for _, field := range result.Data.Fields {
		if !middlewareText(field, 1024) {
			return p.DBResponse{}, errGraphFormat
		}
		out.Columns = append(out.Columns, p.DBColumn{Name: field, Type: "NEO4J", Nullable: true, JDBCType: 1111})
	}
	size := 0
	for _, row := range result.Data.Values[:min(len(result.Data.Values), limit)] {
		if len(row) != len(out.Columns) {
			return p.DBResponse{}, errGraphFormat
		}
		cells := make([]*string, len(row))
		for i, item := range row {
			if len(item) == 0 || item[0] != '{' {
				return p.DBResponse{}, errGraphFormat
			}
			size += len(item)
			if size > graphBodyLimit {
				return p.DBResponse{}, errGraphTooLarge
			}
			cells[i] = cell(string(item))
		}
		out.Rows = append(out.Rows, cells)
	}
	return out, nil
}
