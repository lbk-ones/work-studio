package studio

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestDatabaseAssistantLegacyProfile(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	var saved DatabaseAssistantConfig
	func() {
		s, err := Open(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		// The old encrypted value has no profile ID, list or selected index.
		old := DatabaseAssistantSettings{Revision: id(), Model: "v1", Endpoint: "https://example.invalid/v1/chat/completions", Timeout: 15, APIKey: dummyAssistantKey}
		raw, err := json.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		sealed, err := s.sealSecret("database-assistant:"+old.Revision, raw)
		if err != nil {
			t.Fatal(err)
		}
		stored := base64.StdEncoding.EncodeToString(sealed)
		if _, err = s.db.Exec(ctx, "INSERT INTO database_assistant(id,revision,secret) VALUES(1,?,?)", old.Revision, stored); err != nil {
			t.Fatal(err)
		}
		cfg, err := s.DatabaseAssistantConfig(ctx)
		if err != nil || cfg.Unavailable || cfg.ID == "" || cfg.ID == old.Revision || len(cfg.Profiles) != 1 ||
			cfg.Profiles[0].ID != cfg.ID || cfg.Revision != old.Revision || !cfg.HasKey || cfg.Model != old.Model {
			t.Fatal("single-model workspace was not recognized", err)
		}
		after, err := s.db.GetValue(ctx, "SELECT secret FROM database_assistant WHERE id=1")
		if err != nil || after.String() != stored {
			t.Fatal("reading the old settings modified the vault")
		}
		next, err := s.DatabaseAssistantSave(ctx, DatabaseAssistantSettings{Revision: cfg.Revision, Create: true, Name: "本机", Model: "v2", Endpoint: "http://localhost:11434/v1/chat/completions", Timeout: 10})
		if err != nil || len(next.Profiles) != 2 || next.HasKey || next.Profiles[0] != cfg.Profiles[0] {
			t.Fatal("lost legacy profile", err)
		}
		saved, err = s.DatabaseAssistantSwitch(ctx, next.Revision, cfg.ID)
		if err != nil || saved.ID != cfg.ID || saved.Revision == cfg.Revision || !saved.HasKey {
			t.Fatal("switch to old profile", err)
		}
	}()
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	opened, err := s.DatabaseAssistantConfig(ctx)
	if err != nil || !reflect.DeepEqual(opened, saved) {
		t.Fatal("reopening lost profiles or selection", err)
	}
	current, err := s.readAssistant(ctx)
	if err != nil || current.APIKey != dummyAssistantKey {
		t.Fatal("lost key across upgrade", err)
	}
}

func TestDatabaseAssistantProfileRouting(t *testing.T) {
	ctx, s := t.Context(), assistantTestWorkspace(t)
	const secondKey = "local-fixture-02"
	type seen struct{ path, key, model string }
	requests := make(chan seen, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload assistantRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		requests <- seen{r.URL.Path, r.Header.Get("Authorization"), payload.Model}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"SELECT 1"}}]}`)
	}))
	defer server.Close()
	first := assistantTestConfig(t, s, server.URL)
	newModel := DatabaseAssistantSettings{Revision: first.Revision, Name: "对照模型", Endpoint: first.Endpoint, Model: first.Model, Timeout: 11, KeepKey: true, Create: true}
	if _, err := s.DatabaseAssistantSave(ctx, newModel); err == nil {
		t.Fatal("inherited key on creation")
	}
	newModel.KeepKey = false
	if _, err := s.DatabaseAssistantSave(ctx, DatabaseAssistantSettings{
		Revision: first.Revision, Create: true, Name: dummyAssistantKey, Endpoint: first.Endpoint, Model: "test", Timeout: 11,
	}); !errors.Is(err, errAssistantKeyVisible) {
		t.Fatal("another model's key used as a display name")
	}
	newModel.Endpoint = server.URL + "/second/chat/completions"
	newModel.APIKey = secondKey
	second, err := s.DatabaseAssistantSave(ctx, newModel)
	if err != nil || second.ID == first.ID || second.Name != newModel.Name || len(second.Profiles) != 2 || !second.HasKey {
		t.Fatal("add profile", err)
	}
	edited, err := s.DatabaseAssistantSave(ctx, DatabaseAssistantSettings{Revision: second.Revision, Endpoint: second.Endpoint, Name: "已修改", Model: "v2", KeepKey: true, Timeout: 12})
	if err != nil || edited.ID != second.ID || edited.Name == second.Name || len(edited.Profiles) != 2 || edited.Profiles[0] != first.Profiles[0] {
		t.Fatal("edited wrong profile", err)
	}
	raw, _ := json.Marshal(edited)
	if strings.Contains(string(raw), "apiKey") || strings.Contains(string(raw), dummyAssistantKey) || strings.Contains(string(raw), secondKey) {
		t.Fatal("public settings exposed credentials")
	}
	if _, err = s.DatabaseAssistantSwitch(ctx, second.Revision, first.ID); !errors.Is(err, errAssistantChanged) {
		t.Fatal("stale switch", err)
	}
	if _, err = s.DatabaseAssistantSwitch(ctx, edited.Revision, id()); !errors.Is(err, errAssistantChanged) {
		t.Fatal("switched to unknown profile", err)
	}
	in := DatabaseAssistantInput{Action: "generate", Question: "返回常数", Revision: edited.Revision}
	send := func(config DatabaseAssistantConfig, want seen) {
		t.Helper()
		in.Revision = config.Revision
		p := assistantTestPreview(t, s, in)
		if p.Endpoint != config.Endpoint || p.Model != config.Model || p.Timeout != config.Timeout || strings.Contains(p.Payload, secondKey) {
			t.Fatal("preview route mismatch")
		}
		if _, err := s.DatabaseAssistantSend(ctx, in, p.ID, true); err != nil {
			t.Fatal(err)
		}
		if got := <-requests; got != want {
			t.Fatal("wrong endpoint, model or credential")
		}
	}
	wantSecond := seen{"/second/chat/completions", "Bearer " + secondKey, edited.Model}
	send(edited, wantSecond)
	stale := assistantTestPreview(t, s, in)
	switched, err := s.DatabaseAssistantSwitch(ctx, edited.Revision, first.ID)
	if err != nil || switched.ID != first.ID || switched.Revision == edited.Revision {
		t.Fatal("switch failed", err)
	}
	if _, err = s.DatabaseAssistantSend(ctx, in, stale.ID, true); !errors.Is(err, errAssistantApproval) {
		t.Fatal("used preview from old selection", err)
	}
	if _, err = s.DatabaseAssistantPreview(ctx, in); !errors.Is(err, errAssistantChanged) {
		t.Fatal("stale selection allowed", err)
	}
	send(switched, seen{"/v1/chat/completions", "Bearer " + dummyAssistantKey, first.Model})
	if _, err = s.DatabaseAssistantDelete(ctx, edited.Revision); !errors.Is(err, errAssistantChanged) {
		t.Fatal("deleted stale selection", err)
	}
	left, err := s.DatabaseAssistantDelete(ctx, switched.Revision)
	if err != nil || len(left.Profiles) != 1 || left.ID != edited.ID {
		t.Fatal("did not select remaining profile", err)
	}
	send(left, wantSecond)
	empty, err := s.DatabaseAssistantDelete(ctx, left.Revision)
	if err != nil || empty.Revision != "" || empty.ID != "" || empty.HasKey || empty.Timeout != assistantDefaultTimeout || len(empty.Profiles) != 0 {
		t.Fatal("last profile deletion", err)
	}
}

func TestDatabaseAssistantProfileLimit(t *testing.T) {
	ctx, s := t.Context(), assistantTestWorkspace(t)
	in := DatabaseAssistantSettings{Create: true, Name: strings.Repeat("名", 64), Endpoint: "https://example.invalid/v1/chat/completions", Model: "test", APIKey: strings.Repeat("X", 4096), Timeout: 5}
	for i := 0; i < assistantProfileLimit; i++ {
		cfg, err := s.DatabaseAssistantSave(ctx, in)
		if err != nil || len(cfg.Profiles) != i+1 || !cfg.HasKey || cfg.ID != cfg.Profiles[i].ID {
			t.Fatal("profile capacity", i, err)
		}
		in.Revision = cfg.Revision
	}
	if _, err := s.DatabaseAssistantSave(ctx, in); err == nil {
		t.Fatal("saved more than the profile limit")
	}
	loaded, err := s.DatabaseAssistantConfig(ctx)
	if err != nil || loaded.Unavailable || loaded.Revision != in.Revision || len(loaded.Profiles) != assistantProfileLimit {
		t.Fatal("unreadable full configuration", err)
	}
}

func TestDatabaseAssistantUnreadableProfiles(t *testing.T) {
	s := assistantTestWorkspace(t)
	ctx := t.Context()
	config := assistantTestConfig(t, s, "https://example.invalid")
	if _, err := s.db.Exec(ctx, "UPDATE database_assistant SET secret='invalid' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	unavailable, err := s.DatabaseAssistantConfig(ctx)
	if err != nil || !unavailable.Unavailable || unavailable.ID != "" || len(unavailable.Profiles) != 0 || unavailable.HasKey {
		t.Fatal("bad model list", err)
	}
	if _, err = s.DatabaseAssistantDelete(ctx, config.Revision); !errors.Is(err, errAssistantConfig) {
		t.Fatal("deleted unreadable vault as individual profile", err)
	}
	if _, err = s.DatabaseAssistantSwitch(ctx, config.Revision, config.ID); !errors.Is(err, errAssistantConfig) {
		t.Fatal("switched unreadable profile", err)
	}
	edit := DatabaseAssistantSettings{Revision: config.Revision, Name: "重新配置", Endpoint: config.Endpoint, Model: config.Model, Timeout: 12, Create: true}
	if _, err = s.DatabaseAssistantSave(ctx, edit); !errors.Is(err, errAssistantConfig) {
		t.Fatal("new model replaced unreadable vault", err)
	}
	edit.Create = false
	edit.KeepKey = true
	if _, err = s.DatabaseAssistantSave(ctx, edit); !errors.Is(err, errAssistantConfig) {
		t.Fatal("kept unreadable key", err)
	}
	edit.KeepKey = false
	replaced, err := s.DatabaseAssistantSave(ctx, edit)
	if err != nil || replaced.HasKey || replaced.ID == config.ID || replaced.Revision == config.Revision || len(replaced.Profiles) != 1 {
		t.Fatal("replace unreadable profiles", err)
	}
}
