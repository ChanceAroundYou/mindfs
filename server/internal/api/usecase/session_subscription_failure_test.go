package usecase

import (
	"errors"
	"testing"
)

func TestSubscriptionOverflowDoesNotResendAfterOutput(t *testing.T) {
	for _, started := range []bool{false, true} {
		plan := planSendFailure(errors.New("codex thread error: app server event subscription overflow"), started)
		if plan.RecoverTurn || !plan.RecycleRuntime {
			t.Fatalf("started=%v plan=%+v", started, plan)
		}
	}
}
