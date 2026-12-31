package dbnative

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func influxTestV2(t testing.TB, handler http.HandlerFunc) *httpAdapter {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	h := newHTTP(server.Listener.Addr().String(), agentwire.DatabaseEndpoint{Engine: "influxdb", User: "org 1", Password: "token-123"}, nil)
	h.v2 = true
	t.Cleanup(h.close)
	return h
}

func TestInfluxBucketsProgress(t *testing.T) {
	for _, scenario := range []string{"repeated", "overlap", "oversized"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			h := influxTestV2(t, func(w http.ResponseWriter, r *http.Request) {
				page := int(calls.Add(1))
				if page > 2 {
					w.WriteHeader(400)
					return
				}
				params := r.URL.Query()
				if params.Get("org") != "org 1" || params.Get("offset") != strconv.Itoa((page-1)*100) || params.Get("limit") != "100" || r.Header.Get("Authorization") != "Token token-123" {
					t.Error("incorrect bucket page request")
				}
				count, start := 100, 0
				if scenario == "oversized" {
					count = 101
				}
				if scenario == "overlap" && page == 2 {
					count, start = 4, 99
				}
				var buckets []map[string]string
				for i := range count {
					buckets = append(buckets, map[string]string{"name": fmt.Sprintf("bucket%03d", start+i)})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"buckets": buckets})
			})
			res, err := h.influx(t.Context(), p.DBRequest{Action: "catalogs", Limit: 2, Offset: 99}, true)
			if scenario == "overlap" {
				if err != nil || len(res.Objects) != 2 || !res.More || res.Objects[0].Name != "bucket099" || res.Objects[1].Name != "bucket100" {
					t.Fatal("bucket page lost ordering or repeated entries", res.Objects, err)
				}
			} else if err == nil || calls.Load() > 2 || scenario == "oversized" && calls.Load() != 1 {
				t.Fatalf("non-progressing page not rejected promptly: %d calls, %v", calls.Load(), err)
			}
		})
	}
}

func TestFluxRowLimitAndErrors(t *testing.T) {
	header := ",result,table,_value\n"
	body := header + ",_result,0,\"a,b\nc\"\n,result,table,other\n" + strings.Repeat(",_result,1,b\n", p.DatabasePageLimit)
	for _, tt := range []struct{ scenario, tail string }{
		{"valid", ""}, {"late-error", ",error,reference\n,token-123,0\n"}, {"late-malformed", ",\"not closed\n"},
		{"too-wide", ",result," + strings.Repeat("val,", 5000) + "last\n"},
	} {
		t.Run(tt.scenario, func(t *testing.T) {
			h := influxTestV2(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body+tt.tail) })
			rows, err := h.flux(t.Context(), p.DBRequest{Action: "nativeRead", SQL: "buckets()"})
			if tt.scenario != "valid" {
				if err == nil || strings.Contains(err.Error(), "token-123") || strings.Contains(err.Error(), "_result") {
					t.Fatalf("late failure undisclosed or response exposed: err present %v", err != nil)
				}
				return
			}
			if err != nil || !rows.Truncated || len(rows.Rows) != p.DatabasePageLimit || len(rows.Columns) != 4 ||
				rows.Columns[0].Name != "_value" || *rows.Rows[0][0] != "a,b\nc" || rows.Rows[1][0] != nil || *rows.Rows[1][1] != "b" {
				t.Fatal("CSV quoting, column changes or truncation failed", err)
			}
		})
	}
}

func TestInfluxSharedMetadataBudget(t *testing.T) {
	// Both HTTP responses are small. Repeating a wide series tag or a
	// packed field name on every row would exceed the Agent frame limit.
	large := strings.Repeat("a", 32768)
	v1 := `{"results":[{"series":[{"name":"events","columns":["v"],"tags":{"tag":"` + large + `"},"values":[` + strings.Repeat("[1],", 99) + `[1]]},{"columns":["v"],"values":[[1]]}]}]}`
	var v2 strings.Builder
	v2.WriteString(",result,table," + large)
	for i := range 130 {
		fmt.Fprintf(&v2, ",f%d", i)
	}
	v2.WriteString("\n" + strings.Repeat(",_result,0,v"+strings.Repeat(",1", 130)+"\n", 100))
	h := influxTestV2(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/query" {
			_, _ = io.WriteString(w, v1)
			return
		}
		_, _ = io.WriteString(w, v2.String())
	})
	for _, v2 := range []bool{false, true} {
		h.v2 = v2
		sql := "SELECT * FROM events"
		if v2 {
			sql = "buckets()"
		}
		if _, err := h.influx(t.Context(), p.DBRequest{Action: "nativeRead", SQL: sql}, true); !errors.Is(err, errInfluxSize) {
			t.Errorf("v2=%v: missing projection bound: %v", v2, err)
		}
	}
	if !boundedFluxColumns([]byte("a,\"" + strings.Repeat("x,\n", 5000) + "\"\n")) {
		t.Fatal("counted delimiters inside a quoted string")
	}
}

