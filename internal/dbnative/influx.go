package dbnative

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

const (
	influxColumnLimit = 4096
	influxNameLimit   = 100000
)

var (
	errInfluxSize   = errors.New("InfluxDB 返回的目录或结果过大，请缩小查询范围或减少字段")
	errInfluxFormat = errors.New("InfluxDB 响应格式不正确，请检查服务版本和查询范围")
	errInfluxQuery  = errors.New("InfluxDB 查询返回错误，请检查语句、时间范围和读取权限")
)

// Transport errors can contain the URL (including the InfluxQL text).
// Server error bodies can echo the query or the line protocol payload.
func influxRequestError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, errMiddlewareLimit) {
		return errInfluxSize
	}
	return errors.New("InfluxDB 请求失败，请检查连接、权限、请求内容及结果大小")
}

func influxNameColumn(fields []string, key string) (int, error) {
	index := -1
	for i, name := range fields {
		if name == key {
			if index >= 0 {
				return -1, errInfluxFormat
			}
			index = i
		}
	}
	if index < 0 {
		return -1, errInfluxFormat
	}
	return index, nil
}

// CSV headers and InfluxQL series metadata occur once on the wire but can
// be repeated on every output row. Keep the output bounded before packing
// wide documents into JSON or rendering every tag map as a string.
type influxProjection struct {
	docs                  []map[string]any
	fields                map[string]bool
	keyBytes, seriesBytes int
}

func (pjt *influxProjection) append(doc map[string]any, seriesBytes int) error {
	if pjt.fields == nil {
		pjt.fields = make(map[string]bool)
	}
	pjt.seriesBytes += seriesBytes
	for key := range doc {
		if len(pjt.fields) <= 128 {
			pjt.fields[key] = true
		}
		pjt.keyBytes += len(key) + 4
	}
	if pjt.seriesBytes > p.DatabasePayloadLimit || len(pjt.fields) > 128 && pjt.keyBytes > p.DatabasePayloadLimit {
		return errInfluxSize
	}
	pjt.docs = append(pjt.docs, doc)
	return nil
}

func (h *httpAdapter) openInflux(ctx context.Context) (p.DBResponse, error) {
	_, headers, err := h.request(ctx, "GET", "/ping", "", "")
	if err != nil {
		return p.DBResponse{}, influxRequestError(ctx, err)
	}
	version := strings.TrimPrefix(headers.Get("X-Influxdb-Version"), "v")
	if !strings.HasPrefix(version, "1.") && !strings.HasPrefix(version, "2.") {
		return p.DBResponse{}, errors.New("此连接支持 InfluxDB 1.x 和 2.x")
	}
	h.v2 = strings.HasPrefix(version, "2.")
	res := information("InfluxDB", version, h.database, "MEASUREMENT", "INFLUX INFO")
	res.Metadata.Globals = map[string]string{"INFLUX INFO": "server"}
	if h.v2 {
		res.Metadata.Namespaces[0].Kind = "BUCKET"
		if h.user == "" || h.password == "" {
			return res, errors.New("InfluxDB 2.x 请填写组织和 Token")
		}
		var buckets struct {
			Buckets *middlewareItems[struct{ Name string }]
		}
		if err = h.json(ctx, "GET", "/api/v2/buckets?limit=1&org="+url.QueryEscape(h.user), "", &buckets); err != nil {
			return res, influxRequestError(ctx, err)
		}
	} else {
		res.Metadata.Kinds = append(res.Metadata.Kinds, "RETENTION POLICY")
		_, err = h.influxQL(ctx, p.DBRequest{SQL: "SHOW DATABASES"}, true)
	}
	return res, err
}

