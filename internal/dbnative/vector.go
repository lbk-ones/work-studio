package dbnative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

type vectorOptions struct {
	Field  string          `json:"field"`
	Metric string          `json:"metric"`
	Filter string          `json:"filter"`
	ID     string          `json:"id"`
	After  string          `json:"after"`
	Vector json.RawMessage `json:"vector"`
}

type vectorField struct {
	kind, name, dataType, metric, index, note string
	dimension                                 int
}
type vectorSchema struct {
	fields                        []vectorField
	primary, primaryType, message string
}
type vectorRecord struct {
	id      string
	score   any
	payload json.RawMessage
}

func (v *vectorAdapter) collections(ctx context.Context) ([]string, error) {
	if v.milvus {
		var names middlewareItems[string]
		if err := v.call(ctx, "/v2/vectordb/collections/list", map[string]any{}, &names); err != nil {
			return nil, err
		}
		return names, nil
	}
	var result struct {
		Collections middlewareItems[struct{ Name string }]
	}
	if err := v.call(ctx, "/collections", nil, &result); err != nil {
		return nil, err
	}
	if result.Collections == nil {
		return nil, errVectorFormat
	}
	names := make([]string, 0, len(result.Collections))
	for _, item := range result.Collections {
		names = append(names, item.Name)
	}
	return names, nil
}
func (v *vectorAdapter) open(ctx context.Context) (p.DBResponse, error) {
	if _, err := v.collections(ctx); err != nil {
		return p.DBResponse{}, err
	}
	name, version := "Qdrant", "REST"
	if v.milvus {
		name, version = "Milvus", "REST v2"
	}
	return p.DBResponse{Product: name, Version: version, ReadOnly: true, Catalog: v.database, Metadata: &p.DBMetadata{}}, nil
}

func (v *vectorAdapter) validCollection(name string) bool {
	if v.milvus {
		return milvusName.MatchString(name)
	}
	return name != "" && name != "." && name != ".." && middlewareText(name, 255) && !strings.ContainsAny(name, "/\\?#%")
}

func (v *vectorAdapter) options(q p.DBRequest) (vectorOptions, error) {
	var argument vectorOptions
	if q.Action != "validate" && q.Action != "nativeRead" {
		return argument, readOnlyError
	}
	if q.Catalog != "" || q.Schema != "" || q.OwnerTable != "" || q.SpecificName != "" || q.ObjectType != "" ||
		q.Cursor != "" || q.ExpectTransaction || q.ExplainJSON || len(q.Edits)+len(q.ParamTypes)+len(q.Batch) != 0 ||
		q.Limit < 0 || q.Offset < 0 || q.Offset > 1_000_000 || !middlewareText(q.Search, 255) || len(q.Params) > 1 {
		return argument, errVectorArgs
	}
	if q.Action == "validate" || q.SQL == "collections" {
		if q.Table != "" || len(q.Params) != 0 || q.Action == "validate" && (q.SQL != "" || q.Search != "" || q.Offset != 0) {
			return argument, errVectorArgs
		}
		return argument, nil
	}
	if !v.validCollection(q.Table) || q.Search != "" || q.Offset > 0 && (q.SQL != "browse" || !v.milvus) {
		return argument, errVectorArgs
	}
	if len(q.Params) != 0 {
		if q.Params[0] == nil || len(*q.Params[0]) > 1<<20 {
			return argument, errVectorArgs
		}
		raw := strings.TrimSpace(*q.Params[0])
		if !boundedHTTPJSON([]byte(raw), 4, 32780) {
			return argument, errVectorArgs
		}
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		if !strings.HasPrefix(raw, "{") || dec.Decode(&argument) != nil || dec.Decode(new(any)) != io.EOF {
			return argument, errVectorArgs
		}
	}
	if !middlewareText(argument.Field, 512) || !middlewareText(argument.ID, 2048) || len(argument.Filter) > 8192 || len(argument.After) > 64 ||
		argument.After != "" && (q.SQL != "browse" || v.milvus) || (argument.ID != "") != (q.SQL == "detail" || q.SQL == "index") ||
		argument.Filter != "" && q.SQL != "browse" && q.SQL != "search" || (argument.Vector != nil) != (q.SQL == "search") ||
		(argument.Field != "" || argument.Metric != "") && q.SQL != "search" || !middlewareText(argument.Metric, 64) {
		return argument, errVectorArgs
	}
	switch q.SQL {
	case "describe":
		if len(q.Params) != 0 {
			return argument, errVectorArgs
		}
	case "browse", "detail", "search":
	case "index":
		if !v.milvus {
			return argument, errVectorArgs
		}
	default:
		return argument, errVectorArgs
	}
	return argument, nil
}

