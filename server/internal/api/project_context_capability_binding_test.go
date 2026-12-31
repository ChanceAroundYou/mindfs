//go:build !windows

package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

type workspaceOwnerGrant struct {
	grant *mindfs.ProjectDialogReadGrant
}

func (g workspaceOwnerGrant) ResolveProjectDialogReadGrant(context.Context, mindfs.ProjectDialogReadGrantRequest) (*mindfs.ProjectDialogReadGrant, error) {
	return g.grant, nil
}

// The actual dialog binding must be accepted as a whole by the send boundary.
func TestProjectDialogActualBindingsAdmission(t *testing.T) {
	for _, adapter := range []string{"claude", "codex"} {
		for _, mode := range []string{"read", "write", "workspace-owner"} {
			writable, owner := mode != "read", mode == "workspace-owner"
			t.Run(adapter+"/"+mode, func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv("HOME", dir)
				t.Setenv(mindfs.TestTaskDBDirEnv, t.TempDir())
				t.Setenv("CODEX_HOME", dir)
				t.Setenv("TEST_CODEX_KEY", "fixture")
				if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("model_provider='fixture'\n[model_providers.fixture]\nwire_api='responses'\nenv_key='TEST_CODEX_KEY'\nbase_url='http://127.0.0.1:1/v1'\n"), 0600); err != nil {
					t.Fatal(err)
				}
				cli, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				dirs := fs.NewRegistry(filepath.Join(dir, "registry.json"))
				root, err := dirs.Upsert(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("TMPDIR", t.TempDir())
				protocol := agent.ProtocolClaudeSDK
				if adapter == "codex" {
					protocol = agent.ProtocolCodexSDK
				}
				pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{Name: adapter, Protocol: protocol, Command: cli}}})
				defer pool.CloseAll()
				app := &AppContext{Dirs: dirs, AccountDir: dir, Agents: pool}
				defer app.ReleaseRootResources(root.ID)
				svc := mindfs.NewService(singleRootProviderT{root: root})
				app.Kanban = svc
				svc.SetRouterConfig(mindfs.RouterConfig{Agent: adapter, Mode: mindfs.RouterModeRoute})
				defer svc.RouterServiceForRoot(root.ID).Close()
				ref := projectref.ProjectRef{ProjectID: "project", RootID: root.ID, NodeID: "local", RootInstance: "instance", Revision: 1}
				grant := &mindfs.ProjectDialogReadGrant{ActorID: "owner", ProjectID: ref.ProjectID, RootInstance: ref.RootInstance, RootPath: root.RootPath, Capability: mindfs.RouterReadCapability{Adapter: adapter, Verified: true, VerifiedAt: time.Now(), ToolPolicyEnforced: true, WorkingDirectoryIsolated: true, BuiltinToolsDisabled: true, ExternalToolsDisabled: true}}
				setGrant := func(g *mindfs.ProjectDialogReadGrant) {
					if owner {
						svc.SetProjectDialogReadGrantSource(workspaceOwnerGrant{g})
					} else {
						svc.SetProjectDialogReadGrant(g)
					}
				}
				if owner {
					grant.WorkspaceOwner = true
					grant.ActorID = mindfs.ProjectMainContextKey
					grant.RootID, grant.Revision = root.ID, ref.Revision
				}
				setGrant(grant)
				svc.SetProjectSessionReviewWriter(func(context.Context, *mindfs.ProjectContextTurn, mindfs.ProjectSessionReviewWrite, string, func(context.Context) error) ([]byte, error) {
					return []byte(`{}`), nil
				})
				if writable {
					svc.ProjectTaskIntake = func(context.Context, mindfs.ProjectContext, string, string, func() error) (string, error) {
						return "", nil
					}
					svc.SetApprovalCreator(&recordingApprovalCreator{})
					svc.SetApprovalUserProvider(func() string { return "owner" })
				}
				if owner {
					bindOptionalOwnerTools(svc)
				}
				called := false
				svc.SetRouterAgent(fullProjectModel{projectApprovalModelFunc(func(ctx context.Context, req mindfs.RouterAgentRequest) (mindfs.RouterAgentResult, error) {
					called = true
					if owner {
						checkOwnerSurface(t, req)
					}
					turn, ok := mindfs.ProjectContextTurnFromContext(ctx)
					if !ok {
						return mindfs.RouterAgentResult{}, errors.New("missing turn")
					}
					if turn.HasPilotApprovalChannel(ctx) {
						t.Error("unexpected pilot")
					}
					names := map[string]bool{}
					for _, spec := range req.Tools {
						names[spec.Name] = true
					}
					if names["router_start_runflow"] != owner || names["router_readonly_shell"] != owner || !names["project_session_review_status"] || names["project_session_review"] != writable {
						t.Errorf("unexpected bound tools: %v", names)
					}
					cfg, work, err := app.projectContextDirs(turn.ProjectID, turn.ContextKey)
					if err != nil {
						return mindfs.RouterAgentResult{}, err
					}
					in := usecase.SendMessageInput{Key: req.SessionKey, RootID: root.ID, Agent: adapter, TurnScopedTools: true, ConfigDir: cfg, RuntimeRootPath: work, Tools: routerAgentToolSpecs(req.Tools), ToolPolicy: routerAgentToolPolicy(req.ToolPolicy)}
					if err := app.checkProjectSend(ctx, turn, req, &in); err != nil {
						return mindfs.RouterAgentResult{}, err
					}
					for _, spec := range req.Tools {
						if spec.Name == "router_readonly_shell" {
							if spec.Class != mindfs.RouterToolRead || spec.Mutability != mindfs.RouterToolReadOnly {
								t.Fatal("shell must remain read-only")
							}
							if _, err := spec.Handler(ctx, json.RawMessage(`{"argv":["ls"]}`)); err != nil {
								t.Fatalf("bound shell: %v", err)
							}
							continue
						}
						if spec.Name != "project_session_review_status" {
							continue
						}
						for _, id := range []string{"valid", "other-project", "other-node"} {
							out, err := spec.Handler(ctx, json.RawMessage(`{"request_id":"`+id+`"}`))
							if id == "valid" && (err != nil || !strings.Contains(out, `"request_id":"valid"`)) {
								t.Errorf("valid status: %s %v", out, err)
							}
							if id != "valid" && err == nil {
								t.Errorf("foreign status %s exposed: %s", id, out)
							}
						}
						setGrant(nil)
						_, err := spec.Handler(ctx, json.RawMessage(`{"request_id":"valid"}`))
						setGrant(grant)
						if err == nil {
							t.Error("revoked status grant accepted")
						}
					}
					bad := req
					bad.Tools = append([]mindfs.RouterToolSpec(nil), req.Tools...)
					bad.Tools[0].Name = "unknown_project_tool"
					badInput := in
					badInput.Tools = routerAgentToolSpecs(bad.Tools)
					badInput.ToolPolicy = routerAgentToolPolicy(req.ToolPolicy)
					if err := app.checkProjectSend(ctx, turn, bad, &badInput); !errors.Is(err, errProjectToolBinding) {
						t.Errorf("missing tool binding error: %v", err)
					}
					for _, mutation := range []string{"unknown", "class"} {
						specs := append([]mindfs.RouterToolSpec(nil), req.Tools...)
						if mutation == "unknown" {
							specs[0].Name = "unknown_project_tool"
						} else {
							specs[0].Class = mindfs.RouterToolWrite
						}
						if err := checkProjectTools(specs, routerAgentToolSpecs(specs)); err == nil {
							t.Errorf("%s accepted", mutation)
						}
					}
					return mindfs.RouterAgentResult{FinalText: "ok"}, nil
				})})
				input := mindfs.ProjectDialogMessageInput{RootID: root.ID, Ref: ref, Body: "请派发任务", Origin: mindfs.ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "message"}
				msg, queued, err := svc.PostProjectDialogMessage(t.Context(), input)
				if err != nil || !queued {
					t.Fatalf("post: %v %v", queued, err)
				}
				// Registration requires a current main. Seed foreign historical rows
				// separately so the status filter is exercised on real rows.
				if _, _, err := svc.RegisterProjectSessionReview(t.Context(), mindfs.ProjectSessionReviewRequest{RequestID: "valid", AccountID: "account", NodeID: ref.NodeID, RootID: root.ID, ProjectID: ref.ProjectID, SessionKey: "session", Input: "review"}); err != nil {
					t.Fatal(err)
				}
				db := isolatedTaskDB(t)
				for _, r := range []struct{ id, project, node string }{{"other-project", "other", ref.NodeID}, {"other-node", ref.ProjectID, "other"}} {
					if _, err := db.Exec(`INSERT INTO project_session_reviews(request_id,account_id,node_id,root_id,project_id,session_key,input_hash,registered_at,updated_at) VALUES(?,'account',?,?,?,'session','old','then','then')`, r.id, r.node, root.ID, r.project); err != nil {
						t.Fatal(err)
					}
				}
				_, err = svc.RunProjectDialogTurn(t.Context(), msg, 10*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				if !called {
					t.Fatal("router not called")
				}
			})
		}
	}
}

