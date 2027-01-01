package studio

import (
	"context"
	"time"
)

// The caller supplies a cancellation handle, not arbitrary system messages
// or previous replies. History is loaded against both the scope and version.
type DatabaseAssistantChatRequest struct {
	RequestID string                 `json:"requestId"`
	Scope     DatabaseAssistantScope `json:"scope"`
	ThreadID  string                 `json:"threadId"`
	Version   string                 `json:"version"`
	Input     DatabaseAssistantInput `json:"input"`
}

type DatabaseAssistantChatResult struct {
	ThreadID string                `json:"threadId"`
	Version  string                `json:"version"`
	Title    string                `json:"title"`
	Turn     DatabaseAssistantTurn `json:"turn"`
	Retained int                   `json:"retained"`
	Saved    bool                  `json:"saved"`
}

type assistantChatCall struct {
	assistantCall
	target assistantTarget
	thread DatabaseAssistantThread
	used   int
}

func (s *Studio) beginAssistantChat(ctx context.Context, req DatabaseAssistantChatRequest) (assistantChatCall, error) {
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	var call assistantChatCall
	if a.closed {
		return call, errAssistantClosed
	}
	if !validID(req.RequestID) || (req.ThreadID == "") != (req.Version == "") {
		return call, errAssistantInput
	}
	if len(a.running) >= assistantMaxConcurrent || a.running[req.RequestID] != nil || a.writing[req.ThreadID] {
		return call, errAssistantBusy
	}
	if _, ok := a.previews[req.RequestID]; ok {
		return call, errAssistantInput
	}
	target, err := s.assistantTarget(ctx, req.Scope)
	if err != nil {
		return call, err
	}
	call.target, call.settings = target, target.settings
	if req.ThreadID == "" {
		call.thread.ID = id()
	} else {
		call.thread, err = s.readAssistantThread(ctx, target, req.ThreadID)
		if err != nil {
			return call, err
		}
		if call.thread.Version != req.Version {
			return call, errAssistantThread
		}
	}
	call.body, call.used, err = assistantChatPayload(target.settings, req.Input, call.thread.Turns)
	if err != nil {
		return call, err
	}
	if ctx.Err() != nil {
		clear(call.body)
		return call, errAssistantCancelled
	}
	call.ctx, call.cancel = context.WithTimeout(ctx, time.Duration(call.settings.Timeout)*time.Second)
	if a.running == nil {
		a.running = make(map[string]context.CancelFunc)
	}
	if a.writing == nil {
		a.writing = make(map[string]bool)
	}
	a.running[req.RequestID] = call.cancel
	a.writing[call.thread.ID] = true
	a.wg.Add(1)
	return call, nil
}

// One explicit send in the UI maps to one HTTP request. There is no automatic
// retry, even when a provider has replied but saving to local storage fails.
func (s *Studio) DatabaseAssistantChat(ctx context.Context, req DatabaseAssistantChatRequest) (DatabaseAssistantChatResult, error) {
	var result DatabaseAssistantChatResult
	call, err := s.beginAssistantChat(ctx, req)
	if err != nil {
		return result, err
	}
	a := &s.assistant
	defer a.wg.Done()
	defer call.cancel()
	defer clear(call.body)
	answer, err := call.complete()
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.running, req.RequestID)
	delete(a.writing, call.thread.ID)
	if call.ctx.Err() == context.DeadlineExceeded {
		return result, errAssistantTimeout
	}
	if call.ctx.Err() != nil || a.closed {
		return result, errAssistantCancelled
	}
	if err != nil {
		return result, err
	}
	in := req.Input
	turn := DatabaseAssistantTurn{
		At: time.Now().UnixMilli(), Action: in.Action, Question: in.Question, SQL: in.SQL,
		Dialect: in.Dialect, Answer: answer, ContextTurns: call.used,
	}
	for _, table := range in.Tables {
		turn.TableNames = append(turn.TableNames, table.Name)
		turn.Fields += len(table.Columns)
	}
	result.Turn = turn
	thread := &call.thread
	if len(thread.Turns) == 0 {
		thread.Title = assistantTitle(turn)
	}
	thread.Turns = append(thread.Turns, turn)
	thread.Tables = in.Tables
	if err := s.saveAssistantThread(ctx, call.target, thread); err != nil {
		return result, nil // The UI keeps this reply visible and flags it as unsaved.
	}
	result.Saved = true
	result.ThreadID, result.Version, result.Title = thread.ID, thread.Version, thread.Title
	result.Retained = len(thread.Turns)
	return result, nil
}
