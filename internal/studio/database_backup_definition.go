package studio

import (
	"context"
	"errors"
	"slices"

	p "work-studio/pkg/agentprotocol"
)

type DatabaseBackupDefinition struct {
	Tables []string `json:"tables"`
	DDL    string   `json:"ddl"`
}

// Only decrypt the authenticated catalog block. This is for offline review,
// never a replacement for full verification or a source of executable SQL.
func (s *Studio) DatabaseBackupDefinition(ctx context.Context, id string, index int) (DatabaseBackupDefinition, error) {
	var out DatabaseBackupDefinition
	m := s.backups
	m.mu.Lock()
	at := slices.IndexFunc(m.data.Records, func(r DatabaseBackupRecord) bool {
		return r.ID == id && r.isArchive() && r.Available && r.Status == "success"
	})
	m.mu.Unlock()
	if !p.ValidID(id) || at < 0 || index < 0 {
		return out, errors.New("请选择可用的备份")
	}
	dir, err := s.backupRoot(false)
	if err != nil {
		return out, backupIO
	}
	defer dir.Close()
	name := id + ".wsbak"
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return out, backupIO
	}
	file, err := dir.Open(name)
	if err != nil {
		return out, backupIO
	}
	defer file.Close()
	catalog, err := s.walkBackup(ctx, file, id, nil, true)
	if err != nil {
		return out, err
	}
	if index >= len(catalog.Manifest.Tables) {
		return out, errors.New("表序号无效")
	}
	for _, table := range catalog.Manifest.Tables {
		out.Tables = append(out.Tables, table.Name)
	}
	out.DDL = catalog.Manifest.Tables[index].DDL
	return out, nil
}
