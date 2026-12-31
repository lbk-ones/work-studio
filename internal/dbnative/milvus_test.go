package dbnative

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"work-studio/internal/agentwire"
)

func TestMilvusSchemaIndexAndCustomPrimaryKey(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var args map[string]json.RawMessage
		if r.Method != "POST" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer alice:example-secret" || r.Header.Get("Accept-Type-Allow-Int64") != "true" ||
			json.NewDecoder(r.Body).Decode(&args) != nil || string(args["dbName"]) != `"demo"` {
			t.Error("invalid Milvus request")
		}
		if r.URL.Path != "/v2/vectordb/collections/list" && string(args["collectionName"]) != `"docs"` {
			t.Error("wrong collection")
		}
		if strings.Contains(r.URL.Path, "/entities/") && string(args["outputFields"]) != `["doc_id","tag","attributes"]` {
			t.Error("expected only primary key and explicit scalar fields")
		}
		switch r.URL.Path {
		case "/v2/vectordb/collections/list":
			io.WriteString(w, `{"code":0,"data":["docs"]}`)
		case "/v2/vectordb/collections/describe":
			io.WriteString(w, `{"code":0,"data":{"collectionName":"docs","load":"LoadStateLoaded","enableDynamicField":true,"fields":[{"name":"doc_id","type":"Int64","primaryKey":true},{"name":"embedding","type":"FloatVector","params":[{"key":"dim","value":"4"}]},{"name":"tag","type":"VarChar"},{"name":"attributes","type":"JSON"},{"name":"other","type":"BinaryVector"}],"indexes":[{"indexName":"idx_vec","fieldName":"embedding","metricType":"COSINE"}]}}`)
		case "/v2/vectordb/indexes/describe":
			if string(args["indexName"]) != `"idx_vec"` {
				t.Error("wrong index")
			}
			io.WriteString(w, `{"code":0,"data":[{"indexName":"idx_vec","fieldName":"embedding","metricType":"COSINE","indexType":"HNSW","indexState":"Finished","indexedRows":9007199254740993}]}`)
		case "/v2/vectordb/entities/query":
			if string(args["limit"]) != "2" || string(args["offset"]) != "1" || string(args["filter"]) != `"tag == \"blue\""` {
				t.Error("wrong filter or paging")
			}
			io.WriteString(w, `{"code":0,"data":[{"doc_id":9007199254740993,"tag":"blue","other":[1,2],"private":true},{"doc_id":123,"tag":"blue"}]}`)
		case "/v2/vectordb/entities/get":
			if string(args["id"]) != "[9007199254740993]" {
				t.Error("lossy entity id")
			}
			io.WriteString(w, `{"code":0,"data":[{"doc_id":"9007199254740993","attributes":{"counter":9007199254740999},"embedding":[1,0,0,0]}]}`)
		case "/v2/vectordb/entities/search":
			if string(args["data"]) != "[[0,1,0,0]]" || string(args["annsField"]) != `"embedding"` || string(args["filter"]) != `"tag == \"blue\""` {
				t.Error("wrong search request")
			}
			io.WriteString(w, `{"code":0,"data":[{"id":9007199254740993,"tag":"blue","distance":0.995}]}`)
		default:
			t.Error("unexpected endpoint")
		}
	}))
	defer mock.Close()
	client, err := newMilvus(mock.Listener.Addr().String(), agentwire.DatabaseEndpoint{Database: "demo", User: "alice", Password: "example-secret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	if info, err := client.open(t.Context()); err != nil || info.Catalog != "demo" || !info.ReadOnly {
		t.Fatalf("open: %v", err)
	}
	meta := vectorTestRead(t, client, vectorTestRequest("describe", ""))
	if len(meta.Rows) != 5 || vectorTestCell(meta, 0, 0) != "primary" || vectorTestCell(meta, 1, 3) != "4" || vectorTestCell(meta, 1, 4) != "COSINE" || vectorTestCell(meta, 4, 0) != "vector" {
		t.Fatal("schema mismatch")
	}
	idx := vectorTestRead(t, client, vectorTestRequest("index", `{"id":"idx_vec"}`))
	if vectorTestCell(idx, 0, 2) != "HNSW" || vectorTestCell(idx, 0, 6) != "9007199254740993" {
		t.Fatal("incomplete index details")
	}
	page := vectorTestRequest("browse", `{"filter":"tag == \"blue\""}`)
	page.Limit = 1
	page.Offset = 1
	results := vectorTestRead(t, client, page)
	if !results.More || len(results.Rows) != 1 || vectorTestCell(results, 0, 0) != "9007199254740993" || vectorTestCell(results, 0, 2) != `{"tag":"blue"}` {
		t.Fatal("incorrect or over-broad projection")
	}
	detail := vectorTestRead(t, client, vectorTestRequest("detail", `{"id":"9007199254740993"}`))
	if got := vectorTestCell(detail, 0, 2); !strings.Contains(got, "9007199254740999") || strings.Contains(got, "embedding") {
		t.Fatal("metadata or precision lost")
	}
	result := vectorTestRead(t, client, vectorTestRequest("search", `{"field":"embedding","vector":[0,1,0,0],"filter":"tag == \"blue\""}`))
	if vectorTestCell(result, 0, 0) != "9007199254740993" || vectorTestCell(result, 0, 1) != "0.995" {
		t.Fatal("custom primary key or score lost")
	}
}

func TestMilvusPrimaryIDTypes(t *testing.T) {
	for _, id := range []string{"-9223372036854775808", "9223372036854775807", "0"} {
		if _, err := milvusEntityID("Int64", id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"-0", "001", "9223372036854775808", "1.5", "1e3"} {
		if _, err := milvusEntityID("Int64", id); err == nil {
			t.Fatal("lossy integer id")
		}
		if value, err := milvusEntityID("VarChar", id); err != nil || value != id {
			t.Fatal("varchar key changed")
		}
	}
}

func TestMilvusFinalPageWindow(t *testing.T) {
	var hits atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var args struct{ Limit, Offset int }
		if json.NewDecoder(r.Body).Decode(&args) != nil || args.Limit != 1 || args.Offset+args.Limit != 16383 {
			t.Error("query exceeded the REST result window")
		}
		io.WriteString(w, `{"code":0,"data":[{"id":1}]}`)
	}))
	defer mock.Close()
	client, err := newMilvus(mock.Listener.Addr().String(), agentwire.DatabaseEndpoint{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	v := client.(*vectorAdapter)
	schema := vectorSchema{primary: "id", primaryType: "Int64"}
	q := vectorTestRequest("browse", "")
	q.Offset, q.Limit = 16382, 1
	res, err := v.milvusRecords(t.Context(), q, vectorOptions{}, schema, nil)
	if err != nil || !res.Truncated || res.More || res.Message == "" {
		t.Fatal("query window not reported")
	}
	q.Offset++
	if _, err = v.milvusRecords(t.Context(), q, vectorOptions{}, schema, nil); err == nil || hits.Load() != 1 {
		t.Fatal("query crossed window")
	}
}
