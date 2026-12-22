package usecase

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"mindfs/server/internal/session"
)

// ErrDeliveryOutcomeUnknown marks a replayed DeliveryID whose earlier attempt
// did not record a completed turn. The receiver returns it explicitly instead
// of starting another turn or silently treating the replay as delivered.
var ErrDeliveryOutcomeUnknown = session.ErrDeliveryOutcomeUnknown

const deliverySettleTimeout = 10 * time.Second

// claimDelivery claims a non-empty DeliveryID before any turn-side effect.
// Empty IDs leave ordinary session behavior untouched. A completed replay
// returns (true, nil) so SendMessage skips execution; an ambiguous existing
// claim returns an error wrapping session.ErrDeliveryOutcomeUnknown.
func (c *turnCompletion) claimDelivery(ctx context.Context, manager *session.Manager, sessionKey, deliveryID string) (bool, error) {
	deliveryID = strings.TrimSpace(deliveryID)
	if deliveryID == "" {
		return false, nil
	}
	disposition, err := manager.ClaimDelivery(ctx, sessionKey, deliveryID)
	if err != nil {
		return false, err
	}
	switch disposition {
	case session.DeliveryClaimed:
		c.deliveryManager = manager
		c.deliveryKey = sessionKey
		c.deliveryID = deliveryID
		c.deliveryClaimed = true
		return false, nil
	case session.DeliveryAlreadyCompleted:
		log.Printf("[session] delivery.replay session=%s delivery=%s state=completed", sessionKey, deliveryID)
		return true, nil
	default:
		return false, fmt.Errorf("session delivery %q in session %q: unexpected claim disposition %q", deliveryID, sessionKey, disposition)
	}
}

// settleDelivery persists the outcome of a claimed delivery exactly once,
// detached from the turn context so a canceled or timed-out turn still records
// whether the outcome is known. A receipt-write failure turns an otherwise
// successful turn into an explicit error; the on-disk "started" row then makes
// a later replay report outcome unknown instead of re-executing.
func (c *turnCompletion) settleDelivery(turnErr error) error {
	if c == nil || !c.deliveryClaimed {
		return turnErr
	}
	c.deliveryClaimed = false
	settleCtx, cancel := context.WithTimeout(context.Background(), deliverySettleTimeout)
	defer cancel()
	if turnErr == nil {
		if err := c.deliveryManager.CompleteDelivery(settleCtx, c.deliveryKey, c.deliveryID); err != nil {
			wrapped := fmt.Errorf("session delivery %q in session %q completed but its receipt could not be recorded: %w", c.deliveryID, c.deliveryKey, err)
			if markErr := c.deliveryManager.MarkDeliveryOutcomeUnknown(settleCtx, c.deliveryKey, c.deliveryID, wrapped.Error()); markErr != nil {
				log.Printf("[session] delivery.unknown.persist.failed session=%s delivery=%s err=%v", c.deliveryKey, c.deliveryID, markErr)
			}
			return wrapped
		}
		return nil
	}
	if err := c.deliveryManager.MarkDeliveryOutcomeUnknown(settleCtx, c.deliveryKey, c.deliveryID, turnErr.Error()); err != nil {
		log.Printf("[session] delivery.unknown.persist.failed session=%s delivery=%s err=%v", c.deliveryKey, c.deliveryID, err)
	}
	return turnErr
}
