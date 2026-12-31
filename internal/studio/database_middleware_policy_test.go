package studio

import (
	"crypto/tls"
	"strings"
	"testing"
	"time"

	"work-studio/internal/agentwire"
	p "work-studio/pkg/agentprotocol"
)

func TestNativeClientRequiresAgentCapabilityBeforeDispatch(t *testing.T) {
	id := p.ID()
	client := agentwire.NewClient("https://localhost", id, "", nil, tls.Certificate{})
	defer client.Close()
	policy := &p.DatabasePolicy{Enabled: true, Pooled: true}
	link := &agentSession{ctx: t.Context(), ready: true, client: client, dbPolicy: policy}
	link.last.Store(time.Now().Unix())
	s := &Studio{agents: &agentConnections{sessions: map[string]*agentSession{id: link}}}
	reserve := func(operation, engine string) error {
		req := agentwire.DatabaseRequest{Operation: operation, SessionID: p.ID(), Endpoint: &agentwire.DatabaseEndpoint{
			Engine: engine, DriverID: engine + "@builtin", User: "user", Password: "must-not-be-routed",
		}}
		_, err := s.reserveDatabase(id, "", "", p.ID(), req, &databasePending{})
		return err
	}
	added := []string{"kafka", "rabbitmq", "rocketmq", "nacos", "qdrant", "milvus", "neo4j", "valkey", "opensearch"}
	for _, engine := range added {
		for _, caps := range []string{"", "redis,mongodb", "redis," + engine + "-legacy"} {
			policy.NativeEngines = caps
			for _, operation := range []string{"open", "test"} {
				err := reserve(operation, engine)
				if err == nil || !strings.Contains(err.Error(), "升级") || strings.Contains(err.Error(), "must-not-be-routed") {
					t.Fatalf("accepted or exposed credentials for %s on unsupported Agent", engine)
				}
			}
		}
	}
	policy.NativeEngines = "valkey,opensearch"
	if err := reserve("test", "redis"); err == nil {
		t.Fatal("ignored an explicit client list without Redis")
	}
	if len(link.dbPending) != 0 || len(link.databases) != 0 {
		t.Fatal("unsupported Agent reserved dispatch state")
	}
	policy.NativeEngines = "redis," + strings.Join(added, ",")
	for _, engine := range added {
		if err := reserve("open", engine); err != nil {
			t.Fatal(err)
		}
	}
	policy.NativeEngines = ""
	for _, engine := range []string{"redis", "mongodb", "elasticsearch", "influxdb", "postgresql"} {
		if err := reserve("test", engine); err != nil {
			t.Fatalf("legacy %s: %v", engine, err)
		}
	}
}

func TestMiddlewareProfileHost(t *testing.T) {
	base := DatabaseProfile{Name: "metrics", AgentID: "local", Engine: "nacos", DriverID: "nacos@builtin", Host: "[2001:db8::1]", Port: 8848}
	if err := base.normalize(); err != nil || base.Host != "2001:db8::1" || !base.ReadOnly {
		t.Fatal("IPv6 normalization", base.Host, err)
	}
	for _, host := range []string{"[host]", "[127.0.0.1]", "[::1", "::1]", "[[::1]]", "[::1]:80", "[::1%zone]", "[]", "[::1]/other"} {
		v := base
		v.Host = host
		if err := v.normalize(); err == nil {
			t.Errorf("accepted invalid bracketed address %q", host)
		}
	}
}
