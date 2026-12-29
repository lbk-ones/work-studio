package studio

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestClearOrphanedUnit(t *testing.T) {
	// 本机 SSH 测试服务器仅捕获脚本。先检查原路径，再将全部路径映射到临时目录。
	scripts := make(chan string, 1)
	addr, pin := testSSHServer(t, "test", func(script string) error {
		scripts <- script
		return nil
	})
	conn, err := connectSSH(t.Context(), Credential{Host: addr, Username: "tester", HostKey: pin}, credentialSecret{Secret: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, scope := range []struct {
		name, base, wants, ctl string
	}{
		{"root", "/etc/systemd/system", "multi-user.target.wants", "systemctl --no-ask-password"},
		{"user", "/fixture/.config/systemd/user", "default.target.wants", "systemctl --user --no-ask-password"},
	} {
		t.Run(scope.name, func(t *testing.T) {
			host := deployHost{root: scope.name == "root", dir: "/fixture/workstudio-agent-18765"}
			if err := host.clearOrphanedUnit(conn); err != nil {
				t.Fatal(err)
			}
			script := <-scripts
			for _, want := range []string{
				"dir=" + host.dir, "unit=workstudio-agent-18765.service",
				"link=" + scope.base + "/$unit", "wants=" + scope.base + "/" + scope.wants + "/$unit",
				scope.ctl + " daemon-reload", scope.ctl + " show --property=LoadState",
			} {
				if !strings.Contains(script, want) {
					t.Fatalf("missing %q in cleanup script", want)
				}
			}
			script = strings.NewReplacer(scope.base, "$HOME/units", "/fixture", "$HOME").Replace(script)
			if strings.Contains(script, "/systemctl") || strings.Contains(script, "/etc/") {
				t.Fatal("unexpected host path in test script")
			}
			t.Run("shell", func(t *testing.T) { testOrphanLinks(t, script, scope.wants) })
		})
	}
}

// PATH 指向空目录，systemctl 只由本函数模拟。unlink 只允许操作当前用例创建的两个路径。
const orphanTestCommands = `
readlink() { "$READLINK" "$1"; }
unlink() {
  case "$1" in "$LINK"|"$WANTS") "$UNLINK" "$1" ;; *) return 1 ;; esac
}
systemctl() {
  [ "$1" != --user ] || shift
  [ "$1" = --no-ask-password ] || return 1
  shift
  case "$*" in
    "show --property=FragmentPath --value $unit") echo "$FRAGMENT" ;;
    "show --property=ActiveState --value $unit") echo "$STATE" ;;
    "show --property=SubState --value $unit") echo "$SUBSTATE" ;;
    "show --property=MainPID --value $unit") echo "$MAINPID" ;;
    "show --property=WorkingDirectory --value $unit") echo "$WORKDIR" ;;
    "stop $unit") echo stop; STATE="$AFTER_STOP" ;;
    "reset-failed $unit") echo reset ;;
    daemon-reload) [ ! -L "$LINK" ] && [ ! -L "$WANTS" ] && echo reload ;;
    "show --property=LoadState --value $unit") echo not-found ;;
    *) return 1 ;;
  esac
}
`

func testOrphanLinks(t *testing.T, script, wantsDir string) {
	sh, err := exec.LookPath("sh")
	if runtime.GOOS == "windows" || err != nil {
		t.Skip("requires POSIX sh and symbolic links")
	}
	readlink, err := exec.LookPath("readlink")
	if err != nil {
		t.Fatal(err)
	}
	unlink, err := exec.LookPath("unlink")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state, events string
	}{
		{"dangling", "inactive", "reload\n"},
		{"absolute chain", "inactive", "reload\n"},
		{"relative chain", "inactive", "reload\n"},
		{"chain to foreign unit", "inactive", ""},
		{"failed", "failed", "reset\nreload\n"},
		{"waiting to restart", "activating", "stop\nreload\n"},
		{"failed after stop", "activating", "stop\nreset\nreload\n"},
		{"still activating", "activating", "stop\n"},
		{"starting", "activating", ""},
		{"running pid", "activating", ""},
		{"unknown fragment", "activating", ""},
		{"different working directory", "activating", ""},
		{"active", "active", ""},
		{"other fragment", "inactive", ""},
		{"wrong target", "inactive", ""},
		{"regular file", "inactive", ""},
		{"live unit", "inactive", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const unit = "workstudio-agent-18765.service"
			dir := t.TempDir()
			target := filepath.Join(dir, "workstudio-agent-18765", unit)
			link := filepath.Join(dir, "units", unit)
			wants := filepath.Join(dir, "units", wantsDir, unit)
			if err := os.MkdirAll(filepath.Dir(wants), 0700); err != nil {
				t.Fatal(err)
			}
			fragment, destination, primary := link, target, target
			substate, pid, workdir, afterStop := "auto-restart", "0", filepath.Dir(target), "inactive"
			switch tc.name {
			case "absolute chain":
				destination = link
			case "relative chain":
				destination = "../" + unit
			case "chain to foreign unit":
				destination, primary = "../"+unit, target+".other"
			case "failed after stop":
				afterStop = "failed"
			case "still activating":
				afterStop = "activating"
			case "starting":
				substate = "start"
			case "running pid":
				pid = "1234"
			case "unknown fragment":
				fragment = ""
			case "different working directory":
				workdir = dir
			case "other fragment":
				fragment = filepath.Join(dir, "unrelated", unit)
			case "wrong target":
				destination += ".other"
			case "live unit":
				if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(primary, link); err != nil {
				t.Fatal(err)
			}
			if tc.name == "regular file" {
				if err := os.WriteFile(wants, nil, 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(destination, wants); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), sh, "-c", orphanTestCommands+script)
			cmd.Dir = dir
			cmd.Env = []string{"HOME=" + dir, "PATH=" + filepath.Join(dir, "empty"), "STATE=" + tc.state,
				"SUBSTATE=" + substate, "MAINPID=" + pid, "WORKDIR=" + workdir, "AFTER_STOP=" + afterStop,
				"FRAGMENT=" + fragment, "LINK=" + link, "WANTS=" + wants, "READLINK=" + readlink, "UNLINK=" + unlink}
			out, err := cmd.CombinedOutput()
			remove := strings.HasSuffix(tc.events, "reload\n")
			if (err == nil) != remove || string(out) != tc.events {
				t.Fatalf("cleanup events %q, error %v, wanted %q", out, err, tc.events)
			}
			for _, name := range []string{link, wants} {
				_, err := os.Lstat(name)
				if remove && !errors.Is(err, os.ErrNotExist) || !remove && err != nil {
					t.Fatalf("unexpected state of %s after cleanup: %v", name, err)
				}
			}
		})
	}
}
