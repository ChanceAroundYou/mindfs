package agent

import (
	"os/exec"
	"strconv"
	"testing"
	"time"
)

func TestKillAgentProcessGroup(t *testing.T) {
	pool := NewPool(loadPoolTestConfig(t))

	// Start a sleep process in a new process group
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}

	pid := cmd.Process.Pid
	t.Logf("started process pid=%d", pid)

	// Wait a bit for process to fully start
	time.Sleep(500 * time.Millisecond)

	// Kill the process group
	err := pool.KillAgentProcessGroup(pid, 5*time.Second)
	if err != nil {
		t.Fatalf("kill process group: %v", err)
	}

	// Wait for process to terminate
	time.Sleep(1 * time.Second)

	// Verify process is dead (should fail to find it)
	_, err = exec.Command("ps", "-p", strconv.Itoa(pid)).Output()
	if err == nil {
		t.Error("process still alive after kill")
	}
}

func TestTerminateProcessTree(t *testing.T) {
	pool := NewPool(loadPoolTestConfig(t))

	// Start a parent process with a child
	// Parent: sleep 60
	// Child: spawned by parent
	cmd := exec.Command("sh", "-c", "sleep 60 & sleep 60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start parent: %v", err)
	}

	pid := cmd.Process.Pid
	t.Logf("started parent process pid=%d", pid)

	// Wait for children to spawn
	time.Sleep(1 * time.Second)

	// Terminate the process tree
	err := pool.TerminateProcessTree(pid, 5*time.Second)
	if err != nil {
		t.Fatalf("terminate process tree: %v", err)
	}

	// Wait for cleanup
	time.Sleep(1 * time.Second)

	// Verify parent is dead
	_, err = exec.Command("ps", "-p", strconv.Itoa(pid)).Output()
	if err == nil {
		t.Error("parent process still alive after terminate")
	}
}

func TestGetDescendantPIDs(t *testing.T) {
	// Start a process with children
	cmd := exec.Command("sh", "-c", "sleep 60 & sleep 60 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start parent: %v", err)
	}

	pid := cmd.Process.Pid
	t.Logf("started parent pid=%d", pid)

	// Wait for children to spawn
	time.Sleep(500 * time.Millisecond)

	// Get descendants
	descendants, err := getDescendantPIDs(pid)
	if err != nil {
		t.Fatalf("get descendants: %v", err)
	}

	t.Logf("found %d descendants", len(descendants))
	if len(descendants) == 0 {
		t.Error("expected descendants, got 0")
	}

	// Cleanup
	cmd.Process.Kill()
	cmd.Wait()
}