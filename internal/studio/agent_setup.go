package studio

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"

	p "work-studio/pkg/agentprotocol"
)

type AgentSetupStep struct {
	Stage     string `json:"stage"`
	StartedAt int64  `json:"startedAt"`
}

// Only these display fields leave the worker. Never keep the request, node
// password, SSH secret, private key or generated configuration in history.
type AgentSetupTask struct {
	ID          string            `json:"id"`
	Kind        string            `json:"kind"`
	BatchID     string            `json:"batchId,omitempty"`
	Version     string            `json:"version,omitempty"`
	Name        string            `json:"name"`
	Address     string            `json:"address"`
	SSHHost     string            `json:"sshHost"`
	Overwrite   bool              `json:"overwrite"`
	Status      string            `json:"status"`
	Stage       string            `json:"stage"`
	StartedAt   int64             `json:"startedAt"`
	FinishedAt  int64             `json:"finishedAt"`
	Steps       []AgentSetupStep  `json:"steps"`
	Problem     string            `json:"problem"`
	Fingerprint string            `json:"fingerprint"`
	Result      AgentDeployResult `json:"result"`
}

type agentSetupJob struct {
	task   AgentSetupTask
	answer chan bool
}

func (job *agentSetupJob) snapshot() AgentSetupTask {
	task := job.task
	task.Steps = slices.Clone(task.Steps)
	return task
}

// 保留最近十次提交。一个批次的节点相邻，不能在批次中间截断历史。
func (s *Studio) addAgentTasks(jobs []*agentSetupJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	history := s.agentSetupTasks
	groups := 0
	for i, job := range history {
		if i == 0 || job.task.BatchID == "" || job.task.BatchID != history[i-1].task.BatchID {
			groups++
			if groups == 10 {
				history = history[:i]
				break
			}
		}
	}
	s.agentSetupTasks = slices.Concat(jobs, history)
}

type agentTaskProgress struct {
	studio *Studio
	job    *agentSetupJob
	notify func(AgentSetupTask)
}

func (p agentTaskProgress) update(change func(*AgentSetupTask)) {
	p.studio.mu.Lock()
	// A stopped batch or a declined SSH challenge may still have a queue entry.
	if p.job.task.FinishedAt != 0 {
		p.studio.mu.Unlock()
		return
	}
	change(&p.job.task)
	task := p.job.snapshot()
	p.studio.mu.Unlock()
	if p.notify != nil {
		p.notify(task)
	}
}

func (task *AgentSetupTask) step(status, stage string) {
	task.Status, task.Stage, task.Fingerprint = status, stage, ""
	task.Steps = append(task.Steps, AgentSetupStep{Stage: stage, StartedAt: time.Now().UnixMilli()})
}

func (p agentTaskProgress) report(stage string) {
	p.update(func(task *AgentSetupTask) { task.step("RUNNING", stage) })
}

func (p agentTaskProgress) challenge(fingerprint string) <-chan bool {
	answer := make(chan bool, 1)
	p.update(func(task *AgentSetupTask) {
		p.job.answer = answer
		task.step("WAITING", "等待核对 SSH 主机指纹")
		task.Fingerprint = fingerprint
	})
	return answer
}

func (s *Studio) AgentSetupTasks() []AgentSetupTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]AgentSetupTask, len(s.agentSetupTasks))
	for i, job := range s.agentSetupTasks {
		list[i] = job.snapshot()
	}
	return list
}

func (s *Studio) DismissAgentSetup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, job := range s.agentSetupTasks {
		if job.task.ID == id {
			if job.task.FinishedAt == 0 {
				return errors.New("节点任务尚未结束")
			}
			s.agentSetupTasks = slices.Delete(s.agentSetupTasks, i, i+1)
			break
		}
	}
	return nil
}

// An empty answer declines a first-use challenge. Confirmation is bound to
// one task and the exact observed fingerprint, never a mutable UI form.
func (s *Studio) AnswerAgentSetup(id, fingerprint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, job := range s.agentSetupTasks {
		if job.task.ID != id || job.answer == nil {
			continue
		}
		if fingerprint != "" && fingerprint != job.task.Fingerprint {
			return errors.New("SSH 主机指纹与当前任务不匹配")
		}
		job.answer <- fingerprint != ""
		job.answer = nil
		return nil
	}
	return errors.New("当前任务已不再等待确认")
}

