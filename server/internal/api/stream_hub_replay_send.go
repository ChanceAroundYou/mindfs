package api

// ReplayPending 把一个刚挂上会话的客户端从「重放」推进到「实时」。
//
// **不从客户端取任何进度**：每次挂上都把当前回合的事件整份重发（reset 帧，见
// buildSessionStreamBatchResponse）。曾经这里接受客户端自报的 event_cursor 做增量续传，
// 那条路被删掉了 —— 它要求客户端缓存与服务端游标严格同步，而这条不变量在这套系统里
// 维持不住（游标恒为空 ⇒ 每次都是全量重发，客户端却按「增量」去 merge，于是同一段
// 正文被拼进一行新的 agent 行，表现为「ask 卡下面多出一整份正文」）。
//
// 排空循环本身保留：`GetSessionClientIDs(liveOnly=true)` 会跳过 replay 状态的客户端，
// 所以「取快照 → 排空期间新到的事件 → 切 live」之间不丢事件、不插序。
//
// 空闲会话（没有在途回合、没有待重放事件）不发 reset 帧：这类重连没有内容需要
// 重建，发了只会让客户端清一次瞬时尾巴，表现为界面闪烁。
func (h *StreamHub) ReplayPending(rootID, clientID, sessionKey string) {
	h.mu.Lock()
	h.replayStates[pendingClientKey(clientID, sessionKey)] = &ClientReplayState{
		Status: ClientStreamStatusReplay,
	}
	h.mu.Unlock()

	h.replayQueueToClient(rootID, clientID, sessionKey)
	first := true
	for {
		step := h.collectReplayStep(clientID, sessionKey)
		if first {
			// 首帧带 reset，让「ready 之后尾巴 = 服务端 buffer」无条件成立。
			// 但没有任何在途回合、也没有待重放事件时（最常见的就是空闲会话上的
			// 一次 WS 重连），这一帧只有 reset 标志、没有内容：发出去只会让客户端
			// 白白清一次瞬时尾巴再重建，表现为界面闪一下。这种空转不发。
			if !step.live || len(step.events) > 0 || step.activity != nil {
				resp := buildSessionStreamBatchResponse(rootID, sessionKey, step.events, true)
				step.stamp(resp.Payload)
				h.SendToClient(clientID, resp)
			}
			first = false
		} else {
			if len(step.events) > 0 {
				resp := buildSessionStreamBatchResponse(rootID, sessionKey, step.events, false)
				step.stamp(resp.Payload)
				h.SendToClient(clientID, resp)
			}
		}
		if step.live {
			return
		}
	}
}
