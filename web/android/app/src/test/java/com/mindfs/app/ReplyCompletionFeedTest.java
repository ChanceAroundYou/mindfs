package com.mindfs.app;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

import java.util.ArrayList;
import java.util.List;
import org.junit.Test;

public class ReplyCompletionFeedTest {

    private static ReplyCompletionFeed.Cursor cursor(String epoch, long seq) {
        ReplyCompletionFeed.Cursor cursor = new ReplyCompletionFeed.Cursor();
        cursor.epoch = epoch;
        cursor.seq = seq;
        return cursor;
    }

    private static ReplyCompletionFeed.Completion done(long seq, String sessionKey) {
        return new ReplyCompletionFeed.Completion(seq, "root-1", "Proj", sessionKey, sessionKey, "summary", false, false, false, "");
    }

    private static ReplyCompletionFeed.Completion sub(long seq, String sessionKey) {
        return new ReplyCompletionFeed.Completion(seq, "root-1", "Proj", sessionKey, sessionKey, "summary", true, false, false, "");
    }

    private static ReplyCompletionFeed.Completion silent(long seq, String sessionKey) {
        return new ReplyCompletionFeed.Completion(seq, "root-1", "Proj", sessionKey, sessionKey, "summary", false, true, false, "");
    }

    private static ReplyCompletionFeed.Completion failedTask(long seq, String taskId) {
        return new ReplyCompletionFeed.Completion(seq, "root-1", "Proj", "task:" + taskId, taskId, "summary", false, false, false, "task:fail");
    }

    private static ReplyCompletionFeed.Completion task(long seq, String taskId, String status) {
        return new ReplyCompletionFeed.Completion(seq, "root-1", "Proj", "task:" + taskId, taskId, "summary", false, false, false, "task:" + status);
    }

    private static ReplyCompletionFeed.Completion read(long seq, String sessionKey) {
        return new ReplyCompletionFeed.Completion(seq, "root-1", "Proj", sessionKey, sessionKey, "summary", false, false, false, "", true);
    }

    private static ReplyCompletionFeed.ReadReceipt receipt(long seq, long completionSeq, String sessionKey) {
        return new ReplyCompletionFeed.ReadReceipt(seq, completionSeq, "root-1", sessionKey);
    }

    private static List<ReplyCompletionFeed.Completion> list(ReplyCompletionFeed.Completion... items) {
        List<ReplyCompletionFeed.Completion> out = new ArrayList<>();
        for (ReplyCompletionFeed.Completion item : items) {
            out.add(item);
        }
        return out;
    }

