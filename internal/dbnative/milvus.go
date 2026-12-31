package dbnative

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

// Milvus REST v2 requires query offset + limit to be less than 16,384.
const milvusBrowseWindow = 16_383

type milvusIndexDescription struct {
	FieldName, IndexName, IndexType, MetricType, IndexState string
	TotalRows, PendingRows, IndexedRows                     *json.Number
}

func (v *vectorAdapter) milvusIndex(ctx context.Context, collection, index string) (p.DBResponse, error) {
	if !milvusName.MatchString(index) {
		return p.DBResponse{}, errVectorArgs
	}
	var desc middlewareItems[milvusIndexDescription]
	err := v.call(ctx, "/v2/vectordb/indexes/describe", map[string]any{"collectionName": collection, "indexName": index}, &desc)
	if err != nil {
		return p.DBResponse{}, err
	}
	if len(desc) != 1 || desc[0].IndexName != index {
		return p.DBResponse{}, errVectorFormat
	}
	d := desc[0]
	r := table([]string{"索引名", "字段", "索引类型", "度量", "状态", "总数", "已索引", "待处理"}, [][]any{{d.IndexName, d.FieldName, d.IndexType, d.MetricType, d.IndexState, d.TotalRows, d.IndexedRows, d.PendingRows}})
	r.ReadOnly = true
	return r, nil
}

func (v *vectorAdapter) milvusSchema(ctx context.Context, name string) (vectorSchema, error) {
	var body struct {
		CollectionName, Load, ConsistencyLevel string
		EnableDynamicField                     bool
		Fields                                 middlewareItems[struct {
			Name, Type                       string
			PrimaryKey, PartitionKey, AutoID bool
			Params                           []struct {
				Key   string
				Value middlewareScalar
			}
		}]
		Indexes []milvusIndexDescription
	}
	var s vectorSchema
	if err := v.call(ctx, "/v2/vectordb/collections/describe", map[string]any{"collectionName": name}, &body); err != nil {
		return s, err
	}
	if body.CollectionName != name || len(body.Fields) == 0 {
		return s, errVectorFormat
	}
	if len(body.Fields) > 512 || len(body.Indexes) > 512 {
		return s, errVectorLimit
	}
	indexes := make(map[string]milvusIndexDescription, len(body.Indexes))
	for _, item := range body.Indexes {
		indexes[item.FieldName] = item
	}
	for _, field := range body.Fields {
		if field.Name == "$meta" {
			continue
		}
		if !milvusName.MatchString(field.Name) || field.Type == "" {
			return s, errVectorFormat
		}
		idx := indexes[field.Name]
		f := vectorField{kind: "scalar", name: field.Name, dataType: field.Type, index: idx.IndexName, metric: idx.MetricType}
		switch {
		case field.PrimaryKey:
			if s.primary != "" {
				return s, errVectorFormat
			}
			f.kind = "primary"
			s.primary, s.primaryType = field.Name, field.Type
			if field.AutoID {
				f.note = "自动 ID"
			}
		case field.Type == "FloatVector":
			f.kind = "dense"
		case strings.Contains(field.Type, "Vector"):
			f.kind = "vector"
		case field.PartitionKey:
			f.note = "分区键"
		}
		for _, param := range field.Params {
			if param.Key == "dim" {
				f.dimension, _ = strconv.Atoi(string(param.Value))
			}
			if param.Key == "max_length" {
				f.note = "最大长度 " + string(param.Value)
			}
		}
		s.fields = append(s.fields, f)
	}
	if s.primary == "" {
		return s, errVectorFormat
	}
	s.message = strings.Trim(strings.Join([]string{body.Load, body.ConsistencyLevel}, " · "), " ·")
	if body.EnableDynamicField {
		s.message += " · 仅返回已声明的非向量字段"
	}
	return s, nil
}

