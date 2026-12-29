package desktop

import (
	"context"
	"embed"
	"fmt"

	"work-studio/internal/studio"
)

// Exclude extensionless binaries left by older builds.
//
//go:embed agentbin/*.*
var agentPrograms embed.FS

// GenerateAgentCertificate 在用户选择的目录下生成独立的 Agent 证书目录。
func (s *Service) GenerateAgentCertificate(host string) (*studio.AgentCertificate, error) {
	name, err := studio.AgentCertificateHost(host)
	if err != nil {
		return nil, err
	}
	dir, err := dialogSelection(s.app.Dialog.OpenFile().SetTitle("选择 Agent 证书和私钥的保存目录").
		CanChooseFiles(false).CanChooseDirectories(true).AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || dir == "" {
		return nil, err
	}
	cert, err := studio.GenerateAgentCertificate(name, dir)
	if err != nil {
		return nil, err
	}
	s.certMu.Lock()
	s.generatedCert = cert
	s.certMu.Unlock()
	return cert, nil
}

// 自动部署只使用桌面端本次生成的证书和内置的 Agent。切换页面或
// 为其他节点生成证书不会更换运行中任务的证书。
func (s *Service) StartAgentSetup(request studio.AgentDeployRequest) (string, error) {
	var cert studio.AgentCertificate
	if request.CredentialID != "" {
		s.certMu.Lock()
		if s.generatedCert != nil {
			cert = *s.generatedCert
		}
		s.certMu.Unlock()
		if cert.PEM == "" || request.Node.TLSCertificate == nil || *request.Node.TLSCertificate != cert.PEM {
			return "", fmt.Errorf("请先在当前窗口生成部署证书")
		}
	}
	return s.core.StartAgentSetup(request, cert, agentPrograms, s.notifyAgentTask)
}

func (s *Service) notifyAgentTask(task studio.AgentSetupTask) {
	s.app.Event.Emit("agent:setup", task)
}

func (s *Service) AgentSetupTasks() []studio.AgentSetupTask { return s.core.AgentSetupTasks() }

func (s *Service) AnswerAgentSetup(id, fingerprint string) error {
	return s.core.AnswerAgentSetup(id, fingerprint)
}

func (s *Service) DismissAgentSetup(id string) error { return s.core.DismissAgentSetup(id) }

func (s *Service) AgentUpdateCredentials(id string) ([]studio.Credential, error) {
	return s.core.AgentUpdateCredentials(id)
}

func (s *Service) ReadRemoteAgentConfig(ctx context.Context, request studio.AgentUpdateRequest) (studio.RemoteAgentConfig, error) {
	return s.core.ReadRemoteAgentConfig(ctx, request)
}

func (s *Service) SaveRemoteAgentConfig(ctx context.Context, request studio.AgentUpdateRequest, revision, content string, restart bool) (studio.RemoteAgentConfig, error) {
	return s.core.SaveRemoteAgentConfig(ctx, request, revision, content, restart)
}

func (s *Service) StartAgentUpdates(requests []studio.AgentUpdateRequest) (string, error) {
	return s.core.StartAgentUpdates(requests, agentPrograms, s.notifyAgentTask)
}

func (s *Service) StopAgentUpdates(batchID string) error {
	return s.core.StopAgentUpdates(batchID)
}

// RestartAgent 使用原部署账户重启已安装的 Agent，并重新连接测试。
func (s *Service) RestartAgent(ctx context.Context, request studio.AgentUpdateRequest) (studio.AgentUpdateResult, error) {
	return s.core.RestartAgent(ctx, request, func(stage string) {
		s.app.Event.Emit("agent:restart", map[string]string{"id": request.NodeID, "stage": stage})
	})
}

// PickAgentCertificate 只导入服务器的公钥证书。
func (s *Service) PickAgentCertificate() (*studio.AgentCertificate, error) {
	path, err := dialogSelection(s.app.Dialog.OpenFile().SetTitle("选择 Agent 服务器证书 server.crt").
		AddFilter("PEM 服务器证书", "*.crt;*.pem;*.cer").CanChooseFiles(true).
		CanChooseDirectories(false).AttachToWindow(s.window).PromptForSingleSelection())
	if err != nil || path == "" {
		return nil, err
	}
	return studio.ReadAgentCertificate(path)
}