    @Test
    public void seedsWithoutAlerting() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            new ReplyCompletionFeed.Cursor(), "ep-1", 5L, list(done(4, "s-a"), done(5, "s-b")));
        assertTrue(decision.seeded);
        assertFalse(decision.reset);
        assertEquals(0, decision.alerts.size());
        assertEquals("ep-1", decision.next.epoch);
        assertEquals(5L, decision.next.seq);
    }

    @Test
    public void alertsOnlyRowsAheadOfCursor() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-1", 2L), "ep-1", 4L, list(done(1, "s-a"), done(2, "s-b"), done(3, "s-c"), done(4, "s-d")));
        assertFalse(decision.seeded);
        assertEquals(0, decision.alerts.size());
        assertEquals(4L, decision.next.seq);
    }

    @Test
    public void suppressesRoutineCompletionsAndCancelledTasksButKeepsFailures() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-1", 1L), "ep-1", 5L,
            list(done(2, "s-main"), task(3, "ok", "success"),
                task(4, "cancelled", "cancelled"), task(5, "failed", "fail")));
        assertEquals(1, decision.alerts.size());
        assertEquals("task:failed", decision.alerts.get(0).sessionKey);
        assertEquals("task:fail", decision.alerts.get(0).kind);
        assertEquals(5L, decision.next.seq);
    }

    @Test
    public void subSessionsAdvanceCursorWithoutAlerting() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-1", 2L), "ep-1", 4L, list(done(3, "s-main"), sub(4, "s-child")));
        assertEquals(0, decision.alerts.size());
        assertEquals(4L, decision.next.seq);
    }

    @Test
    public void silentCompletionsAdvanceCursorWithoutAlerting() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-1", 2L), "ep-1", 4L, list(silent(3, "s-node"), done(4, "s-main")));
        assertEquals(0, decision.alerts.size());
        assertEquals(4L, decision.next.seq);
    }

    @Test
    public void reseedsSilentlyWhenServerRestarted() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-old", 40L), "ep-new", 2L, list(done(1, "s-a"), done(2, "s-b")));
        assertTrue(decision.reset);
        assertTrue(decision.seeded);
        assertEquals(0, decision.alerts.size());
        assertEquals("ep-new", decision.next.epoch);
        assertEquals(2L, decision.next.seq);
    }

    @Test
    public void reseedsSilentlyWhenHeadGoesBackwards() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-1", 40L), "ep-1", 3L, list(done(4, "s-a")));
        assertEquals(0, decision.alerts.size());
        assertEquals(3L, decision.next.seq);
    }

    @Test
    public void readCompletionsAdvanceCursorWithoutAlerting() {
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-1", 2L), "ep-1", 4L, list(read(3, "s-read"), done(4, "s-main")));
        assertEquals(0, decision.alerts.size());
        assertEquals(4L, decision.next.seq);
    }

    @Test
    public void readReceiptsDismissOnlyNewRows() {
        ReplyCompletionFeed.ReadDecision decision = ReplyCompletionFeed.decideReads(
            cursor("ep-1", 1L), "ep-1", 3L,
            reads(receipt(1, 1, "s-old"), receipt(2, 2, "s-a"), receipt(3, 3, "s-b")));
        assertEquals(2, decision.dismissals.size());
        assertEquals("s-a", decision.dismissals.get(0).sessionKey);
        assertEquals(2L, decision.dismissals.get(0).completionSeq);
        assertEquals(3L, decision.next.seq);
    }

    @Test
    public void readReceiptsReseedOnEpochOrSeqRegression() {
        ReplyCompletionFeed.ReadDecision epochChanged = ReplyCompletionFeed.decideReads(
            cursor("ep-1", 2L), "ep-2", 5L, reads(receipt(3, 3, "s-a")));
        assertEquals(0, epochChanged.dismissals.size());
        assertTrue(epochChanged.reset);
        assertEquals("ep-2", epochChanged.next.epoch);
        assertEquals(5L, epochChanged.next.seq);

        ReplyCompletionFeed.ReadDecision seeded = ReplyCompletionFeed.decideReads(
            new ReplyCompletionFeed.Cursor(), "ep-1", 5L, null);
        assertTrue(seeded.seeded);
        assertEquals(0, seeded.dismissals.size());
    }

    @Test
    public void readReceiptsKeepCursorWithoutLedger() {
        ReplyCompletionFeed.Cursor base = cursor("ep-1", 7L);
        ReplyCompletionFeed.ReadDecision decision = ReplyCompletionFeed.decideReads(base, "", 0L, null);
        assertEquals(0, decision.dismissals.size());
        assertTrue(decision.next.sameAs(base));
    }

    private static List<ReplyCompletionFeed.ReadReceipt> reads(ReplyCompletionFeed.ReadReceipt... items) {
        List<ReplyCompletionFeed.ReadReceipt> out = new ArrayList<>();
        for (ReplyCompletionFeed.ReadReceipt item : items) {
            out.add(item);
        }
        return out;
    }

    @Test
    public void capsAlertsToTheNewestOnes() {
        List<ReplyCompletionFeed.Completion> backlog = new ArrayList<>();
        for (int i = 1; i <= 20; i++) {
            backlog.add(failedTask(i, String.valueOf(i)));
        }
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor("ep-1", 0L), "ep-1", 20L, backlog);
        assertEquals(ReplyCompletionFeed.MAX_ALERTS, decision.alerts.size());
        // 离线一整天醒来只弹最新几条，但游标仍推到 head —— 老的不再重复弹。
        assertEquals(20L - ReplyCompletionFeed.MAX_ALERTS + 1, decision.alerts.get(0).seq);
        assertEquals(20L, decision.alerts.get(decision.alerts.size() - 1).seq);
        assertEquals(20L, decision.next.seq);
    }

    @Test
    public void keepsCursorWhenServerHasNoLedger() {
        ReplyCompletionFeed.Cursor base = cursor("ep-1", 7L);
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(base, "", 0L, null);
        assertFalse(decision.seeded);
        assertFalse(decision.reset);
        assertEquals(0, decision.alerts.size());
        assertTrue(decision.next.sameAs(base));
    }

    @Test
    public void cursorRoundTripsThroughPreferencesString() {
        ReplyCompletionFeed.Cursor base = cursor("ep-9", 123L);
        String encoded = base.encode();
        ReplyCompletionFeed.Cursor decoded = ReplyCompletionFeed.Cursor.decode(encoded);
        assertEquals("ep-9", decoded.epoch);
        assertEquals(123L, decoded.seq);
        assertTrue(base.sameAs(decoded));
        assertFalse(new ReplyCompletionFeed.Cursor().seeded());
        assertFalse(ReplyCompletionFeed.Cursor.decode("").seeded());
        assertFalse(ReplyCompletionFeed.Cursor.decode("garbage").seeded());
    }
}
