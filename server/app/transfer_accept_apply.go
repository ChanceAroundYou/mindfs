package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mindfs/internal/profile"
	"mindfs/server/internal/api"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/update"
)

func (a *localAdmin) stageTransfer(profileName string, tr controlsync.Transfer, snapRaw []byte, snap controlsync.ControlPlaneSnapshot, token string, baseURL string, id string, cred transferCredential) error {
	dir := filepath.Join(a.store.ProfileDir(profileName), transferStageDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("transfer: create staging dir: %w", err)
	}
	config, err := transferControllerConfig(a.currentConfig(), tr.ToControllerID, tr.ToInstanceID, filepath.Join(a.store.ProfileDir(profileName), "control_sync.token"))
	if err != nil {
		return err
	}
	if warning := transferAddrWarning(a.currentConfig()); warning != "" {
		log.Print(warning)
	}
	trRaw, err := json.Marshal(tr)
	if err != nil {
		return err
	}
	for name, payload := range map[string][]byte{
		transferSnapshotFile: snapRaw,
		transferConfigFile:   config,
		transferTokenFile:    []byte(token + "\n"),
		"transfer.json":      trRaw,
	} {
		if err := writePrivateFile(filepath.Join(dir, name), payload); err != nil {
			return err
		}
	}
	manifest := transferManifest{
		Version:       1,
		TransferID:    id,
		Profile:       profileName,
		ControllerID:  tr.ToControllerID,
		InstanceID:    tr.ToInstanceID,
		TargetRole:    tr.TargetRole,
		ControllerURL: baseURL,
		SnapshotHash:  snap.SnapshotHash,
		Generation:    tr.Generation,
		HeadRev:       snap.HeadRev,
		Staged:        true,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}
	_ = cred
	return writeTransferManifest(a.transferManifestPath(), &manifest)
}

func (a *localAdmin) currentConfig() []byte {
	if a.profile.ConfigPath == "" {
		return nil
	}
	raw, err := os.ReadFile(a.profile.ConfigPath)
	if err != nil {
		return nil
	}
	return raw
}

// transferAddrWarning 显式提示晋升后继承的监听地址。保留源 addr 是为了让
// 运维在 accept 前后看到的入口一致；但源若绑全网卡，控制面会随之暴露，不能静默。
func transferAddrWarning(base []byte) string {
	var doc struct {
		Addr string `json:"addr"`
	}
	if len(base) == 0 || json.Unmarshal(base, &doc) != nil {
		return ""
	}
	addr := strings.TrimSpace(doc.Addr)
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	if host != "0.0.0.0" && host != "::" && host != "[::]" {
		return ""
	}
	return fmt.Sprintf("[transfer] WARNING: staged controller keeps source addr %q; control-plane UI/API will listen on all interfaces after activation; set addr to a loopback/private address in the staged config before restarting if that is not intended", addr)
}

// transferControllerConfig 在当前节点本地配置上改写身份段，保留 agent/router 等
// 与本机有关的配置。enrollment.relay 必须删除：controller 不能再拨出中继。
func transferControllerConfig(base []byte, controllerID, instanceID, tokenPath string) ([]byte, error) {
	doc := map[string]json.RawMessage{}
	if len(base) > 0 {
		if err := json.Unmarshal(base, &doc); err != nil {
			return nil, fmt.Errorf("transfer: decode current config: %w", err)
		}
	}
	id := strings.TrimSpace(controllerID)
	if id == "" {
		id = strings.TrimSpace(instanceID)
	}
	rawID, err := json.Marshal(id)
	if err != nil {
		return nil, err
	}
	doc["role"] = json.RawMessage(`"controller"`)
	delete(doc, "enrollment")
	node := map[string]json.RawMessage{}
	if raw, ok := doc["node"]; ok {
		_ = json.Unmarshal(raw, &node)
	}
	node["id"] = rawID
	if _, ok := node["name"]; !ok {
		rawName, _ := json.Marshal(id)
		node["name"] = rawName
	}
	rawNode, err := json.Marshal(node)
	if err != nil {
		return nil, err
	}
	doc["node"] = rawNode
	cs, err := json.Marshal(map[string]any{
		"enabled":     true,
		"role":        "primary",
		"instance_id": strings.TrimSpace(instanceID),
		"token_file":  tokenPath,
	})
	if err != nil {
		return nil, err
	}
	doc["control_sync"] = cs
	return json.MarshalIndent(doc, "", "  ")
}

