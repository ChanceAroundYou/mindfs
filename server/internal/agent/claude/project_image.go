package claude

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync/atomic"

	sdk "github.com/roasbeef/claude-agent-sdk-go"
)

// The pinned SDK's ToolContent has no data or mimeType field. Carry the
// already-normalized JPEG in Resource until the project transport serializes
// the tool result. Only router_view_image can set this private content type.
const projectJPEG = "mindfs_project_jpeg"

func projectImageContent(uri string, used *atomic.Int64) (sdk.ToolResult, error) {
	data, ok := strings.CutPrefix(uri, "data:image/jpeg;base64,")
	if !ok || len(data) > 4<<20 || !strings.HasPrefix(data, "/9j/") {
		return sdk.ToolResult{}, errors.New("invalid project image result")
	}
	if _, err := base64.StdEncoding.Strict().DecodeString(data); err != nil {
		return sdk.ToolResult{}, errors.New("invalid project image encoding")
	}
	if used.Add(int64(len(uri))) > 10<<20 {
		used.Add(-int64(len(uri)))
		return sdk.ToolResult{}, errors.New("IMAGE_TURN_LIMIT")
	}
	return sdk.ToolResult{Content: []sdk.ToolContent{{Type: projectJPEG, Resource: data}}}, nil
}

type projectTransport struct{ *sdk.SubprocessTransport }

func (t projectTransport) Write(ctx context.Context, msg sdk.Message) error {
	if response, ok := msg.(sdk.SDKControlResponse); ok {
		rpc, _ := response.Response.Response["mcp_response"].(map[string]any)
		result, _ := rpc["result"].(map[string]any)
		content, _ := result["content"].([]sdk.ToolContent)
		if len(content) == 1 && content[0].Type == projectJPEG {
			result["content"] = []map[string]string{{"type": "image", "mimeType": "image/jpeg", "data": content[0].Resource}}
		}
	}
	return t.SubprocessTransport.Write(ctx, msg)
}
