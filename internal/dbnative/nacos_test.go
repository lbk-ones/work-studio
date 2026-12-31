package dbnative

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func TestNacosReadOnly(t *testing.T) {
	const token = "fake-private-token"
	const password = "secret + &/value"
	var logins, requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		if q.Has("accessToken") || q.Has("password") || r.Header.Get("Authorization") != "" {
			t.Error("credentials in unexpected place")
		}
		if r.URL.Path == "/nacos/v3/auth/user/login" {
			logins.Add(1)
			if r.Method != "POST" || r.PostFormValue("username") != "test" || r.PostFormValue("password") != password || r.Header.Get("accessToken") != "" {
				t.Error("bad login form")
			}
			fmt.Fprint(w, `{"accessToken":"fake-private-token","tokenTtl":3600}`)
			return
		}
		if r.Method != "GET" {
			t.Errorf("unexpected HTTP method %s", r.Method)
		}
		if r.URL.Path == nacosAdmin+"core/state" {
			fmt.Fprint(w, `{"version":"3.1.1","auth_enabled":true,"startup_mode":"standalone","password":"unwanted"}`)
			return
		}
		if r.Header.Get("accessToken") != token || q.Get("namespaceId") != "public" {
			t.Error("bad auth or namespace")
		}
		switch r.URL.Path {
		case nacosAdmin + "cs/config/list":
			if q.Get("pageNo") != "1" || q.Get("pageSize") != "1" {
				t.Error("unexpected page")
			}
			if q.Get("search") != "" && (q.Get("dataId") != "*my&app*" || q.Get("groupName") != "team") {
				t.Error("not escaped or filtered")
			}
			fmt.Fprint(w, `{"code":0,"data":{"pageItems":[{"dataId":"my&app","groupName":"team","type":"yaml","appName":"fake-private-token","content":"sensitive-body","md5":"sensitive-body","createTime":1700000000000}],"totalCount":2,"pageNumber":1}}`)
		case nacosAdmin + "ns/service/list":
			if q.Get("serviceNameParam") != "app" {
				http.Error(w, "not allowed sensitive-body", http.StatusForbidden)
				return
			}
			if q.Get("groupNameParam") != "g" || q.Get("withInstances") != "false" {
				t.Error("missing service group")
			}
			fmt.Fprint(w, `{"code":0,"data":{"pageItems":[{"name":"app","groupName":"g","clusterCount":1,"ipCount":2,"healthyInstanceCount":"1","triggerFlag":"false","metadata":{"secret":"sensitive-body"}}],"totalCount":1}}`)
		case nacosAdmin + "ns/instance/list":
			if q.Get("groupName") != "DEFAULT_GROUP" || q.Get("serviceName") != "app&other" || q.Get("healthyOnly") != "false" {
				t.Error("instance filter mismatch")
			}
			fmt.Fprint(w, `{"code":0,"data":[{"ip":"10.0.0.1","port":8080},{"ip":"10.0.0.2","port":8181,"healthy":false,"enabled":true,"ephemeral":false,"metadata":{"token":"sensitive-body"}}]}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	a, err := newNacos(srv.Listener.Addr().String(), agentwire.DatabaseEndpoint{User: "test", Password: password}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	info, err := a.open(t.Context())
	if err != nil || info.Product != "Nacos" || info.Catalog != "public" || !info.ReadOnly {
		t.Fatalf("Nacos open: %v", err)
	}
	if _, err = a.run(t.Context(), p.DBRequest{Action: "validate"}, true); err != nil {
		t.Fatal(err)
	}
	read := func(q p.DBRequest) p.DBResponse {
		t.Helper()
		q.Action = "nativeRead"
		data, err := a.run(t.Context(), q, false)
		if err != nil || len(data.Rows) != 1 || data.Cursor != "" {
			t.Fatalf("%s: %v", q.SQL, err)
		}
		encoded, _ := json.Marshal(data)
		for _, secret := range []string{token, password, "sensitive-body", "unwanted"} {
			if strings.Contains(string(encoded), secret) {
				t.Fatalf("%s leaked sensitive values", q.SQL)
			}
		}
		return data
	}
	summary := read(p.DBRequest{SQL: "summary"})
	if summary.Message == "" || *summary.Rows[0][2] != "2" || summary.Rows[0][3] != nil {
		t.Fatal("missing partial permissions hint")
	}
	configs := read(p.DBRequest{SQL: "configs", Schema: "team", Search: "my&app", Limit: 1})
	if !configs.More || *configs.Rows[0][0] != "my&app" || *configs.Rows[0][3] != "（已隐藏）" {
		t.Fatal("config projection")
	}
	services := read(p.DBRequest{SQL: "services", Schema: "g", Search: "app"})
	if *services.Rows[0][3] != "2" || *services.Rows[0][4] != "1" {
		t.Fatal("service counts")
	}
	instances := read(p.DBRequest{SQL: "instances", Table: "app&other", Search: ".2"})
	if *instances.Rows[0][0] != "10.0.0.2" || *instances.Rows[0][3] != "false" {
		t.Fatal("instance state")
	}
	if logins.Load() != 1 {
		t.Fatal("token not reused")
	}
	a.(*nacosAdapter).expiry = time.Now().Add(-time.Second)
	read(p.DBRequest{SQL: "services", Schema: "g", Search: "app"})
	if logins.Load() != 2 {
		t.Fatal("expired token not renewed")
	}
	before := requests.Load()
	for _, bad := range []p.DBRequest{
		{Action: "query", SQL: "summary"}, {Action: "nativeRead", SQL: "instances"}, {Action: "nativeRead", SQL: "configs", Table: "private"},
		{Action: "nativeRead", SQL: "/nacos/v3/admin/cs/config"}, {Action: "nativeRead", SQL: "summary", Schema: "x"},
	} {
		if _, err := a.run(t.Context(), bad, false); err == nil {
			t.Fatal("invalid action accepted")
		}
	}
	if requests.Load() != before {
		t.Fatal("network access for rejected action")
	}
}

func TestNacosWrappedStateRequiresCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":0,"data":{"version":"3.1.1","auth_enabled":"true"}}`)
	}))
	defer srv.Close()
	c, err := newNacos(srv.Listener.Addr().String(), agentwire.DatabaseEndpoint{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if _, err = c.open(t.Context()); !errors.Is(err, errMiddlewareDenied) {
		t.Fatal(err)
	}
}