func (a *localAdmin) applyCommitted(ctx context.Context, manifest *transferManifest) error {
	if manifest == nil || !manifest.Staged || manifest.TransferID == "" || manifest.Profile == "" {
		return fmt.Errorf("%w: 交接 manifest 不完整", api.ErrLocalTransferInvalid)
	}
	stage := filepath.Join(a.store.ProfileDir(manifest.Profile), transferStageDirName)
	config, err := os.ReadFile(filepath.Join(stage, transferConfigFile))
	if err != nil {
		return fmt.Errorf("transfer: read staged config: %w", err)
	}
	token, err := os.ReadFile(filepath.Join(stage, transferTokenFile))
	if err != nil {
		return fmt.Errorf("transfer: read staged token: %w", err)
	}
	snapRaw, err := os.ReadFile(filepath.Join(stage, transferSnapshotFile))
	if err != nil {
		return fmt.Errorf("transfer: read staged snapshot: %w", err)
	}
	var snap controlsync.ControlPlaneSnapshot
	if err := json.Unmarshal(snapRaw, &snap); err != nil {
		return fmt.Errorf("transfer: decode staged snapshot: %w", err)
	}
	computed, err := controlsync.SnapshotHash(snap)
	if err != nil {
		return err
	}
	if computed != manifest.SnapshotHash || snap.SnapshotHash != manifest.SnapshotHash {
		return fmt.Errorf("%w: staged snapshot hash mismatch", api.ErrLocalTransferInvalid)
	}

	profileDir := a.store.ProfileDir(manifest.Profile)
	if err := ensureTransferProfile(a.store, manifest.Profile, config, token); err != nil {
		return err
	}
	db, err := controlsync.Open(filepath.Join(profileDir, "control_sync.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		return fmt.Errorf("transfer: migrate imported state: %w", err)
	}
	_, err = db.ImportSnapshot(ctx, snap, controlsync.ImportSnapshotOptions{
		SelfControllerID:    manifest.ControllerID,
		SelfInstanceID:      manifest.InstanceID,
		CommittedGeneration: manifest.Generation,
		Discard:             true,
	})
	if err != nil {
		return fmt.Errorf("transfer: import snapshot: %w", err)
	}
	if err := a.store.Activate(manifest.Profile); err != nil {
		return fmt.Errorf("transfer: activate profile: %w", err)
	}
	manifest.Applied = true
	manifest.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return writeTransferManifest(a.transferManifestPath(), manifest)
}

// ensureTransferProfile 允许崩溃发生在「写了一半」的位置：config 与 token 必须
// 要么都不存在（整份 Install），要么都存在且内容一致。只有其中一个文件时直接
// 补写缺失的那个，否则下一次启动会拿着没有 token 的 controller 配置起来。
func ensureTransferProfile(store *profile.Store, name string, config, token []byte) error {
	configPath := store.ConfigPath(name)
	tokenPath := filepath.Join(store.ProfileDir(name), "control_sync.token")
	files := map[string][]byte{configPath: config, tokenPath: token}
	present := map[string]bool{}
	for path, want := range files {
		existing, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("transfer: inspect %s: %w", path, err)
		}
		if !bytes.Equal(existing, want) {
			return fmt.Errorf("%w: %s 已存在且内容不同", api.ErrLocalTransferInvalid, path)
		}
		present[path] = true
	}
	if !present[configPath] && !present[tokenPath] {
		if err := store.Install(name, config, token); err != nil {
			return fmt.Errorf("transfer: install profile: %w", err)
		}
		return nil
	}
	for path, want := range files {
		if present[path] {
			continue
		}
		// 这里写的是 staging 里已经校验过 hash 的内容，不是外部输入。
		if err := writePrivateFile(path, want); err != nil {
			return err
		}
	}
	return nil
}

func (a *localAdmin) finishRestart(result api.LocalTransferAcceptResult) (api.LocalTransferAcceptResult, error) {
	if a.restartSelf == nil {
		result.RequiresManual = true
		return result, nil
	}
	strategy, err := a.restartSelf()
	result.RestartStrategy = strategy
	if errors.Is(err, update.ErrManualRestartRequired) {
		// 交接本身已经完成；需要人工重启不是失败，否则调用方会误以为身份没切过去。
		result.RequiresManual = true
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("transfer: restart: %w", err)
	}
	result.Restarting = true
	return result, nil
}

func cleanupTransfer(store *profile.Store, manifest *transferManifest) error {
	if manifest == nil || manifest.Profile == "" {
		return nil
	}
	stage := filepath.Join(store.ProfileDir(manifest.Profile), transferStageDirName)
	if err := os.RemoveAll(stage); err != nil {
		return fmt.Errorf("transfer: remove staging: %w", err)
	}
	if err := os.Remove(transferManifestPathFor(store)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("transfer: remove manifest: %w", err)
	}
	return nil
}

func readTransferManifest(path string) (*transferManifest, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("transfer: read manifest: %w", err)
	}
	var m transferManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("transfer: decode manifest: %w", err)
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("%w: unknown manifest version %d", api.ErrLocalTransferInvalid, m.Version)
	}
	return &m, nil
}

func writeTransferManifest(path string, m *transferManifest) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(path, raw)
}

func writePrivateFile(path string, payload []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("transfer: create dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return fmt.Errorf("transfer: temp file in %s: %w", dir, err)
	}
	name := tmp.Name()
	committed := false
	defer func() {
		_ = tmp.Close()
		if !committed {
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	committed = true
	return nil
}

func transferProfileName(controllerID, instanceID string) string {
	for _, candidate := range []string{controllerID, instanceID} {
		name := strings.ToLower(strings.TrimSpace(candidate))
		var b strings.Builder
		for _, r := range name {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
				b.WriteRune(r)
			default:
				b.WriteByte('-')
			}
		}
		clean := strings.Trim(b.String(), "-")
		if clean == "" {
			continue
		}
		if len(clean) > 32 {
			clean = strings.Trim(clean[:32], "-")
		}
		if profile.ValidateName(clean) == nil {
			return clean
		}
	}
	return ""
}

func logTransferApplied(profileName string) {
	log.Printf("[transfer] committed snapshot applied to profile %q", profileName)
}
