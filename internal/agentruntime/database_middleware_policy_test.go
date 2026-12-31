package agentruntime

import (
	"encoding/json"
	"errors"
	"testing"

	"work-studio/internal/agentwire"
	"work-studio/internal/dbdrivers"
	p "work-studio/pkg/agentprotocol"
)

func TestMiddlewarePolicyMatchesBuiltinDrivers(t *testing.T) {
	current := DatabaseConfig{Enabled: true}.policy()
	for _, d := range dbdrivers.Builtins() {
		if current.SupportsNative(d.Engine) != (d.Kind == "builtin") {
			t.Fatalf("catalog mismatch %s", d.ID)
		}
	}
	if current.SupportsNative("kaf") || current.SupportsNative("") {
		t.Fatal("partial native engine match")
	}
	legacy := p.DatabasePolicy{}
	if err := json.Unmarshal([]byte(`{"enabled":true}`), &legacy); err != nil || legacy.SupportsNative("kafka") {
		t.Fatal("unexpected legacy capability")
	}
	raw, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	var copy p.DatabasePolicy
	if err = json.Unmarshal(raw, &copy); err != nil || copy != *current {
		t.Fatal("native policy not comparable or lost in transit")
	}
}

func TestMiddlewareHostPolicyBeforeDial(t *testing.T) {
	r := &Runtime{}
	r.config.Database = DatabaseConfig{Enabled: true, AllowedHosts: []string{"[::1]:8848"}}
	seen := 0
	stop := errors.New("request stopped before dial")
	h := &DatabaseExecutor{target: func(e agentwire.DatabaseEndpoint) (string, error) {
		seen++
		if _, err := r.databaseTarget("test", e); err != nil {
			return "", err
		}
		if e.Host != "::1" {
			t.Fatal("brackets persisted into target check")
		}
		return "", stop
	}}
	for _, host := range []string{"[::1]", "::1", "[::2]", "[foo]", "[::1]:8848"} {
		_, _, err := h.dial(t.Context(), agentwire.DatabaseEndpoint{Engine: "nacos", DriverID: "nacos@builtin", Host: host, Port: 8848})
		if err == nil || errors.Is(err, stop) != (host == "[::1]" || host == "::1") {
			t.Fatalf("host %q: %v", host, err)
		}
	}
	if seen != 3 {
		t.Fatal("malformed brackets reached target policy")
	}
}