func TestProjectReviewToolClassification(t *testing.T) {
	for _, tc := range []struct {
		name  string
		class mindfs.RouterToolClass
	}{{"project_disposition", mindfs.RouterToolWrite}, {"router_readonly_shell", mindfs.RouterToolRead}, {"project_session_review_status", mindfs.RouterToolRead}, {"project_session_review", mindfs.RouterToolWrite}} {
		t.Run(tc.name, func(t *testing.T) {
			spec := mindfs.RouterToolSpec{Name: tc.name, Class: tc.class, Handler: func(context.Context, json.RawMessage) (string, error) { return "", nil }}
			if err := checkProjectTools([]mindfs.RouterToolSpec{spec}, routerAgentToolSpecs([]mindfs.RouterToolSpec{spec})); err != nil {
				t.Fatal(err)
			}
			if tc.class == mindfs.RouterToolRead {
				spec.Class = mindfs.RouterToolWrite
			} else {
				spec.Class = mindfs.RouterToolRead
			}
			if err := checkProjectTools([]mindfs.RouterToolSpec{spec}, routerAgentToolSpecs([]mindfs.RouterToolSpec{spec})); err == nil || !strings.Contains(err.Error(), "class mismatch") {
				t.Fatalf("wrong class: %v", err)
			}
		})
	}
}
