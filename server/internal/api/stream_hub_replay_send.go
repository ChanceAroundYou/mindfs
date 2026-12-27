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
	key := pendingClientKey(clientID, sessionKey)
	h.mu.Lock()
	conn := h.clients[clientID]
	if conn == nil {
		h.mu.Unlock()
		return
	}
	if prior := h.replayStates[key]; prior != nil && prior.Status == ClientStreamStatusReplay && prior.conn == conn {
		h.mu.Unlock()
		return
	}
	owner := &ClientReplayState{Status: ClientStreamStatusReplay, conn: conn}
	h.replayStates[key] = owner
	h.mu.Unlock()
	h.replayQueueToClient(rootID, clientID, sessionKey)
	first := true
	for {
		step := h.collectOwnedReplayStep(clientID, sessionKey, owner)
		if step.live {
			return
		}
		var resp WSResponse
		if first {
			resp = buildSessionStreamBatchResponse(rootID, sessionKey, step.events, true)
		} else {
			resp = buildSessionStreamBatchResponse(rootID, sessionKey, step.events, false)
		}
		step.stamp(resp.Payload)
		if err := h.WriteJSON(clientID, conn, resp); err != nil {
			// A failed socket cannot resume at a guessed cursor. Reconnect with a fresh snapshot.
			h.UnregisterClient(clientID, conn)
			_ = conn.Close()
			return
		}
		h.mu.Lock()
		if h.replayStates[key] != owner || h.clients[clientID] != conn {
			h.mu.Unlock()
			return
		}
		owner.snapshotSent = true
		owner.LastEventSeq = step.through
		h.mu.Unlock()
		first = false
	}
}
