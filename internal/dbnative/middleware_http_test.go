package dbnative

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	p "work-studio/pkg/agentprotocol"
)

func TestMiddlewareTransport(t *testing.T) {
	const private = "private-response-value"
	var followed atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed.Store(true) }))
	defer other.Close()
	entered := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, other.URL+"?key="+private, http.StatusTemporaryRedirect)
		case "/denied":
			http.Error(w, private, http.StatusForbidden)
		case "/error":
			http.Error(w, private, http.StatusInternalServerError)
		case "/broken":
			fmt.Fprintf(w, `{"secret":"%s"`, private)
		case "/big":
			w.(http.Flusher).Flush()
			fmt.Fprint(w, strings.Repeat("x", middlewareBodyLimit+10))
		case "/slow":
			close(entered)
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	defer srv.Close()
	trust := x509.NewCertPool()
	trust.AddCert(srv.Certificate())
	h, err := newMiddlewareHTTP(srv.Listener.Addr().String(), &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: trust})
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	h.token = "header-secret-string"
	var out struct{ Ok bool }
	if err = h.read(t.Context(), "/ok", nil, &out); err != nil || !out.Ok {
		t.Fatalf("verified TLS request failed %v", err)
	}
	for _, path := range []string{"/redirect", "/denied", "/error", "/broken", "/big"} {
		err = h.read(t.Context(), path, nil, &out)
		if err == nil || strings.Contains(err.Error(), private) || strings.Contains(err.Error(), h.token) {
			t.Fatalf("unsafe diagnostic for %s", path)
		}
		if path == "/denied" && !errors.Is(err, errMiddlewareDenied) || path == "/big" && !errors.Is(err, errMiddlewareLimit) {
			t.Errorf("%s: %v", path, err)
		}
	}
	if followed.Load() {
		t.Fatal("redirect followed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.read(ctx, "/slow", nil, &out) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err = <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("request did not stop")
	}
}

func TestMiddlewareArgumentsAndBoundedLists(t *testing.T) {
	for _, bad := range []p.DBRequest{
		{Action: "query", SQL: "summary"}, {Action: "pooledRead", SQL: "summary"}, {Action: "validate", SQL: "custom"},
		{Action: "nativeRead", SQL: "summary", Catalog: "other"}, {Action: "nativeRead", SQL: "queues", Search: "bad\nheader"},
		{Action: "nativeRead", SQL: "summary", Params: []*string{nil}}, {Action: "nativeRead", SQL: "summary", Cursor: "bad"},
		{Action: "nativeRead", SQL: "summary", Offset: -1}, {Action: "nativeRead", SQL: "summary", Offset: 1000001},
		{Action: "nativeRead", SQL: "summary", Table: strings.Repeat("x", 513)},
	} {
		if _, err := middlewareQuery(bad); err == nil {
			t.Errorf("accepted invalid %s request", bad.Action)
		}
	}
	var items middlewareItems[struct{}]
	raw := "[" + strings.Repeat("{},", middlewareItemLimit) + "{}]"
	if err := json.Unmarshal([]byte(raw), &items); !errors.Is(err, errMiddlewareLimit) {
		t.Fatalf("unbounded empty items: %v", err)
	}
	var value middlewareScalar
	if err := json.Unmarshal([]byte(`{"private":1}`), &value); err == nil {
		t.Fatal("accepted compound object as a scalar")
	}
	h := middlewareHTTP{}
	page, err := h.paged(p.DBRequest{Offset: 1, Limit: 2}, []string{"n"}, func(page, size int) ([][]any, int, error) {
		from := (page - 1) * size
		return [][]any{{from}, {from + 1}}, 5, nil
	})
	if err != nil || !page.More || len(page.Rows) != 2 || *page.Rows[0][0] != "1" || *page.Rows[1][0] != "2" {
		t.Fatalf("unaligned pagination: %+v %v", page, err)
	}
}
