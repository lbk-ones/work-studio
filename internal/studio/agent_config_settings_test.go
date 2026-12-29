package studio

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"work-studio/internal/agentruntime"
)

func TestRemoteAgentConfigFields(t *testing.T) {
	data := []byte(`{
        "agentId":"private-id",
        "password":"private-password",
        "controllers":{"other":"private-credential"},
        "controllerCertificates":{"other":"private-cert"},
        "listen":"127.0.0.1:123",
        "tlsCertFile":"server.crt","tlsKeyFile":"server.key",
        "shell":{"allowlist":{"logs":["/bin/example","private-argument"]},"future":true},
        "database":{"java":"/private-java","allowedHosts":null,"future":"private-policy"},
        "custom":{"large":9007199254740993,"secret":"private-setting"}
    }`)
	var cfg agentruntime.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	editable := editableAgentSettings(cfg)
	view, err := json.Marshal(editable)
	if err != nil || bytes.Contains(view, []byte("private-")) || bytes.Contains(view, []byte("null")) ||
		!bytes.Contains(view, []byte(`"maxConcurrency":1`)) || !bytes.Contains(view, []byte(`"maxSessions":12`)) {
		t.Fatal("did not return just non-sensitive editable settings with effective defaults", err)
	}
	fields, err := parseAgentConfig(data, false)
	if err != nil {
		t.Fatal(err)
	}
	change := bytes.Replace(view, []byte(`"maxConcurrency":1`), []byte(`"maxConcurrency":42`), 1)
	change = bytes.Replace(change, []byte(`"workDir":""`), []byte(`"workDir":"/srv/work"`), 1)
	change = bytes.Replace(change, []byte(`"authorizedDirectories":{}`), []byte(`"authorizedDirectories":{"test":"/srv/work-old"}`), 1)
	next, err := mergeAgentSettings(fields, editable, change, "/srv/agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(next, &cfg); err != nil || cfg.MaxConcurrency != 42 || cfg.WorkDir != "/srv/work" ||
		cfg.Directories["test"] != "/srv/work-old" || cfg.Password != "private-password" || cfg.Controllers["other"] != "private-credential" ||
		cfg.ControllerCertificates["other"] != "private-cert" || cfg.Database.Java != "/private-java" ||
		cfg.Shell.Allowlist["logs"][1] != "private-argument" || !bytes.Contains(next, []byte("9007199254740993")) ||
		!bytes.Contains(next, []byte("private-policy")) || !bytes.Contains(next, []byte("private-setting")) {
		t.Fatal("merging editable fields changed private or unknown configuration", err)
	}
}

func TestRemoteAgentConfigValidation(t *testing.T) {
	for _, input := range []string{
		`[]`, `{}{}`, `{"password":"first","password":"second"}`, `{"password":"first","Password":"second"}`,
		`{"database":{"JAVA":"/other"}}`, `{"shell":{"enabled":true,"enabled":false}}`,
	} {
		if _, err := parseAgentConfig([]byte(input), false); err == nil {
			t.Errorf("accepted invalid source %s", input)
		}
	}
	cfg := agentruntime.Config{TLSCertFile: "server.crt", TLSKeyFile: "server.key"}
	editable := editableAgentSettings(cfg)
	view, err := json.Marshal(editable)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{
		{`"workDir":""`, `"workDir":"relative"`},
		{`"workDir":""`, `"password":"overwritten"`},
		{`"workDir":""`, `"workDir":"","listen":"localhost:80"`},
		{`"workDir":""`, `"workDir":"","workDir":"/home"`},
		{`"workDir":""`, `"WORKDIR":""`},
		{`"maxConcurrency":1`, `"maxConcurrency":0`},
		{`"maxConcurrency":1`, `"maxConcurrency":65`},
		{`"maxConcurrency":1`, `"maxConcurrency":"2"`},
		{`"authorizedDirectories":{}`, `"authorizedDirectories":{"logs":"/srv/agent/logs"}`},
		{`"authorizedDirectories":{}`, `"authorizedDirectories":{"logs":"/srv/abc/../.."}`},
		{`"authorizedDirectories":{}`, `"authorizedDirectories":{"a":"/x","a":"/y"}`},
		{`"redactEnv":[]`, `"redactEnv":["KEY=value"]`},
		{`"systemTools":[]`, `"systemTools":["../tool"]`},
		{`"systemTools":[]`, `"systemTools":[null]`},
		{`"shell":{`, `"shell":{"allowlist":{},`},
		{`"directory":""`, `"directory":"relative"`},
		{`"database":{`, `"database":{"java":"/custom",`},
		{`"readOnly":false`, `"readOnly":null`},
		{`"readOnly":false`, `"readOnly":0`},
		{`,"readOnly":false`, ``},
		{`"allowedHosts":[]`, `"allowedHosts":["*:3306"]`},
		{`"idleMinutes":30`, `"idleMinutes":1441`},
		{`"maxSessions":12`, `"maxSessions":33`},
	} {
		input := strings.Replace(string(view), tc[0], tc[1], 1)
		if input == string(view) {
			t.Fatalf("test fixture missing %s", tc[0])
		}
		fields := configFields{"tlsCertFile": cfg.TLSCertFile, "tlsKeyFile": cfg.TLSKeyFile}
		if _, err := mergeAgentSettings(fields, editable, []byte(input), "/srv/agent"); err == nil {
			t.Errorf("accepted invalid settings change %s", tc[1])
		}
	}
}