// StartAgentSetup is independent of the originating window's RPC lifetime.
// Studio.Close still cancels and joins it through the normal deployment slot.
func (s *Studio) StartAgentSetup(req AgentDeployRequest, cert AgentCertificate, programs fs.FS, notify func(AgentSetupTask)) (string, error) {
	if err := req.Node.normalize(true); err != nil {
		return "", err
	}
	var host string
	if req.CredentialID != "" {
		credential, err := s.credential(req.CredentialID)
		if err != nil {
			return "", err
		}
		if credential.Kind != "ssh" || credential.Revision != req.Revision {
			return "", errors.New("SSH 凭证已变更，请重新选择")
		}
		host = credential.Username + "@" + credential.Host
	} else if req.Overwrite || req.Revision != "" {
		return "", errors.New("请先选择部署所用的 SSH 凭证")
	}
	req.ConfirmedFingerprint = ""
	ctx, done, err := s.beginAgentDeployment(context.Background())
	if err != nil {
		return "", err
	}
	id := p.ID()
	start := time.Now().UnixMilli()
	job := &agentSetupJob{task: AgentSetupTask{
		ID: id, Kind: "setup", Name: req.Node.Name, Address: req.Node.Address, SSHHost: host, Overwrite: req.Overwrite,
		Status: "RUNNING", Stage: "确认节点配置", StartedAt: start,
		Steps: []AgentSetupStep{{Stage: "确认节点配置", StartedAt: start}},
	}}
	s.addAgentTasks([]*agentSetupJob{job})
	go func() {
		defer done()
		progress := agentTaskProgress{s, job, notify}
		confirm := func(fingerprint string) bool {
			answer := progress.challenge(fingerprint)
			select {
			case <-ctx.Done():
				return false
			case ok := <-answer:
				return ok && ctx.Err() == nil
			}
		}
		result, err := s.runAgentSetup(ctx, req, cert, programs, progress.report, confirm)
		progress.update(func(task *AgentSetupTask) {
			job.answer = nil
			task.Fingerprint = ""
			task.FinishedAt = time.Now().UnixMilli()
			task.Result = result
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded) && result.NodeID == "":
				task.Status, task.Problem = "FAILED", "节点接入超过 3 分钟，请检查当前步骤后重试"
			case errors.Is(err, context.Canceled):
				task.Status = "CANCELLED"
			case err != nil:
				task.Status = "FAILED"
				task.Problem = strings.ReplaceAll(err.Error(), req.Node.Password, "***")
			case result.TestError != "":
				task.Status = "UNREACHABLE"
				task.Result.TestError = strings.ReplaceAll(result.TestError, req.Node.Password, "***")
			default:
				task.Status = "SUCCEEDED"
				task.Stage = "已登记，节点未启用"
				if req.Node.Enabled {
					task.Stage = "节点已登记，连接测试通过"
				}
			}
		})
	}()
	return id, nil
}

func (s *Studio) runAgentSetup(ctx context.Context, req AgentDeployRequest, cert AgentCertificate, programs fs.FS, report func(string), confirm func(string) bool) (AgentDeployResult, error) {
	if req.CredentialID == "" {
		report("登记节点")
		node, err := s.AddAgent(req.Node)
		if err != nil {
			return AgentDeployResult{}, err
		}
		result := AgentDeployResult{NodeID: node.ID}
		if req.Node.Enabled {
			if err := s.testSetupConnection(ctx, node.ID, report); err != nil {
				result.TestError = err.Error()
			}
		}
		return result, nil
	}
	result, err := s.deployAgent(ctx, req, cert, programs, report)
	if err != nil || result.Fingerprint == "" {
		return result, err
	}
	if !confirm(result.Fingerprint) {
		return AgentDeployResult{}, context.Canceled
	}
	// Reconnect and verify the server presents exactly the key just approved.
	req.ConfirmedFingerprint = result.Fingerprint
	return s.deployAgent(ctx, req, cert, programs, report)
}
