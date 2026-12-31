package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Loading a launch agent over itself works every time: a machine that joins
// its hub again must not be left with nothing sending. This asks the real
// launchd, with an agent of its own that is slow to stop, which is when
// loading at once is refused, so it runs when asked:
//
//	DAYBOOK_TEST_LAUNCHD=1 go test -run TestLaunchdLoadsOverItself
func TestLaunchdLoadsOverItself(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("DAYBOOK_TEST_LAUNCHD") == "" {
		t.Skip("asks the real launchd: set DAYBOOK_TEST_LAUNCHD=1 on a Mac")
	}
	sandbox(t)
	label := fmt.Sprintf("com.daybook.selftest.%d", os.Getpid())
	target := "gui/" + fmt.Sprint(os.Getuid()) + "/" + label
	path := filepath.Join(t.TempDir(), label+".plist")
	keep := "  <key>RunAtLoad</key><true/>\n  <key>KeepAlive</key><true/>\n"
	slow := []string{"/bin/sh", "-c", "trap 'sleep 2; exit 0' TERM; while :; do sleep 1; done"}
	if err := os.WriteFile(path, []byte(plist(label, slow, keep)), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = runTool(20*time.Second, nil, "launchctl", "bootout", target) }()
	if err := os.MkdirAll(filepath.Join(homeDir(), "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	running := func() bool {
		out, err := runTool(5*time.Second, nil, "launchctl", "print", target)
		return err == nil && strings.Contains(string(out), "state = running")
	}
	for i := 1; i <= 3; i++ {
		began := time.Now()
		if err := launchdLoad(label, path); err != nil {
			t.Fatalf("load %d was refused: %v", i, err)
		}
		// It has to be running for the next load to find one that is slow to leave.
		for end := time.Now().Add(10 * time.Second); !running() && time.Now().Before(end); {
			time.Sleep(100 * time.Millisecond)
		}
		if !running() {
			t.Fatalf("after load %d it is not running", i)
		}
		t.Logf("load %d took %s", i, time.Since(began).Round(100*time.Millisecond))
	}
	_, _ = runTool(20*time.Second, nil, "launchctl", "bootout", target)
	for end := time.Now().Add(10 * time.Second); launchdLoaded(label) && time.Now().Before(end); {
		time.Sleep(100 * time.Millisecond)
	}
	if launchdLoaded(label) {
		t.Fatal("it is still there after being taken out")
	}
}
