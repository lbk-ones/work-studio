package studio

import (
	"context"
	"errors"
	"io/fs"
	"time"

	p "work-studio/pkg/agentprotocol"
)

// Only the worker retains the request. Neither the credential reference nor
// a previously confirmed host key can be reused from task history.
type agentUpdateItem struct {
	agentTaskProgress
	request AgentUpdateRequest
}

func (s *Studio) StartAgentUpdates(requests []AgentUpdateRequest, programs fs.FS, notify func(AgentSetupTask)) (string, error) {
	if len(requests) == 0 {
		return "", errors.New("请选择要更新的节点")
	}
	seen := make(map[string]bool, len(requests))
	for _, req := range requests {
		if req.NodeID == "" || seen[req.NodeID] {
			return "", errors.New("节点 ID 为空或重复，请重新选择")
		}
		if len(requests) > 1 && req.ExpectedVersion == "" {
			return "", errors.New("批量更新需要核对每台节点的版本")
		}
		seen[req.NodeID] = true
	}
	ctx, done, err := s.reserveAgentDeployment(context.Background())
	if err != nil {
		return "", err
	}
	id := p.ID()
	jobs := make([]*agentSetupJob, 0, len(requests))
	ready := make(chan agentUpdateItem, len(requests))
	for _, req := range requests {
		req.ConfirmedFingerprint = ""
		task := AgentSetupTask{ID: id, Kind: "update", Name: req.NodeID, StartedAt: time.Now().UnixMilli()}
		if req.ExpectedVersion != "" {
			task.ID, task.BatchID = p.ID(), id
		}
		if req.EnrollOnly {
			task.Kind = "enroll"
		}
		// These fields are for display only. The worker checks the address,
		// credential revision and version again at execution time.
		if node, err := s.updateNode(req.NodeID); err == nil {
			task.Name, task.Address = node.Name, node.Address
		}
		if key, err := s.credential(req.CredentialID); err == nil && key.Kind == "ssh" && key.Revision == req.Revision {
			task.SSHHost = key.Username + "@" + key.Host
		}
		task.step("QUEUED", "等待执行")
		job := &agentSetupJob{task: task}
		jobs = append(jobs, job)
		ready <- agentUpdateItem{agentTaskProgress{s, job, notify}, req}
	}
	s.addAgentTasks(jobs)
	go func() {
		defer done()
		// A waiting host gives up its turn. Each challenge returns exactly
		// one item, even on shutdown, so done also joins all the waiters.
		for remaining := len(jobs); remaining > 0; {
			item := <-ready
			if pin := item.run(ctx, programs); pin != "" {
				answer := item.challenge(pin)
				go item.awaitFingerprint(ctx, pin, answer, ready)
			} else {
				remaining--
			}
		}
	}()
	return id, nil
}

func (item agentUpdateItem) run(ctx context.Context, programs fs.FS) string {
	start := false
	item.update(func(task *AgentSetupTask) {
		if ctx.Err() != nil {
			task.Status, task.FinishedAt = "CANCELLED", time.Now().UnixMilli()
			return
		}
		task.step("RUNNING", "检查节点状态")
		start = true
	})
	if !start {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, agentDeploymentTimeout)
	defer cancel()
	result, err := item.studio.runAgentMaintenance(ctx, item.request, programs, false, item.report)
	if err == nil && result.Fingerprint != "" {
		return result.Fingerprint
	}
	item.update(func(task *AgentSetupTask) {
		task.FinishedAt = time.Now().UnixMilli()
		task.Result.NodeID = item.request.NodeID
		task.Result.Warning = result.Warning
		task.Version = result.Version
		switch {
		case err == nil:
			task.Status, task.Stage = "SUCCEEDED", "已更新并通过连接测试"
			if result.EnrollmentOnly {
				task.Kind, task.Stage = "enroll", "证书已登记，连接测试通过，Agent 未重启"
			}
		case errors.Is(ctx.Err(), context.Canceled):
			task.Status = "CANCELLED"
		default:
			task.Status, task.Problem = "FAILED", err.Error()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				task.Problem = "操作超过 3 分钟，请检查当前步骤。" + task.Problem
			}
		}
	})
	return ""
}

func (item agentUpdateItem) awaitFingerprint(ctx context.Context, pin string, answer <-chan bool, ready chan<- agentUpdateItem) {
	ctx, cancel := context.WithTimeout(ctx, agentDeploymentTimeout)
	defer cancel()
	var approved bool
	select {
	case <-ctx.Done():
	case approved = <-answer:
	}
	item.update(func(task *AgentSetupTask) {
		item.job.answer = nil
		task.Fingerprint = ""
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			task.Status, task.Problem = "FAILED", "核对 SSH 主机指纹超时，请重试"
			task.Result.NodeID = item.request.NodeID
		case !approved || ctx.Err() != nil:
			task.Status = "CANCELLED"
		default:
			item.request.ConfirmedFingerprint = pin
			task.step("QUEUED", "指纹已确认，等待执行")
			return
		}
		task.FinishedAt = time.Now().UnixMilli()
	})
	ready <- item
}

// 只停止尚未执行的节点，避免打断当前节点的程序替换或回退。
func (s *Studio) StopAgentUpdates(batchID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if batchID == "" {
		return errors.New("请选择更新批次")
	}
	for _, job := range s.agentSetupTasks {
		task := &job.task
		if task.BatchID != batchID || (task.Status != "QUEUED" && task.Status != "WAITING") {
			continue
		}
		if job.answer != nil {
			job.answer <- false
			job.answer = nil
		}
		task.Status, task.Fingerprint, task.FinishedAt = "CANCELLED", "", time.Now().UnixMilli()
	}
	return nil
}
