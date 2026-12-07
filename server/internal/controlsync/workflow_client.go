package controlsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mindfs/server/internal/kanban"
)

// WorkflowPublishRequest 是 worker 向主控追加一个已发布版本的请求。
// 主控只追加不可变版本，不碰主控人工草稿。
type WorkflowPublishRequest struct {
	WorkflowID  string                     `json:"workflow_id"`
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	RootID      string                     `json:"root_id"`
	Graph       kanban.WorkflowDefinition  `json:"graph"`
	Parameters  []kanban.WorkflowParameter `json:"parameters,omitempty"`
	RequestID   string                     `json:"request_id"`
}

// WorkflowDeleteRequest 是 worker 墓碑删除请求：confirm 必须等于 workflow id。
type WorkflowDeleteRequest struct {
	WorkflowID    string `json:"workflow_id"`
	LatestVersion string `json:"latest_version"`
	Confirm       string `json:"confirm"`
}

// WorkflowCatalog 是主控控制面工作流库的只读目录。Deleted 是墓碑：
// worker 拉取后据此清掉镜像与存量缓存里的残留。
type WorkflowCatalog struct {
	Metas    []kanban.WorkflowMeta      `json:"metas"`
	Drafts   []kanban.WorkflowDraft     `json:"drafts"`
	Versions []kanban.WorkflowVersion   `json:"versions"`
	Deleted  []kanban.WorkflowTombstone `json:"deleted"`
}

// WorkflowRelayOptions 是 worker → 主控工作流 relay 客户端的连接参数。
type WorkflowRelayOptions struct {
	PrimaryURL string
	Token      string
	InstanceID string
	CAFile     string
	Timeout    time.Duration
	// Client 只给测试注入 TLS 客户端用；nil 时按 CAFile 构造。
	Client *http.Client
}

// WorkflowRelayClient 通过 relay 信任命名空间调用主控的工作流接口。
// 签名覆盖规范化查询串，POST body 的哈希放在 body_sha256 查询参数里。
type WorkflowRelayClient struct {
	base       *url.URL
	token      string
	instanceID string
	client     *http.Client
}

const defaultWorkflowRelayTimeout = 10 * time.Second

func NewWorkflowRelayClient(opts WorkflowRelayOptions) (*WorkflowRelayClient, error) {
	base, err := url.Parse(strings.TrimSpace(opts.PrimaryURL))
	if err != nil {
		return nil, fmt.Errorf("controlsync: bad primary_url: %w", err)
	}
	if base.Scheme != "https" {
		return nil, fmt.Errorf("controlsync: primary_url must be https, got %q", base.Scheme)
	}
	if base.Host == "" {
		return nil, errors.New("controlsync: primary_url has no host")
	}
	if strings.TrimSpace(opts.Token) == "" {
		return nil, errors.New("controlsync: relay token required")
	}
	client := opts.Client
	if client == nil {
		client, err = newSyncHTTPClient(opts.CAFile)
		if err != nil {
			return nil, err
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultWorkflowRelayTimeout
	}
	client.Timeout = timeout
	return &WorkflowRelayClient{
		base:       base,
		token:      strings.TrimSpace(opts.Token),
		instanceID: strings.TrimSpace(opts.InstanceID),
		client:     client,
	}, nil
}

func (c *WorkflowRelayClient) Publish(ctx context.Context, req WorkflowPublishRequest) (kanban.WorkflowVersion, error) {
	var out struct {
		Version kanban.WorkflowVersion `json:"version"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/control-sync/workflows/publish", req, &out); err != nil {
		return kanban.WorkflowVersion{}, err
	}
	return out.Version, nil
}

func (c *WorkflowRelayClient) Delete(ctx context.Context, req WorkflowDeleteRequest) error {
	return c.do(ctx, http.MethodPost, "/api/control-sync/workflows/delete", req, nil)
}

func (c *WorkflowRelayClient) Catalog(ctx context.Context) (WorkflowCatalog, error) {
	var out WorkflowCatalog
	if err := c.do(ctx, http.MethodGet, "/api/control-sync/workflows/catalog", nil, &out); err != nil {
		return WorkflowCatalog{}, err
	}
	return out, nil
}

// PullWorkflowCatalog 实现 kanban.WorkflowRemoteSource：worker 的解析/列表
// 路径通过它按需拉取主控目录。草稿属于主控作者工作区，不进入镜像。
func (c *WorkflowRelayClient) PullWorkflowCatalog(ctx context.Context) (kanban.WorkflowRemoteCatalog, error) {
	catalog, err := c.Catalog(ctx)
	if err != nil {
		return kanban.WorkflowRemoteCatalog{}, err
	}
	return kanban.WorkflowRemoteCatalog{
		Metas:    catalog.Metas,
		Versions: catalog.Versions,
		Deleted:  catalog.Deleted,
	}, nil
}

var _ kanban.WorkflowRemoteSource = (*WorkflowRelayClient)(nil)

func (c *WorkflowRelayClient) do(ctx context.Context, method, apiPath string, reqBody any, out any) error {
	var body []byte
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = b
	}
	endpoint := *c.base
	endpoint.Path = joinSyncPath(c.base.Path, apiPath)
	endpoint.Fragment = ""
	q := url.Values{}
	q.Set("role", "worker")
	if body != nil {
		sum := sha256.Sum256(body)
		q.Set("body_sha256", hex.EncodeToString(sum[:]))
	}
	endpoint.RawQuery = q.Encode()
	httpReq, err := http.NewRequestWithContext(ctx, method, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if err := SignSyncRequest(httpReq, c.token, c.instanceID, []byte(q.Encode()), time.Now()); err != nil {
		return err
	}
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("controlsync: workflow relay %s: %w", apiPath, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("controlsync: workflow relay %s: status %d: %s", apiPath, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("controlsync: decode workflow relay %s: %w", apiPath, err)
		}
	}
	return nil
}
