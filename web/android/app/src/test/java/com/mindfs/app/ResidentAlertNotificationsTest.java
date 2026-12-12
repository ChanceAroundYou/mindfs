package com.mindfs.app;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertTrue;

import java.util.Arrays;
import java.util.List;
import org.junit.Test;

public class ResidentAlertNotificationsTest {
    @Test
    public void capsAtFiveAndEvictsOldest() {
        ResidentAlertNotifications tracker = new ResidentAlertNotifications();
        for (int id = 1; id <= 5; id++) {
            assertTrue(tracker.add(id).isEmpty());
        }
        assertEquals(5, tracker.snapshot().size());

        List<Integer> evicted = tracker.add(6);
        assertEquals(1, evicted.size());
        assertEquals(Integer.valueOf(1), evicted.get(0));
        assertEquals(5, tracker.snapshot().size());
        assertEquals(Integer.valueOf(6), tracker.snapshot().get(4));
    }

    @Test
    public void reAlertingSameSessionRefreshesItsPosition() {
        ResidentAlertNotifications tracker = new ResidentAlertNotifications();
        for (int id = 1; id <= 5; id++) {
            tracker.add(id);
        }
        assertTrue(tracker.add(2).isEmpty());
        List<Integer> evicted = tracker.add(6);
        assertEquals(Integer.valueOf(1), evicted.get(0));
        assertEquals(Integer.valueOf(6), tracker.snapshot().get(4));
        assertTrue(tracker.snapshot().contains(2));
    }

    @Test
    public void reseedFromSystemKeepsPostTimeOrderAndDropsOverflow() {
        ResidentAlertNotifications tracker = new ResidentAlertNotifications();
        tracker.add(99); // 进程重启前残留的内存态，重建时必须丢掉

        List<Integer> evicted = tracker.reseed(Arrays.asList(3, 1, 4, 2, 5, 6, 7));
        assertEquals(Arrays.asList(3, 1), evicted);
        assertEquals(Arrays.asList(4, 2, 5, 6, 7), tracker.snapshot());

        assertEquals(Integer.valueOf(4), tracker.add(8).get(0));
        assertEquals(Arrays.asList(2, 5, 6, 7, 8), tracker.snapshot());
    }

    @Test
    public void removeDropsOneWithoutEvictingOthers() {
        ResidentAlertNotifications tracker = new ResidentAlertNotifications();
        tracker.add(1);
        tracker.add(2);
        tracker.remove(1);
        assertEquals(Arrays.asList(2), tracker.snapshot());
        tracker.remove(99); // 不存在时也必须安全
        assertEquals(Arrays.asList(2), tracker.snapshot());
    }
}