func (h *httpAdapter) influx(ctx context.Context, q p.DBRequest, ro bool) (p.DBResponse, error) {
	var res p.DBResponse
	if q.Action == "objects" && q.ObjectType == "INFLUX INFO" {
		q.Catalog = ""
		if h.v2 {
			return names(q, []string{"buckets()"}), nil
		}
		return names(q, []string{"SHOW DIAGNOSTICS", "SHOW STATS"}), nil
	}
	if q.Catalog == "" {
		q.Catalog = h.database
	}
	if q.Action == "catalogs" || q.Action == "objects" {
		if h.v2 && q.Action == "catalogs" {
			return h.influxBuckets(ctx, q)
		}
		if q.Action == "catalogs" {
			q.SQL, q.Catalog = "SHOW DATABASES", ""
		} else if q.Catalog == "" {
			return res, errors.New("请先选择数据库或 Bucket")
		} else if q.ObjectType == "MEASUREMENT" {
			if h.v2 {
				bucket, _ := json.Marshal(q.Catalog)
				if strings.Contains(q.Catalog, "${") {
					return res, unsupported
				}
				q.SQL = "import \"influxdata/influxdb/schema\"\nschema.measurements(bucket: " + string(bucket) + ", start: 0)"
				return h.flux(ctx, q)
			}
			q.SQL = "SHOW MEASUREMENTS"
		} else if q.ObjectType == "RETENTION POLICY" && !h.v2 {
			q.SQL = "SHOW RETENTION POLICIES"
		} else {
			return res, unsupported
		}
		return h.influxQL(ctx, q, true)
	}
	sql := strings.TrimSpace(q.SQL)
	if strings.HasPrefix(strings.ToUpper(sql), "WRITE ") {
		if ro {
			return res, readOnlyError
		}
		if q.Catalog == "" {
			return res, errors.New("请配置写入的数据库或 Bucket")
		}
		path := "/write?db=" + url.QueryEscape(q.Catalog)
		if h.v2 {
			path = "/api/v2/write?org=" + url.QueryEscape(h.user) + "&bucket=" + url.QueryEscape(q.Catalog)
		}
		if _, _, err := h.request(ctx, "POST", path, strings.TrimSpace(sql[6:]), "text/plain"); err != nil {
			return res, influxRequestError(ctx, err)
		}
		return p.DBResponse{Affected: -1, Message: "写入成功"}, nil
	}
	if h.v2 {
		if !readFlux(sql) {
			return res, errors.New("请使用 buckets()、from 开头的只读 Flux 管道，或 WRITE 加行协议数据")
		}
		return h.flux(ctx, q)
	}
	return h.influxQL(ctx, q, ro)
}

// Sort and search across all pages as before. The server may overlap pages
// during a catalog change, or ignore offset altogether. Limit both the
// retained names and the number of records requested across the listing.
func (h *httpAdapter) influxBuckets(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	const page = 100
	var list []string
	seen := make(map[string]bool)
	size := 0
	urlPrefix := "/api/v2/buckets?org=" + url.QueryEscape(h.user) + "&limit=100&offset="
	for offset := 0; ; offset += page {
		if err := ctx.Err(); err != nil {
			return p.DBResponse{}, err
		}
		var result struct {
			Buckets *middlewareItems[struct{ Name string }]
		}
		if err := h.json(ctx, "GET", urlPrefix+strconv.Itoa(offset), "", &result); err != nil {
			return p.DBResponse{}, influxRequestError(ctx, err)
		}
		if result.Buckets == nil {
			break
		}
		items := *result.Buckets
		if len(items) > page || offset+len(items) > influxNameLimit {
			return p.DBResponse{}, errInfluxSize
		}
		before := len(list)
		for _, bucket := range items {
			if seen[bucket.Name] {
				continue
			}
			size += len(bucket.Name)
			if size > p.DatabasePayloadLimit {
				return p.DBResponse{}, errInfluxSize
			}
			seen[bucket.Name] = true
			list = append(list, bucket.Name)
		}
		if len(items) < page {
			break
		}
		if len(list) == before {
			return p.DBResponse{}, errors.New("InfluxDB 重复返回同一批 Bucket，请刷新目录并检查分页支持")
		}
	}
	return names(q, list), nil
}

