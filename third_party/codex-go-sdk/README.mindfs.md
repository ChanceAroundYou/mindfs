# Codex Go SDK local copy

Source: `github.com/yandc/codex-go-sdk` version
`v0.0.0-20260928161246-a990e9b37338`, module
`github.com/fanwenlin/codex-go-sdk`. Licensed under MIT; see LICENSE.

MindFS patch: app server event subscriptions use an ordered, bounded queue
(4096 events and 16 MiB) and report `app server event subscription overflow`
instead of silently dropping events when a consumer cannot keep up. The RPC
reader does not wait for consumers. Queued events are drained on server close.
