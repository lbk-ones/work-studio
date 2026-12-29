package studio

import (
	"encoding/json"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	p "work-studio/pkg/agentprotocol"
)

func TestStopAgentUpdates(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Block the first progress callback before looking up the missing node.
	// This keeps the remaining nodes queued without a timing dependency.
	requests := make([]AgentUpdateRequest, 12)
	for i := range requests {
		requests[i] = AgentUpdateRequest{NodeID: p.ID(), ExpectedVersion: "1.0.0"}
	}
	for _, invalid := range [][]AgentUpdateRequest{nil, {requests[0], requests[0]}, {requests[0], {NodeID: p.ID()}}} {
		if _, err := s.StartAgentUpdates(invalid, nil, nil); err == nil || s.Busy() {
			t.Fatal("invalid queue accepted")
		}
	}
	first := make(chan AgentSetupTask, len(requests))
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	batch, err := s.StartAgentUpdates(requests, nil, func(task AgentSetupTask) {
		if task.Status == "RUNNING" {
			first <- task
			<-release
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case task := <-first:
		if task.BatchID != batch {
			t.Fatal(task)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("batch never started")
	}
	tasks := s.AgentSetupTasks()
	if len(tasks) != len(requests) || tasks[1].Status != "QUEUED" || s.DismissAgentSetup(tasks[1].ID) == nil {
		t.Fatal("incomplete batch or dismissible queued task", tasks)
	}
	if _, err := s.StartAgentUpdates(requests, nil, nil); err == nil || !s.Busy() {
		t.Fatal("lost exclusive deployment slot")
	}
	if err := s.StopAgentUpdates(batch); err != nil {
		t.Fatal(err)
	}
	if tasks := s.AgentSetupTasks(); tasks[0].Status != "RUNNING" || tasks[1].Status != "CANCELLED" {
		t.Fatal(tasks)
	}
	unblock()
	waitForSetupIdle(t, s)
	tasks = s.AgentSetupTasks()
	if len(first) != 0 || tasks[0].Status != "FAILED" || tasks[0].Result.NodeID != requests[0].NodeID {
		t.Fatal("stop interrupted the first node or ran another", tasks)
	}
	for _, task := range tasks[1:] {
		if task.Status != "CANCELLED" || task.FinishedAt == 0 || len(task.Steps) != 1 {
			t.Fatal(task)
		}
	}
	for range 9 {
		s.addAgentTasks([]*agentSetupJob{{task: AgentSetupTask{ID: p.ID()}}})
	}
	if len(s.AgentSetupTasks()) != 9+len(requests) {
		t.Fatal("history truncated a batch")
	}
	s.addAgentTasks([]*agentSetupJob{{task: AgentSetupTask{ID: p.ID()}}})
	if len(s.AgentSetupTasks()) != 10 {
		t.Fatal("history retained more than ten submissions")
	}
}

// Exercise the real SSH challenge and update path in TestAgentSSHDeployment.
func testBackgroundUpdate(t *testing.T, s *Studio, req AgentUpdateRequest, otherID string, programs fs.FS) AgentSetupTask {
	t.Helper()
	events := make(chan AgentSetupTask, 16)
	start := func(requests ...AgentUpdateRequest) (string, AgentSetupTask) {
		t.Helper()
		id, err := s.StartAgentUpdates(requests, programs, func(task AgentSetupTask) {
			if task.Status == "WAITING" || task.FinishedAt != 0 {
				events <- task
			}
		})
		if err != nil || id == "" {
			t.Fatal(id, err)
		}
		// Even a valid pin supplied at submission must not authorize a new task.
		waiting := setupEvent(t, events, "WAITING")
		if waiting.Fingerprint == "" || waiting.Fingerprint != req.ConfirmedFingerprint ||
			!strings.HasPrefix(waiting.SSHHost, "tester@") || waiting.Kind != "update" || !s.Busy() {
			t.Fatal(waiting)
		}
		if s.AnswerAgentSetup(waiting.ID, "wrong") == nil || s.DismissAgentSetup(waiting.ID) == nil {
			t.Fatal("accepted incorrect fingerprint or dismissed a pending update")
		}
		return id, waiting
	}

	// The second node must finish while the first is still awaiting approval.
	first := req
	first.ExpectedVersion = "1.2.0"
	second := first
	second.NodeID, second.Revision = otherID, "stale"
	batch, waiting := start(first, second)
	failed := setupEvent(t, events, "FAILED")
	if waiting.BatchID != batch || failed.BatchID != batch || failed.ID == waiting.ID ||
		failed.Result.NodeID != otherID || !strings.Contains(failed.Problem, "凭证") {
		t.Fatalf("unexpected batch result: %+v, %+v", waiting, failed)
	}
	if s.AnswerAgentSetup(failed.ID, waiting.Fingerprint) == nil {
		t.Fatal("accepted fingerprint for another node")
	}
	if err := s.AnswerAgentSetup(waiting.ID, waiting.Fingerprint); err != nil {
		t.Fatal(err)
	}
	// The test runtime reports deploy-test, so the batch version check must
	// still reject the first node after its fingerprint has been confirmed.
	if task := setupEvent(t, events, "FAILED"); task.ID != waiting.ID || !strings.Contains(task.Problem, "版本已改变") {
		t.Fatalf("lost expected version when resuming: %+v", task)
	}
	waitForSetupIdle(t, s)

	// Stopping a batch must also release its pending host key prompts.
	batch, waiting = start(first)
	if err := s.StopAgentUpdates(batch); err != nil {
		t.Fatal(err)
	}
	waitForSetupIdle(t, s)
	if task := s.AgentSetupTasks()[0]; task.ID != waiting.ID || task.Status != "CANCELLED" ||
		task.Fingerprint != "" || s.AnswerAgentSetup(waiting.ID, waiting.Fingerprint) == nil {
		t.Fatal(task)
	}

	// Studio.Close cancels the shared deployment context even when no node
	// is currently performing SSH work.
	id, _ := start(req)
	s.mu.Lock()
	s.agentDeployCancel()
	s.mu.Unlock()
	if task := setupEvent(t, events, "CANCELLED"); task.ID != id || task.Fingerprint != "" {
		t.Fatal(task)
	}
	waitForSetupIdle(t, s)

	id, _ = start(req)
	if err := s.AnswerAgentSetup(id, ""); err != nil {
		t.Fatal(err)
	}
	if task := setupEvent(t, events, "CANCELLED"); task.ID != id || task.Fingerprint != "" {
		t.Fatal(task)
	}
	waitForSetupIdle(t, s)

	id, waiting = start(req)
	if waiting.ID != id || waiting.BatchID != "" {
		t.Fatal(waiting)
	}
	if err := s.AnswerAgentSetup(id, waiting.Fingerprint); err != nil {
		t.Fatal(err)
	}
	done := setupEvent(t, events, "SUCCEEDED")
	waitForSetupIdle(t, s)
	if done.ID != id || done.Result.NodeID != req.NodeID || done.FinishedAt < done.StartedAt ||
		len(done.Steps) < 8 || done.Fingerprint != "" || s.AnswerAgentSetup(id, waiting.Fingerprint) == nil {
		t.Fatal(done)
	}
	data, err := json.Marshal(s.AgentSetupTasks())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{req.CredentialID, req.Revision, req.ConfirmedFingerprint, "test-only", "PRIVATE KEY"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("update history leaked credential or confirmation data")
		}
	}
	return done
}
