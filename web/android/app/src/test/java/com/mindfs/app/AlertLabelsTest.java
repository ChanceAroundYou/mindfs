package com.mindfs.app;

import static org.junit.Assert.assertEquals;

import org.junit.Test;

public class AlertLabelsTest {
    @Test
    public void completionDistinguishesTaskFromSession() {
        assertEquals("任务完成", AlertLabels.statusLabel("done", false, "task:success"));
        assertEquals("任务失败", AlertLabels.statusLabel("done", false, "task:fail"));
        assertEquals("任务已取消", AlertLabels.statusLabel("done", false, "task:cancelled"));
        assertEquals("会话完成", AlertLabels.statusLabel("done", false, ""));
    }

    @Test
    public void askUserAlsoNamesTaskOrSession() {
        assertEquals("任务需要你回答", AlertLabels.statusLabel("awaiting", true, ""));
        assertEquals("会话需要你回答", AlertLabels.statusLabel("awaiting", false, ""));
    }
}