package dbnative

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func TestDenseFloat32Limits(t *testing.T) {
	schema := vectorSchema{fields: []vectorField{{kind: "dense", dimension: 4, metric: "Cosine"}}}
	for _, raw := range []string{"[1e-400,1,0,0]", "[-1e-400,1,0,0]", "[1e-46,1,0,0]", "[3.4028236e38,1,0,0]"} {
		if _, err := schema.dense(vectorOptions{Vector: json.RawMessage(raw)}); err == nil {
			t.Errorf("accepted out-of-range component %s", raw)
		}
	}
	raw := "[3.4028235e38,1e-45,-0.00e-400,0e+20]"
	v, err := schema.dense(vectorOptions{Vector: json.RawMessage(raw)})
	if err != nil || len(v) != 4 || v[0] != math.MaxFloat32 || v[1] != math.SmallestNonzeroFloat32 || v[2] != 0 || !math.Signbit(float64(v[2])) || v[3] != 0 {
		t.Fatal("valid float32 boundary rejected or changed", err, v)
	}
}

func TestVectorReadGuard(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count.Add(1); w.WriteHeader(405) }))
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	for _, factory := range []struct {
		engine string
		mk     func() (adapter, error)
	}{
		{"qdrant", func() (adapter, error) { return newQdrant(addr, agentwire.DatabaseEndpoint{}, nil) }},
		{"milvus", func() (adapter, error) { return newMilvus(addr, agentwire.DatabaseEndpoint{}, nil) }},
	} {
		t.Run(factory.engine, func(t *testing.T) {
			client, err := factory.mk()
			if err != nil {
				t.Fatal(err)
			}
			defer client.close()
			for _, q := range []p.DBRequest{
				{Action: "query", SQL: "collections"}, {Action: "pooledRead", SQL: "collections"},
				{Action: "nativeRead", SQL: "collections", Table: "other"}, {Action: "validate", SQL: "collections"},
				{Action: "nativeRead", SQL: "collections", Edits: []p.DBGridEdit{{}}},
				{Action: "nativeRead", SQL: "describe", Table: "../delete"},
				{Action: "nativeRead", SQL: "describe", Table: "%2e%2e"},
				{Action: "nativeRead", SQL: "browse", Table: "docs", Catalog: "other"},
				{Action: "nativeRead", SQL: "browse", Table: "docs", Schema: "other"},
				{Action: "nativeRead", SQL: "browse", Table: "docs", Cursor: "expired"},
				{Action: "nativeRead", SQL: "browse", Table: "docs", ObjectType: "text"},
				{Action: "nativeRead", SQL: "browse", Table: "docs", Search: "ignored"},
				vectorTestRequest("POST /collections/x", ""), vectorTestRequest("upsert", ""),
				vectorTestRequest("search", `{"params":{"mode":"write"}}`),
				vectorTestRequest("browse", `{"path":"https://example.invalid"}`),
				vectorTestRequest("browse", `{"id":"other"}`),
				vectorTestRequest("detail", `{}`),
				vectorTestRequest("search", `{"filter":"x"}`),
				vectorTestRequest("browse", `{} {}`),
			} {
				if _, err := client.run(t.Context(), q, false); err == nil || count.Load() != 0 {
					t.Fatalf("unexpected network dispatch for %s", q.SQL)
				}
			}
		})
	}
	if _, err := newQdrant(addr, agentwire.DatabaseEndpoint{Password: "key\nx"}, nil); err == nil {
		t.Fatal("invalid API key accepted")
	}
	if _, err := newMilvus(addr, agentwire.DatabaseEndpoint{Password: "secret"}, nil); err == nil {
		t.Fatal("ignored incomplete credentials")
	}
	if _, err := newMilvus(addr, agentwire.DatabaseEndpoint{Database: "a/b"}, nil); err == nil {
		t.Fatal("invalid database accepted")
	}
}

func TestVectorSecretsLimitsAndRedirects(t *testing.T) {
	const secret = "private-credential"
	var redirected atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Store(true) }))
	defer other.Close()
	for _, kind := range []string{"redirect", "oversize", "nested", "status", "malformed", "service", "credential"} {
		t.Run(kind, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch kind {
				case "redirect":
					http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
				case "oversize":
					w.Header().Set("Content-Length", "4194304")
					w.WriteHeader(200)
				case "nested":
					io.WriteString(w, strings.Repeat("[", 33)+strings.Repeat("]", 33))
				case "status":
					http.Error(w, secret, 403)
				case "malformed":
					io.WriteString(w, secret)
				case "service":
					io.WriteString(w, `{"code":500,"message":"private-credential"}`)
				case "credential":
					io.WriteString(w, `{"status":"ok","result":{"points":[{"id":2,"payload":{"echo":"private-credential"}}]}}`)
				}
			}))
			defer srv.Close()
			e := agentwire.DatabaseEndpoint{Password: secret}
			a, err := newQdrant(srv.Listener.Addr().String(), e, nil)
			if kind == "service" {
				a.close()
				e.User = "mock"
				a, err = newMilvus(srv.Listener.Addr().String(), e, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			if kind == "credential" {
				_, err = a.run(t.Context(), vectorTestRequest("browse", ""), false)
			} else {
				_, err = a.open(t.Context())
			}
			if err == nil || strings.Contains(err.Error(), secret) || redirected.Load() {
				t.Fatal("sensitive or redirected response accepted")
			}
		})
	}
}

func TestVectorCancel(t *testing.T) {
	entered, done := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(done)
	}))
	defer srv.Close()
	client, err := newQdrant(srv.Listener.Addr().String(), agentwire.DatabaseEndpoint{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, e := client.open(ctx); result <- e }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("request never sent")
	}
	cancel()
	select {
	case e := <-result:
		if !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("request did not cancel")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("socket still open")
	}
}
