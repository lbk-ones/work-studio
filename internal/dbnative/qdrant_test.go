package dbnative

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func vectorTestRequest(op, opts string) p.DBRequest {
	q := p.DBRequest{Action: "nativeRead", SQL: op, Table: "docs", Limit: 20}
	if op == "collections" {
		q.Table = ""
	}
	if opts != "" {
		q.Params = []*string{&opts}
	}
	return q
}

func vectorTestRead(t *testing.T, client adapter, q p.DBRequest) p.DBResponse {
	t.Helper()
	r, err := client.run(t.Context(), q, true)
	if err != nil {
		t.Fatalf("%s: %v", q.SQL, err)
	}
	if len(r.Rows) > q.Limit || !r.ReadOnly || r.Cursor != "" {
		t.Fatal("invalid vector result")
	}
	return r
}
func vectorTestCell(r p.DBResponse, i, j int) string {
	if i >= len(r.Rows) || j >= len(r.Rows[i]) || r.Rows[i][j] == nil {
		return ""
	}
	return *r.Rows[i][j]
}

const vectorCollectionJSON = `{"status":"ok","result":{"status":"green","points_count":3,"indexed_vectors_count":2,"config":{"hnsw_config":{"m":16,"ef_construct":100},"params":{"vectors":{"dense":{"size":4,"distance":"Cosine"},"tokens":{"size":2,"distance":"Dot","multivector_config":{"comparator":"max_sim"}}},"sparse_vectors":{"words":{}}}},"payload_schema":{"tag":{"data_type":"keyword","points":3}}}}`

func TestQdrantNamedVectorMetadataScrollAndSearch(t *testing.T) {
	const collection = "/collections/docs"
	var requests atomic.Int32
	mock := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("api-key") != "test-credential" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
			t.Error("credential transport invalid")
		}
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/collections":
				io.WriteString(w, `{"status":"ok","result":{"collections":[{"name":"spam"},{"name":"docs"},{"name":"docs2"}]}}`)
			case collection:
				io.WriteString(w, vectorCollectionJSON)
			default:
				t.Error("unexpected collection path")
			}
			return
		}
		var a map[string]json.RawMessage
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&a) != nil || string(a["with_vector"]) != "false" || string(a["with_payload"]) != "true" {
			t.Error("unexpected point request")
		}
		switch r.URL.Path {
		case collection + "/points/scroll":
			if string(a["offset"]) != "18446744073709551614" {
				t.Error("point key lost precision")
			}
			io.WriteString(w, `{"status":"ok","result":{"points":[{"id":18446744073709551614,"payload":{"tag":"alpha","n":9007199254740993}}],"next_page_offset":18446744073709551615}}`)
		case collection + "/points/query":
			if string(a["query"]) != "[1,0,0,0]" || string(a["using"]) != `"dense"` || string(a["filter"]) != `{"must":[]}` {
				t.Error("wrong query or filter")
			}
			io.WriteString(w, `{"status":"ok","result":{"points":[{"id":2,"score":0.87001,"payload":{"tag":"alpha"},"vector":[999,998]}]}}`)
		case collection + "/points":
			if string(a["ids"]) != `["550e8400-e29b-41d4-a716-446655440000"]` {
				t.Error("wrong detail id")
			}
			io.WriteString(w, `{"status":"ok","result":[{"id":"550e8400-e29b-41d4-a716-446655440000","payload":{"note":"说明","n":9007199254740993}}]}`)
		default:
			t.Error("unexpected operation")
		}
	}))
	defer mock.Close()
	roots := x509.NewCertPool()
	roots.AddCert(mock.Certificate())
	v, err := newQdrant(mock.Listener.Addr().String(), agentwire.DatabaseEndpoint{Password: "test-credential"}, &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	defer v.close()
	if info, err := v.open(t.Context()); err != nil || !info.ReadOnly || info.Product != "Qdrant" {
		t.Fatalf("open: %v", err)
	}
	q := vectorTestRequest("collections", "")
	q.Search = "DOC"
	q.Limit = 1
	if r := vectorTestRead(t, v, q); !r.More || vectorTestCell(r, 0, 0) != "docs" {
		t.Fatal("list filtering")
	}
	meta := vectorTestRead(t, v, vectorTestRequest("describe", ""))
	if len(meta.Rows) != 4 || vectorTestCell(meta, 0, 0) != "dense" || vectorTestCell(meta, 1, 0) != "multi" || vectorTestCell(meta, 2, 0) != "sparse" || vectorTestCell(meta, 3, 0) != "payload" {
		t.Fatal("missing vector types")
	}
	browse := vectorTestRead(t, v, vectorTestRequest("browse", `{"after":"18446744073709551614"}`))
	if !browse.More || len(browse.Objects) != 1 || browse.Objects[0].Name != "18446744073709551615" || !strings.Contains(vectorTestCell(browse, 0, 2), "9007199254740993") {
		t.Fatal("lossy pagination")
	}
	result := vectorTestRead(t, v, vectorTestRequest("search", `{"field":"dense","vector":[1,0,0,0],"filter":"{\"must\":[]}"}`))
	if vectorTestCell(result, 0, 1) != "0.87001" || strings.Contains(vectorTestCell(result, 0, 2), "999") {
		t.Fatal("wrong search fields")
	}
	point := vectorTestRead(t, v, vectorTestRequest("detail", `{"id":"550e8400-e29b-41d4-a716-446655440000"}`))
	if !strings.Contains(vectorTestCell(point, 0, 2), "9007199254740993") {
		t.Fatal("detail metadata precision")
	}
	for _, bad := range []string{
		`{"field":"dense","vector":[1,2]}`, `{"field":"tokens","vector":[1,0]}`,
		`{"field":"dense","vector":[null,0,0,0]}`, `{"field":"dense","vector":[1e200,0,0,0]}`,
		`{"field":"dense","vector":[0,0,0,0]}`, `{"field":"dense","metric":"L2","vector":[1,0,0,0]}`,
	} {
		before := requests.Load()
		if _, err := v.run(t.Context(), vectorTestRequest("search", bad), false); err == nil || requests.Load() != before+1 {
			t.Fatal("invalid vector sent to search API")
		}
	}
}

func TestQdrantDefaultVectorAndFilterValidation(t *testing.T) {
	var read atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/collections/docs" {
			fmt.Fprint(w, `{"status":"ok","result":{"status":"green","config":{"params":{"vectors":{"size":2,"distance":"Euclid"}}}}}`)
			return
		}
		read.Add(1)
		var a map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&a) != nil || a["using"] != nil || r.URL.Path != "/collections/docs/points/query" {
			t.Error("unexpected default vector request")
		}
		io.WriteString(w, `{"status":"ok","result":{"points":[]}}`)
	}))
	defer mock.Close()
	v, err := newQdrant(mock.Listener.Addr().String(), agentwire.DatabaseEndpoint{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer v.close()
	if len(vectorTestRead(t, v, vectorTestRequest("search", `{"vector":[1,2]}`)).Rows) != 0 {
		t.Fatal("unexpected match")
	}
	for _, wrong := range []string{`{"after":"-1"}`, `{"after":"18446744073709551616"}`, `{"filter":"{\"query\":[1]}"}`, `{"filter":"null"}`} {
		if _, err := v.run(t.Context(), vectorTestRequest("browse", wrong), true); err == nil {
			t.Fatal("unsafe filter or id accepted")
		}
	}
	if read.Load() != 1 {
		t.Fatal("sent invalid request")
	}
}
