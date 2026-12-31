package dbnative

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"work-studio/internal/agentwire"
)

func TestProductDetection(t *testing.T) {
	for _, c := range []struct{ info, engine, name, version string }{
		{"redis_version:7.4.1\r\n", "redis", "Redis", "7.4.1"},
		{"valkey_version:8.1.3\r\nserver_name:valkey\r\nredis_version:7.2.4", "redis", "Valkey", "8.1.3"},
		{"", "valkey", "Valkey", ""},
		{"redis_version:7.2.4\nserver_name:valkey", "valkey", "Valkey", ""},
	} {
		if n, v := redisProduct(c.info, c.engine); n != c.name || v != c.version {
			t.Errorf("unexpected identity %s %s", n, v)
		}
	}
	for _, c := range []struct{ distribution, engine, product string }{
		{"", "elasticsearch", "Elasticsearch"},
		{"opensearch", "opensearch", "OpenSearch"},
		{"opensearch", "elasticsearch", "OpenSearch"},
		{"", "opensearch", ""},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"version":{"number":"2.19.3","distribution":%q}}`, c.distribution)
		}))
		h := newHTTP(strings.TrimPrefix(server.URL, "http://"), agentwire.DatabaseEndpoint{Engine: c.engine}, nil)
		info, err := h.open(t.Context())
		h.close()
		server.Close()
		if (err != nil) != (c.product == "") || info.Product != c.product {
			t.Errorf("%+v got product %s and error %v", c, info.Product, err)
		}
	}
}
