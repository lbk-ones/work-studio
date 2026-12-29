package studio

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	p "work-studio/pkg/agentprotocol"

	"golang.org/x/crypto/ssh"
)

// 部署命令仅包含校验过的路径和数字端口，密钥与口令始终走 SFTP。
type deployHost struct {
	arch    string
	root    bool
	dir     string
	service string
}

const deployInspect = `uname -s && uname -m && id -u && printf '%s\n' "$HOME"`

var deployHome = regexp.MustCompile(`^/[A-Za-z0-9_./+-]+$`)

func inspectDeployHost(conn *ssh.Client, port string, autostart bool) (deployHost, error) {
	var target deployHost
	session, err := conn.NewSession()
	if err != nil {
		return target, err
	}
	defer session.Close()
	output, err := session.Output(deployInspect)
	if err != nil {
		return target, fmt.Errorf("无法获取服务器平台：%w", err)
	}
	return parseDeployHost(string(output), port, autostart)
}

func parseDeployHost(output, port string, autostart bool) (deployHost, error) {
	var target deployHost
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if len(lines) != 4 || lines[0] != "Linux" {
		return target, errors.New("自动部署仅支持 Linux x64 和 ARM64，请检查 SSH 登录环境")
	}
	switch lines[1] {
	case "x86_64", "amd64":
		target.arch = "amd64"
	case "aarch64", "arm64":
		target.arch = "arm64"
	default:
		return target, errors.New("自动部署仅支持 Linux x64 和 ARM64")
	}
	uid, err := strconv.ParseUint(lines[2], 10, 32)
	if err != nil || !deployHome.MatchString(lines[3]) || path.Clean(lines[3]) != lines[3] {
		return target, errors.New("无法识别 SSH 用户或其主目录，请使用标准 Linux 主目录")
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil || p == 0 || strconv.Itoa(int(p)) != port {
		return target, errors.New("Agent 端口无效")
	}
	target.root = uid == 0
	name := "workstudio-agent-" + port
	target.dir = path.Join(lines[3], name)
	if autostart {
		target.service = name + ".service"
	}
	return target, nil
}

func (target deployHost) systemctl() string {
	if target.root {
		return "systemctl --no-ask-password"
	}
	return "systemctl --user --no-ask-password"
}

func (target deployHost) check(conn *ssh.Client, port string) error {
	script := fmt.Sprintf(`command -v sha256sum >/dev/null || exit 40
if [ -e %[1]s ] || [ -L %[1]s ]; then exit 41; fi
if command -v ss >/dev/null && ss -H -ltn 'sport = :%[2]s' | grep -q .; then exit 42; fi
`, target.dir, port)
	if target.service == "" {
		script += "command -v nohup >/dev/null || exit 43\n"
	} else {
		script += fmt.Sprintf(`state=$(%s show --property=LoadState --value %s)
case "$state" in
  not-found) ;;
  "") exit 44 ;;
  *) exit 45 ;;
esac
`, target.systemctl(), target.service)
		if !target.root {
			script += "command -v loginctl >/dev/null || exit 44\n"
		}
	}
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	err = session.Run(script)
	if exit, ok := errors.AsType[*ssh.ExitError](err); ok {
		switch exit.ExitStatus() {
		case 40:
			return errors.New("服务器缺少 sha256sum，无法校验上传文件")
		case 41:
			return fmt.Errorf("%s 已存在，为避免覆盖已停止部署", target.dir)
		case 42:
			return fmt.Errorf("Agent 端口 %s 已被占用", port)
		case 43:
			return errors.New("服务器缺少 nohup，无法后台启动")
		case 44:
			return errors.New("无法访问 systemd，请检查 SSH 用户的服务管理权限，或关闭开机自启")
		case 45:
			return fmt.Errorf("已有同名服务 %s，未覆盖", target.service)
		}
	}
	if err != nil {
		return fmt.Errorf("检查部署环境失败：%w", err)
	}
	return nil
}

// 先完成文件校验，再改变用户的登录设置。无权启用时仍可清理文件并重试。
func enableDeployLinger(conn *ssh.Client) error {
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	if err := session.Run(`[ "$(loginctl show-user "$(id -u)" -p Linger --value)" = yes ] ||
loginctl --no-ask-password enable-linger "$(id -un)"`); err != nil {
		return fmt.Errorf("无法启用用户开机自启，请管理员为该 SSH 用户启用 linger，或关闭开机自启：%w", err)
	}
	return nil
}

func (target deployHost) unit() string {
	wantedBy := "default.target"
	if target.root {
		wantedBy = "multi-user.target"
	}
	return fmt.Sprintf(`[Unit]
Description=Work Studio Agent
After=network.target

[Service]
Type=simple
WorkingDirectory=%[1]s
Environment=WORK_STUDIO_AGENT_HOME=%[1]s
ExecStart=%[1]s/workstudio-agent --home %[1]s
UMask=0077
Restart=on-failure
RestartSec=5

[Install]
WantedBy=%[2]s
`, target.dir, wantedBy)
}

func (target deployHost) start(conn *ssh.Client) error {
	// 校验启动后的状态，避免仅凭后台命令提交成功就判定服务可用。
	var script string
	if target.service == "" {
		script = `nohup ./workstudio-agent --home "$PWD" </dev/null >agent.log 2>&1 &
pid=$!
sleep 1
kill -0 "$pid"
`
	} else {
		ctl := target.systemctl()
		script = fmt.Sprintf(`%[1]s enable %[2]s/%[3]s &&
%[1]s start %[3]s &&
%[1]s is-enabled --quiet %[3]s || exit 1
`, ctl, target.dir, target.service) + target.waitForService()
	}
	return target.launch(conn, script, false)
}

func (target deployHost) logLocation() string {
	if target.service == "" {
		return target.dir + "/agent.log"
	}
	if !target.root {
		return "journalctl --user -u " + target.service
	}
	return "journalctl -u " + target.service
}

// 仅在启动失败时读取本次启动的少量日志。在远端归类，SSH 只传回退出码，
// 不把可能含有口令、证书或命令输出的原文带回桌面端。
func (target deployHost) launchScript(script string, restart bool) string {
	before := ""
	logs := `[ -f agent.log ] && [ ! -L agent.log ] && tail -c 32768 agent.log 2>/dev/null`
	if target.service != "" {
		before = "started=$(date +%s)\n"
		logs = `[ -n "$started" ] && timeout 2s ` + target.logLocation() + ` --no-pager -o cat -n 40 --since "@$started" 2>/dev/null`
	} else if restart {
		before = "size=$(stat -c %s agent.log 2>/dev/null)\n"
		logs = `[ -n "$size" ] && [ -f agent.log ] && [ ! -L agent.log ] &&
  tail -c "+$((size + 1))" agent.log 2>/dev/null | tail -c 32768`
	}
	return before + `failure=$(
  {
` + script + `
  } 2>&1
) && exit 0
{
  printf '%s\n' "$failure"
  ` + logs + `
} | LC_ALL=C awk '
  { msg = tolower($0) }
  /XDG_CONFIG_HOME|WORK_STUDIO_AGENT_HOME/ { reason = 51; next }
  msg ~ /address already in use/ { reason = 52; next }
  msg ~ /permission denied|access denied|operation not permitted|authentication required|read-only file system/ { reason = 53; next }
  msg ~ /read agent configuration|listen must be|workdir must be|maxconcurrency must|controllercertificates|controller.*password|agent requires https|database[.]|tls:|server[.](crt|key)/ { reason = 54; next }
  msg ~ /agent data directory already in use/ { reason = 55 }
  END { exit (reason ? reason : 1) }
'`
}

func (target deployHost) launch(conn *ssh.Client, script string, restart bool) error {
	err := target.runInDirectory(conn, target.launchScript(script, restart))
	if err == nil {
		return nil
	}
	reason := "未能确认 Agent 启动"
	if exit, ok := errors.AsType[*ssh.ExitError](err); ok {
		switch exit.ExitStatus() {
		case 51:
			reason = "Agent 缺少 HOME 或 XDG_CONFIG_HOME，请将 WORK_STUDIO_AGENT_HOME 设为 " + target.dir
		case 52:
			reason = "Agent 监听端口已被占用"
		case 53:
			reason = "Agent 启动权限不足，请检查服务管理权限、安装目录读写权限和程序执行权限"
		case 54:
			reason = "Agent 配置或证书无效，请检查 agent.json、server.crt 和 server.key"
		case 55:
			reason = "Agent 数据目录已被其他进程占用"
		}
	}
	return fmt.Errorf("%s。文件保留在 %s，请检查 %s", reason, target.dir, target.logLocation())
}

func (target deployHost) runInDirectory(conn *ssh.Client, script string) error {
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	return session.Run("cd " + target.dir + " || exit 1\numask 077\n" + script)
}

// 仅管理一键部署的服务或以原参数、原目录运行的独立进程。
func (target deployHost) checkRestart(conn *ssh.Client) error {
	script := `[ -f agent.log ] && [ ! -L agent.log ] && [ -d /proc/self ] && command -v nohup >/dev/null`
	if target.service != "" {
		script = fmt.Sprintf(`unit=$(%[1]s show --property=FragmentPath --value %[2]s) &&
[ "$unit" -ef "$PWD/%[2]s" ] &&
pid=$(%[1]s show --property=MainPID --value %[2]s) &&
{ [ "$pid" = 0 ] || [ "/proc/$pid/exe" -ef workstudio-agent ]; }
`, target.systemctl(), target.service)
	}
	if err := target.runInDirectory(conn, script); err != nil {
		return fmt.Errorf("无法核对 %s 的原启动方式或服务归属，已停止操作：%w", target.dir, err)
	}
	return nil
}

// Type=simple 可能在 exec 完成前就返回 active。只轮询状态和目标程序的 inode，
// 不重复发送启动命令。真正的可用性还需通过新的 WebSocket 握手和 Ping 验证。
func (target deployHost) waitForService() string {
	return fmt.Sprintf(`i=0
while [ "$i" -lt 50 ]; do
  if %[1]s is-active --quiet %[2]s &&
     pid=$(%[1]s show --property=MainPID --value %[2]s) &&
     [ "$pid" -gt 0 ] && [ "/proc/$pid/exe" -ef workstudio-agent ]; then
    sleep 0.1
    [ "/proc/$pid/exe" -ef workstudio-agent ] && exit 0
  fi
  case "$(%[1]s show --property=SubState --value %[2]s)" in
    auto-restart|failed) exit 1 ;;
  esac
  i=$((i+1))
  sleep 0.1
done
exit 1
`, target.systemctl(), target.service)
}

func (target deployHost) restart(conn *ssh.Client, old string) error {
	if target.service != "" {
		return target.launch(conn, target.systemctl()+" restart "+target.service+" || exit 1\n"+target.waitForService(), true)
	}
	// 历史版本的 nohup 安装没有 PID 文件。原地重启用当前程序，更新或回退用备份的 inode 核对进程，
	// 不以进程名或端口批量停止，也不影响同一程序的构建辅助进程。
	exe := "./workstudio-agent"
	if old != "" {
		exe = updateDir + "/" + old
	}
	return target.launch(conn, "old="+exe+"\n"+restartBackground, true)
}

const stopBackground = `pid=
for exe in /proc/[0-9]*/exe; do
  [ "$exe" -ef "$old" ] || continue
  proc=${exe%/exe}
  [ "$proc/cwd" -ef "$PWD" ] || continue
  args=$(tr '\000' '\n' <"$proc/cmdline") || exit 1
  [ "$args" = "./workstudio-agent
--home
$PWD" ] || continue
  [ -z "$pid" ] || exit 1
  pid=${proc##*/}
done
if [ -n "$pid" ] && [ "/proc/$pid/exe" -ef "$old" ]; then
  kill -TERM "$pid" || exit 1
  i=0
  while [ "/proc/$pid/exe" -ef "$old" ]; do
    [ "$i" -lt 100 ] || exit 1
    sleep 0.1
    i=$((i+1))
  done
fi
`

const restartBackground = stopBackground + `nohup ./workstudio-agent --home "$PWD" </dev/null >>agent.log 2>&1 &
pid=$!
sleep 1
[ "/proc/$pid/exe" -ef workstudio-agent ]
`

// 工作区可能含单独挂载或 bind mount。检查实际路径并拒绝跨挂载点清理。
const checkOverwriteDirectory = `[ "$(pwd -P)" = "$PWD" ] && [ ! -L "$PWD" ] &&
awk -v dir="$PWD" '$5 == dir || index($5, dir "/") == 1 { exit 1 }' /proc/self/mountinfo || exit 60
`

// 旧程序在解析 HOME 或配置时就可能退出，此时还没创建 agent.lock。
// 只接受常规文件，停服后取得与 Agent 相同的排他锁，直至本次脚本退出。
const lockStoppedAgent = `[ ! -L agent.lock ] && [ -f agent.lock ] || exit 62
exec 9<>agent.lock
[ ! -L agent.lock ] && [ /proc/$$/fd/9 -ef agent.lock ] || exit 62
flock -n 9 || exit 63
`

func overwriteFailure(err error, fallback string) error {
	exit, ok := errors.AsType[*ssh.ExitError](err)
	if !ok {
		return fmt.Errorf("%s：%w", fallback, err)
	}
	switch exit.ExitStatus() {
	case 60:
		return errors.New("安装目录的真实路径不符、存在挂载点或无法读取挂载信息")
	case 61:
		return errors.New("服务器缺少 flock，无法确认原 Agent 已退出")
	case 62:
		return errors.New("agent.lock 不是常规文件、指向符号链接或已被替换")
	case 63:
		return errors.New("无法独占 agent.lock，请确认原 Agent 和其他维护任务已退出")
	case 64:
		return errors.New("无法停止原 systemd 服务，请检查服务状态和 SSH 用户权限")
	case 65:
		return errors.New("原 Agent 进程仍在运行，无法安全接管缺少 agent.lock 的目录")
	case 66:
		return errors.New("无法在原安装目录创建 agent.lock，请检查目录写入权限")
	case 67:
		return errors.New("无法重置原 systemd 服务的失败状态")
	case 68:
		return errors.New("无法禁用原 systemd 服务，请检查服务链接和 SSH 用户权限")
	case 69:
		return errors.New("systemd 刷新失败，请检查 daemon-reload 权限")
	case 70:
		return errors.New("刷新后仍有同名 systemd 服务，或无法查询 LoadState")
	case 71:
		return errors.New("原安装目录已重新出现，请重新核对后重试")
	case 72:
		return errors.New("原服务或自启链接仍有效、指向其他位置或无法确认归属")
	case 73:
		return errors.New("同名 systemd 服务的 FragmentPath 与原安装位置不符")
	case 74:
		return errors.New("原服务仍在运行或无法确认已停止，请检查 ActiveState、SubState 和 MainPID")
	case 75:
		return errors.New("无法移除已失效的 systemd 链接，请检查 SSH 用户权限")
	}
	return errors.New(fallback)
}

// 手动移走安装目录后，systemd 可能仍缓存旧 unit，且 disable 无法解析失效的链接。
// 只处理一键部署创建、仍精确指向原 unit 的悬空链接，不接管其他同名服务。
func (target deployHost) clearOrphanedUnit(conn *ssh.Client) error {
	unit := path.Base(target.dir) + ".service"
	base, wanted := "/etc/systemd/system", "multi-user.target.wants"
	if !target.root {
		base, wanted = path.Join(path.Dir(target.dir), ".config/systemd/user"), "default.target.wants"
	}
	session, err := conn.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	script := fmt.Sprintf(`dir=%[1]s
unit=%[2]s
link=%[3]s/$unit
wants=%[3]s/%[4]s/$unit
[ ! -e "$dir" ] && [ ! -L "$dir" ] || exit 71
[ -L "$link" ] || [ -L "$wants" ] || exit 0
check_links() {
  [ ! -e "$dir" ] && [ ! -L "$dir" ] || exit 71
  [ -L "$link" ] || [ -L "$wants" ] || exit 72
  [ ! -L "${wants%%/*}" ] || exit 72
  [ ! -e "$link" ] && [ ! -e "$wants" ] || exit 72
  [ ! -L "$link" ] || [ "$(readlink "$link")" = "$dir/$unit" ] || exit 72
  if [ -L "$wants" ]; then
    case "$(readlink "$wants")" in
      "$dir/$unit") ;;
      "$link"|"../$unit") [ -L "$link" ] || exit 72 ;;
      *) exit 72 ;;
    esac
  fi
}
check_links
fragment=$(%[5]s show --property=FragmentPath --value "$unit")
case "$fragment" in ""|"$link"|"$dir/$unit") ;; *) exit 73 ;; esac
state=$(%[5]s show --property=ActiveState --value "$unit")
if [ "$state" = activating ]; then
  [ -n "$fragment" ] && [ -L "$link" ] &&
  [ "$(%[5]s show --property=SubState --value "$unit")" = auto-restart ] &&
  [ "$(%[5]s show --property=MainPID --value "$unit")" = 0 ] &&
  [ "$(%[5]s show --property=WorkingDirectory --value "$unit")" = "$dir" ] || exit 74
  check_links
  %[5]s stop "$unit" || exit 64
  state=$(%[5]s show --property=ActiveState --value "$unit")
fi
case "$state" in
  inactive) ;;
  failed) %[5]s reset-failed "$unit" || exit 67 ;;
  *) exit 74 ;;
esac
for file in "$wants" "$link"; do
  [ -L "$file" ] || continue
  check_links
  unlink "$file" || exit 75
done
%[5]s daemon-reload || exit 69
[ "$(%[5]s show --property=LoadState --value "$unit")" = not-found ] || exit 70
`, target.dir, unit, base, wanted, target.systemctl())
	if err := session.Run(script); err != nil {
		return fmt.Errorf("清理 %s 残留链接失败：%w", unit, overwriteFailure(err, "请检查原服务状态和归属"))
	}
	return nil
}

func (target deployHost) stopForOverwriteScript() string {
	script := checkOverwriteDirectory + `command -v flock >/dev/null || exit 61
[ ! -L agent.lock ] && { [ ! -e agent.lock ] || [ -f agent.lock ]; } || exit 62
had_lock=no
if [ -f agent.lock ]; then
  had_lock=yes
  exec 8<agent.lock
fi
`
	// 缺锁时不能用一个新文件掩盖仍在运行的进程。已有锁也不能在停服期间被替换。
	const stopped = `if [ "$had_lock" = yes ]; then
  [ /proc/$$/fd/8 -ef agent.lock ] || exit 62
elif [ ! -e agent.lock ]; then
  for exe in /proc/[0-9]*/exe; do
    [ ! "$exe" -ef workstudio-agent ] || exit 65
  done
  (set -C; : >agent.lock) || exit 66
fi
` + lockStoppedAgent
	if target.service == "" {
		return script + "old=./workstudio-agent\n" + stopBackground + stopped
	}
	// 即使本次改为 nohup，也必须确认旧服务已从 systemd 卸载。
	return script + fmt.Sprintf(`%[1]s stop %[2]s || exit 64
%[3]sif %[1]s is-failed --quiet %[2]s; then
  %[1]s reset-failed %[2]s || exit 67
fi
%[1]s disable %[2]s || exit 68
%[1]s daemon-reload || exit 69
[ "$(%[1]s show --property=LoadState --value %[2]s)" = not-found ] || exit 70
`, target.systemctl(), target.service, stopped)
}

func (target deployHost) stopForOverwrite(conn *ssh.Client) error {
	if err := target.runInDirectory(conn, target.stopForOverwriteScript()); err != nil {
		return fmt.Errorf("%w，未清空 %s", overwriteFailure(err, "无法安全停止原 Agent，请检查进程状态和安装目录权限"), target.dir)
	}
	return nil
}

// 只清理本次移走、带维护锁的旧安装。禁止清理当前安装、符号链接或其他路径。
func (target deployHost) removePrevious(conn *ssh.Client, previous string) error {
	suffix, ok := strings.CutPrefix(previous, target.dir+".previous-")
	if !ok || !p.ValidID(suffix) {
		return errors.New("旧安装路径无效")
	}
	target.dir = previous
	err := target.runInDirectory(conn, checkOverwriteDirectory+lockStoppedAgent+`
[ -d .workstudio-update ] && [ ! -L .workstudio-update ] &&
[ -f workstudio-agent ] && [ -f agent.json ] &&
[ "$PWD" = `+previous+` ] && cd .. &&
rm -rf --one-file-system -- `+previous)
	if err != nil {
		return overwriteFailure(err, "旧安装文件或维护锁已改变，或无法清理旧目录")
	}
	return nil
}
