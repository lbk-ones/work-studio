package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"work-studio/internal/studio"
)

func TestLargeScriptDesktopToken(t *testing.T) {
	s := new(Service)
	path := filepath.Join(t.TempDir(), "demo.txt")
	if err := os.WriteFile(path, []byte("SELECT 1;"), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := studio.NewLargeScriptSource(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.rememberScript(source)
	if err != nil || info.Token == "" || info.Name != "demo.txt" || info.Pages != 1 {
		t.Fatal("invalid selection", info, err)
	}
	ctx := t.Context()
	if _, err = s.DatabaseLargeScriptPage(ctx, path, 1); !errors.Is(err, errScriptFileClosed) {
		t.Fatal("path accepted as token", err)
	}
	page, err := s.DatabaseLargeScriptPage(ctx, info.Token, 1)
	if err != nil || page.Text != "SELECT 1;" {
		t.Fatal("failed to read bounded preview", err)
	}
	result := s.DatabaseLargeScriptRun(ctx, info.Token, studio.LargeScriptApproval{Reviewed: true})
	if result.Status != "failed" || result.Token != info.Token {
		t.Fatal("execution before preflight", result)
	}
	child, _, _, finish, err := s.startScript(ctx, info.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err = s.startScript(ctx, info.Token); err == nil {
		t.Fatal("concurrent execution allowed")
	}
	s.DatabaseLargeScriptCancel("other")
	if child.Err() != nil {
		t.Fatal("wrong token stopped work")
	}
	s.DatabaseLargeScriptCancel(info.Token)
	if child.Err() == nil {
		t.Fatal("stop not delivered")
	}
	finish(&studio.LargeScriptPlan{})
	if s.scriptRuns[info.Token].plan != nil {
		t.Fatal("cancelled check published a grant")
	}
	child, _, _, finish, err = s.startScript(ctx, info.Token)
	if err != nil {
		t.Fatal(err)
	}
	s.DatabaseLargeScriptForget(info.Token)
	if child.Err() == nil {
		t.Fatal("forgotten operation is still running")
	}
	finish(&studio.LargeScriptPlan{})
	if len(s.scriptRuns) != 0 {
		t.Fatal("late check revived a released token")
	}
	if _, err = s.DatabaseLargeScriptPage(ctx, info.Token, 1); !errors.Is(err, errScriptFileClosed) {
		t.Fatal("read after release")
	}
	if _, err = s.rememberScript(source); err != nil {
		t.Fatal(err)
	}
	s.scriptRuns[info.Token].expires = time.Now().Add(-time.Second)
	if _, err = s.DatabaseLargeScriptPage(ctx, info.Token, 1); !errors.Is(err, errScriptFileClosed) {
		t.Fatal("read after expiration")
	}
}