// Accept only read pipelines. Don't allow imports, aliases, interpolation
// or arbitrary output functions under a read-only Agent policy.
var fluxStep = regexp.MustCompile("^(range|filter|keep|drop|sort|limit|tail|first|last|count|mean|sum|max|min|group|aggregateWindow|pivot|yield|distinct)\\s*\\(")
var fluxString = regexp.MustCompile("\"([^\"\\\\]|\\\\.)*\"")
var fluxUnsafe = regexp.MustCompile(`\b(to|import|option|die|experimental|http)\b`)

func readFlux(sql string) bool {
	if sql == "buckets()" {
		return true
	}
	if !strings.HasPrefix(sql, "from(") || strings.Contains(sql, "${") {
		return false
	}
	clean := fluxString.ReplaceAllString(sql, "")
	if strings.ContainsAny(clean, "{}\";") || strings.Contains(clean, "//") || strings.Contains(clean, "/*") {
		return false
	}
	for i, step := range strings.Split(clean, "|>") {
		if i > 0 && !fluxStep.MatchString(strings.TrimSpace(step)) {
			return false
		}
	}
	return !fluxUnsafe.MatchString(clean)
}

func (h *httpAdapter) flux(ctx context.Context, q p.DBRequest) (p.DBResponse, error) {
	var res p.DBResponse
	payload, err := json.Marshal(map[string]any{"query": q.SQL, "type": "flux", "dialect": map[string]any{"annotations": []string{}}})
	if err != nil {
		return res, err
	}
	data, _, err := h.request(ctx, "POST", "/api/v2/query?org="+url.QueryEscape(h.user), string(payload), "application/json")
	if err != nil {
		return res, influxRequestError(ctx, err)
	}
	if !boundedFluxColumns(data) {
		return res, errInfluxSize
	}
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	reader.ReuseRecord = true
	var projected influxProjection
	var list []string
	var fields []string
	var valueColumn int
	for n := 0; ; n++ {
		if n%256 == 0 && ctx.Err() != nil {
			return res, ctx.Err()
		}
		line, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return res, errInfluxFormat
		}
		if len(line) < 2 {
			continue
		}
		if line[1] == "error" {
			// Flux may append an error after a partial result. Never
			// expose the returned rows or echoed query as an error.
			return res, errors.New("Flux 查询返回错误，请检查语句、时间范围和读取权限")
		}
		if line[1] == "result" || fields == nil {
			fields = append(fields[:0], line...)
			if q.Action == "objects" {
				valueColumn, err = influxNameColumn(fields, "_value")
				if err != nil {
					return res, err
				}
			}
			continue
		}
		if q.Action == "objects" {
			if valueColumn >= len(line) {
				return res, errInfluxFormat
			}
			if len(list) >= influxNameLimit {
				return res, errInfluxSize
			}
			list = append(list, line[valueColumn])
			continue
		}
		// Retain one extra row to signal truncation. Continue validating
		// subsequent records so a late Flux error is never hidden.
		if len(projected.docs) > p.DatabasePageLimit {
			continue
		}
		doc := make(map[string]any)
		for i, value := range line[:min(len(line), len(fields))] {
			if fields[i] != "" {
				doc[fields[i]] = value
			}
		}
		if err := projected.append(doc, 0); err != nil {
			return res, err
		}
	}
	if q.Action == "objects" {
		return names(q, list), nil
	}
	return documents(projected.docs), nil
}

// encoding/csv allocates a string and position slot for every column even
// in a single nearly empty record. Bound width before it expands. Doubled
// quotes toggle twice, so commas and newlines inside quoted cells are safe.
func boundedFluxColumns(data []byte) bool {
	quoted, width := false, 1
	for _, c := range data {
		switch c {
		case '"':
			quoted = !quoted
		case '\n':
			if !quoted {
				width = 1
			}
		case ',':
			if !quoted {
				width++
				if width > influxColumnLimit {
					return false
				}
			}
		}
	}
	return true
}

