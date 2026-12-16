package agent

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// KillAgentProcessGroup kills an entire process group (pgid).
// This ensures all child processes in the group are terminated.
func (p *Pool) KillAgentProcessGroup(pgid int, waitTimeout time.Duration) error {
	if pgid <= 0 {
		return fmt.Errorf("invalid pgid: %d", pgid)
	}

	// Send SIGTERM to the entire process group
	// First check if process exists
	if _, err := os.FindProcess(pgid); err != nil {
		// Process might already be dead
		return nil
	}

	// Kill the process group (negative pgid means entire group)
	pg, err := syscall.Getpgid(pgid)
	if err != nil {
		return fmt.Errorf("get pgid for %d: %w", pgid, err)
	}

	// Send SIGTERM to process group
	if err := syscall.Kill(-pg, syscall.SIGTERM); err != nil {
		if err != syscall.ESRCH {
			return fmt.Errorf("send SIGTERM to pgid %d: %w", pg, err)
		}
		// Process already dead
		return nil
	}

	log.Printf("[agent] kill_process_group_sent pgid=%d waiting=%v", pg, waitTimeout)

	// Wait for process to terminate
	deadline := time.Now().Add(waitTimeout)
	for time.Now().Before(deadline) {
		// Check if process still exists
		if _, err := os.FindProcess(pgid); err != nil {
			log.Printf("[agent] kill_process_group_completed pgid=%d", pg)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Force kill with SIGKILL
	log.Printf("[agent] kill_process_group_force pgid=%d timeout=%v", pg, waitTimeout)
	if err := syscall.Kill(-pg, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return fmt.Errorf("send SIGKILL to pgid %d: %w", pg, err)
	}

	log.Printf("[agent] kill_process_group_forced pgid=%d", pg)
	return nil
}

// TerminateProcessTree kills a process and all its descendants.
// This is more aggressive than KillAgentProcessGroup and walks the process tree.
func (p *Pool) TerminateProcessTree(pid int, waitTimeout time.Duration) error {
	if pid <= 0 {
		return fmt.Errorf("invalid pid: %d", pid)
	}

	// Get all descendant PIDs
	descendants, err := getDescendantPIDs(pid)
	if err != nil {
		log.Printf("[agent] terminate_process_tree get_descendants pid=%d err=%v", pid, err)
		// Continue anyway - try to kill the main process
	}

	// Kill descendants first (deepest first to avoid orphaned children)
	for _, dpid := range descendants {
		if err := syscall.Kill(dpid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			log.Printf("[agent] terminate_descendant dpid=%d err=%v", dpid, err)
		}
	}

	// Kill main process
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		return fmt.Errorf("send SIGTERM to pid %d: %w", pid, err)
	}

	log.Printf("[agent] terminate_process_tree_sent pid=%d descendants=%d", pid, len(descendants))

	// Wait for main process to terminate
	deadline := time.Now().Add(waitTimeout)
	for time.Now().Before(deadline) {
		if _, err := os.FindProcess(pid); err != nil {
			log.Printf("[agent] terminate_process_tree_completed pid=%d", pid)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Force kill main process
	log.Printf("[agent] terminate_process_tree_force pid=%d timeout=%v", pid, waitTimeout)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return fmt.Errorf("send SIGKILL to pid %d: %w", pid, err)
	}

	// Force kill descendants
	for _, dpid := range descendants {
		if err := syscall.Kill(dpid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			log.Printf("[agent] terminate_descendant_force dpid=%d err=%v", dpid, err)
		}
	}

	log.Printf("[agent] terminate_process_tree_forced pid=%d", pid)
	return nil
}

// getDescendantPIDs returns all descendant PIDs of a process (BFS walk).
func getDescendantPIDs(rootPID int) ([]int, error) {
	// Use ps to get children
	cmd := exec.Command("ps", "-eo", "pid,ppid")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ps command failed: %w", err)
	}

	// Parse output and build child map
	children := make(map[int][]int)
	lines := splitLines(string(out))
	for i := 1; i < len(lines); i++ { // Skip header
		var pid, ppid int
		if _, err := fmt.Sscanf(lines[i], "%d %d", &pid, &ppid); err != nil {
			continue
		}
		children[ppid] = append(children[ppid], pid)
	}

	// BFS walk to collect all descendants
	descendants := []int{}
	queue := []int{rootPID}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, child := range children[current] {
			descendants = append(descendants, child)
			queue = append(queue, child)
		}
	}

	return descendants, nil
}

// splitLines splits a string into lines, ignoring empty lines.
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i > start {
				lines = append(lines, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}