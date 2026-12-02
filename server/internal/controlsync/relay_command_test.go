package controlsync

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// 指令必须经控制通道送达并把回执配回调用方；离线与超时要区分开：
// 离线可以立刻报错，超时只说明「可能正在重启」。
func TestRelayHubSendCommandRoundTrip(t *testing.T) {
	hub := NewRelayHub()
	if _, err := hub.Register("pc", "pc", 1); err != nil {
		t.Fatal(err)
	}
	var frame controlFrame
	hub.AttachControl("pc", func(b []byte) error {
		if err := json.Unmarshal(b, &frame); err != nil {
			return err
		}
		go hub.DeliverCommandResult("pc", CommandResult{ID: frame.ID, OK: true, Message: "switched"})
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := hub.SendCommand(ctx, "pc", NewCommand(CommandSwitchRole, "edge", false))
	if err != nil {
		t.Fatalf("SendCommand: %v", err)
	}
	if !res.OK || res.Message != "switched" {
		t.Fatalf("回执 = %+v", res)
	}
	if frame.Type != controlFrameCommand || frame.Command != CommandSwitchRole || frame.Role != "edge" {
		t.Fatalf("下行帧 = %+v", frame)
	}
}

func TestRelayHubSendCommandOffline(t *testing.T) {
	hub := NewRelayHub()
	if _, err := hub.Register("pc", "pc", 1); err != nil {
		t.Fatal(err)
	}
	// 只登记了数据池、没有控制通道：必须立刻报离线，而不是等到超时。
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := hub.SendCommand(ctx, "pc", NewCommand(CommandSwitchRole, "worker", false)); !errors.Is(err, ErrRelayOffline) {
		t.Fatalf("err = %v，want ErrRelayOffline", err)
	}
}

func TestRelayHubSendCommandTimeout(t *testing.T) {
	hub := NewRelayHub()
	if _, err := hub.Register("pc", "pc", 1); err != nil {
		t.Fatal(err)
	}
	hub.AttachControl("pc", func([]byte) error { return nil })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := hub.SendCommand(ctx, "pc", NewCommand(CommandSwitchRole, "edge", false)); !errors.Is(err, ErrCommandTimeout) {
		t.Fatalf("err = %v，want ErrCommandTimeout", err)
	}
}

func TestParseCommandResultIgnoresOtherFrames(t *testing.T) {
	if _, ok := ParseCommandResult([]byte(`{"type":"ping"}`)); ok {
		t.Fatal("ping 不是指令回执")
	}
	res, ok := ParseCommandResult([]byte(`{"type":"command-result","id":"x","ok":true}`))
	if !ok || res.ID != "x" || !res.OK {
		t.Fatalf("回执解析 = %+v ok=%v", res, ok)
	}
}
