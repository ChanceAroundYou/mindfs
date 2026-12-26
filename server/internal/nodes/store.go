package nodes

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"mindfs/server/internal/config"
)

const nodesFileName = "nodes.json"

type NodeConnection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// URL 是直连基址（用户可填，可为空）。
	URL   string `json:"url"`
	Color string `json:"color"`
	// RelayURL 是主控替这台机器转发时用的兜底基址（<主控>/relay/<name>）。
	// 它是**同一节点上的第二通道**，不是另一个节点：直连 URL 为空时才用它。
	// 由 relay 服务按 InstanceID 合并写入；零值 = 没有 relay 通道，老 nodes.json 免迁移。
	RelayURL string `json:"relayUrl,omitempty"`
	// InstanceID 是这台设备的稳定身份（edge 的 control_sync.instance_id）。
	// 主控据此把 relay 地址并回既有节点行；手工添加的节点为空。
	InstanceID string `json:"instanceId,omitempty"`
	// Role 是这条连接拨入时的角色（worker/edge）；空串 = 旧数据或未走 relay。
	Role string `json:"role,omitempty"`
	// Remote 标记这是**另一台机器**上的节点。跨节点请求不带 user=
	// （账户表每台机器独立，id 带不过去），由服务端回落到对方主节点；
	// 认用户名那条老路仍然有效，但调用方不必再猜对方有没有这个账户。
	//
	// 零值 false = 本机节点，行为与加此字段之前逐字节一致，老 nodes.json 免迁移。
	Remote bool `json:"remote,omitempty"`
	// Order 是用户在共享表里排的显示顺序（1 起）。PUT 按数组下标写它，List 按它排序，
	// 因此顺序是控制面数据的一部分，随 control-sync 一起跨端同步。
	// 零值 = 旧数据/没排过：读时排在有序行之后，并保持原相对顺序。
	Order int `json:"order,omitempty"`
}

// RouteBase 返回这个节点实际可用的基址：直连优先，relay 兜底。
func (n NodeConnection) RouteBase() string {
	if u := strings.TrimSpace(n.URL); u != "" {
		return u
	}
	return strings.TrimSpace(n.RelayURL)
}

type Store struct {
	mu   sync.RWMutex
	path string
	data []NodeConnection
}

func NewStore() (*Store, error) {
	configDir, err := config.MindFSConfigDir()
	if err != nil {
		return nil, err
	}
	return NewStoreAt(configDir)
}

// NewStoreAt 把节点表放在指定目录（多账户：每个账户一套节点）。
func NewStoreAt(configDir string) (*Store, error) {
	store := &Store{path: filepath.Join(configDir, nodesFileName)}
	if err := store.load(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *Store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	var data []NodeConnection
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}
	normalized := normalize(data)
	s.data = normalized
	// 归一可能丢掉遗留 relay:* 行或合并同 InstanceID 的行；长度变了就落盘，
	// 让「清理旧 relay:* 数据」真正写回文件，而不是等下一次写操作。
	if len(normalized) != len(data) {
		_ = s.saveLocked()
	}
	return nil
}

func (s *Store) Get(id string) (NodeConnection, bool) {
	id = strings.TrimSpace(id)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, n := range s.data {
		if n.ID == id {
			return n, true
		}
	}
	return NodeConnection{}, false
}

func (s *Store) List() []NodeConnection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]NodeConnection, len(s.data))
	copy(out, s.data)
	return sortByOrder(out)
}

func (s *Store) Replace(nodes []NodeConnection) error {
	incoming := normalize(nodes)
	s.mu.Lock()
	defer s.mu.Unlock()
	// 整表替换来自前端缓存，可能比 relay 发布晚一拍（页面先加载、隧道后接通）。
	// 同 ID / 同 instanceId 的行把本机已知的 relay 通道与设备身份带回来，
	// 否则一次改名/改色就会把兜底地址抹掉 —— 现场症状正是「hasee 的 relay 行
	// 在别人改节点表后消失，只能等隧道重连才回来」。
	for i := range incoming {
		if incoming[i].RelayURL != "" && incoming[i].InstanceID != "" {
			continue
		}
		for _, old := range s.data {
			if old.ID != incoming[i].ID {
				if old.InstanceID == "" || old.InstanceID != incoming[i].InstanceID || !rolesMergeable(old.Role, incoming[i].Role) {
					continue
				}
			}
			if incoming[i].RelayURL == "" {
				incoming[i].RelayURL = old.RelayURL
			}
			if incoming[i].InstanceID == "" {
				incoming[i].InstanceID = old.InstanceID
			}
			if incoming[i].Role == "" {
				incoming[i].Role = old.Role
			}
			// 老客户端/老同步记录不带 order：保留原有排序，别把它打回「未排序」。
			if incoming[i].Order == 0 {
				incoming[i].Order = old.Order
			}
			break
		}
	}
	s.data = mergeByInstance(incoming)
	return s.saveLocked()
}

