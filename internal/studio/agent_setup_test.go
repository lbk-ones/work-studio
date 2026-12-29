package studio

import (
	"context"
	"encoding/json"
	"io/fs"
	"net"
	"strings"
	"testing"
	"time"

	p "work-studio/pkg/agentprotocol"
)

func setupEvent(t *testing.T, events <-chan AgentSetupTask, status string) AgentSetupTask {
	t.Helper()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		select {
		case task := <-events:
			if task.Status == status {
				return task
			}
			if task.Status != "RUNNING" {
				t.Fatalf("wanted %s, got %+v", status, task)
			}
		case <-timer.C:
			t.Fatalf("no %s event", status)
		}
	}
}

func waitForSetupIdle(t *testing.T, s *Studio) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	waitAgent(t, ctx, func() bool { return !s.Busy() })
}

func TestBackgroundAgentRegistration(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := AgentDeployRequest{Node: AgentNodeRequest{
		ID: p.ID(), Address: "https://127.0.0.1:18765", Name: "manual", Password: s.GenerateAgentPassword(), MaxConcurrency: 1,
	}}
	events := make(chan AgentSetupTask, 10)
	start := func() string {
		t.Helper()
		id, err := s.StartAgentSetup(req, AgentCertificate{}, nil, func(task AgentSetupTask) { events <- task })
		if err != nil || id == "" {
			t.Fatal(id, err)
		}
		return id
	}
	id := start()
	done := setupEvent(t, events, "SUCCEEDED")
	if done.ID != id || done.Result.NodeID != req.Node.ID || done.FinishedAt < done.StartedAt || len(done.Steps) != 2 {
		t.Fatal(done)
	}
	waitForSetupIdle(t, s)
	// A duplicate registration fails asynchronously and must not erase the
	// previous job or incorrectly report an unreachable registered node.
	duplicate := start()
	failed := setupEvent(t, events, "FAILED")
	if failed.ID != duplicate || !strings.Contains(failed.Problem, "已登记") || failed.Result.NodeID != "" {
		t.Fatal(failed)
	}
	tasks := s.AgentSetupTasks()
	if len(tasks) != 2 || tasks[0].ID != duplicate || tasks[1].ID != id {
		t.Fatal(tasks)
	}
	tasks[0].Steps[0].Stage = "changed"
	if s.AgentSetupTasks()[0].Steps[0].Stage == "changed" {
		t.Fatal("history leaked mutable progress")
	}
	data, err := json.Marshal(tasks)
	if err != nil || strings.Contains(string(data), req.Node.Password) {
		t.Fatal("invalid public history", err)
	}
	if err := s.DismissAgentSetup(id); err != nil || len(s.AgentSetupTasks()) != 1 {
		t.Fatal(err)
	}
}

func TestAgentSetupUnreachableKeepsRegisteredNode(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Accept no TLS handshake. No external host or open Agent is needed.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	node := AgentNodeRequest{ID: p.ID(), Name: "local", Address: "https://" + listener.Addr().String(),
		Enabled: true, Password: s.GenerateAgentPassword(), MaxConcurrency: 1}
	if _, err := s.AgentControllerCertificate(node.ID); err != nil {
		t.Fatal(err)
	}
	events := make(chan AgentSetupTask, 16)
	id, err := s.StartAgentSetup(AgentDeployRequest{Node: node}, AgentCertificate{}, nil, func(task AgentSetupTask) { events <- task })
	if err != nil {
		t.Fatal(err)
	}
	task := setupEvent(t, events, "UNREACHABLE")
	if task.ID != id || task.Result.NodeID != node.ID || !strings.Contains(task.Result.TestError, listener.Addr().String()) ||
		!strings.Contains(task.Result.TestError, "超时") || task.Problem != "" {
		t.Fatal(task)
	}
	if registered, err := s.updateNode(node.ID); err != nil || registered.Name != node.Name {
		t.Fatal(registered, err)
	}
}

// Run against the SSH and SFTP test server from TestAgentSSHDeployment. The
// task survives its start call and must pause before sending any commands.
func testBackgroundDeployment(t *testing.T, s *Studio, req AgentDeployRequest, cert AgentCertificate, programs fs.FS) AgentDeployResult {
	t.Helper()
	events := make(chan AgentSetupTask, 64)
	var result AgentDeployResult
	for _, confirm := range []bool{false, true} {
		id, err := s.StartAgentSetup(req, cert, programs, func(task AgentSetupTask) { events <- task })
		if err != nil {
			t.Fatal(err)
		}
		waiting := setupEvent(t, events, "WAITING")
		if waiting.ID != id || waiting.Fingerprint == "" || waiting.Fingerprint != req.ConfirmedFingerprint ||
			!strings.HasPrefix(waiting.SSHHost, "tester@") || !s.Busy() {
			t.Fatal(waiting)
		}
		if s.DismissAgentSetup(id) == nil || s.AnswerAgentSetup(id, "wrong") == nil || s.AnswerAgentSetup(p.ID(), waiting.Fingerprint) == nil {
			t.Fatal("incorrect SSH confirmation accepted")
		}
		if _, err := s.StartAgentSetup(req, cert, programs, nil); err == nil {
			t.Fatal("second deployment acquired a busy slot")
		}
		if !confirm {
			if err := s.AnswerAgentSetup(id, ""); err != nil {
				t.Fatal(err)
			}
			_ = setupEvent(t, events, "CANCELLED")
		} else {
			if err := s.AnswerAgentSetup(id, waiting.Fingerprint); err != nil {
				t.Fatal(err)
			}
			done := setupEvent(t, events, "SUCCEEDED")
			result = done.Result
			data, err := json.Marshal(done)
			if err != nil || len(done.Steps) < 8 || done.Fingerprint != "" || strings.Contains(string(data), req.Node.Password) ||
				strings.Contains(string(data), cert.KeyPath) || strings.Contains(string(data), "BEGIN CERTIFICATE") {
				t.Fatal("invalid SSH task history", err)
			}
		}
		if s.AnswerAgentSetup(id, waiting.Fingerprint) == nil {
			t.Fatal("replayed SSH confirmation")
		}
		waitForSetupIdle(t, s)
	}
	return result
}
