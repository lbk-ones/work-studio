package desktop

import (
	"context"
	"errors"

	"work-studio/internal/studio"
)

func (s *Service) DatabasePickQueryFile(driver string) (*studio.DatabaseQueryFile, error) {
	path, err := dialogSelection(s.app.Dialog.OpenFile().SetTitle("选择要查询的本机文件").
		AddFilter("CSV / TSV / JSON / Parquet", "*.csv;*.tsv;*.json;*.jsonl;*.ndjson;*.parquet").
		CanChooseFiles(true).CanChooseDirectories(false).AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return nil, err
	}
	source, file, err := studio.NewDatabaseQuerySource(path, driver)
	if err != nil {
		return nil, err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if s.queryFiles == nil {
		s.queryFiles = make(map[string]*studio.DatabaseQuerySource)
	}
	if len(s.queryFiles) >= 4 {
		return nil, errors.New("已达到临时查询文件数上限，请先关闭其他文件")
	}
	s.queryFiles[file.Token] = source
	return &file, nil
}

func (s *Service) querySource(token string, release bool) *studio.DatabaseQuerySource {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	src := s.queryFiles[token]
	if release {
		delete(s.queryFiles, token)
	}
	return src
}

func (s *Service) DatabaseQueryFilePage(ctx context.Context, token string, filter studio.DatabaseFileFilter) (studio.DatabaseQueryPage, error) {
	src := s.querySource(token, false)
	if src == nil {
		return studio.DatabaseQueryPage{}, errors.New("数据文件已关闭，请重新选择")
	}
	return src.Query(ctx, s.core, filter)
}

func (s *Service) DatabaseCancelFileQuery(token string) {
	if src := s.querySource(token, false); src != nil {
		src.Cancel()
	}
}

func (s *Service) DatabaseReleaseQueryFile(token string) {
	if src := s.querySource(token, true); src != nil {
		src.Release(s.core)
	}
}