func TestInfluxQLBoundedResponse(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"many-series", `{"results":[{"series":[` + strings.Repeat(`{},`, 130000) + `{}]}]}`},
		{"many-results", `{"results":[` + strings.Repeat(`{},`, 130000) + `{}]}`},
		{"many-values", `{"results":[{"series":[{"columns":["v"],"values":[` + strings.Repeat(`[],`, 130000) + `[]]}]}]}`},
		{"nested", `{"results":[{"series":[{"columns":["v"],"values":` + strings.Repeat("[", 40) + strings.Repeat("]", 40) + `}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := influxTestV2(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, tc.body) })
			h.v2 = false
			_, err := h.influx(t.Context(), p.DBRequest{Action: "nativeRead", SQL: "SELECT * FROM events"}, true)
			if !errors.Is(err, errInfluxSize) {
				t.Fatal("unbounded JSON expansion", err)
			}
		})
	}
}

func TestInfluxErrorDoesNotEchoOrReturnPartialData(t *testing.T) {
	const secret = "private-query-value"
	for _, tc := range []struct {
		name   string
		v2     bool
		status int
		body   string
	}{
		{"error", false, 200, `{"error":"private-query-value"}`},
		{"late", false, 200, `{"results":[{"series":[{"columns":["v"],"values":[[1]]}]},{"error":"private-query-value"}]}`},
		{"invalid", false, 200, `{"results":[{"series":[{"columns":["v"],"values":[[1]]}]}]} {"error":"private-query-value"}`},
		{"influx-http", false, 400, secret},
		{"flux-http", true, 400, secret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := influxTestV2(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			h.v2 = tc.v2
			sql := "SELECT * FROM events"
			if tc.v2 {
				sql = "buckets()"
			}
			res, err := h.influx(t.Context(), p.DBRequest{Action: "nativeRead", SQL: sql}, true)
			if err == nil || strings.Contains(err.Error(), secret) || len(res.Rows) != 0 {
				t.Fatalf("leaked server response or partial rows: err present %v, rows %d", err != nil, len(res.Rows))
			}
		})
	}
}

func TestInfluxCatalogShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		v2   bool
		body string
	}{
		{"too-wide", false, `{"results":[{"series":[{"columns":[` + strings.Repeat(`"x",`, influxColumnLimit) + `"name"],"values":[]}]}]}`},
		{"duplicate-name", false, `{"results":[{"series":[{"columns":["name","name"],"values":[["db","db"]]}]}]}`},
		{"missing-name", false, `{"results":[{"series":[{"columns":["v"],"values":[["db"]]}]}]}`},
		{"invalid-row", false, `{"results":[{"series":[{"columns":["name"],"values":[["db"],[]]}]}]}`},
		{"duplicate-value", true, ",result,table,_value,_value\n,_result,0,x,y\n"},
		{"invalid-flux-row", true, ",result,table,_value\n,_result,0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := influxTestV2(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, tc.body) })
			h.v2 = tc.v2
			page, err := h.influx(t.Context(), p.DBRequest{Action: "objects", ObjectType: "MEASUREMENT", Catalog: "test", Limit: 10}, true)
			if err == nil || len(page.Objects) > 0 {
				t.Fatalf("accepted invalid catalog shape: %d names", len(page.Objects))
			}
		})
	}
}

func TestInfluxQLValidResponses(t *testing.T) {
	h := influxTestV2(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "SHOW RETENTION POLICIES":
			_, _ = io.WriteString(w, `{"results":[{"statement_id":0,"series":[{"columns":["duration","name","default"],"values":[["48h","old",false],["1h","live",true]]}]}]}`)
		case "SHOW MEASUREMENTS":
			_, _ = io.WriteString(w, `{"results":[{"statement_id":0}]}`)
		default:
			_, _ = io.WriteString(w, `{"results":[{"statement_id":0,"series":[{"name":"events","columns":["n","tag"],"values":[[18446744073709551615,"[[[,,,{\"\"}"]]}]}]}`)
		}
	})
	h.v2 = false
	q := p.DBRequest{Action: "objects", Catalog: "test", ObjectType: "RETENTION POLICY", Limit: 1}
	res, err := h.influx(t.Context(), q, true)
	if err != nil || len(res.Objects) != 1 || res.Objects[0].Name != "live" || !res.More {
		t.Fatal("retention policy catalog changed", err)
	}
	q.ObjectType = "MEASUREMENT"
	res, err = h.influx(t.Context(), q, true)
	if err != nil || len(res.Objects) != 0 || res.More {
		t.Fatal("empty measurement catalog changed", err)
	}
	res, err = h.influx(t.Context(), p.DBRequest{Action: "nativeRead", SQL: "SELECT * FROM events"}, true)
	if err != nil || len(res.Rows) != 1 || len(res.Rows[0]) != 2 || *res.Rows[0][0] != "18446744073709551615" || *res.Rows[0][1] != `[[[,,,{""}` {
		t.Fatal("numeric precision or escaping changed", err)
	}
}

func BenchmarkFluxLargePage(b *testing.B) {
	response := ",result,table,_value\n" + strings.Repeat(",_result,0,1234\n", 100000)
	h := influxTestV2(b, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, response) })
	b.ReportAllocs()
	for b.Loop() {
		res, err := h.flux(b.Context(), p.DBRequest{Action: "nativeRead", SQL: "buckets()"})
		if err != nil || !res.Truncated || len(res.Rows) != p.DatabasePageLimit {
			b.Fatal("truncation failed", err)
		}
	}
}