func milvusEntityID(kind, id string) (any, error) {
	if kind == "VarChar" {
		return id, nil
	}
	if kind == "Int64" {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && strconv.FormatInt(n, 10) == id {
			return n, nil
		}
	}
	return nil, errors.New("实体主键必须与集合定义的 Int64 或 VarChar 类型一致")
}

func (v *vectorAdapter) milvusRecords(ctx context.Context, q p.DBRequest, a vectorOptions, s vectorSchema, query []float32) (p.DBResponse, error) {
	fields := []string{s.primary}
	for _, f := range s.fields {
		if f.kind == "scalar" && !(q.SQL == "search" && (f.name == "distance" || f.name == "id")) {
			fields = append(fields, f.name)
		}
	}
	args := map[string]any{"collectionName": q.Table, "outputFields": fields}
	if filter := strings.TrimSpace(a.Filter); filter != "" {
		args["filter"] = filter
	}
	const path = "/v2/vectordb/entities/"
	endpoint := ""
	maximum := q.Limit
	switch q.SQL {
	case "detail":
		id, err := milvusEntityID(s.primaryType, a.ID)
		if err != nil {
			return p.DBResponse{}, err
		}
		args["id"] = []any{id}
		endpoint = "get"
		maximum = 1
	case "browse":
		if q.Offset+q.Limit > milvusBrowseWindow {
			return p.DBResponse{}, errors.New("Milvus 偏移与页长之和必须小于 16384，请缩小过滤范围")
		}
		maximum = min(milvusBrowseWindow-q.Offset, q.Limit+1)
		args["limit"], args["offset"] = maximum, q.Offset
		endpoint = "query"
	case "search":
		if s.primary == "distance" {
			return p.DBResponse{}, errors.New("主键与检索分数字段重名，无法安全区分")
		}
		args["data"] = [][]float32{query}
		args["annsField"], args["limit"] = a.Field, q.Limit
		endpoint = "search"
	default:
		return p.DBResponse{}, errVectorArgs
	}
	var data middlewareItems[map[string]json.RawMessage]
	if err := v.call(ctx, path+endpoint, args, &data); err != nil {
		return p.DBResponse{}, err
	}
	if len(data) > maximum {
		return p.DBResponse{}, errVectorFormat
	}
	more := len(data) > q.Limit
	records := make([]vectorRecord, 0, min(q.Limit, len(data)))
	for _, row := range data[:min(q.Limit, len(data))] {
		key := row[s.primary]
		if key == nil && q.SQL == "search" {
			key = row["id"]
		}
		id := string(key)
		if len(key) > 0 && key[0] == '"' {
			if json.Unmarshal(key, &id) != nil {
				return p.DBResponse{}, errVectorFormat
			}
		} else if s.primaryType == "VarChar" {
			return p.DBResponse{}, errVectorFormat
		}
		if _, err := milvusEntityID(s.primaryType, id); err != nil || q.SQL == "detail" && id != a.ID {
			return p.DBResponse{}, errVectorFormat
		}
		record := vectorRecord{id: id}
		if q.SQL == "search" {
			var score json.Number
			if json.Unmarshal(row["distance"], &score) != nil {
				return p.DBResponse{}, errVectorFormat
			}
			if _, err := score.Float64(); err != nil {
				return p.DBResponse{}, errVectorFormat
			}
			record.score = score.String()
		}
		output := make(map[string]json.RawMessage, len(fields)-1)
		for _, name := range fields[1:] {
			if value, ok := row[name]; ok {
				output[name] = value
			}
		}
		raw, err := json.Marshal(output)
		if err != nil {
			return p.DBResponse{}, errVectorFormat
		}
		record.payload = raw
		records = append(records, record)
	}
	result, err := v.pack(q, records)
	result.More = more
	if q.SQL == "browse" && q.Offset+q.Limit == milvusBrowseWindow && len(data) == q.Limit {
		result.Truncated = true
		result.Message = "已达 Milvus 16383 条查询窗口上限，请缩小过滤范围"
	}
	return result, err
}
