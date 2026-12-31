package desktop

import (
	"context"
	"errors"
	"time"

	"work-studio/internal/studio"
)

type scriptRunEntry struct {
	source  *studio.LargeScriptSource
	plan    *studio.LargeScriptPlan
	cancel  context.CancelFunc
	expires time.Time
}

var errScriptFileClosed = errors.New("脚本已关闭或授权过期，请重新选择")

func (s *Service) DatabaseLargeScriptSelect() (*studio.LargeScriptFile, error) {
	path, err := dialogSelection(s.app.Dialog.OpenFile().SetTitle("选择要预检的 SQL 文件").AddFilter("SQL 文件", "*.sql;*.txt").
		CanChooseFiles(true).CanChooseDirectories(false).AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return nil, err
	}
	source, err := studio.NewLargeScriptSource(path)
	if err != nil {
		return nil, err
	}
	return s.rememberScript(source)
}

func (s *Service) rememberScript(source *studio.LargeScriptSource) (*studio.LargeScriptFile, error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if s.scriptRuns == nil {
		s.scriptRuns = make(map[string]*scriptRunEntry)
	}
	for token := range s.scriptRuns {
		s.scriptEntryLocked(token)
	}
	if len(s.scriptRuns) >= 8 {
		return nil, errors.New("已打开 8 个脚本，请关闭其他文件")
	}
	info := source.Info()
	s.scriptRuns[info.Token] = &scriptRunEntry{source: source, expires: time.Now().Add(30 * time.Minute)}
	return &info, nil
}

func (s *Service) scriptEntryLocked(token string) *scriptRunEntry {
	entry := s.scriptRuns[token]
	if entry != nil && entry.cancel == nil && !time.Now().Before(entry.expires) {
		delete(s.scriptRuns, token)
		return nil
	}
	return entry
}

func (s *Service) DatabaseLargeScriptPage(ctx context.Context, token string, page int) (studio.LargeScriptPage, error) {
	s.fileMu.Lock()
	entry := s.scriptEntryLocked(token)
	if entry == nil {
		s.fileMu.Unlock()
		return studio.LargeScriptPage{}, errScriptFileClosed
	}
	source, plan := entry.source, entry.plan
	s.fileMu.Unlock()
	return source.View(ctx, page, plan)
}

// A new check or execution invalidates the previous grant before doing I/O.
// The short-lived registry never holds a file descriptor or a copy of the SQL.
func (s *Service) startScript(ctx context.Context, token string) (context.Context, *studio.LargeScriptSource, *studio.LargeScriptPlan, func(*studio.LargeScriptPlan), error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	entry := s.scriptEntryLocked(token)
	if entry == nil {
		return ctx, nil, nil, nil, errScriptFileClosed
	}
	if entry.cancel != nil {
		return ctx, nil, nil, nil, errors.New("该文件正在处理，请稍候")
	}
	child, cancel := context.WithCancel(ctx)
	plan := entry.plan
	entry.cancel, entry.plan = cancel, nil
	finish := func(next *studio.LargeScriptPlan) {
		s.fileMu.Lock()
		defer s.fileMu.Unlock()
		if s.scriptRuns[token] == entry {
			if child.Err() == nil {
				entry.plan = next
			}
			entry.cancel = nil
			entry.expires = time.Now().Add(30 * time.Minute)
		}
		cancel()
	}
	return child, entry.source, plan, finish, nil
}

func (s *Service) reportScript(progress studio.LargeScriptProgress) {
	if s.app != nil {
		s.app.Event.Emit("database:large-script", progress)
	}
}

func (s *Service) DatabaseLargeScriptCheck(ctx context.Context, token string, opts studio.LargeScriptOptions) (studio.LargeScriptReview, error) {
	ctx, source, _, finish, err := s.startScript(ctx, token)
	if err != nil {
		return studio.LargeScriptReview{}, err
	}
	var next *studio.LargeScriptPlan
	defer func() { finish(next) }()
	next, review, err := s.core.CheckLargeScript(ctx, source, opts, s.reportScript)
	if ctx.Err() != nil {
		return studio.LargeScriptReview{}, errors.New("已停止预检")
	}
	return review, err
}

func (s *Service) DatabaseLargeScriptRun(ctx context.Context, token string, req studio.LargeScriptApproval) studio.LargeScriptProgress {
	ctx, _, plan, finish, err := s.startScript(ctx, token)
	if err != nil {
		return studio.LargeScriptProgress{Token: token, Status: "failed", Stage: "确认失败", Message: err.Error()}
	}
	defer finish(nil)
	result := s.core.ExecuteLargeScript(ctx, plan, req, s.reportScript)
	result.Token = token
	return result
}

func (s *Service) DatabaseLargeScriptCancel(token string) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if entry := s.scriptRuns[token]; entry != nil {
		entry.plan = nil
		if entry.cancel != nil {
			entry.cancel()
		}
	}
}

func (s *Service) DatabaseLargeScriptForget(token string) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if entry := s.scriptRuns[token]; entry != nil && entry.cancel != nil {
		entry.cancel()
	}
	delete(s.scriptRuns, token)
}