var influxRead = regexp.MustCompile("(?i)^(SELECT|SHOW|EXPLAIN)\\b")
var influxInto = regexp.MustCompile("(?i)\\bINTO\\b")

func (h *httpAdapter) influxQL(ctx context.Context, q p.DBRequest, ro bool) (p.DBResponse, error) {
	var res p.DBResponse
	sql := strings.TrimSuffix(strings.TrimSpace(q.SQL), ";")
	read := influxRead.MatchString(sql) && !influxInto.MatchString(sql)
	if strings.Contains(sql, ";") {
		return res, errors.New("一次只能执行一条 InfluxQL 语句")
	}
	method, path, body := "GET", "/query", ""
	values := url.Values{"q": {sql}}
	if q.Catalog != "" {
		values.Set("db", q.Catalog)
	}
	if read {
		path += "?" + values.Encode()
	} else {
		if ro {
			return res, readOnlyError
		}
		method, body = "POST", values.Encode()
	}
	data, _, err := h.request(ctx, method, path, body, "application/x-www-form-urlencoded")
	if err != nil {
		return res, influxRequestError(ctx, err)
	}
	// Even a small response can contain hundreds of thousands of empty
	// result/series structs or nested arrays. Bound expansion before Decode.
	// Allow a full directory (one array and a separator per name).
	if !boundedHTTPJSON(data, 32, 250000) {
		return res, errInfluxSize
	}
	var result struct {
		Error   string
		Results []struct {
			Error  string
			Series []struct {
				Name    string
				Tags    map[string]string
				Columns []string
				Values  [][]any
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&result) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return res, errInfluxFormat
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if result.Error != "" || result.Results == nil {
		return res, errInfluxQuery
	}
	// Validate every statement before returning any result, including
	// errors sent after the first series.
	for _, r := range result.Results {
		if r.Error != "" {
			return res, errInfluxQuery
		}
		for _, s := range r.Series {
			if len(s.Columns) > influxColumnLimit {
				return res, errInfluxSize
			}
		}
	}
	for _, r := range result.Results {
		if q.Action == "catalogs" || q.Action == "objects" {
			// Apply the name filter and offset before the query result row cap.
			var list []string
			for _, s := range r.Series {
				if len(s.Values) > influxNameLimit-len(list) {
					return res, errInfluxSize
				}
				if len(s.Values) == 0 {
					continue
				}
				i, err := influxNameColumn(s.Columns, "name")
				if err != nil {
					return res, err
				}
				for _, row := range s.Values {
					if i >= len(row) {
						return res, errInfluxFormat
					}
					name, ok := row[i].(string)
					if !ok {
						return res, errInfluxFormat
					}
					list = append(list, name)
				}
			}
			return names(q, list), nil
		}
		if len(r.Series) == 1 {
			cols := len(r.Series[0].Columns)
			if cols*min(len(r.Series[0].Values), p.DatabasePageLimit) > p.DatabasePayloadLimit/3 {
				return res, errInfluxSize
			}
			return table(r.Series[0].Columns, r.Series[0].Values), nil
		}
		var projected influxProjection
	series:
		for _, s := range r.Series {
			tags, _ := json.Marshal(s.Tags)
			for _, row := range s.Values {
				if len(projected.docs) > p.DatabasePageLimit {
					break series
				}
				d := map[string]any{"_measurement": s.Name, "_tags": s.Tags}
				for i, v := range row[:min(len(row), len(s.Columns))] {
					d[s.Columns[i]] = v
				}
				if err := projected.append(d, len(tags)+len(s.Name)); err != nil {
					return res, err
				}
			}
		}
		if len(projected.docs) > 0 {
			return documents(projected.docs), nil
		}
	}
	return p.DBResponse{Affected: -1}, nil
}
