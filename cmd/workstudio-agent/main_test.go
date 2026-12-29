package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentHomeWithoutUserConfig(t *testing.T) {
	base := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "WORK_STUDIO_AGENT_HOME"} {
		t.Setenv(key, "")
	}
	for _, arg := range []string{"-version", "--version"} {
		if err := run([]string{arg}); err != nil {
			t.Fatalf("%s: %v", arg, err)
		}
	}
	if _, err := os.UserConfigDir(); err != nil {
		if err = run(nil); err == nil || !strings.Contains(err.Error(), "--home") {
			t.Fatalf("missing home should explain how to set it: %v", err)
		}
	}
	check := func(want string, args ...string) {
		t.Helper()
		err := run(args)
		var file *os.PathError
		if !errors.As(err, &file) || file.Path != want || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("args %v should read %q, got %v", args, want, err)
		}
	}
	explicit, env := filepath.Join(base, "explicit"), filepath.Join(base, "env")
	check(filepath.Join(explicit, "agent.json"), "--home", explicit)
	t.Setenv("WORK_STUDIO_AGENT_HOME", env)
	check(filepath.Join(env, "agent.json"))
	check(filepath.Join(explicit, "agent.json"), "--home="+explicit)
	custom := filepath.Join(base, "custom.json")
	check(custom, "-config", custom)
	t.Setenv("WORK_STUDIO_AGENT_HOME", "")
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, base)
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(dir, "WorkStudioAgent", "agent.json"))
}
