//go:build linux

package studio

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// PATH 为空。仅 awk、flock 使用真实命令，所有服务操作都由函数模拟。
const overwriteTestCommands = `
umask 077
exec 3>&1
awk() { "$AWK" "$@"; }
flock() { "$FLOCK" "$@"; }
kill() { echo unexpected-kill >&3; exit 1; }
systemctl() {
  [ "$1" = --no-ask-password ] || return 1
  shift
  echo "$1" >&3
  case "$*" in
    "stop $UNIT") [ "$STATE" != refuse ] ;;
    "is-failed --quiet $UNIT") [ "$STATE" = failed ] ;;
    "reset-failed $UNIT") [ "$STATE" = failed ] ;;
    "disable $UNIT")
      # 卸载服务期间必须仍持有旧目录的独占锁。
      [ -f agent.lock ] && ! flock -n 7 7<>agent.lock ;;
    daemon-reload) return 0 ;;
    "show --property=LoadState --value $UNIT")
      if [ "$STATE" = remains ]; then echo loaded; else echo not-found; fi ;;
    *) return 1 ;;
  esac
}
`

func TestStopForOverwrite(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	awk, err := exec.LookPath("awk")
	if err != nil {
		t.Fatal(err)
	}
	flock, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("requires flock")
	}

	const stopped = "stop is-failed disable daemon-reload show"
	// 隔离进程列表和挂载点，保留 /proc/$$/fd 对脚本自身文件描述符的检查。
	sandbox := strings.NewReplacer("/proc/[0-9]", "./proc/[0-9]", "/proc/$pid/", "./proc/$pid/",
		"/proc/self/mountinfo", "./proc/self/mountinfo")
	for _, mode := range []string{"systemd", "nohup"} {
		for _, tc := range []struct {
			lock, state, calls string
			exit               int
		}{
			{"missing", "failed", "stop is-failed reset-failed disable daemon-reload show", 0},
			{"unlocked", "", stopped, 0},
			{"locked", "", "stop", 63},
			{"symlink", "", "", 62},
			{"dangling", "", "", 62},
			{"directory", "", "", 62},
			{"mount", "", "", 60},
			{"missing-running", "", "stop", 65},
			{"missing", "refuse", "stop", 64},
			{"missing", "remains", stopped, 70},
		} {
			if mode == "nohup" && (tc.state == "refuse" || tc.state == "remains") {
				continue
			}
			t.Run(mode+"/"+strings.TrimSpace(tc.lock+" "+tc.state), func(t *testing.T) {
				dir := overwriteTestDir(t, tc.lock)
				host := deployHost{root: true, dir: dir}
				want := ""
				if mode == "systemd" {
					host.service = "workstudio-agent-18765.service"
					want = tc.calls
				}
				script := sandbox.Replace(host.stopForOverwriteScript())
				cmd := exec.CommandContext(t.Context(), sh, "-c", overwriteTestCommands+script)
				cmd.Dir = dir
				cmd.Env = []string{"PATH=" + filepath.Join(dir, "empty"), "AWK=" + awk, "FLOCK=" + flock,
					"UNIT=" + host.service, "STATE=" + tc.state}
				out, err := cmd.CombinedOutput()
				if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit || strings.Join(strings.Fields(string(out)), " ") != want {
					t.Fatalf("stop: %v, output %q; want exit=%d, systemctl calls %q", err, out, tc.exit, want)
				}
			})
		}
	}
}

func overwriteTestDir(t *testing.T, kind string) string {
	t.Helper()
	dir := t.TempDir()
	proc := filepath.Join(dir, "proc", "self")
	if err := os.MkdirAll(proc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "mountinfo"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "agent.lock")
	switch kind {
	case "mount":
		if err := os.WriteFile(filepath.Join(proc, "mountinfo"), []byte("5 1 0:23 / "+dir+"/workspaces rw\n"), 0600); err != nil {
			t.Fatal(err)
		}
	case "missing-running":
		// 同一二进制仍有进程，工作目录不匹配时不能直接终止它。
		exe := filepath.Join(dir, "workstudio-agent")
		if err := os.WriteFile(exe, nil, 0600); err != nil {
			t.Fatal(err)
		}
		pid := filepath.Join(dir, "proc", "17")
		if err := os.Mkdir(pid, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(exe, filepath.Join(pid, "exe")); err != nil {
			t.Fatal(err)
		}
	case "unlocked", "locked":
		f, err := os.Create(lock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		if kind == "locked" {
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
		}
	case "symlink", "dangling":
		target := lock + ".target"
		if kind == "symlink" {
			if err := os.WriteFile(target, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(target, lock); err != nil {
			t.Fatal(err)
		}
	case "directory":
		if err := os.Mkdir(lock, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
