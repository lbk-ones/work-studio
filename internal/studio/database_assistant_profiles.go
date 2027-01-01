package studio

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/gogf/gf/v2/database/gdb"
)

// One sealed record makes selection, model settings and credential changes
// atomic across windows. Its revision always identifies one selected model.
const assistantProfileLimit = 32

type assistantProfiles struct {
	Revision string             `json:"revision"`
	Selected int                `json:"selected"`
	Profiles []assistantProfile `json:"profiles"`
}

type assistantProfile struct {
	ID string `json:"id"`
	DatabaseAssistantSettings
}

func (m assistantProfiles) public() DatabaseAssistantConfig {
	out := DatabaseAssistantConfig{Revision: m.Revision, Timeout: assistantDefaultTimeout, Profiles: make([]DatabaseAssistantProfile, len(m.Profiles))}
	for i, p := range m.Profiles {
		out.Profiles[i] = DatabaseAssistantProfile{
			ID: p.ID, Name: p.Name, Model: p.Model, Endpoint: p.Endpoint, Timeout: p.Timeout, HasKey: p.APIKey != "",
		}
		if i == m.Selected {
			out.ID, out.Name, out.Model, out.Endpoint, out.Timeout, out.HasKey = p.ID, p.Name, p.Model, p.Endpoint, p.Timeout, p.APIKey != ""
		}
	}
	return out
}

func (s *Studio) readAssistantProfiles(ctx context.Context) (assistantProfiles, error) {
	record, err := s.db.GetOne(ctx, "SELECT revision,secret FROM database_assistant WHERE id=1")
	if err != nil {
		return assistantProfiles{}, errAssistantConfig
	}
	if record.IsEmpty() {
		return assistantProfiles{}, nil
	}
	revision := record["revision"].String()
	unavailable := assistantProfiles{Revision: revision}
	stored := record["secret"].String()
	if !validID(revision) || len(stored) > assistantProfileLimit*32768 {
		return unavailable, errAssistantConfig
	}
	sealed, err := base64.StdEncoding.DecodeString(stored)
	if err != nil {
		return unavailable, errAssistantConfig
	}
	plain, err := s.openSecret("database-assistant:"+revision, sealed)
	if err != nil {
		return unavailable, errAssistantConfig
	}
	defer clear(plain)
	var models assistantProfiles
	if json.Unmarshal(plain, &models) != nil || models.Revision != revision {
		return unavailable, errAssistantConfig
	}
	// Legacy workspaces contain a single encrypted settings object. Upgrade
	// in memory and only rewrite it on an explicit configuration change.
	if models.Profiles == nil {
		var legacy DatabaseAssistantSettings
		if json.Unmarshal(plain, &legacy) != nil {
			return unavailable, errAssistantConfig
		}
		legacy.Revision = ""
		models.Profiles = []assistantProfile{{ID: "legacy", DatabaseAssistantSettings: legacy}}
	}
	if len(models.Profiles) > assistantProfileLimit || models.Selected < 0 || models.Selected >= len(models.Profiles) {
		return unavailable, errAssistantConfig
	}
	seen := make(map[string]bool, len(models.Profiles))
	for _, p := range models.Profiles {
		if (p.ID != "legacy" && !validID(p.ID)) || seen[p.ID] || p.validate() != nil {
			return unavailable, errAssistantConfig
		}
		seen[p.ID] = true
	}
	return models, nil
}

func (s *Studio) readAssistant(ctx context.Context) (DatabaseAssistantSettings, error) {
	models, err := s.readAssistantProfiles(ctx)
	if err != nil || len(models.Profiles) == 0 {
		return DatabaseAssistantSettings{}, err
	}
	settings := models.Profiles[models.Selected].DatabaseAssistantSettings
	settings.Revision = models.Revision
	return settings, nil
}

func (s *Studio) DatabaseAssistantConfig(ctx context.Context) (DatabaseAssistantConfig, error) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return DatabaseAssistantConfig{}, errAssistantClosed
	}
	models, err := s.readAssistantProfiles(ctx)
	out := models.public()
	if err != nil && validID(models.Revision) {
		// Moving a workspace can leave the old credentials unreadable.
		out.Unavailable = true
		return out, nil
	}
	return out, err
}

