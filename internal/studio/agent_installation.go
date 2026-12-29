package studio

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// 所有 SSH 维护都从已登记的节点推导安装目录，禁止调用方传入文件路径。
type agentInstallation struct {
	node     AgentNode
	conn     *ssh.Client
	files    *sftp.Client
	target   deployHost
	original []byte
	stage    string
	keep     bool // 无法确认替换结果时，保留备份和维护锁
}

func (s *Studio) openAgentInstallation(ctx context.Context, req AgentUpdateRequest, report func(string)) (*agentInstallation, string, error) {
	node, err := s.updateNode(req.NodeID)
	if err != nil {
		return nil, "", err
	}
	if req.Address != node.Address {
		return nil, "", errors.New("节点地址已改变，请刷新后重试")
	}
	host, err := AgentCertificateHost(node.Address)
	if err != nil {
		return nil, "", err
	}
	report("验证 SSH 主机并登录")
	conn, pin, err := s.agentDeploySSH(ctx, host, req.CredentialID, req.Revision, req.ConfirmedFingerprint)
	if err != nil || pin != "" {
		return nil, pin, err
	}
	report("核对 Linux 架构、安装目录与节点 ID")
	target, err := inspectDeployHost(conn, deployPort(node.Address), true)
	if err != nil {
		conn.Close()
		return nil, "", err
	}
	files, err := sftp.NewClient(conn)
	if err != nil {
		conn.Close()
		return nil, "", fmt.Errorf("打开 SFTP 失败：%w", err)
	}
	original, err := target.readInstallation(files)
	if err != nil {
		files.Close()
		conn.Close()
		return nil, "", err
	}
	return &agentInstallation{node: node, conn: conn, files: files, target: target, original: original}, "", nil
}

// 暂存目录同时充当远端互斥锁。只读打开不会创建目录或修改文件。
func (a *agentInstallation) lock() error {
	stage := path.Join(a.target.dir, updateDir)
	if err := a.files.Mkdir(stage); err != nil {
		return fmt.Errorf("无法新建 %s，请检查是否已有维护任务或未处理的备份：%w", stage, err)
	}
	a.stage = stage
	if err := a.files.Chmod(stage, 0700); err != nil {
		return err
	}
	return a.target.checkLaunchMethod(a.conn, a.files)
}

func (a *agentInstallation) close() {
	clear(a.original)
	if a.stage != "" && !a.keep {
		for _, name := range []string{"next", "previous", "candidate", "agent.json.next", "agent.json.previous"} {
			_ = a.files.Remove(path.Join(a.stage, name))
		}
		_ = a.files.RemoveDirectory(a.stage)
	}
	a.files.Close()
	a.conn.Close()
}

func (a *agentInstallation) stageConfig(data []byte) (string, error) {
	file := deployFile{"agent.json.next", data, 0600}
	if err := file.upload(a.files, path.Join(a.stage, file.name)); err != nil {
		return "", fmt.Errorf("上传临时 agent.json 失败：%w", err)
	}
	return fmt.Sprintf("%x  agent.json.next\n", sha256.Sum256(data)), nil
}

func (a *agentInstallation) backupPath() string { return path.Join(a.stage, "agent.json.previous") }

// 写入前再核对一次完整文件，包括可能刚续期的其他控制端证书。
func (a *agentInstallation) replaceConfig(data []byte) error {
	configPath := path.Join(a.target.dir, "agent.json")
	if data == nil {
		return a.target.checkConfigUnchanged(a.files, a.original)
	}
	if err := a.files.Link(configPath, a.backupPath()); err != nil {
		return fmt.Errorf("备份 agent.json 失败，未替换文件：%w", err)
	}
	if err := a.target.checkConfigUnchanged(a.files, a.original); err != nil {
		return err
	}
	a.keep = true
	if err := a.files.PosixRename(path.Join(a.stage, "agent.json.next"), configPath); err != nil {
		if _, ok := errors.AsType[*sftp.StatusError](err); ok {
			a.keep = false
			return fmt.Errorf("SFTP 原子替换 agent.json 失败：%w", err)
		}
		return fmt.Errorf("无法确认配置替换结果，请检查 %s 和备份 %s：%w", configPath, a.backupPath(), err)
	}
	return nil
}

func (a *agentInstallation) restoreConfig(data []byte) error {
	if data == nil {
		return nil
	}
	if err := a.target.checkConfigUnchanged(a.files, data); err != nil {
		return err
	}
	return a.files.PosixRename(a.backupPath(), path.Join(a.target.dir, "agent.json"))
}
