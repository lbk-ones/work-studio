package studio

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"work-studio/internal/agentruntime"
)

// RemoteAgentConfig 仅包含可编辑的运行策略，不向界面传输完整文件、口令或证书。
type RemoteAgentConfig struct {
	Fingerprint string `json:"fingerprint"`
	Revision    string `json:"revision"`
	Content     string `json:"content"`
	Warning     string `json:"warning"`
}

func (s *Studio) ReadRemoteAgentConfig(ctx context.Context, req AgentUpdateRequest) (RemoteAgentConfig, error) {
	return s.remoteAgentConfig(ctx, req, "", "", false)
}

func (s *Studio) SaveRemoteAgentConfig(ctx context.Context, req AgentUpdateRequest, revision, content string, restart bool) (RemoteAgentConfig, error) {
	if revision == "" || content == "" || len(content) > agentConfigLimit {
		return RemoteAgentConfig{}, errors.New("请先读取远端 agent.json，并确认配置不为空且未超过 1 MiB")
	}
	return s.remoteAgentConfig(ctx, req, revision, content, restart)
}

func remoteConfigRevision(req AgentUpdateRequest, data []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00", req.NodeID, req.Address, req.CredentialID, req.Revision)
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (s *Studio) remoteAgentConfig(ctx context.Context, req AgentUpdateRequest, revision, content string, restart bool) (RemoteAgentConfig, error) {
	var result RemoteAgentConfig
	if req.ExpectedVersion != "" || req.EnrollOnly {
		return result, errors.New("远程配置不接受批量更新版本或登记证书选项")
	}
	ctx, done, err := s.beginAgentDeployment(ctx)
	if err != nil {
		return result, err
	}
	defer done()
	a, pin, err := s.openAgentInstallation(ctx, req, func(string) {})
	if err != nil || pin != "" {
		return RemoteAgentConfig{Fingerprint: pin}, err
	}
	defer a.close()
	current := remoteConfigRevision(req, a.original)
	if revision != "" && revision != current {
		return result, errors.New("远端 agent.json 或 SSH 凭证已变化，请重新读取配置后再保存")
	}
	// 使用与原地重启相同的身份、证书绑定和安装校验，不触发证书登记。
	if _, err := s.prepareAgentConfig(a.original, a.node.ID, true, false); err != nil {
		return result, err
	}
	var cfg agentruntime.Config
	if err := json.Unmarshal(a.original, &cfg); err != nil {
		return result, errors.New("远端 agent.json 格式无效")
	}
	if _, port, err := net.SplitHostPort(cfg.Listen); err != nil || port != deployPort(a.node.Address) {
		return result, errors.New("远端 agent.json 监听端口与节点不符")
	}
	fields, err := parseAgentConfig(a.original, false)
	if err != nil {
		return result, err
	}
	editable := editableAgentSettings(cfg)
	if revision == "" {
		view, err := json.MarshalIndent(editable, "", "  ")
		if err != nil {
			return result, err
		}
		return RemoteAgentConfig{Revision: current, Content: string(view)}, nil
	}
	data, err := mergeAgentSettings(fields, editable, []byte(content), a.target.dir)
	if err != nil {
		return result, err
	}
	defer clear(data)
	if err := s.writeRemoteAgentConfig(ctx, a, data, restart); err != nil {
		return result, err
	}
	info, err := s.finishAgentMaintenance(ctx, a.node, req.CredentialID, "保存配置")
	if err != nil {
		return result, err
	}
	return RemoteAgentConfig{Revision: remoteConfigRevision(req, data), Content: content, Warning: info.Warning}, nil
}

func (s *Studio) writeRemoteAgentConfig(ctx context.Context, a *agentInstallation, data []byte, restart bool) error {
	if err := a.lock(); err != nil {
		return err
	}
	if err := s.checkAgentIdle(a.node, "", ""); err != nil {
		return err
	}
	checksum, err := a.stageConfig(data)
	if err != nil {
		return err
	}
	if err := verifyDeployFiles(a.conn, a.stage, checksum); err != nil {
		return err
	}
	release, err := s.reserveMaintenance(a.node.ID)
	if err != nil {
		return err
	}
	defer release()
	if err := s.checkAgentIdle(a.node, "", ""); err != nil {
		return err
	}
	if deadline, _ := ctx.Deadline(); time.Until(deadline) < 50*time.Second {
		return errors.New("准备耗时过长，未修改配置，请检查网络后重试")
	}
	if err := a.replaceConfig(data); err != nil {
		return err
	}
	if restart {
		probe := func() error {
			return s.restartAndProbe(ctx, a.node.ID, a.target, a.conn, "", func(string) {})
		}
		if err := probe(); err != nil {
			if restoreErr := a.restoreConfig(data); restoreErr != nil {
				return fmt.Errorf("新配置重启失败（%v），请检查配置备份 %s：%w", err, a.backupPath(), restoreErr)
			}
			a.keep = false
			if restartErr := probe(); restartErr != nil {
				return fmt.Errorf("已恢复原配置，但未能确认 Agent 可用：%w", restartErr)
			}
			return fmt.Errorf("新配置未生效，已恢复原配置并通过连接测试：%w", err)
		}
	}
	a.keep = false
	return nil
}