func (s *Studio) DatabaseAssistantSave(ctx context.Context, in DatabaseAssistantSettings) (DatabaseAssistantConfig, error) {
	return s.updateAssistant(ctx, in.Revision, !in.KeepKey && !in.Create, func(m *assistantProfiles) error {
		in.Endpoint = strings.TrimSpace(in.Endpoint)
		in.Model = strings.TrimSpace(in.Model)
		in.Name = strings.TrimSpace(in.Name)
		if in.Create || len(m.Profiles) == 0 {
			if len(m.Profiles) >= assistantProfileLimit {
				return errors.New("最多保存 32 个模型配置")
			}
			m.Selected = len(m.Profiles)
			m.Profiles = append(m.Profiles, assistantProfile{ID: id()})
		}
		current := &m.Profiles[m.Selected]
		if in.KeepKey {
			if current.APIKey == "" || in.APIKey != "" || current.Endpoint != in.Endpoint {
				return errors.New("变更服务地址后请重新输入密钥，或明确选择不使用密钥")
			}
			in.APIKey = current.APIKey
		}
		if err := in.validate(); err != nil {
			return err
		}
		// A pasted credential from another profile must never become a
		// display name or be forwarded as the model identifier.
		for _, p := range m.Profiles {
			if p.APIKey != "" && (in.Name == p.APIKey || in.Model == p.APIKey) {
				return errAssistantKeyVisible
			}
		}
		in.Revision, in.KeepKey, in.Create = "", false, false
		current.DatabaseAssistantSettings = in
		return nil
	})
}

func (s *Studio) DatabaseAssistantSwitch(ctx context.Context, revision, id string) (DatabaseAssistantConfig, error) {
	return s.updateAssistant(ctx, revision, false, func(m *assistantProfiles) error {
		for i, p := range m.Profiles {
			if p.ID == id {
				m.Selected = i
				return nil
			}
		}
		return errAssistantChanged
	})
}

func (s *Studio) DatabaseAssistantDelete(ctx context.Context, revision string) (DatabaseAssistantConfig, error) {
	return s.updateAssistant(ctx, revision, false, func(m *assistantProfiles) error {
		if len(m.Profiles) == 0 {
			return errAssistantChanged
		}
		m.Profiles = slices.Delete(m.Profiles, m.Selected, m.Selected+1)
		m.Selected = 0
		return nil
	})
}

func (s *Studio) DatabaseAssistantClear(ctx context.Context, revision string) error {
	_, err := s.updateAssistant(ctx, revision, true, func(m *assistantProfiles) error {
		m.Profiles = nil
		return nil
	})
	return err
}

func (s *Studio) updateAssistant(ctx context.Context, revision string, replaceUnavailable bool, change func(*assistantProfiles) error) (DatabaseAssistantConfig, error) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	var empty DatabaseAssistantConfig
	if a.closed {
		return empty, errAssistantClosed
	}
	if len(a.running) > 0 {
		return empty, errAssistantBusy
	}
	models, err := s.readAssistantProfiles(ctx)
	if err != nil && (!replaceUnavailable || !validID(models.Revision)) {
		return empty, errAssistantConfig
	}
	if models.Revision != revision {
		return empty, errAssistantChanged
	}
	oldCount := len(models.Profiles)
	var removed string
	if oldCount != 0 {
		removed = models.Profiles[models.Selected].ID
	}
	if err = change(&models); err != nil {
		return empty, err
	}
	if len(models.Profiles) >= oldCount {
		removed = ""
	}
	if err = s.writeAssistantProfiles(ctx, &models, removed, oldCount == 0 && models.Revision != ""); err != nil {
		return empty, err
	}
	clear(a.previews)
	return models.public(), nil
}

func (s *Studio) writeAssistantProfiles(ctx context.Context, models *assistantProfiles, removed string, replacingUnreadable bool) error {
	previous := models.Revision
	query := "DELETE FROM database_assistant WHERE id=1 AND revision=?"
	args := []any{previous}
	if len(models.Profiles) == 0 {
		if !validID(previous) {
			return errAssistantChanged
		}
		models.Revision = ""
	} else {
		models.Revision = id()
		plain, err := json.Marshal(models)
		if err != nil {
			return errAssistantStorage
		}
		defer clear(plain)
		sealed, err := s.sealSecret("database-assistant:"+models.Revision, plain)
		if err != nil {
			return errAssistantStorage
		}
		query = `INSERT INTO database_assistant(id,revision,secret)
            SELECT 1,?,? WHERE COALESCE((SELECT revision FROM database_assistant WHERE id=1),'')=?
            ON CONFLICT(id) DO UPDATE SET revision=excluded.revision,secret=excluded.secret`
		args = []any{models.Revision, base64.StdEncoding.EncodeToString(sealed), previous}
	}
	return s.db.Transaction(ctx, func(_ context.Context, tx gdb.TX) error {
		res, err := tx.Exec(query, args...)
		if err != nil {
			return errAssistantStorage
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errAssistantChanged
		}
		if len(models.Profiles) == 0 || replacingUnreadable {
			_, err = tx.Exec("DELETE FROM database_assistant_thread")
		} else if removed != "" {
			_, err = tx.Exec("DELETE FROM database_assistant_thread WHERE model_id=?", removed)
		}
		if err != nil {
			return errAssistantStorage
		}
		return nil
	})
}