// nextOrderLocked 返回下一行该用的 Order（现有最大值 +1）。调用方必须持写锁。
func (s *Store) nextOrderLocked() int {
	max := 0
	for _, n := range s.data {
		if n.Order > max {
			max = n.Order
		}
	}
	return max + 1
}

func (s *Store) Upsert(node NodeConnection) (NodeConnection, error) {
	node.ID = strings.TrimSpace(node.ID)
	node.Name = strings.TrimSpace(node.Name)
	node.URL = strings.TrimSpace(strings.TrimRight(node.URL, "/"))
	node.Color = strings.TrimSpace(node.Color)
	node.RelayURL = strings.TrimSpace(strings.TrimRight(node.RelayURL, "/"))
	node.InstanceID = strings.TrimSpace(node.InstanceID)
	node.Role = normalizeConnectionRole(node.Role)
	if node.ID == "" {
		return NodeConnection{}, errors.New("id required")
	}
	if node.Name == "" {
		return NodeConnection{}, errors.New("name required")
	}
	if node.URL == "" && node.RelayURL == "" {
		return NodeConnection{}, errors.New("url required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, n := range s.data {
		if n.ID == node.ID {
			if node.Order == 0 {
				node.Order = n.Order
			}
			s.data[i] = node
			s.data = mergeByInstance(s.data)
			return node, s.saveLocked()
		}
	}
	if node.Order == 0 {
		node.Order = s.nextOrderLocked()
	}
	s.data = append(s.data, node)
	s.data = mergeByInstance(s.data)
	return node, s.saveLocked()
}

// CreateUnique appends a new node only if its name remains unique while the
// store lock is held. This prevents concurrent local registrations racing.
func (s *Store) CreateUnique(node NodeConnection) (NodeConnection, NodeConnection, bool, error) {
	node.ID = strings.TrimSpace(node.ID)
	node.Name = strings.TrimSpace(node.Name)
	node.URL = strings.TrimSpace(strings.TrimRight(node.URL, "/"))
	node.RelayURL = strings.TrimSpace(strings.TrimRight(node.RelayURL, "/"))
	node.InstanceID = strings.TrimSpace(node.InstanceID)
	node.Role = normalizeConnectionRole(node.Role)
	if node.ID == "" || node.Name == "" || (node.URL == "" && node.RelayURL == "") {
		return NodeConnection{}, NodeConnection{}, false, errors.New("id, name and url required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.data {
		if n.ID == node.ID || strings.EqualFold(strings.TrimSpace(n.Name), node.Name) {
			return NodeConnection{}, n, true, nil
		}
	}
	if node.Order == 0 {
		node.Order = s.nextOrderLocked()
	}
	s.data = append(s.data, node)
	if err := s.saveLocked(); err != nil {
		s.data = s.data[:len(s.data)-1]
		return NodeConnection{}, NodeConnection{}, false, err
	}
	return node, NodeConnection{}, false, nil
}

// SetDirectURL changes only the direct URL while holding the store lock.
func (s *Store) SetDirectURL(name, directURL string) (NodeConnection, error) {
	name = strings.TrimSpace(name)
	directURL = strings.TrimRight(strings.TrimSpace(directURL), "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	index := -1
	for i, n := range s.data {
		if n.ID == name || n.Name == name {
			if index >= 0 {
				return NodeConnection{}, errors.New("node name is ambiguous")
			}
			index = i
		}
	}
	if index < 0 {
		return NodeConnection{}, errors.New("node not found")
	}
	if directURL == "" && s.data[index].RelayURL == "" {
		return NodeConnection{}, errors.New("node requires a direct or relay URL")
	}
	for i, n := range s.data {
		if i != index && directURL != "" && strings.EqualFold(strings.TrimRight(n.URL, "/"), directURL) {
			return NodeConnection{}, errors.New("direct URL already assigned")
		}
	}
	old := s.data[index]
	s.data[index].URL = directURL
	if err := s.saveLocked(); err != nil {
		s.data[index] = old
		return NodeConnection{}, err
	}
	return s.data[index], nil
}

// SetRelay 把一条 relay 通道并进设备对应的节点行（按 InstanceID 配对）。
//
// 找不到设备时才新建一行 relay-only 节点；绝不产生 relay:* 这样的第二节点。
// 这是「一台设备、直连优先、relay 兜底」的落点：直连 URL 原样保留，只补 RelayURL。
// 最后一个参数 role 可省：老调用（只有 edge）与老 nodes.json 不需要迁移。
func (s *Store) SetRelay(instanceID, name, relayURL string, role ...string) (NodeConnection, error) {
	var incomingRole string
	if len(role) > 0 {
		incomingRole = normalizeConnectionRole(role[0])
	}
	instanceID = strings.TrimSpace(instanceID)
	name = strings.TrimSpace(name)
	relayURL = strings.TrimSpace(strings.TrimRight(relayURL, "/"))
	if instanceID == "" {
		return NodeConnection{}, errors.New("instance id required")
	}
	if relayURL == "" {
		return NodeConnection{}, errors.New("relay url required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	if i := relayRowIndex(s.data, instanceID, incomingRole); i >= 0 {
		s.data[i].InstanceID = instanceID
		s.data[i].RelayURL = relayURL
		s.data[i].Remote = true
		if incomingRole != "" {
			s.data[i].Role = incomingRole
		}
		found = true
	}
	if !found {
		// 直连行是用户手工加的（id 是随机 uuid），可能没有 InstanceID；relay 只知道
		// instance_id。名字就是 instance_id 且唯一的直连行可以确定是同一台设备，
		// 把身份与 relay 补上去，而不是再建一条 relay-only 行（同一台机器两个节点）。
		if i, ok := uniqueDirectRowByName(s.data, instanceID, incomingRole); ok {
			s.data[i].InstanceID = instanceID
			s.data[i].RelayURL = relayURL
			s.data[i].Remote = true
			if incomingRole != "" {
				s.data[i].Role = incomingRole
			}
			found = true
		}
	}
	if !found {
		if name == "" {
			name = instanceID
		}
		s.data = append(s.data, NodeConnection{
			ID:         instanceID,
			Name:       name,
			RelayURL:   relayURL,
			InstanceID: instanceID,
			Role:       incomingRole,
			Remote:     true,
			Order:      s.nextOrderLocked(),
		})
	}
	// 旧版本只按 instanceId 合并，角色不同的两机器可能共用同一个 relay 地址。
	// 新行落定后从另一角色行摘掉同一条 relay，避免界面出现两条指向同一通道的节点。
	for i := range s.data {
		other := &s.data[i]
		if other.InstanceID != instanceID && other.ID != instanceID {
			continue
		}
		if incomingRole == "" || normalizeConnectionRole(other.Role) == incomingRole {
			continue
		}
		if strings.TrimSpace(strings.TrimRight(other.RelayURL, "/")) == relayURL {
			other.RelayURL = ""
		}
	}
	s.data = mergeByInstance(s.data)
	var out NodeConnection
	for _, n := range s.data {
		if n.InstanceID != instanceID {
			continue
		}
		if incomingRole != "" && normalizeConnectionRole(n.Role) != incomingRole {
			continue
		}
		out = n
		break
	}
	return out, s.saveLocked()
}

// relayRowIndex 选择 relay 应并入的行：角色一致优先，旧数据（role 为空）按 instanceId 兜底。
func relayRowIndex(rows []NodeConnection, instanceID, incomingRole string) int {
	for i := range rows {
		if rows[i].InstanceID != instanceID && rows[i].ID != instanceID {
			continue
		}
		if incomingRole != "" && normalizeConnectionRole(rows[i].Role) == incomingRole {
			return i
		}
	}
	for i := range rows {
		if rows[i].InstanceID != instanceID && rows[i].ID != instanceID {
			continue
		}
		if rolesMergeable(rows[i].Role, incomingRole) {
			return i
		}
	}
	return -1
}

// uniqueDirectRowByName 找唯一一条「没有身份、名字等于 instanceID」的直连行。
//
// 只在恰好一条时返回；多个同名候选说明无法确定是哪台机器，宁可退回 relay-only
// 行，也不要把通道并到别人身上。
func uniqueDirectRowByName(rows []NodeConnection, instanceID, incomingRole string) (int, bool) {
	idx := -1
	for i := range rows {
		if rows[i].InstanceID != "" || rows[i].URL == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(rows[i].Name), instanceID) {
			continue
		}
		if !rolesMergeable(rows[i].Role, incomingRole) {
			continue
		}
		if idx >= 0 {
			return -1, false
		}
		idx = i
	}
	return idx, idx >= 0
}

func (s *Store) Remove(id string) (NodeConnection, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return NodeConnection{}, errors.New("id required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, n := range s.data {
		if n.ID == id {
			removed := n
			s.data = append(s.data[:i], s.data[i+1:]...)
			return removed, s.saveLocked()
		}
	}
	return NodeConnection{}, errors.New("node not found")
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(s.path)
		if retryErr := os.Rename(tmp, s.path); retryErr != nil {
			return err
		}
	}
	return nil
}
