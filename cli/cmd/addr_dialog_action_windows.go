//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// restartLocalManagedService asks the running local service to restart.
// Prefer the loopback /local/api/restart endpoint (same path the /local/ console uses,
// so it respects the service's own restart strategy). Fall back to the scheduled task.
func restartLocalManagedService(cfg desktopShellConfig) error {
	if err := restartViaLocalAPI(cfg); err == nil {
		return nil
	} else {
		// 回退到计划任务：服务可能已经不在监听（比如刚写坏端口后手工停了）。
		logTaskErr := err
		if taskErr := restartViaScheduledTask(); taskErr != nil {
			return fmt.Errorf("local api: %v; scheduled task: %w", logTaskErr, taskErr)
		}
		return nil
	}
}

func restartViaLocalAPI(cfg desktopShellConfig) error {
	client := &http.Client{Timeout: 5 * time.Second}
	// consoleURL() 形如 http://127.0.0.1:7331/mindfs/local/（或无前缀）。
	base := strings.TrimSuffix(strings.TrimRight(cfg.consoleURL(), "/"), "/local")
	url := base + "/local/api/restart"
	body, _ := json.Marshal(map[string]any{"reason": "tray: set listen addr"})
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MindFS-Local", "1")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var payload struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&payload)
		if strings.TrimSpace(payload.Error) != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, payload.Error)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func restartViaScheduledTask() error {
	// 与 deploy-pcwin.sh 的约定一致：先停再起；/End 在未运行时会报错，忽略。
	_ = exec.Command("schtasks", "/End", "/TN", `\mindfs`).Run()
	out, err := exec.Command("schtasks", "/Run", "/TN", `\mindfs`).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}
