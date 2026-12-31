package mindfs

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This exercises the project-main tool handlers with two independently stored
// uploads that had the same client-side basename. The returned pixels, rather
// than the names or references, identify which message/order was read.
func TestProjectAttachmentToolImageIdentityAcrossMessages(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_media_image_identity", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	cap := lcVerifiedReadCap()
	cap.Adapter = "codex"
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	dir := filepath.Join(root.SharedMetaDir(), "upload", "2026-12-27")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeMarked := func(name string, mark color.Color) {
		t.Helper()
		img := image.NewRGBA(image.Rect(0, 0, 32, 32))
		for y := 0; y < 32; y++ {
			for x := 0; x < 32; x++ {
				img.Set(x, y, mark)
			}
		}
		file, e := os.Create(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		if e = png.Encode(file, img); e != nil {
			file.Close()
			t.Fatal(e)
		}
		if e = file.Close(); e != nil {
			t.Fatal(e)
		}
	}
	writeMarked("same.png", color.RGBA{R: 240, G: 20, B: 20, A: 255})
	writeMarked("same (1).png", color.RGBA{R: 20, G: 30, B: 240, A: 255})
	post := func(clientID, path string) ProjectDialogMessage {
		t.Helper()
		msg, _, e := f.svc.PostProjectDialogMessage(t.Context(), ProjectDialogMessageInput{
			RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main",
			ClientMessageID: clientID, Body: "inspect upload\n[file: .mindfs/upload/2026-12-27/" + path + "]",
		})
		if e != nil {
			t.Fatal(e)
		}
		return msg
	}
	first := post("image-first", "same.png")
	second := post("image-second", "same (1).png")
	decodeMark := func(raw string) color.RGBA {
		t.Helper()
		const prefix = "data:image/jpeg;base64,"
		if !strings.HasPrefix(raw, prefix) {
			t.Fatalf("tool returned non-image result: %q", raw)
		}
		data, e := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, prefix))
		if e != nil {
			t.Fatal(e)
		}
		img, e := jpeg.Decode(bytes.NewReader(data))
		if e != nil {
			t.Fatal(e)
		}
		r, g, b, _ := img.At(img.Bounds().Dx()/2, img.Bounds().Dy()/2).RGBA()
		return color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: 255}
	}
	assertMark := func(got color.RGBA, want color.RGBA) {
		t.Helper()
		for _, pair := range [][2]uint8{{got.R, want.R}, {got.G, want.G}, {got.B, want.B}} {
			delta := int(pair[0]) - int(pair[1])
			if delta < -25 || delta > 25 {
				t.Fatalf("decoded center pixel = %+v, want near %+v", got, want)
			}
		}
	}
	turnIndex := 0
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		turnIndex++
		tools := map[string]RouterToolSpec{}
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
		}
		view := tools["router_view_image"].Handler
		list := tools["router_list_attachments"].Handler
		if view == nil || list == nil {
			return RouterAgentResult{}, fmt.Errorf("media tools missing")
		}
		if req.Prompt == "" {
			return RouterAgentResult{}, fmt.Errorf("empty prompt")
		}
		if req.SessionKey == "" {
			return RouterAgentResult{}, fmt.Errorf("empty session")
		}
		if turnIndex == 1 {
			got, e := view(ctx, []byte(`{"order":1}`))
			if e != nil {
				return RouterAgentResult{}, e
			}
			assertMark(decodeMark(got), color.RGBA{R: 240, G: 20, B: 20, A: 255})
		} else {
			listed, e := list(ctx, []byte(`{}`))
			if e != nil || !strings.Contains(listed, second.ID) || !strings.Contains(listed, first.ID) {
				return RouterAgentResult{}, fmt.Errorf("attachment list lost current/history: %s (%v)", listed, e)
			}
			for _, probe := range []struct {
				args string
				want color.RGBA
			}{{`{"order":1}`, color.RGBA{R: 20, G: 30, B: 240, A: 255}}, {fmt.Sprintf(`{"message_id":%q,"order":1}`, first.ID), color.RGBA{R: 240, G: 20, B: 20, A: 255}}} {
				got, e := view(ctx, []byte(probe.args))
				if e != nil {
					return RouterAgentResult{}, e
				}
				assertMark(decodeMark(got), probe.want)
			}
			if got, e := view(ctx, []byte(fmt.Sprintf(`{"message_id":%q,"order":2}`, first.ID))); e == nil || got != "" {
				return RouterAgentResult{}, fmt.Errorf("out-of-range order accepted: %q %v", got, e)
			}
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "verified image pixels"}, nil
	}
	for _, msg := range []ProjectDialogMessage{first, second} {
		if _, err = f.svc.RunProjectDialogTurn(t.Context(), msg, 10*time.Second); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProjectAttachments(t *testing.T) {
	f := newLCDialogActionFixture(t, "proj_media", nil)
	root, err := f.svc.Roots.GetRoot(f.rootID)
	if err != nil {
		t.Fatal(err)
	}
	cap := lcVerifiedReadCap()
	cap.Adapter = "codex"
	f.svc.SetProjectDialogReadGrant(&ProjectDialogReadGrant{ActorID: "owner", ProjectID: f.ref.ProjectID, RootInstance: f.ref.RootInstance, RootPath: root.RootPath, Capability: cap})
	f.svc.ProjectTaskIntake = func(context.Context, ProjectContext, string, string, func() error) (string, error) {
		panic("unexpected write")
	}
	dir := filepath.Join(root.SharedMetaDir(), "upload", "2026-12-27")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "报告 (1).txt"), filepath.Join(root.RootPath, "report.txt")} {
		if err = os.WriteFile(path, []byte("user evidence sk-1234567890abcdefghij"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	input := ProjectDialogMessageInput{RootID: f.rootID, Ref: f.ref, Origin: ProjectDialogOriginUser, Source: "workspace", Timeline: "project-main", ClientMessageID: "first", Body: "read\n[file: .mindfs/upload/2026-12-27/报告 (1).txt]\n[file: .mindfs/upload/2026-12-27/.env]\n[file: .mindfs/upload/2026-12-27/../private.txt]\n[file: .mindfs/tasks.db]"}
	ctx := t.Context()
	first, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil || len(first.Attachments) != 1 || first.Attachments[0].Name != "报告 (1).txt" {
		t.Fatalf("%+v: %v", first.Attachments, err)
	}
	input.ClientMessageID = "stopped"
	stopped, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.svc.StopProjectDialog(ctx, f.binds["main"], stopped.ID); err != nil {
		t.Fatal(err)
	}
	f.agent.run = func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		tools := map[string]RouterToolSpec{}
		for _, spec := range req.Tools {
			tools[spec.Name] = spec
		}
		check := func(name, args, want string) {
			t.Helper()
			if tools[name].Handler == nil {
				t.Fatal("not bound", name)
			}
			result, err := tools[name].Handler(ctx, []byte(args))
			if want == "" && err == nil || want != "" && (err != nil || !strings.Contains(result, want)) || strings.Contains(result, "1234567890abcdefghij") {
				t.Fatalf("%s %s: %s %v", name, args, result, err)
			}
		}
		check("router_list_attachments", "{}", first.ID)
		check("router_read_attachment", fmt.Sprintf(`{"message_id":%q,"order":1}`, stopped.ID), "")
		if tools["router_browser_inspect"].Handler == nil {
			t.Fatal("missing browser tool")
		}
		if required, _ := tools["router_browser_inspect"].InputSchema["required"].([]string); len(required) != 0 {
			t.Fatal("path and order are alternative selectors")
		}
		check("router_read_attachment", fmt.Sprintf(`{"message_id":%q,"order":1}`, first.ID), "user evidence")
		check("router_read_attachment", `{"message_id":"foreign","order":1}`, "")
		check("router_read_attachment", `{"path":".mindfs/upload/2026-12-27/报告 (1).txt","order":1}`, "")
		check("router_view_image", `{"order":1}`, "")
		check("router_read_resource", `{"path":"report.txt"}`, "user evidence")
		check("router_read_resource", `{"path":".mindfs/tasks.db"}`, "")
		check("router_read_resource", `{"task_id":"foreign","path":"report.txt"}`, "")
		if strings.Contains(req.Prompt, "read again") {
			check("router_read_attachment", `{"order":1}`, "")
			f.svc.SetProjectDialogReadGrant(nil)
			check("router_list_attachments", "{}", "")
		} else {
			check("router_read_attachment", `{"order":1}`, "user evidence")
		}
		return RouterAgentResult{SessionKey: req.SessionKey, FinalText: "ok"}, nil
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, first, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	input.ClientMessageID = "second"
	input.Body = "read again"
	second, _, err := f.svc.PostProjectDialogMessage(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.RunProjectDialogTurn(ctx, second, 10*time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestProjectInspectNoManualTaskAuthority(t *testing.T) {
	spec := (&routerToolEnv{}).projectInspect(&ProjectContextTurn{})
	if strings.Contains(spec.Description, "preflight") || strings.Contains(spec.Description, "试点") {
		t.Fatal(spec.Description)
	}
}