func (v *vectorAdapter) run(ctx context.Context, q p.DBRequest, _ bool) (p.DBResponse, error) {
	a, err := v.options(q)
	if err != nil {
		return p.DBResponse{}, err
	}
	if q.Action == "validate" {
		return v.open(ctx)
	}
	if q.Limit == 0 {
		q.Limit = 100
	}
	if q.SQL == "collections" {
		names, err := v.collections(ctx)
		if err != nil {
			return p.DBResponse{}, err
		}
		slices.Sort(names)
		needle := strings.ToLower(strings.TrimSpace(q.Search))
		var rows [][]any
		more := false
		for _, name := range names {
			if !v.validCollection(name) {
				return p.DBResponse{}, errVectorFormat
			}
			if !strings.Contains(strings.ToLower(name), needle) {
				continue
			}
			if q.Offset > 0 {
				q.Offset--
				continue
			}
			if len(rows) >= min(q.Limit, 100) {
				more = true
				break
			}
			rows = append(rows, []any{name})
		}
		r := table([]string{"集合"}, rows)
		r.More, r.ReadOnly = more, true
		return r, nil
	}
	if q.SQL == "index" {
		return v.milvusIndex(ctx, q.Table, a.ID)
	}
	var schema vectorSchema
	if v.milvus {
		schema, err = v.milvusSchema(ctx, q.Table)
	} else if q.SQL == "describe" || q.SQL == "search" {
		schema, err = v.qdrantSchema(ctx, q.Table)
	}
	if err != nil {
		return p.DBResponse{}, err
	}
	if q.SQL == "describe" {
		if len(schema.fields) > min(q.Limit, 512) {
			return p.DBResponse{}, errVectorLimit
		}
		rows := make([][]any, 0, len(schema.fields))
		for _, f := range schema.fields {
			var dim any
			if f.dimension > 0 {
				dim = f.dimension
			}
			rows = append(rows, []any{f.kind, f.name, f.dataType, dim, f.metric, f.index, f.note})
		}
		r := table([]string{"类型", "字段名", "数据类型", "维数", "度量", "索引", "说明"}, rows)
		r.Message, r.ReadOnly = schema.message, true
		return r, nil
	}
	if q.Limit > 100 {
		return p.DBResponse{}, errors.New("每次最多查询 100 个向量结果")
	}
	var query []float32
	if q.SQL == "search" {
		query, err = schema.dense(a)
		if err != nil {
			return p.DBResponse{}, err
		}
	}
	if v.milvus {
		return v.milvusRecords(ctx, q, a, schema, query)
	}
	return v.qdrantRecords(ctx, q, a, query)
}

func (s vectorSchema) dense(a vectorOptions) ([]float32, error) {
	field := slices.IndexFunc(s.fields, func(f vectorField) bool { return f.kind == "dense" && f.name == a.Field })
	if field < 0 {
		return nil, errors.New("未找到可检索的稠密向量字段，请刷新集合结构")
	}
	dim := s.fields[field].dimension
	if a.Metric != "" && !strings.EqualFold(a.Metric, s.fields[field].metric) {
		return nil, errors.New("向量字段的度量已更改，请刷新集合结构后再检索")
	}
	if dim < 1 || dim > 32768 {
		return nil, errors.New("当前支持 1 到 32768 维的稠密向量")
	}
	dec := json.NewDecoder(bytes.NewReader(a.Vector))
	dec.UseNumber()
	if c, err := dec.Token(); err != nil || c != json.Delim('[') {
		return nil, errVectorArgs
	}
	values := make([]float32, 0, dim)
	for dec.More() {
		token, err := dec.Token()
		number, ok := token.(json.Number)
		if !ok || err != nil {
			return nil, errors.New("向量需要由有效的单精度数值组成")
		}
		// Match JSON.parse + Math.fround in the desktop. Check the
		// original coefficient because 1e-400 already underflows float64.
		n, err := number.Float64()
		value := float32(n)
		if err != nil || math.IsInf(float64(value), 0) || value == 0 && !vectorZero(number.String()) {
			return nil, errors.New("向量需要由有效的单精度数值组成")
		}
		if len(values) == dim {
			return nil, fmt.Errorf("向量超出字段维数 %d", dim)
		}
		values = append(values, value)
	}
	if len(values) != dim {
		return nil, fmt.Errorf("向量维数不匹配，需要 %d 维", dim)
	}
	if strings.EqualFold(s.fields[field].metric, "cosine") && !slices.ContainsFunc(values, func(n float32) bool { return n != 0 }) {
		return nil, errors.New("余弦相似度需要非零向量")
	}
	return values, nil
}

func vectorZero(token string) bool {
	for i := 0; i < len(token); i++ {
		if token[i] == 'e' || token[i] == 'E' {
			break
		}
		if token[i] >= '1' && token[i] <= '9' {
			return false
		}
	}
	return true
}

func (v *vectorAdapter) pack(q p.DBRequest, values []vectorRecord) (p.DBResponse, error) {
	rows := make([][]any, 0, len(values))
	clipped := false
	for _, record := range values {
		if record.id == "" || !middlewareText(record.id, 2048) {
			return p.DBResponse{}, errVectorFormat
		}
		data := record.payload
		if len(data) == 0 || string(data) == "null" {
			data = json.RawMessage("{}")
		}
		if len(v.secret) >= 4 && bytes.Contains(data, []byte(v.secret)) {
			return p.DBResponse{}, errors.New("响应可能包含连接凭据，已隐藏结果")
		}
		var buf bytes.Buffer
		if q.SQL == "detail" {
			if len(data) > 256<<10 || json.Indent(&buf, data, "", "  ") != nil || buf.Len() > 512<<10 {
				return p.DBResponse{}, errVectorLimit
			}
		} else if len(data) > 8192 {
			buf.WriteString("元数据较长，请查看详情")
			clipped = true
		} else if json.Compact(&buf, data) != nil {
			return p.DBResponse{}, errVectorFormat
		}
		rows = append(rows, []any{record.id, record.score, buf.String()})
	}
	r := table([]string{"ID", "分数", "元数据"}, rows)
	r.ReadOnly = true
	if clipped {
		r.Message = "部分元数据较长，可通过详情查看"
	}
	return r, nil
}
