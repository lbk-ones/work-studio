package agentruntime

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLinuxPressureAndCounters(t *testing.T) {
	if n := parsePressure("some avg10=0.00 avg60=5.50 avg300=8.00 total=645\nfull avg10=3.35"); n == nil || *n != 0 {
		t.Fatalf("expected zero some avg10: %v", n)
	}
	for _, bad := range []string{"", "some avg10=NaN", "some avg10=111.1", "full avg10=2.0"} {
		if parsePressure(bad) != nil {
			t.Errorf("invalid pressure accepted: %s", bad)
		}
	}
	path := filepath.Join(t.TempDir(), "vmstat")
	if err := os.WriteFile(path, []byte("oom_kill_other 4\noom_kill 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if n := procCounter(path, "oom_kill"); n == nil || *n != 0 || procCounter(path, "missing") != nil {
		t.Fatalf("counter missing or misread: %v", n)
	}
}

func TestLinuxHostParsing(t *testing.T) {
	dev := "  lo: 1 0 0 0 0 0 0 0 1 0 0 0 0 0 0 0\n  eth0: 100 1 2 3 4 5 6 7 200 9 10 11 12 13 14 15\n malformed: oops"
	if got := parseNetwork(dev); len(got) != 1 || got[0].Received != 100 || got[0].Sent != 200 ||
		got[0].Errors != 12 || got[0].Drops != 14 || got[0].Name != "eth0" {
		t.Fatalf("bad counters: %+v", got)
	}
	mounts := "/dev/a / ext4 rw\n/dev/b /srv/build\\040jobs xfs rw\n/dev/a /bind ext4 rw\nserver:/share /mnt nfs rw\n/dev/loop1 /snap squashfs ro"
	if got := localMounts(mounts); !slices.Equal(got, []string{"/", "/srv/build jobs"}) {
		t.Fatalf("bad mounts: %v", got)
	}
}
