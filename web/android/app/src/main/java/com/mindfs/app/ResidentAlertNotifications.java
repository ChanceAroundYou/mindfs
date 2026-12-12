package com.mindfs.app;

import java.util.ArrayList;
import java.util.Iterator;
import java.util.LinkedHashSet;
import java.util.List;

/**
 * 已投递完成/提问提醒的常驻集合：最多保留 {@link #MAX_RESIDENT} 条，新的顶掉最旧。
 *
 * 单独抽出来是为了能在 JVM 单测里验证顺序与撤销集合，不必启动 Android 通知服务；
 * {@link ReplyPollerService#postAlert} 只管把返回的 id 交给 NotificationManager。
 */
final class ResidentAlertNotifications {
    static final int MAX_RESIDENT = 5;

    private final LinkedHashSet<Integer> ids = new LinkedHashSet<>();

    /** 记一条新提醒，返回需要撤销的旧通知 id（可能为空，按最旧优先）。 */
    List<Integer> add(int id) {
        // 同一会话再次提醒时应视为最新：先移除再插入，避免旧位置把它当成最旧顶掉。
        ids.remove(id);
        ids.add(id);
        List<Integer> evicted = new ArrayList<>();
        Iterator<Integer> it = ids.iterator();
        while (ids.size() > MAX_RESIDENT && it.hasNext()) {
            evicted.add(it.next());
            it.remove();
        }
        return evicted;
    }

    /** 进程重启后用系统仍在展示的提醒重建顺序；返回超出上限、需要撤销的旧 id。 */
    List<Integer> reseed(List<Integer> activeIds) {
        ids.clear();
        List<Integer> evicted = new ArrayList<>();
        if (activeIds != null) {
            for (Integer id : activeIds) {
                if (id == null) {
                    continue;
                }
                ids.remove(id);
                ids.add(id);
            }
        }
        Iterator<Integer> it = ids.iterator();
        while (ids.size() > MAX_RESIDENT && it.hasNext()) {
            evicted.add(it.next());
            it.remove();
        }
        return evicted;
    }

    boolean isEmpty() {
        return ids.isEmpty();
    }

    /** 另一台设备读过这条提醒后，把它从常驻集合里摘掉。 */
    void remove(int id) {
        ids.remove(id);
    }

    List<Integer> snapshot() {
        return new ArrayList<>(ids);
    }

    void clear() {
        ids.clear();
    }
}