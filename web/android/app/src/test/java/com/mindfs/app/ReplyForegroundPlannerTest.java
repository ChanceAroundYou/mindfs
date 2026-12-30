package com.mindfs.app;

import static org.junit.Assert.*;
import java.util.Collections;
import java.util.HashSet;
import org.junit.Test;

public class ReplyForegroundPlannerTest {
    @Test public void remoteOrBackgroundNeedsSystemDelivery() {
        assertTrue(ReplyAlertPlanner.canUseForegroundPage(true, true));
        assertFalse(ReplyAlertPlanner.canUseForegroundPage(true, false));
        assertFalse(ReplyAlertPlanner.canUseForegroundPage(false, true));
        assertFalse(ReplyAlertPlanner.canUseForegroundPage(false, false));
    }

    @Test public void waitingQuestionDefersWhileForegroundAndAlertsOnceInBackground() {
        ReplyAlertPlanner planner = new ReplyAlertPlanner();
        ReplyAlertPlanner.Snapshot snapshot = new ReplyAlertPlanner.Snapshot();
        snapshot.rootId = "node\u001fproject";
        snapshot.sessionKey = "session";
        snapshot.awaiting = true;
        ReplyAlertPlanner.Plan front = planner.apply(Collections.singletonList(snapshot), new HashSet<>(), true);
        assertTrue(front.post.isEmpty());
        assertTrue(front.awaitingNotified.isEmpty());
        ReplyAlertPlanner.Plan back = planner.apply(Collections.singletonList(snapshot), front.awaitingNotified, false);
        assertEquals(1, back.post.size());
        ReplyAlertPlanner.Plan again = planner.apply(Collections.singletonList(snapshot), back.awaitingNotified, false);
        assertTrue(again.post.isEmpty());
    }

    @Test public void answeredQuestionIsNotSentWhenAppGoesBackground() {
        ReplyAlertPlanner planner = new ReplyAlertPlanner();
        ReplyAlertPlanner.Snapshot snapshot = new ReplyAlertPlanner.Snapshot();
        snapshot.rootId = "node\u001fproject";
        snapshot.sessionKey = "session";
        snapshot.awaiting = true;
        ReplyAlertPlanner.Plan front = planner.apply(Collections.singletonList(snapshot), new HashSet<>(), true);
        snapshot.awaiting = false;
        ReplyAlertPlanner.Plan back = planner.apply(Collections.singletonList(snapshot), front.awaitingNotified, false);
        assertTrue(back.post.isEmpty());
        assertTrue(back.awaitingNotified.isEmpty());
    }

    @Test public void pollingOneNodeDoesNotClearAnotherNodesAwaitingNotification() {
        ReplyAlertPlanner planner = new ReplyAlertPlanner();
        ReplyAlertPlanner.Snapshot local = awaiting("local\u001fproject", "session-local");
        ReplyAlertPlanner.Snapshot remote = awaiting("remote\u001fproject", "session-remote");

        ReplyAlertPlanner.Plan localFirst = planner.apply(Collections.singletonList(local),
            new HashSet<>(), false, "local");
        ReplyAlertPlanner.Plan remoteFirst = planner.apply(Collections.singletonList(remote),
            localFirst.awaitingNotified, false, "remote");
        assertEquals(1, remoteFirst.post.size());

        ReplyAlertPlanner.Plan localAgain = planner.apply(Collections.singletonList(local),
            remoteFirst.awaitingNotified, false, "local");
        assertTrue(localAgain.post.isEmpty());
        assertTrue(localAgain.awaitingNotified.contains(ReplyAlertPlanner.keyOf(
            "remote\u001fproject", "session-remote")));

        ReplyAlertPlanner.Plan localGone = planner.apply(Collections.emptyList(),
            localAgain.awaitingNotified, false, "local");
        assertEquals(1, localGone.cancel.size());
        assertTrue(localGone.awaitingNotified.contains(ReplyAlertPlanner.keyOf(
            "remote\u001fproject", "session-remote")));
    }

    private static ReplyAlertPlanner.Snapshot awaiting(String rootId, String sessionKey) {
        ReplyAlertPlanner.Snapshot snapshot = new ReplyAlertPlanner.Snapshot();
        snapshot.rootId = rootId;
        snapshot.sessionKey = sessionKey;
        snapshot.awaiting = true;
        return snapshot;
    }

    @Test public void failureUsesSystemFallbackAndCursorDoesNotReplayInBackground() {
        ReplyCompletionFeed.Cursor cursor = new ReplyCompletionFeed.Cursor();
        cursor.epoch = "epoch";
        cursor.seq = 1;
        ReplyCompletionFeed.Completion failure = new ReplyCompletionFeed.Completion(
            2, "project", "project", "task:one", "task", "failed", false, false, false, "task:fail");
        ReplyCompletionFeed.Decision front = ReplyCompletionFeed.decide(
            cursor, "epoch", 2, Collections.singletonList(failure));
        assertEquals(2, front.next.seq);
        assertEquals(1, front.alerts.size());
        ReplyCompletionFeed.Decision back = ReplyCompletionFeed.decide(
            front.next, "epoch", 2, Collections.singletonList(failure));
        assertEquals(2, back.next.seq);
        assertTrue(back.alerts.isEmpty());
    }
}
