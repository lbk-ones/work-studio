package dbnative

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	p "work-studio/pkg/agentprotocol"
)

type qdrantVector struct {
	Size     int
	Distance string
	Datatype string
	Multi    json.RawMessage `json:"multivector_config"`
	HNSW     json.RawMessage `json:"hnsw_config"`
}

func (v *vectorAdapter) qdrantSchema(ctx context.Context, name string) (vectorSchema, error) {
	var body struct {
		Status  string
		Points  *int64 `json:"points_count"`
		Indexed *int64 `json:"indexed_vectors_count"`
		Config  struct {
			Params struct {
				Vectors json.RawMessage
				Sparse  map[string]json.RawMessage `json:"sparse_vectors"`
			}
			HNSW struct {
				M  int
				EF int `json:"ef_construct"`
			} `json:"hnsw_config"`
		}
		Payload map[string]struct {
			DataType string `json:"data_type"`
			Points   *int64
		} `json:"payload_schema"`
	}
	var s vectorSchema
	if err := v.call(ctx, "/collections/"+url.PathEscape(name), nil, &body); err != nil {
		return s, err
	}
	if body.Status == "" {
		return s, errVectorFormat
	}
	s.message = "状态 " + body.Status
	if body.Points != nil {
		s.message += fmt.Sprintf(" · 约 %d 个点", *body.Points)
	}
	if body.Indexed != nil {
		s.message += fmt.Sprintf(" · 约 %d 个已索引向量", *body.Indexed)
	}
	var vectors map[string]json.RawMessage
	raw := body.Config.Params.Vectors
	if len(raw) != 0 && json.Unmarshal(raw, &vectors) != nil {
		return s, errVectorFormat
	}
	if size := vectors["size"]; len(size) > 0 && size[0] != '{' {
		vectors = map[string]json.RawMessage{"": raw}
	}
	if len(vectors)+len(body.Config.Params.Sparse)+len(body.Payload) > 512 {
		return s, errVectorLimit
	}
	for _, key := range slices.Sorted(maps.Keys(vectors)) {
		var desc qdrantVector
		if json.Unmarshal(vectors[key], &desc) != nil || desc.Size <= 0 || desc.Distance == "" {
			return s, errVectorFormat
		}
		if desc.Datatype == "" {
			desc.Datatype = "float32"
		}
		f := vectorField{kind: "dense", name: key, dataType: desc.Datatype, metric: desc.Distance, dimension: desc.Size}
		if len(desc.Multi) > 0 && string(desc.Multi) != "null" {
			f.kind = "multi"
		}
		if body.Config.HNSW.M > 0 {
			f.index = "HNSW"
			f.note = fmt.Sprintf("集合配置 M=%d，ef_construct=%d", body.Config.HNSW.M, body.Config.HNSW.EF)
		}
		if len(desc.HNSW) > 0 && string(desc.HNSW) != "null" {
			f.index = "HNSW"
			f.note = "字段配置 " + string(desc.HNSW)
		}
		s.fields = append(s.fields, f)
	}
	for _, key := range slices.Sorted(maps.Keys(body.Config.Params.Sparse)) {
		s.fields = append(s.fields, vectorField{kind: "sparse", name: key, dataType: "SparseVector"})
	}
	for _, key := range slices.Sorted(maps.Keys(body.Payload)) {
		d := body.Payload[key]
		f := vectorField{kind: "payload", name: key, dataType: d.DataType, index: "Payload"}
		if d.Points != nil {
			f.note = fmt.Sprintf("%d 个已索引点", *d.Points)
		}
		s.fields = append(s.fields, f)
	}
	s.message += " · 仅列出有索引的 payload 字段"
	return s, nil
}

var qdrantUUID = regexp.MustCompile("^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$")

func qdrantID(id string) (any, error) {
	if qdrantUUID.MatchString(id) {
		return id, nil
	}
	if n, err := strconv.ParseUint(id, 10, 64); err == nil && strconv.FormatUint(n, 10) == id {
		return n, nil
	}
	return nil, errVectorArgs
}
func qdrantTextID(raw json.RawMessage) (string, error) {
	text := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if json.Unmarshal(raw, &text) != nil || !qdrantUUID.MatchString(text) {
			return "", errVectorFormat
		}
	} else if _, err := qdrantID(text); err != nil {
		return "", errVectorFormat
	}
	return text, nil
}

type qdrantPoint struct {
	ID      json.RawMessage
	Score   *json.Number
	Payload json.RawMessage
}

func (v *vectorAdapter) qdrantRecords(ctx context.Context, q p.DBRequest, a vectorOptions, query []float32) (p.DBResponse, error) {
	path := "/collections/" + url.PathEscape(q.Table) + "/points"
	args := map[string]any{"with_payload": true, "with_vector": false}
	if filter := strings.TrimSpace(a.Filter); filter != "" {
		var fields map[string]json.RawMessage
		if !boundedHTTPJSON([]byte(filter), 12, 256) || json.Unmarshal([]byte(filter), &fields) != nil || fields == nil {
			return p.DBResponse{}, errVectorArgs
		}
		for key := range fields {
			switch key {
			case "must", "must_not", "should", "min_should":
			default:
				return p.DBResponse{}, errVectorArgs
			}
		}
		args["filter"] = fields
	}
	var rows struct {
		Points middlewareItems[qdrantPoint]
		Next   json.RawMessage `json:"next_page_offset"`
	}
	var target any = &rows
	switch q.SQL {
	case "detail":
		id, err := qdrantID(a.ID)
		if err != nil {
			return p.DBResponse{}, err
		}
		args["ids"] = []any{id}
		target = &rows.Points
	case "browse":
		path += "/scroll"
		args["limit"] = q.Limit
		if a.After != "" {
			id, err := qdrantID(a.After)
			if err != nil {
				return p.DBResponse{}, err
			}
			args["offset"] = id
		}
	case "search":
		path += "/query"
		args["limit"] = q.Limit
		args["query"] = query
		if a.Field != "" {
			args["using"] = a.Field
		}
	default:
		return p.DBResponse{}, errVectorArgs
	}
	if err := v.call(ctx, path, args, target); err != nil {
		return p.DBResponse{}, err
	}
	if rows.Points == nil || len(rows.Points) > q.Limit || q.SQL == "detail" && len(rows.Points) > 1 {
		return p.DBResponse{}, errVectorFormat
	}
	records := make([]vectorRecord, 0, len(rows.Points))
	for _, point := range rows.Points {
		id, err := qdrantTextID(point.ID)
		if err != nil || q.SQL == "detail" && !strings.EqualFold(id, a.ID) {
			return p.DBResponse{}, errVectorFormat
		}
		r := vectorRecord{id: id, payload: point.Payload}
		if q.SQL == "search" {
			if point.Score == nil {
				return p.DBResponse{}, errVectorFormat
			}
			if _, err := point.Score.Float64(); err != nil {
				return p.DBResponse{}, errVectorFormat
			}
			r.score = point.Score.String()
		}
		records = append(records, r)
	}
	result, err := v.pack(q, records)
	if q.SQL == "browse" && len(rows.Next) > 0 && string(rows.Next) != "null" {
		next, e := qdrantTextID(rows.Next)
		if e != nil || next == a.After {
			return p.DBResponse{}, errVectorFormat
		}
		// A point key is not an open database cursor. Keep its full wire
		// precision through JSON/Wails and send it back only on Next.
		result.Objects = []p.DBObject{{Type: "NEXT_POINT", Name: next}}
		result.More = true
	}
	return result, err
}
