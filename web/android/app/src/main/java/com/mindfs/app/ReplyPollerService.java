package com.mindfs.app;

import android.app.AlarmManager;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.Manifest;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.content.pm.ServiceInfo;
import android.media.AudioAttributes;
import android.net.Uri;
import android.os.Build;
import android.os.IBinder;
import android.service.notification.StatusBarNotification;
import androidx.core.content.ContextCompat;
import android.os.VibrationEffect;
import android.os.Vibrator;
import android.os.VibratorManager;
import android.text.TextUtils;
import android.util.Base64;
import android.util.Log;
import java.io.BufferedReader;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.SecureRandom;
import java.security.cert.X509Certificate;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.Date;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Iterator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;
import java.util.TimeZone;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import javax.crypto.Cipher;
import javax.crypto.Mac;
import javax.crypto.spec.GCMParameterSpec;
import javax.crypto.spec.SecretKeySpec;
import javax.net.ssl.HostnameVerifier;
import javax.net.ssl.HttpsURLConnection;
import javax.net.ssl.SSLContext;
import javax.net.ssl.SSLSession;
import javax.net.ssl.SSLSocketFactory;
import javax.net.ssl.TrustManager;
import javax.net.ssl.X509TrustManager;
import org.json.JSONArray;
import org.json.JSONObject;

public class ReplyPollerService extends Service {
    static final String ACTION_CONFIGURE = "com.mindfs.app.reply_poller.CONFIGURE";
    static final String ACTION_RESUME = "com.mindfs.app.reply_poller.RESUME";
    static final String ACTION_PAUSE = "com.mindfs.app.reply_poller.PAUSE";
    static final String ACTION_CLEAR_COMPLETED = "com.mindfs.app.reply_poller.CLEAR_COMPLETED";
    static final String ACTION_STOP = "com.mindfs.app.reply_poller.STOP";
    // 定时唤醒：进程被系统清掉/循环死掉时的兜底。它只是把同一个服务再起一次，
    // ACTION_RESUME 是幂等的，所以正常运行时这条唤醒等于空操作。
    static final String ACTION_WATCHDOG = "com.mindfs.app.reply_poller.WATCHDOG";
    static final String EXTRA_API_BASE_URL = "apiBaseUrl";
    // 单节点兜底用的长轮询整条地址，由前端算好（前缀 + user= 账户参数），原生不许自己拼。
    static final String EXTRA_WAIT_URL = "waitUrl";
    static final String EXTRA_TOKEN = "token";
    static final String EXTRA_E2EE_REQUIRED = "e2eeRequired";
    static final String EXTRA_E2EE_NODE_ID = "e2eeNodeId";
    static final String EXTRA_E2EE_CLIENT_ID = "e2eeClientId";
    static final String EXTRA_E2EE_TRANSPORT_KEY = "e2eeTransportKey";
    static final String EXTRA_NODES = "nodes";
    static final String EXTRA_VIEWING = "viewing";

    private static final String TAG = "MindFSReplyPoller";
    private static final String PREFS_NAME = "mindfs_reply_poller";
    private static final String PREF_API_BASE_URL = "api_base_url";
    private static final String PREF_WAIT_URL = "wait_url";
    private static final String PREF_TOKEN = "token";
    private static final String PREF_E2EE_REQUIRED = "e2ee_required";
    private static final String PREF_E2EE_NODE_ID = "e2ee_node_id";
    private static final String PREF_E2EE_CLIENT_ID = "e2ee_client_id";
    private static final String PREF_E2EE_TRANSPORT_KEY = "e2ee_transport_key";
    private static final String PREF_AWAITING_NOTIFIED = "awaiting_notified";
    private static final String PREF_DEBUG = "debug_status";
    private static final String PREF_NODES = "nodes";
    private static final String PREF_STARTED_AT = "started_at";
    private static final String PREF_LAST_ALERT = "last_alert";
    private static final String PREF_VIEWING = "viewing";
    // 每节点一份「完成补发游标」（epoch␟seq）。每个节点是独立进程、独立账本，不能共用。
    private static final String PREF_COMPLETION_CURSOR_PREFIX = "completion_cursor_";
    private static final String PREF_COMPLETION_READ_CURSOR_PREFIX = "completion_read_cursor_";
    // 完成提示 6 小时后自动从通知栏消失，与服务端账本 TTL 一致。
    private static final long COMPLETION_ALERT_TTL_MS = 6L * 60L * 60L * 1000L;
    private static final String E2EE_HEADER = "X-MindFS-E2EE";
    private static final String CLIENT_ID_HEADER = "X-MindFS-Client-ID";
    private static final String PROOF_HEADER = "X-MindFS-Proof";
    private static final String TS_HEADER = "X-MindFS-TS";
    private static final String SERVICE_CHANNEL_ID = "mindfs_reply_service_v1";
    private static final String VISIBLE_PROGRESS_CHANNEL_ID = SERVICE_CHANNEL_ID;
    private static final String PROGRESS_CHANNEL_ID = SERVICE_CHANNEL_ID;
    // v5：渠道一旦建出来，重要级别与开关就由系统记住、App 改不动了。
    // v4 在很多机器上被静音过，新建 v5 才能拿到干净的 HIGH 渠道。
    private static final String ALERT_CHANNEL_ID = "mindfs_reply_alert_v5";
    private static final String REPLY_GROUP_KEY = "com.mindfs.app.REPLY_NOTIFICATIONS";
    private static final int FOREGROUND_ID = 750001;
    private static final int NOTIFICATION_BASE_ID = 760000;
    // notificationIdFor 的哈希空间：进程重启后靠这个区间从系统通知里认回自己的提醒。
    private static final int ALERT_ID_SPAN = 100000;
    // 长轮询：服务端空等最长 20s（隔着反向代理，25s 会先被代理掐断），客户端读超时留 10s 余量。
    private static final int WAIT_TIMEOUT_SECONDS = 20;
    private static final int WAIT_READ_TIMEOUT_MS = 30_000;
    // 降级成普通轮询后的间隔；10 分钟后再试一次长轮询（旧服务端可能已经升级）。
    private static final long POLL_FALLBACK_INTERVAL_MS = ReplyRetryPolicy.POLL_INTERVAL_MILLIS;
    // 未降级的偶发错误退避；连续 3 次才降级。
    private static final long ERROR_BACKOFF_MS = 5_000;
    // 服务端在途等待数到顶时回 503 + Retry-After: 3（spec §1）。读不到/非法时按 3s，
    // 上限 60s，避免一个离谱的响应头把这条节点饿死。
    private static final long DEFAULT_RETRY_AFTER_MS = 3_000L;
    private static final long MAX_RETRY_AFTER_MS = 60_000L;
    // 节点的快照只在最近 90s 内成功过才算「可信」，否则不进 live、不参与「恰好 1 个」直达。
    private static final long NODE_FRESH_MS = 90_000;
    private static final int WAIT_FAILURES_BEFORE_FALLBACK = 3;
    // 失败路径重算 live 时用的「伪节点」id：applyNode 会按各节点自己的 lastSuccessAt
    // 重算全局新鲜度，但没有任何条目属于这个 id，所以不会误判完成。见 failNode()。
    private static final String FRESHNESS_REFRESH_NODE_ID = "\u0000freshness-refresh";
    private static final long[] ALERT_VIBRATION_PATTERN = new long[] {0, 160, 110, 160};

    // 已被 ReplyStateMerger 取代的旧状态表：只剩死代码（showReplyNotifications 等）引用，
    // 本次改动明确不动那批死代码，保留它们只为了不再放大 diff。
    private final Map<String, ReplyState> states = new HashMap<>();
    private final Map<Integer, String> notificationSignatures = new HashMap<>();
    private NotificationManager notificationManager;
    // 每个节点一条等待循环；线程池随 resume/stop 启停，nodeGeneration 让旧循环退出。
    private ScheduledExecutorService nodeExecutor;
    private volatile int nodeGeneration = 0;
    // 每次「回到前台」自增；退避中的循环看到它变了就提前醒来重试。
    private volatile int resumeSignal = 0;
    private String activeNodesSignature = "";
    // 合并 + DONE 判定 + 新鲜度全在 ReplyStateMerger 里；所有应用都串行化在 applyLock 下。
    private final Object applyLock = new Object();
    private ReplyStateMerger merger = new ReplyStateMerger(NODE_FRESH_MS);
    // 诊断用镜像（关于弹窗要能一眼看出哪个节点走 push、哪个降级到 poll）。
    private final Map<String, String> nodeModes = new ConcurrentHashMap<>();
    private final Map<String, String> nodeResults = new ConcurrentHashMap<>();
    private final Map<String, Long> nodeLastSuccessAt = new ConcurrentHashMap<>();
    // 完成补发游标的内存副本（持久化在 SharedPreferences，键按节点分）。读多写少。
    private final Map<String, ReplyCompletionFeed.Cursor> completionCursors = new ConcurrentHashMap<>();
    // 已读回执游标：另一台设备读过提醒后，靠它把撤销事件消费掉并撤掉本机通知。
    private final Map<String, ReplyCompletionFeed.Cursor> completionReadCursors = new ConcurrentHashMap<>();
    // 每个会话最近一次入账的完成 seq：旧回执不能撤掉之后才完成的新通知。
    private final Map<String, Long> lastCompletionSeq = new ConcurrentHashMap<>();
    // 停服时主动 disconnect，别让阻塞中的等待请求拖住线程直到读超时。
    private final Set<HttpURLConnection> openConnections =
        Collections.synchronizedSet(new HashSet<HttpURLConnection>());
    // 已投递的完成/提问提醒：合并器会把已完成条目剪掉，stopAll 只能靠这份清单撤销通知。
    // 常驻上限由 ResidentAlertNotifications 控制：最多 5 条，新的顶掉最旧。
    private final ResidentAlertNotifications alertNotifications = new ResidentAlertNotifications();
    private volatile boolean running = false;
    private String apiBaseUrl = "";
    // 单节点兜底的长轮询整条地址（前端随 apiBaseUrl 成对下发）；空串时走老配置的兜底拼接。
    private String waitUrl = "";
    private String token = "";
    private boolean e2eeRequired = false;
    private String e2eeNodeId = "";
    private String e2eeClientId = "";
    private String e2eeTransportKey = "";
    private NotificationMode notificationMode = NotificationMode.NONE;
    // 节点表：[{id,url}]，url 是前端算好的整条 /api/replying-sessions 地址
    // （含节点路由、user= 账户参数、挂载前缀）——原生自己拼必然漏前缀。
    private String nodesJSON = "";
    // 用户当前正在看的会话（nodeId␟rootId␟sessionKey）；为空表示页面未上报 viewing。
    // 仅抑制该会话的系统通知，由可见页面提醒；切后台时 MainActivity 会清空。
    private String viewingKey = "";
    private static volatile boolean appVisible = false;
    private static volatile int visibilityGeneration = 0;

    static void setAppVisible(boolean visible) {
        if (appVisible == visible) return;
        appVisible = visible;
        visibilityGeneration++;
    }
    private static SSLSocketFactory localTrustAllSocketFactory;

    @Override
    public void onCreate() {
        super.onCreate();
        notificationManager = (NotificationManager) getSystemService(Context.NOTIFICATION_SERVICE);
        createChannels();
        loadConfig();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        String action = intent == null ? "" : intent.getAction();
        if (ACTION_CONFIGURE.equals(action)) {
            configure(intent);
            // 必须是 STICKY：切后台时最后送达的命令正是这一条（MainActivity.onStop →
            // 清 viewing，前端 visibilitychange → 300ms 后再 configure 一次）。返回
            // NOT_STICKY 等于在用户最需要它活着的时刻把「被杀后自动重启」关掉了 ——
            // 进程一死，后台提醒就永久沉默，直到手动打开 App。
            return START_STICKY;
        }
        if (ACTION_RESUME.equals(action)) {
            resumePolling();
            return START_STICKY;
        }
        if (ACTION_PAUSE.equals(action)) {
            pausePolling();
            return START_NOT_STICKY;
        }
        if (ACTION_STOP.equals(action)) {
            stopAll();
            return START_NOT_STICKY;
        }
        if (ACTION_WATCHDOG.equals(action)) {
            // Doze/待机里进程可能被清掉、前台服务也可能被系统停掉；这条唤醒只负责
            // 「把轮询再拉起来」。resumePolling 幂等，正常运行时时它什么也不改。
            // 记下时间戳：闹钟到底有没有响，是区分「ROM 冻进程」与「ROM 直接清掉并
            // 取消闹钟（force-stop 语义）」的唯一证据 —— 前者这里会持续更新，后者会停在
            // 某个时间点不再前进。
            getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
                .putString(PREF_LAST_WAKE, new SimpleDateFormat("MM-dd HH:mm:ss", Locale.US).format(new Date()))
                .apply();
            resumePolling();
            return START_STICKY;
        }
        // 系统粘性重启（进程被杀后重建）给的 intent 是 null，旧实现直接 START_NOT_STICKY
        // 返回 —— 服务起来了、前台通知在、循环一条没开，用户看到的就是「后台再也不提醒」。
        if (intent == null) {
            Log.i(TAG, "service restarted by system without intent, resuming polling");
            resumePolling();
            return START_STICKY;
        }
        return START_NOT_STICKY;
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    @Override
    public void onDestroy() {
        running = false;
        stopNodeLoops();
        super.onDestroy();
    }

    private void configure(Intent intent) {
        String nextApiBaseUrl = safe(intent.getStringExtra(EXTRA_API_BASE_URL)).replaceAll("/+$", "");
        if (isLocalShellOrigin(nextApiBaseUrl)) {
            Log.w(TAG, "ignore local shell apiBaseUrl=" + nextApiBaseUrl);
            nextApiBaseUrl = apiBaseUrl;
        }
        SharedPreferences.Editor editor = getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit();
        if (!nextApiBaseUrl.isEmpty()) {
            apiBaseUrl = nextApiBaseUrl;
            editor.putString(PREF_API_BASE_URL, apiBaseUrl);
        }
        if (intent.hasExtra(EXTRA_WAIT_URL)) {
            // 与 apiBaseUrl 成对下发：节点表为空时是完整兜底地址，有节点表时是空串。
            waitUrl = safe(intent.getStringExtra(EXTRA_WAIT_URL));
            editor.putString(PREF_WAIT_URL, waitUrl);
        }
        if (intent.hasExtra(EXTRA_TOKEN)) {
            token = safe(intent.getStringExtra(EXTRA_TOKEN));
            editor.putString(PREF_TOKEN, token);
        }
        if (intent.hasExtra(EXTRA_E2EE_REQUIRED)) {
            e2eeRequired = intent.getBooleanExtra(EXTRA_E2EE_REQUIRED, false);
            editor.putBoolean(PREF_E2EE_REQUIRED, e2eeRequired);
        }
        if (intent.hasExtra(EXTRA_E2EE_NODE_ID)) {
            e2eeNodeId = safe(intent.getStringExtra(EXTRA_E2EE_NODE_ID));
            editor.putString(PREF_E2EE_NODE_ID, e2eeNodeId);
        }
        if (intent.hasExtra(EXTRA_E2EE_CLIENT_ID)) {
            e2eeClientId = safe(intent.getStringExtra(EXTRA_E2EE_CLIENT_ID));
            editor.putString(PREF_E2EE_CLIENT_ID, e2eeClientId);
        }
        if (intent.hasExtra(EXTRA_NODES)) {
            nodesJSON = safe(intent.getStringExtra(EXTRA_NODES));
            editor.putString(PREF_NODES, nodesJSON);
        }
        if (intent.hasExtra(EXTRA_VIEWING)) {
            viewingKey = safe(intent.getStringExtra(EXTRA_VIEWING));
            editor.putString(PREF_VIEWING, viewingKey);
        }
        if (intent.hasExtra(EXTRA_E2EE_TRANSPORT_KEY)) {
            e2eeTransportKey = safe(intent.getStringExtra(EXTRA_E2EE_TRANSPORT_KEY));
            editor.putString(PREF_E2EE_TRANSPORT_KEY, e2eeTransportKey);
        }
        editor.apply();
        Log.i(TAG, "configured apiBaseUrl=" + apiBaseUrl + " e2eeRequired=" + e2eeRequired + " e2eeReady=" + hasE2EESession());
        if (!running) {
            // 服务被系统重建 / 上一次 configure 之后循环已经死了：配置齐了就必须把循环
            // 拉起来。早先这里只在 `running` 为真时比较节点签名 —— 于是「服务在、循环不在」
            // 这种半死状态永远自愈不了。
            resumePolling();
            return;
        }
        // 节点表/兜底地址变了才重启循环：viewing 会频繁下发，按它重启会把 ETag 和
        // 正在进行的等待全部打掉。
        ensureNodeLoops();
    }

    // 循环该在而不在时就把它拉起来；节点签名没变时什么都不做（保住 ETag 与在途等待）。
    private void ensureNodeLoops() {
        if (!running || apiBaseUrl.isEmpty()) {
            return;
        }
        if (nodeExecutor == null || nodeExecutor.isShutdown()
            || !nodesSignature().equals(activeNodesSignature)) {
            Log.i(TAG, "starting reply loops (executor missing or node targets changed)");
            startNodeLoops();
        }
    }

    /**
     * 用户是否已经配置过（= 至少在 app 里打开过一次）。开机广播与系统重启都靠它
     * 决定要不要拉起服务：没配过就拉起来只会得到一条指向空地址的前台通知。
     */
    static boolean isConfigured(Context context) {
        if (context == null) {
            return false;
        }
        SharedPreferences prefs = context.getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        return !safe(prefs.getString(PREF_API_BASE_URL, "")).isEmpty();
    }

    private void loadConfig() {
        SharedPreferences prefs = getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        apiBaseUrl = safe(prefs.getString(PREF_API_BASE_URL, ""));
        waitUrl = safe(prefs.getString(PREF_WAIT_URL, ""));
        token = safe(prefs.getString(PREF_TOKEN, ""));
        e2eeRequired = prefs.getBoolean(PREF_E2EE_REQUIRED, false);
        e2eeNodeId = safe(prefs.getString(PREF_E2EE_NODE_ID, ""));
        e2eeClientId = safe(prefs.getString(PREF_E2EE_CLIENT_ID, ""));
        e2eeTransportKey = safe(prefs.getString(PREF_E2EE_TRANSPORT_KEY, ""));
        nodesJSON = safe(prefs.getString(PREF_NODES, ""));
        viewingKey = safe(prefs.getString(PREF_VIEWING, ""));
    }

    private boolean isLocalShellOrigin(String value) {
        if (value == null || value.trim().isEmpty()) {
            return false;
        }
        try {
            URL url = new URL(value);
            String protocol = safe(url.getProtocol());
            String host = safe(url.getHost());
            return "http".equalsIgnoreCase(protocol) &&
                ("localhost".equalsIgnoreCase(host) || "127.0.0.1".equals(host) || "::1".equals(host));
        } catch (Exception ignored) {
            return false;
        }
    }

    private void resumePolling() {
        loadConfig();
        if (apiBaseUrl.isEmpty()) {
            Log.w(TAG, "skip resume: apiBaseUrl is empty");
            stopSelf();
            return;
        }
        Log.i(TAG, "resume polling apiBaseUrl=" + apiBaseUrl);
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
            .putString(PREF_STARTED_AT, new SimpleDateFormat("MM-dd HH:mm:ss", Locale.US).format(new Date()))
            .apply();
        running = true;
        startForegroundCompat(FOREGROUND_ID, buildIdleNotification());
        // 幂等：MainActivity 每次 onResume 都会调一次，重复调用不能把正在进行的
        // 长轮询打断（每条等待请求后面跟着一个 nginx 499）。
        if (nodeExecutor == null || nodeExecutor.isShutdown()) {
            startNodeLoops();
        } else {
            // 循环还在跑：不清掉正在进行的等待（那会多出一次 499），但要让处在
            // 退避里的循环立刻重试 —— 用户回到前台就是「网络大概好了」的最强信号。
            resumeSignal++;
        }
        scheduleWatchdog();
    }

    /**
     * 兜底唤醒间隔（也是「App 在后台时提醒最晚会迟到多久」）。
     *
     * <p>2026-11-19 的 nginx 实测：切后台 1–4 分钟后原生 /wait 与 WebView 轮询**同时**消失，
     * 8 小时里 110/63/158/54/22 分钟六段静默，每一段都以「用户打开 App」结束 —— 进程被
     * ROM 冻死/清掉，而 15 分钟一次的 {@code setAndAllowWhileIdle} 一次都没把它拉回来
     * （inexact 闹钟在国产 ROM 的省电模式里会被无限推迟）。改为精确闹钟，间隔按「用户能
     * 接受的最大迟到」定为 3 分钟。</p>
     *
     * <p>精确闹钟有两个 API，选 {@code setExactAndAllowWhileIdle} 而不是
     * {@code setAlarmClock}：后者会被系统当成「用户自己设的闹钟」，在状态栏常驻一个闹钟
     * 图标，用户明确不要。前者的代价只是 Doze 深度睡眠下被限频到约 9 分钟一次（不是无限
     * 推迟），而本 App 已申请「不受电池优化限制」，在豁免名单里 Doze 那条限频不生效。</p>
     */
    static final long WATCHDOG_INTERVAL_MS = 3 * 60_000L;
    private static final int WATCHDOG_REQUEST_CODE = 750100;
    private static final String PREF_LAST_WAKE = "last_wake";

    @Override
    public void onTaskRemoved(Intent rootIntent) {
        // 从最近任务里划掉不等于「别提醒了」（manifest 里 stopWithTask=false）。划卡之后
        // 进程仍可能被 ROM 顺手清掉，这里先把兜底闹钟提前到 10 秒后 —— 真被清掉时要马上
        // 回来，等满 3 分钟的巡检窗口用户就会发现「划一下提醒就没了」。
        if (running) {
            scheduleWatchdogAt(this, 10_000L);
        }
        super.onTaskRemoved(rootIntent);
    }

    private void scheduleWatchdog() {
        scheduleWatchdogAt(this, WATCHDOG_INTERVAL_MS);
    }

    /**
     * 用**广播**而不是 getService 递闹钟。Android 8+ 禁止后台进程 startService，
     * PendingIntent.getService 在「进程已经被杀」这个唯一需要它的场景下恰好起不来 ——
     * 兜底闹钟等于没有。广播接收器里可以申请前台服务，也可以自己把下一次闹钟排上。
     */
    static void scheduleWatchdogAt(Context context, long delayMillis) {
        if (context == null) {
            return;
        }
        AlarmManager alarms = (AlarmManager) context.getSystemService(Context.ALARM_SERVICE);
        if (alarms == null) {
            return;
        }
        try {
            PendingIntent pending = watchdogPendingIntent(context);
            long at = System.currentTimeMillis() + Math.max(0L, delayMillis);
            // 精确闹钟：AOSP 保证不延迟，Doze 下同样允许唤醒 —— 这是唯一能压住
            // 「inexact 闹钟被无限推迟」的手段。用 setExactAndAllowWhileIdle 而不是
            // setAlarmClock：后者会在状态栏常驻闹钟图标（系统把它当用户设的闹钟）。
            // Android 12+ 对 targetSdk>=31 要求 SCHEDULE_EXACT_ALARM 授权（或在省电
            // 豁免名单里）；没授权时两者都抛 SecurityException，而这条路径上一次失败
            // 就是「后台永远不再巡检」，所以必须先判定、再退回 inexact 兜底。
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S && !alarms.canScheduleExactAlarms()) {
                Log.w(TAG, "watchdog: exact alarm not permitted, falling back to inexact");
                alarms.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, at, pending);
                return;
            }
            alarms.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, at, pending);
        } catch (RuntimeException ex) {
            Log.w(TAG, "watchdog schedule failed", ex);
        }
    }

    static void cancelWatchdog(Context context) {
        AlarmManager alarms = (AlarmManager) context.getSystemService(Context.ALARM_SERVICE);
        if (alarms == null) {
            return;
        }
        alarms.cancel(watchdogPendingIntent(context));
    }

    private static PendingIntent watchdogPendingIntent(Context context) {
        Intent intent = new Intent(context, ReplyPollerWatchdogReceiver.class)
            .setAction(ACTION_WATCHDOG);
        return PendingIntent.getBroadcast(
            context,
            WATCHDOG_REQUEST_CODE,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE
        );
    }

    private void cancelWatchdog() {
        cancelWatchdog(this);
    }

    private void pausePolling() {
        Log.i(TAG, "pause polling");
        running = false;
        // 必须取消巡检：间隔缩到 3 分钟后，忘了这一句就等于「暂停」最多维持 3 分钟 ——
        // 下一次 watchdog 会把服务重新拉起来。stopAll 早已取消，这里补齐。
        cancelWatchdog();
        stopNodeLoops();
        stopForegroundCompat();
        stopSelf();
    }

    private void stopAll() {
        running = false;
        stopNodeLoops();
        List<ReplyStateMerger.Entry> tracked;
        Set<String> notified;
        synchronized (applyLock) {
            tracked = new ArrayList<>(merger.states().values());
            // 与 applyNodeSnapshot 的读改写同一把锁：不能读到在途应用写下的半套集合。
            notified = readAwaitingNotifiedLocked();
            merger = new ReplyStateMerger(NODE_FRESH_MS);
            getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit().remove(PREF_AWAITING_NOTIFIED).apply();
        }
        for (ReplyStateMerger.Entry entry : tracked) {
            notificationManager.cancel(notificationIdFor(entry));
        }
        synchronized (alertNotifications) {
            for (Integer id : alertNotifications.snapshot()) {
                notificationManager.cancel(id);
            }
            alertNotifications.clear();
        }
        for (String k : notified) {
            String[] parts = k.split("\u001f", 3);
            if (parts.length < 3) {
                continue;
            }
            notificationManager.cancel(notificationIdFor(parts[0], parts[1], parts[2]));
        }
        notificationManager.cancel(FOREGROUND_ID);
        notificationSignatures.clear();
        states.clear();
        nodeModes.clear();
        nodeResults.clear();
        nodeLastSuccessAt.clear();
        cancelWatchdog();
        stopForegroundCompat();
        stopSelf();
    }

    // ── 每节点一条循环：长轮询为主，404/405 或连续失败降级成 10s 普通轮询 ─────────

    private synchronized void startNodeLoops() {
        stopNodeLoopsLocked();
        final int generation = ++nodeGeneration;
        List<NodeTarget> targets = nodeTargets();
        activeNodesSignature = signatureOf(targets);
        if (targets.isEmpty()) {
            recordPollDebug(false, 0, "没有配置任何节点");
            return;
        }
        ScheduledExecutorService pool = Executors.newScheduledThreadPool(Math.max(2, targets.size()));
        nodeExecutor = pool;
        for (final NodeTarget target : targets) {
            try {
                pool.execute(new Runnable() {
                    @Override
                    public void run() {
                        runNodeLoop(target, generation);
                    }
                });
            } catch (RuntimeException ex) {
                Log.w(TAG, "failed to start reply loop node=" + diagnosticKey(target), ex);
            }
        }
        Log.i(TAG, "started " + targets.size() + " reply loop(s) generation=" + generation);
    }

    private synchronized void stopNodeLoops() {
        stopNodeLoopsLocked();
    }

    private void stopNodeLoopsLocked() {
        nodeGeneration++;
        ScheduledExecutorService pool = nodeExecutor;
        nodeExecutor = null;
        if (pool != null) {
            pool.shutdownNow();
        }
        // 阻塞在读上的等待请求不会因为 interrupt 立刻返回：主动断开，暂停/停止才能马上收工。
        disconnectOpenConnections();
    }

    private void disconnectOpenConnections() {
        List<HttpURLConnection> pending;
        synchronized (openConnections) {
            pending = new ArrayList<>(openConnections);
            openConnections.clear();
        }
        for (HttpURLConnection conn : pending) {
            try {
                conn.disconnect();
            } catch (Exception ignored) {
                // 这里的断开失败无所谓：读写线程最多再等到读超时自行退出。
            }
        }
    }

    private String nodesSignature() {
        return signatureOf(nodeTargets());
    }

    private static String signatureOf(List<NodeTarget> targets) {
        StringBuilder builder = new StringBuilder();
        for (NodeTarget target : targets) {
            builder.append(target.id).append('\u001f')
                .append(target.url).append('\u001f')
                .append(target.waitUrl).append('\u001f')
                .append(target.self).append('\n');
        }
        return builder.toString();
    }

    private void runNodeLoop(NodeTarget target, int generation) {
        String etag = "";
        int failures = 0;
        // retryWaitAt：> now 表示这一轮走普通轮询，到点再试长轮询。MAGIC 上限 = 该节点没有长轮询端点。
        long retryWaitAt = target.waitUrl.isEmpty() ? Long.MAX_VALUE : 0L;
        int signalSeen = resumeSignal;
        int visibilitySeen = visibilityGeneration;
        if (target.waitUrl.isEmpty()) {
            setNodeMode(target, "poll", "长轮询不可用");
        }
        while (running && nodeGeneration == generation) {
            if (visibilitySeen != visibilityGeneration) {
                visibilitySeen = visibilityGeneration;
                etag = "";
            }
            // 「回到前台」只把退避窗口清掉，正在等的那条长轮询不动 —— 打断它只会多一次 499。
            if (resumeSignal != signalSeen) {
                signalSeen = resumeSignal;
                if (retryWaitAt != Long.MAX_VALUE && System.currentTimeMillis() < retryWaitAt) {
                    retryWaitAt = 0L;
                }
            }
            if (System.currentTimeMillis() >= retryWaitAt) {
                try {
                    // 第一次不带 If-None-Match：服务端立刻回全量快照，用来播种。
                    WaitResult result = fetchWait(target, etag, completionCursor(target));
                    if (result.status == 404 || result.status == 405) {
                        // 旧服务端：这是「能力」问题而不是网络抖动，等待时间可以长；
                        // 但 10s 的普通轮询仍然照跑，所以提醒不会断。
                        failures = 0;
                        retryWaitAt = System.currentTimeMillis() + ReplyRetryPolicy.ENDPOINT_MISSING_MILLIS;
                        setNodeMode(target, "poll", "等待端点不可用（HTTP " + result.status + "）");
                        continue;
                    }
                    if (result.status == 503) {
                        // 在途等待数到顶：服务器忙，不是节点坏了。按 Retry-After 退避，
                        // 且不计入 3 次失败降级 —— 否则一次高峰就把节点误判离线并退回 10s 轮询 10 分钟。
                        failures = 0;
                        setNodeMode(target, "push", "服务端忙（503），退避 " + (result.retryAfterMillis / 1000L) + "s");
                        if (!sleepWhileRunning(result.retryAfterMillis, generation)) {
                            return;
                        }
                        continue;
                    }
                    if (result.status != 200 && result.status != 304) {
                        throw new IllegalStateException("HTTP " + result.status);
                    }
                    failures = 0;
                    if (!result.etag.isEmpty()) {
                        etag = result.etag;
                    }
                    if (result.status == 200) {
                        applyNodeSnapshot(target, result.snapshot, generation);
                        setNodeMode(target, "push", "等待返回 200");
                    } else {
                        // 304：快照没变，但要刷新节点新鲜度，否则空闲节点 90s 后会被判成掉线。
                        if (visibilitySeen != visibilityGeneration) {
                            // A background transition during the wait must fetch
                            // the current waiting state before deferring again.
                            continue;
                        }
                        refreshNodeFreshness(target, generation);
                        setNodeMode(target, "push", "等待返回 304");
                    }
                } catch (Exception ex) {
                    if (!isCurrentLoop(generation)) {
                        return;
                    }
                    failures++;
                    // 连续失败到阈值才算「判掉线」，单次失败交给 90s 新鲜度窗口。
                    failNode(target, ex, failures >= WAIT_FAILURES_BEFORE_FALLBACK);
                    setNodeMode(target, "push", "等待失败：" + summarize(ex));
                    // 长轮询失败一律走指数退避（15s→30s→60s 封顶），不再一停十分钟。
                    // 降到普通轮询也行，但 10s 一次的代价换不来多久的时间 —— 退避
                    // 用不着把「重试间隔」和「降级模式」绑在一起。
                    long delay = ReplyRetryPolicy.retryDelayMillis(failures);
                    setNodeMode(target, "push", "等待失败 " + failures + " 次，" + (delay / 1000L) + "s 后重试");
                    if (!sleepWhileRunning(delay, generation, resumeSignal)) {
                        return;
                    }
                }
                continue;
            }

            // 普通轮询（降级路径 / 没有长轮询端点的旧配置）。
            if (!sleepWhileRunning(POLL_FALLBACK_INTERVAL_MS, generation)) {
                return;
            }
            try {
                applyNodeSnapshot(target, fetchReplyingSessions(target), generation);
                failures = 0;
                setNodeMode(target, "poll", "轮询正常");
            } catch (Exception ex) {
                if (!isCurrentLoop(generation)) {
                    return;
                }
                failures++;
                // 轮询路径同样只在连续失败到阈值时才判掉线。
                failNode(target, ex, failures >= WAIT_FAILURES_BEFORE_FALLBACK);
                setNodeMode(target, "poll", "轮询失败：" + summarize(ex));
                if (!sleepWhileRunning(ERROR_BACKOFF_MS, generation)) {
                    return;
                }
            }
        }
        Log.i(TAG, "reply loop stopped node=" + diagnosticKey(target) + " generation=" + generation);
    }

    private boolean isCurrentLoop(int generation) {
        return running && nodeGeneration == generation;
    }

    private boolean sleepWhileRunning(long millis, int generation) {
        long deadline = System.currentTimeMillis() + millis;
        while (isCurrentLoop(generation)) {
            long remaining = deadline - System.currentTimeMillis();
            if (remaining <= 0) {
                return true;
            }
            try {
                Thread.sleep(Math.min(remaining, 1000L));
            } catch (InterruptedException ex) {
                Thread.currentThread().interrupt();
                return false;
            }
        }
        return false;
    }

    /**
     * 与 {@link #sleepWhileRunning(long, int)} 相同，但期间只要 {@code resumeSignal}
     * 变了就提前醒来返回 true —— 「回到前台」不该再等满退避窗口。
     */
    private boolean sleepWhileRunning(long millis, int generation, int signalAtEntry) {
        long deadline = System.currentTimeMillis() + millis;
        while (isCurrentLoop(generation)) {
            if (resumeSignal != signalAtEntry) {
                return true;
            }
            long remaining = deadline - System.currentTimeMillis();
            if (remaining <= 0) {
                return true;
            }
            try {
                Thread.sleep(Math.min(remaining, 1000L));
            } catch (InterruptedException ex) {
                Thread.currentThread().interrupt();
                return false;
            }
        }
        return false;
    }

    private static final class NodeTarget {
        final String id;
        final String url;
        final String waitUrl;
        final boolean self;
        NodeTarget(String id, String url, String waitUrl, boolean self) {
            this.id = id == null ? "" : id;
            this.url = url == null ? "" : url;
            this.waitUrl = waitUrl == null ? "" : waitUrl;
            this.self = self;
        }
    }

    private static final class WaitResult {
        final int status;
        final String etag;
        final ParsedSnapshot snapshot;
        // 503 时服务端会带 Retry-After；单位毫秒，其余状态为 0。
        final long retryAfterMillis;
        WaitResult(int status, String etag, ParsedSnapshot snapshot) {
            this(status, etag, snapshot, 0L);
        }
        WaitResult(int status, String etag, ParsedSnapshot snapshot, long retryAfterMillis) {
            this.status = status;
            this.etag = etag == null ? "" : etag;
            this.snapshot = snapshot == null ? new ParsedSnapshot() : snapshot;
            this.retryAfterMillis = retryAfterMillis > 0L ? retryAfterMillis : 0L;
        }
    }

    // 一次响应的全部内容：出现的会话 + 完成账本的游标与补发行。两者必须一起解析，
    // 因为「这一轮结束」既可能表现为会话从形状里消失，也可能只表现为账本多一行。
    private static final class ParsedSnapshot {
        final Map<String, ReplyStateMerger.Entry> entries = new LinkedHashMap<>();
        final List<ReplyCompletionFeed.Completion> completions = new ArrayList<>();
        String completedEpoch = "";
        long completedSeq = 0L;
        final List<ReplyCompletionFeed.ReadReceipt> completionReads = new ArrayList<>();
        String completedReadEpoch = "";
        long completedReadSeq = 0L;
        // 服务端带账本时才为真：老服务端没有完成补发能力，只能退回边沿检测。
        boolean hasFeed = false;
    }

    private static String resolveWaitUrl(String url, String explicit) {
        String wait = safe(explicit);
        if (!wait.isEmpty()) {
            return wait;
        }
        // 老配置/单节点兜底没带 waitUrl：只有确认 url 就是普通端点时才敢拼（带查询串时拼出来是错的）。
        if (safe(url).endsWith("/api/replying-sessions")) {
            return url + "/wait";
        }
        return "";
    }

    private static String withWaitTimeout(String urlString) {
        // waitUrl 可能已经带 user= 账户参数，第二个参数得用 &。
        if (urlString.matches(".*[?&]timeout=.*")) {
            return urlString;
        }
        return urlString + (urlString.contains("?") ? "&" : "?") + "timeout=" + WAIT_TIMEOUT_SECONDS;
    }

    // 带上「我消费到哪一条完成」。没播种过就别带：服务端不带游标时只回游标不回历史，
    // 这正是新装客户端不该被旧完成刷屏的那条契约。
    private static String withCompletedSince(String urlString, ReplyCompletionFeed.Cursor cursor) {
        if (cursor == null || !cursor.seeded()) {
            return urlString;
        }
        if (urlString.matches(".*[?&]completed_since=.*")) {
            return urlString;
        }
        return urlString + (urlString.contains("?") ? "&" : "?") + "completed_since=" + cursor.seq;
    }

    // 已读回执与完成补发共用同一次轮询。未播种时也带 0：新装/重装客户端要拉回
    // 最近 6 小时内的回执，把本地可能残留的旧提醒清掉。
    private static String withCompletedReadSince(String urlString, ReplyCompletionFeed.Cursor cursor) {
        long seq = cursor == null ? 0L : Math.max(0L, cursor.seq);
        if (urlString.matches(".*[?&]completed_read_since=.*")) {
            return urlString;
        }
        return urlString + (urlString.contains("?") ? "&" : "?") + "completed_read_since=" + seq;
    }

    private ReplyCompletionFeed.Cursor completionCursor(NodeTarget target) {
        String key = diagnosticKey(target);
        ReplyCompletionFeed.Cursor cached = completionCursors.get(key);
        if (cached != null) {
            return cached;
        }
        ReplyCompletionFeed.Cursor loaded = ReplyCompletionFeed.Cursor.decode(
            getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
                .getString(PREF_COMPLETION_CURSOR_PREFIX + key, ""));
        completionCursors.put(key, loaded);
        return loaded;
    }

    private void saveCompletionCursor(NodeTarget target, ReplyCompletionFeed.Cursor cursor) {
        if (cursor == null) {
            return;
        }
        String key = diagnosticKey(target);
        completionCursors.put(key, cursor);
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
            .putString(PREF_COMPLETION_CURSOR_PREFIX + key, cursor.encode()).apply();
    }

    private ReplyCompletionFeed.Cursor completionReadCursor(NodeTarget target) {
        String key = diagnosticKey(target);
        ReplyCompletionFeed.Cursor cached = completionReadCursors.get(key);
        if (cached != null) {
            return cached;
        }
        ReplyCompletionFeed.Cursor loaded = ReplyCompletionFeed.Cursor.decode(
            getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
                .getString(PREF_COMPLETION_READ_CURSOR_PREFIX + key, ""));
        completionReadCursors.put(key, loaded);
        return loaded;
    }

    private void saveCompletionReadCursor(NodeTarget target, ReplyCompletionFeed.Cursor cursor) {
        if (cursor == null) {
            return;
        }
        String key = diagnosticKey(target);
        completionReadCursors.put(key, cursor);
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
            .putString(PREF_COMPLETION_READ_CURSOR_PREFIX + key, cursor.encode()).apply();
    }

    // Retry-After 只按「秒数」解析（服务端发的就是 3）。HTTP-date 形态解析不了时回落默认，
    // 那种情况下退避 3s 也不会出错，只是没跟着服务端走。
    private static long parseRetryAfterMillis(String raw) {
        String value = safe(raw);
        if (value.isEmpty()) {
            return DEFAULT_RETRY_AFTER_MS;
        }
        try {
            long seconds = Long.parseLong(value);
            if (seconds <= 0L) {
                return DEFAULT_RETRY_AFTER_MS;
            }
            return Math.min(seconds, MAX_RETRY_AFTER_MS / 1000L) * 1000L;
        } catch (NumberFormatException ex) {
            return DEFAULT_RETRY_AFTER_MS;
        }
    }

    // 节点表由前端推送（每项是算好的完整 URL）。没推过时退回单节点 apiBaseUrl，
    // 兼容升级前的配置。
    private List<NodeTarget> nodeTargets() {
        List<NodeTarget> out = new ArrayList<>();
        try {
            JSONArray arr = new JSONArray(nodesJSON);
            for (int i = 0; i < arr.length(); i++) {
                JSONObject node = arr.optJSONObject(i);
                if (node == null) {
                    continue;
                }
                String url = safe(node.optString("url", ""));
                if (url.isEmpty()) {
                    continue;
                }
                out.add(new NodeTarget(
                    safe(node.optString("id", "")),
                    url,
                    resolveWaitUrl(url, node.optString("waitUrl", "")),
                    node.optBoolean("self", false)));
            }
        } catch (Exception ignored) {
            // nodesJSON 为空或格式不对：走下面的单节点兜底。
        }
        if (out.isEmpty() && !apiBaseUrl.isEmpty()) {
            String url = apiBaseUrl + "/api/replying-sessions";
            // 优先用前端下发的整条 waitUrl（带挂载前缀与 user= 账户参数）；
            // resolveWaitUrl 里的 +"/wait" 只是老配置/从未 configure 过时的最后兜底。
            out.add(new NodeTarget("", url, resolveWaitUrl(url, waitUrl), true));
        }
        return out;
    }

    static String compositeKey(String nodeId, String rootId, String sessionKey) {
        return safe(nodeId) + "\u001f" + safe(rootId) + "\u001f" + safe(sessionKey);
    }

    private static String diagnosticKey(NodeTarget target) {
        return target.id.isEmpty() ? "default" : target.id;
    }

    private void setNodeMode(NodeTarget target, String mode, String result) {
        String key = diagnosticKey(target);
        nodeModes.put(key, mode);
        nodeResults.put(key, result);
    }

    private int freshNodeCount() {
        long now = System.currentTimeMillis();
        int fresh = 0;
        for (Long lastSuccess : nodeLastSuccessAt.values()) {
            if (lastSuccess != null && now - lastSuccess <= NODE_FRESH_MS) {
                fresh++;
            }
        }
        return fresh;
    }

    private static String summarize(Exception ex) {
        if (ex == null) {
            return "";
        }
        String message = ex.getMessage();
        String type = ex.getClass().getSimpleName();
        return message == null || message.isEmpty() ? type : type + ": " + message;
    }

    // 抽出连接构造（token / E2EE / proof / 本地自签 TLS），等待与普通轮询共用。
    private HttpURLConnection openConnection(NodeTarget target, String urlString) throws Exception {
        URL url = new URL(urlString);
        HttpURLConnection conn = (HttpURLConnection) url.openConnection();
        if (conn instanceof HttpsURLConnection && MainActivity.isLocalNetworkHost(url.getHost())) {
            HttpsURLConnection https = (HttpsURLConnection) conn;
            https.setSSLSocketFactory(localTrustAllSocketFactory());
            https.setHostnameVerifier(new HostnameVerifier() {
                @Override
                public boolean verify(String hostname, SSLSession session) {
                    return MainActivity.isLocalNetworkHost(hostname);
                }
            });
        }
        conn.setRequestMethod("GET");
        conn.setConnectTimeout(5000);
        conn.setReadTimeout(8000);
        conn.setRequestProperty("Accept", "application/json");
        if (!token.isEmpty()) {
            conn.setRequestProperty("Authorization", "Bearer " + token);
        }
        if (e2eeRequired) {
            if (!hasE2EESession()) {
                conn.disconnect();
                throw new IllegalStateException("e2ee session missing");
            }
            conn.setRequestProperty(E2EE_HEADER, "1");
            conn.setRequestProperty(CLIENT_ID_HEADER, e2eeClientId);
            addRequestProofHeaders(conn, "GET", url);
        }
        openConnections.add(conn);
        return conn;
    }

    // 一次长轮询。返回 200（新快照）/304（未变）/404/405（端点不存在）；其他状态码抛异常走失败路径。
    private WaitResult fetchWait(NodeTarget target, String etag, ReplyCompletionFeed.Cursor cursor) throws Exception {
        HttpURLConnection conn = openConnection(target,
            withCompletedReadSince(
                withCompletedSince(withWaitTimeout(target.waitUrl), cursor),
                completionReadCursor(target)));
        try {
            // 服务端最多等 timeout，客户端晚 10s 才判超时，避免把正常的空等当成失败。
            conn.setReadTimeout(WAIT_READ_TIMEOUT_MS);
            if (etag != null && !etag.isEmpty()) {
                conn.setRequestProperty("If-None-Match", etag);
            }
            int status = conn.getResponseCode();
            String responseEtag = safe(conn.getHeaderField("ETag"));
            if (status == HttpURLConnection.HTTP_NOT_MODIFIED) {
                return new WaitResult(status, responseEtag, null);
            }
            if (status == HttpURLConnection.HTTP_NOT_FOUND || status == HttpURLConnection.HTTP_BAD_METHOD) {
                return new WaitResult(status, "", null);
            }
            if (status == HttpURLConnection.HTTP_UNAVAILABLE) {
                // 在途等待数到顶（spec §1）：这是「服务器忙」，不是节点坏了 ——
                // 交给调用方按 Retry-After 退避，且不计入连续失败。
                return new WaitResult(status, "", null, parseRetryAfterMillis(conn.getHeaderField("Retry-After")));
            }
            InputStream stream = status >= 200 && status < 300 ? conn.getInputStream() : conn.getErrorStream();
            String body = readAll(stream);
            boolean protectedResponse = "1".equals(safe(conn.getHeaderField(E2EE_HEADER)));
            if (status < 200 || status >= 300) {
                if (status == 401 && e2eeRequired) {
                    clearE2EESession();
                }
                throw new IllegalStateException("HTTP " + status + ": " + body);
            }
            if (protectedResponse) {
                body = decryptProtectedBody(body);
            }
            return new WaitResult(status, responseEtag, parseSnapshot(target, body));
        } finally {
            openConnections.remove(conn);
            conn.disconnect();
        }
    }

    private ParsedSnapshot fetchReplyingSessions(NodeTarget target) throws Exception {
        ReplyCompletionFeed.Cursor cursor = completionCursor(target);
        HttpURLConnection conn = openConnection(target,
            withCompletedReadSince(withCompletedSince(target.url, cursor), completionReadCursor(target)));
        try {
            int status = conn.getResponseCode();
            InputStream stream = status >= 200 && status < 300 ? conn.getInputStream() : conn.getErrorStream();
            String body = readAll(stream);
            boolean protectedResponse = "1".equals(safe(conn.getHeaderField(E2EE_HEADER)));
            if (status < 200 || status >= 300) {
                if (status == 401 && e2eeRequired) {
                    clearE2EESession();
                }
                throw new IllegalStateException("HTTP " + status + ": " + body);
            }
            if (protectedResponse) {
                body = decryptProtectedBody(body);
            }
            return parseSnapshot(target, body);
        } finally {
            openConnections.remove(conn);
            conn.disconnect();
        }
    }

    private ParsedSnapshot parseSnapshot(NodeTarget target, String body) throws Exception {
        JSONObject root = new JSONObject(body);
        ParsedSnapshot snapshot = new ParsedSnapshot();
        JSONArray sessions = root.optJSONArray("sessions");
        if (sessions != null) {
            for (int i = 0; i < sessions.length(); i++) {
                JSONObject item = sessions.optJSONObject(i);
                if (item == null) {
                    continue;
                }
                String sessionKey = safe(item.optString("sessionKey", ""));
                if (sessionKey.isEmpty()) {
                    continue;
                }
                String rootId = safe(item.optString("rootId", ""));
                // nodeId 必须与 applyNode(nodeId, ...) 收到的完全一致，否则这个节点的快照清不掉这些行。
                ReplyStateMerger.Entry entry = new ReplyStateMerger.Entry(target.id, rootId, sessionKey);
                entry.rootTitle = safe(item.optString("rootTitle", ""));
                entry.sessionTitle = safe(item.optString("sessionTitle", ""));
                entry.summary = safe(item.optString("summary", ""));
                entry.updatedAt = safe(item.optString("updatedAt", ""));
                entry.subSession = item.optBoolean("subSession", false);
                entry.taskSession = item.optBoolean("taskSession", false);
                entry.silent = item.optBoolean("silent", false);
                String st = safe(item.optString("status", ""));
                entry.replying = "replying".equalsIgnoreCase(st) || item.optBoolean("active", false);
                entry.awaiting = item.optBoolean("awaiting_answer", false) || item.optBoolean("awaitingAnswer", false);
                snapshot.entries.put(entry.key(), entry);
            }
        }
        snapshot.completedEpoch = safe(root.optString("completedEpoch", ""));
        snapshot.completedSeq = Math.max(0L, root.optLong("completedSeq", 0L));
        snapshot.hasFeed = !snapshot.completedEpoch.isEmpty();
        JSONArray completed = root.optJSONArray("completed");
        if (completed != null) {
            for (int i = 0; i < completed.length(); i++) {
                JSONObject item = completed.optJSONObject(i);
                if (item == null) {
                    continue;
                }
                snapshot.completions.add(new ReplyCompletionFeed.Completion(
                    Math.max(0L, item.optLong("seq", 0L)),
                    item.optString("rootId", ""),
                    item.optString("rootTitle", ""),
                    item.optString("sessionKey", ""),
                    item.optString("sessionTitle", ""),
                    item.optString("summary", ""),
                    item.optBoolean("subSession", false),
                    item.optBoolean("silent", false),
                    item.optBoolean("taskSession", false),
                    item.optString("kind", ""),
                    item.optBoolean("read", false)));
            }
        }
        snapshot.completedReadEpoch = safe(root.optString("completedReadEpoch", ""));
        snapshot.completedReadSeq = Math.max(0L, root.optLong("completedReadSeq", 0L));
        JSONArray completedRead = root.optJSONArray("completedRead");
        if (completedRead != null) {
            for (int i = 0; i < completedRead.length(); i++) {
                JSONObject item = completedRead.optJSONObject(i);
                if (item == null) {
                    continue;
                }
                snapshot.completionReads.add(new ReplyCompletionFeed.ReadReceipt(
                    item.optLong("seq", 0L),
                    item.optLong("completionSeq", 0L),
                    item.optString("rootId", ""),
                    item.optString("sessionKey", "")));
            }
        }
        return snapshot;
    }

    private boolean hasE2EESession() {
        return !e2eeClientId.isEmpty() && !e2eeTransportKey.isEmpty();
    }

    private void clearE2EESession() {
        e2eeClientId = "";
        e2eeTransportKey = "";
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
            .edit()
            .remove(PREF_E2EE_CLIENT_ID)
            .remove(PREF_E2EE_TRANSPORT_KEY)
            .apply();
    }

    private String decryptProtectedBody(String body) throws Exception {
        if (!hasE2EESession()) {
            throw new IllegalStateException("e2ee session missing");
        }
        JSONObject envelope = new JSONObject(body);
        byte[] key = Base64.decode(e2eeTransportKey, Base64.DEFAULT);
        byte[] nonce = Base64.decode(envelope.optString("nonce", ""), Base64.DEFAULT);
        byte[] ciphertext = Base64.decode(envelope.optString("ciphertext", ""), Base64.DEFAULT);
        Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(Cipher.DECRYPT_MODE, new SecretKeySpec(key, "AES"), new GCMParameterSpec(128, nonce));
        byte[] plaintext = cipher.doFinal(ciphertext);
        return new String(plaintext, StandardCharsets.UTF_8);
    }

    private void addRequestProofHeaders(HttpURLConnection conn, String method, URL url) throws Exception {
        String ts = utcTimestamp();
        String proofPath = requestProofPath(url);
        byte[] key = Base64.decode(e2eeTransportKey, Base64.DEFAULT);
        String proof = buildRequestProof(key, method, proofPath, ts, e2eeClientId);
        conn.setRequestProperty(TS_HEADER, ts);
        conn.setRequestProperty(PROOF_HEADER, proof);
    }

    private static String utcTimestamp() {
        SimpleDateFormat format = new SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss'Z'", Locale.US);
        format.setTimeZone(TimeZone.getTimeZone("UTC"));
        return format.format(new Date());
    }

    private static String requestProofPath(URL url) {
        String path = safe(url == null ? "" : url.getPath());
        if (path.isEmpty()) {
            path = "/";
        }
        path = path.replaceFirst("^/n/[^/]+", "");
        if (path.isEmpty()) {
            path = "/";
        }
        String query = url == null ? "" : safe(url.getQuery());
        return query.isEmpty() ? path : path + "?" + query;
    }

    private static String buildRequestProof(byte[] key, String method, String path, String ts, String clientId) throws Exception {
        String joined = "mindfs-request-proof\u001f" + method + "\u001f" + path + "\u001f" + ts + "\u001f" + clientId;
        MessageDigest digest = MessageDigest.getInstance("SHA-256");
        byte[] sum = digest.digest(joined.getBytes(StandardCharsets.UTF_8));
        Mac hmac = Mac.getInstance("HmacSHA256");
        hmac.init(new SecretKeySpec(key, "HmacSHA256"));
        return Base64.encodeToString(hmac.doFinal(sum), Base64.NO_WRAP);
    }

    private static synchronized SSLSocketFactory localTrustAllSocketFactory() throws Exception {
        if (localTrustAllSocketFactory != null) {
            return localTrustAllSocketFactory;
        }
        TrustManager[] trustManagers = new TrustManager[] {
            new X509TrustManager() {
                @Override
                public void checkClientTrusted(X509Certificate[] chain, String authType) {}

                @Override
                public void checkServerTrusted(X509Certificate[] chain, String authType) {}

                @Override
                public X509Certificate[] getAcceptedIssuers() {
                    return new X509Certificate[0];
                }
            },
        };
        SSLContext context = SSLContext.getInstance("TLS");
        context.init(null, trustManagers, new SecureRandom());
        localTrustAllSocketFactory = context.getSocketFactory();
        return localTrustAllSocketFactory;
    }

    // 只能在 applyLock 内调用：awaiting 集合是「读-改-写」，两个节点的循环并发应用时
    // 必须串行，否则后写的一方会覆盖另一方刚加进去的键（提醒被重复发、撤销路径丢失）。
    private Set<String> readAwaitingNotifiedLocked() {
        Set<String> stored = getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
            .getStringSet(PREF_AWAITING_NOTIFIED, new HashSet<String>());
        return new HashSet<>(stored);
    }

    // 把一个节点的权威快照应用到合并视图：DONE 判定、awaiting 提醒、常驻通知都在这里。
    // 网络请求在外层完成；applyLock 只保护「应用」这一段，绝不持锁做 I/O。
    // generation 必须匹配：旧循环在途的响应（最长 30s）不能把「已不在节点表里的节点」写回来。
    private void applyNodeSnapshot(NodeTarget target, ParsedSnapshot snapshot, int generation) {
        if (!isCurrentLoop(generation)) {
            return;
        }
        List<ReplyStateMerger.Entry> snapshotEntries = new ArrayList<>();
        if (snapshot != null) {
            snapshotEntries.addAll(snapshot.entries.values());
        }
        synchronized (applyLock) {
            if (!isCurrentLoop(generation)) {
                return;
            }
            // 读取-修改-写回都在锁内：两个节点同时应用时不能互相覆盖 awaiting 集合。
            Set<String> awaitingNotified = readAwaitingNotifiedLocked();
            long now = System.currentTimeMillis();
            ReplyStateMerger.Result result = merger.applyNode(target.id, snapshotEntries, now);
            nodeLastSuccessAt.put(diagnosticKey(target), now);

            // 1. 完成提醒。服务端带完成账本时以账本为准：边沿检测只在客户端恰好在线时
            //    有效，而账本能补发「进程被杀那段时间跑完的轮次」—— 那正是后台提醒丢失的
            //    主因。老服务端没有账本，只能退回边沿检测（在线时不漏、离线仍会丢）。
            if (snapshot == null || !snapshot.hasFeed) {
                for (ReplyStateMerger.Entry entry : result.newlyCompleted) {
                    if (entry.subSession || entry.silent || !ReplyCompletionFeed.isActionableFailure(entry.kind)) {
                        continue;
                    }
                    postAlert("done", entry);
                    vibrateReplyCompletion();
                }
            } else {
                applyCompletionFeedLocked(target, snapshot);
            }
            // 其他设备读过的提醒要在这一帧撤掉；与完成补发同一次轮询，不新增通道。
            if (snapshot != null) {
                applyCompletionReadsLocked(target, snapshot);
            }

            // 2. awaiting 生命周期：只看新鲜的合并视图（不可信节点的会话不提醒）。
            //    planner 的键是 nodeId␟rootId，复合后与 Entry.key() 一致。
            Map<String, ReplyStateMerger.Entry> all = merger.states();
            List<ReplyAlertPlanner.Snapshot> snaps = new ArrayList<>();
            for (String key : result.currentKeys) {
                ReplyStateMerger.Entry entry = all.get(key);
                if (entry == null || !target.id.equals(entry.nodeId)) {
                    continue;
                }
                ReplyAlertPlanner.Snapshot sn = new ReplyAlertPlanner.Snapshot();
                sn.rootId = safe(entry.nodeId) + "\u001f" + entry.rootId;
                sn.sessionKey = entry.sessionKey;
                sn.rootTitle = entry.rootTitle;
                sn.sessionTitle = entry.sessionTitle;
                sn.summary = entry.summary;
                sn.updatedAt = entry.updatedAt;
                sn.replying = entry.replying;
                sn.awaiting = entry.awaiting;
                snaps.add(sn);
            }
            ReplyAlertPlanner planner = new ReplyAlertPlanner();
            // Remote nodes do not always have a live WebSocket in the page.
            // Keep their native alert until foreground delivery is confirmed.
            ReplyAlertPlanner.Plan plan = planner.apply(
                snaps, awaitingNotified, ReplyAlertPlanner.canUseForegroundPage(appVisible, target.self), target.id);
            for (ReplyAlertPlanner.Alert alert : plan.post) {
                ReplyStateMerger.Entry entry = all.get(safe(alert.rootId) + "\u001f" + alert.sessionKey);
                if (entry != null) {
                    postAlert(alert.kind, entry);
                    vibrateReplyCompletion();
                }
            }
            for (String key : plan.cancel) {
                String[] parts = key.split("\u001f", 3);
                if (parts.length < 3) {
                    continue;
                }
                notificationManager.cancel(notificationIdFor(parts[0], parts[1], parts[2]));
            }
            getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
                .edit().putStringSet(PREF_AWAITING_NOTIFIED, plan.awaitingNotified).apply();

            // 3. 常驻前台服务通知：只说「有几个在跑」，不点名。
            updateForegroundNotification(result.live);
            recordPollDebug(true, all.size(), "");
        }
    }

    // 只能在 applyLock 内调用。把服务端账本里「本机还没消费的完成」变成提醒。
    // 游标按节点持久化：每个节点是独立进程、独立账本，epoch/seq 不能混用。
    private void applyCompletionFeedLocked(NodeTarget target, ParsedSnapshot snapshot) {
        // 先记下每个会话的最新完成 seq：已读回执若指向更旧的一次完成，
        // 就不能撤掉之后才贴出的新通知。
        for (ReplyCompletionFeed.Completion completion : snapshot.completions) {
            lastCompletionSeq.merge(completionKey(target.id, completion.rootId, completion.sessionKey),
                completion.seq, Math::max);
        }
        ReplyCompletionFeed.Cursor cursor = completionCursor(target);
        ReplyCompletionFeed.Decision decision = ReplyCompletionFeed.decide(
            cursor, snapshot.completedEpoch, snapshot.completedSeq, snapshot.completions);
        if (decision.seeded || decision.reset) {
            // 首次播种 / 服务端重启过：只推进游标，不补发（旧账本已经没了，补不出来）。
            saveCompletionCursor(target, decision.next);
            return;
        }
        for (ReplyCompletionFeed.Completion completion : decision.alerts) {
            ReplyStateMerger.Entry entry = new ReplyStateMerger.Entry(
                target.id, completion.rootId, completion.sessionKey);
            entry.rootTitle = completion.rootTitle;
            entry.sessionTitle = completion.sessionTitle;
            entry.summary = completion.summary;
            entry.replying = false;
            entry.subSession = completion.subSession;
            entry.taskSession = completion.taskSession;
            entry.kind = completion.kind;
            entry.silent = completion.silent;
            postAlert("done", entry);
            vibrateReplyCompletion();
        }
        if (!decision.next.sameAs(cursor)) {
            saveCompletionCursor(target, decision.next);
        }
    }

    // 已读回执：设备 A 上读过提醒后，服务端把回执放进同一次轮询响应；
    // 这里据此撤掉本机通知，不额外增加任何轮询或推送通道。
    private void applyCompletionReadsLocked(NodeTarget target, ParsedSnapshot snapshot) {
        ReplyCompletionFeed.Cursor current = completionReadCursor(target);
        ReplyCompletionFeed.ReadDecision decision = ReplyCompletionFeed.decideReads(
            current, snapshot.completedReadEpoch, snapshot.completedReadSeq, snapshot.completionReads);
        for (ReplyCompletionFeed.ReadReceipt receipt : decision.dismissals) {
            Long last = lastCompletionSeq.get(completionKey(target.id, receipt.rootId, receipt.sessionKey));
            if (last != null && receipt.completionSeq < last) {
                continue;
            }
            int id = notificationIdFor(target.id, receipt.rootId, receipt.sessionKey);
            notificationManager.cancel(id);
            alertNotifications.remove(id);
            notificationSignatures.remove(id);
        }
        if (!decision.next.sameAs(current)) {
            saveCompletionReadCursor(target, decision.next);
        }
    }

    private static String completionKey(String nodeId, String rootId, String sessionKey) {
        return safe(nodeId) + "\u001f" + safe(rootId) + "\u001f" + safe(sessionKey);
    }

    // 304：快照内容没变，但这也是「节点还活着」的证据 —— 原样回填一次，刷新新鲜度。
    // 与 applyNodeSnapshot 一样，旧 generation 的响应直接丢弃（节点已不在配置里）。
    private void refreshNodeFreshness(NodeTarget target, int generation) {
        if (!isCurrentLoop(generation)) {
            return;
        }
        synchronized (applyLock) {
            if (!isCurrentLoop(generation)) {
                return;
            }
            List<ReplyStateMerger.Entry> current = new ArrayList<>();
            for (ReplyStateMerger.Entry entry : merger.states().values()) {
                if (target.id.equals(entry.nodeId)) {
                    current.add(entry);
                }
            }
            long now = System.currentTimeMillis();
            ReplyStateMerger.Result result = merger.applyNode(target.id, current, now);
            nodeLastSuccessAt.put(diagnosticKey(target), now);
            updateForegroundNotification(result.live);
            recordPollDebug(true, merger.states().size(), "");
        }
    }

    // 节点失败：保留它的条目（离线不等于任务结束），但从 live 里摘掉并刷新常驻通知，
    // 否则节点掉线后常驻通知会永远显示「有会话正在回复」。
    // 只有「连续失败到判掉线」（declaredDown）才立刻 markNodeFailed 把新鲜度摘掉；
    // 单次超时/代理掐断属于暂时性失败，保留 lastSuccessAt，让 90s 新鲜度窗口决定何时
    // 不再可信 —— 否则一次读超时就会让常驻通知在「有会话正在回复」和空闲之间闪。
    private void failNode(NodeTarget target, Exception ex, boolean declaredDown) {
        Log.w(TAG, "reply wait failed node=" + diagnosticKey(target), ex);
        synchronized (applyLock) {
            if (!running) {
                return;
            }
            if (declaredDown) {
                merger.markNodeFailed(target.id);
                nodeLastSuccessAt.remove(diagnosticKey(target));
            }
            // applyNode 会按各节点自己的 lastSuccessAt 重算全局 live；伪节点没有条目，
            // 所以 DONE 判定不会命中任何会话。
            ReplyStateMerger.Result result = merger.applyNode(
                FRESHNESS_REFRESH_NODE_ID,
                Collections.<ReplyStateMerger.Entry>emptyList(),
                System.currentTimeMillis());
            updateForegroundNotification(result.live);
            recordPollDebug(freshNodeCount() > 0, merger.states().size(),
                "节点 " + diagnosticKey(target) + " 失败：" + summarize(ex));
        }
    }


    // 轮询是后台黑盒：把「最近一次成功/失败、拿到几个会话、打的哪个地址」落到 prefs，
    // 供关于弹窗里的诊断行读出来。没有它，用户只看到「没有提醒」，没法判断是
    // 服务没跑、地址打错、账号不对还是接口 401。
    private void recordPollDebug(boolean ok, int sessionCount, String error) {
        JSONObject o = new JSONObject();
        try {
            o.put("at", new SimpleDateFormat("MM-dd HH:mm:ss", Locale.US).format(new Date()));
            o.put("ok", ok);
            o.put("running", running);
            o.put("sessions", sessionCount);
            o.put("apiBaseUrl", apiBaseUrl);
            o.put("nodes", nodeTargets().size());
            // 每个节点走的是长轮询（push）还是降级的普通轮询（poll），以及最近一次结果。
            JSONObject modes = new JSONObject();
            for (Map.Entry<String, String> item : nodeModes.entrySet()) {
                modes.put(item.getKey(), item.getValue());
            }
            o.put("modes", modes);
            JSONObject results = new JSONObject();
            for (Map.Entry<String, String> item : nodeResults.entrySet()) {
                results.put(item.getKey(), item.getValue());
            }
            o.put("results", results);
            o.put("freshNodes", freshNodeCount());
            o.put("error", error == null ? "" : error);
        } catch (Exception ignored) {
            // JSONObject.put 只在键为 null 时抛，这里不可能发生；真出错就保留上一条记录。
        }
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit().putString(PREF_DEBUG, o.toString()).apply();
    }

    // 前端上报的地址才是准的（Vite 的 BASE_URL 带 /mindfs 这类挂载前缀）；
    // 原生侧从 WebView 的 URL 只能推出 origin。已经配过就别再覆盖。
    static boolean hasConfiguredBase(Context context) {
        String stored = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(PREF_API_BASE_URL, "");
        return stored != null && !stored.trim().isEmpty();
    }

    // 「有没有发出去」「是不是被正在看抑制了」必须能事后核对，否则只能靠猜。
    private void recordAlert(String kind, ReplyState state, boolean suppressed) {
        recordAlert(kind, state.sessionTitle, suppressed);
    }

    private void recordAlert(String kind, ReplyStateMerger.Entry state, boolean suppressed) {
        recordAlert(kind, state.sessionTitle, suppressed);
    }

    private void recordAlert(String kind, String sessionTitle, boolean suppressed) {
        String line = (suppressed ? "已抑制（正在看）" : "已发送")
            + " " + kind + " · " + sessionTitle
            + " · " + new SimpleDateFormat("MM-dd HH:mm:ss", Locale.US).format(new Date());
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
            .putString(PREF_LAST_ALERT, line)
            .apply();
    }

    static String readPollDebug(Context context) {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE).getString(PREF_DEBUG, "");
    }

    // 通知到底是被系统挡了还是投出去了：总开关、渠道等级、通知栏里有没有这一条、勿扰模式。
    // 用户那边「已发送但什么都没有」全靠这几项区分。
    static String describeNotificationState(Context context) {
        NotificationManager nm = (NotificationManager) context.getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm == null) {
            return "通知服务不可用";
        }
        StringBuilder sb = new StringBuilder();
        sb.append("通知总开关=").append(nm.areNotificationsEnabled() ? "开" : "关");
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationChannel channel = nm.getNotificationChannel(ALERT_CHANNEL_ID);
            if (channel == null) {
                sb.append(" · 渠道=缺失");
            } else {
                sb.append(" · 渠道=").append(channel.getImportance() == NotificationManager.IMPORTANCE_NONE
                    ? "关闭" : "等级" + channel.getImportance());
            }
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            android.service.notification.StatusBarNotification[] active = nm.getActiveNotifications();
            boolean mine = false;
            for (android.service.notification.StatusBarNotification statusBar : active) {
                if (statusBar != null && statusBar.getId() == 799999) {
                    mine = true;
                }
            }
            sb.append(" · 通知栏=").append(active.length).append(" 条").append(mine ? "（含测试提醒）" : "（不含测试提醒）");
        }
        sb.append(" · 勿扰=").append(interruptionLabel(nm.getCurrentInterruptionFilter()));
        SharedPreferences prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
        String startedAt = prefs.getString(PREF_STARTED_AT, "");
        String lastAlert = prefs.getString(PREF_LAST_ALERT, "");
        String lastWake = prefs.getString(PREF_LAST_WAKE, "");
        sb.append(" · 轮询始于=").append(startedAt.isEmpty() ? "未启动" : startedAt);
        // 巡检间隔与「最近唤醒」放在一起：数值一直不前进 = 系统在清后台并取消了闹钟，
        // 这时唯一的出路是厂商白名单（自启动 / 后台无限制 / 锁定后台），不是再改代码。
        sb.append(" · 巡检=每").append(WATCHDOG_INTERVAL_MS / 60_000L).append("分钟");
        sb.append(" · 最近唤醒=").append(lastWake.isEmpty() ? "无" : lastWake);
        // 精确闹钟授权（或省电豁免）决定巡检是 setExactAndAllowWhileIdle 还是 inexact 兜底：
        // 没有它，巡检可能被 ROM 推迟到「根本没有」。
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            AlarmManager alarms = (AlarmManager) context.getSystemService(Context.ALARM_SERVICE);
            boolean exact = alarms != null && alarms.canScheduleExactAlarms();
            sb.append(" · 精确闹钟=").append(exact ? "已授权" : "未授权（巡检可能被推迟）");
        }
        sb.append(" · 模式=").append(pollModeSummary(prefs.getString(PREF_DEBUG, "")));
        sb.append(" · 最近提醒=").append(lastAlert.isEmpty() ? "无" : lastAlert);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M) {
            android.os.PowerManager pm =
                (android.os.PowerManager) context.getSystemService(Context.POWER_SERVICE);
            boolean exempt = pm != null && pm.isIgnoringBatteryOptimizations(context.getPackageName());
            // 这一条决定「后台能不能长期活着」：没进白名单时，Doze / 厂商清理会让
            // 前台服务之外的进程被反复清掉，现象就是「时间一长完全没有新提示」。
            sb.append(" · 电池优化=").append(exempt ? "已豁免" : "受限（建议在设置里允许后台运行）");
        }
        return sb.toString();
    }

    // 诊断串里的「模式=push 3 / poll 1」：数最近一次落库的每节点模式。
    private static String pollModeSummary(String debugJSON) {
        int push = 0;
        int poll = 0;
        try {
            JSONObject debug = new JSONObject(safe(debugJSON));
            JSONObject modes = debug.optJSONObject("modes");
            if (modes != null) {
                Iterator<String> keys = modes.keys();
                while (keys.hasNext()) {
                    String mode = safe(modes.optString(keys.next(), ""));
                    if ("push".equals(mode)) {
                        push++;
                    } else if ("poll".equals(mode)) {
                        poll++;
                    }
                }
            }
        } catch (Exception ignored) {
            // 没有调试记录或格式不对：按 0 显示，不影响其他诊断项。
        }
        return "push " + push + " / poll " + poll;
    }

    private static String interruptionLabel(int filter) {
        switch (filter) {
            case NotificationManager.INTERRUPTION_FILTER_ALL: return "关";
            case NotificationManager.INTERRUPTION_FILTER_PRIORITY: return "仅优先";
            case NotificationManager.INTERRUPTION_FILTER_NONE: return "全静音";
            case NotificationManager.INTERRUPTION_FILTER_ALARMS: return "仅闹钟";
            default: return "未知";
        }
    }

    // 返回空串 = 已投递；非空 = 需要展示给用户的原因（权限、渠道被关、投递异常）。
    public static String postTestAlert(Context context) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU
            && ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS)
                != PackageManager.PERMISSION_GRANTED) {
            return "通知权限未授予：请在系统设置里允许本应用发送通知";
        }
        ensureChannels(context);
        NotificationManager nm = (NotificationManager) context.getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm == null) {
            return "系统通知服务不可用";
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationChannel channel = nm.getNotificationChannel(ALERT_CHANNEL_ID);
            if (channel == null) {
                return "提醒渠道创建失败，请重启应用后重试";
            }
            if (channel.getImportance() == NotificationManager.IMPORTANCE_NONE) {
                return "「任务提醒」渠道被关闭，请在系统设置里重新打开";
            }
        }
        String error = showTestNotification(context, 799999, "测试提醒", "通知链路正常。");
        if (!error.isEmpty()) {
            return error;
        }
        // 前台发通知时，很多 ROM（MIUI 等）会吞掉横幅，通知只在通知栏里躺着 ——
        // 那不代表后台也收不到。10 秒后再发一条，用户这时已切到后台，
        // 正好用来验证真正的提醒场景。
        final Context appContext = context.getApplicationContext();
        new android.os.Handler(android.os.Looper.getMainLooper()).postDelayed(() -> {
            ensureChannels(appContext);
            showTestNotification(appContext, 799998, "后台提醒测试", "这条是在你切到后台之后发出的。");
        }, 10000);
        return "";
    }

    private static String showTestNotification(Context context, int id, String title, String text) {
        NotificationManager nm = (NotificationManager) context.getSystemService(Context.NOTIFICATION_SERVICE);
        if (nm == null) {
            return "系统通知服务不可用";
        }
        // autoCancel 只在通知带 contentIntent 时才生效：没有 PendingIntent 的点击
        // 不会触发任何事务，系统也就没有机会把它撤掉（点完一直挂在通知栏）。
        Intent launch = context.getPackageManager().getLaunchIntentForPackage(context.getPackageName());
        Notification.Builder b = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
            ? new Notification.Builder(context, ALERT_CHANNEL_ID)
            : new Notification.Builder(context);
        if (launch != null) {
            launch.setFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP | Intent.FLAG_ACTIVITY_CLEAR_TOP);
            b.setContentIntent(PendingIntent.getActivity(
                context, id, launch,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE));
        }
        b.setSmallIcon(R.drawable.ic_stat_mindfs_notification)
         .setContentTitle(title)
         .setContentText(text)
         .setAutoCancel(true)
         .setCategory(Notification.CATEGORY_STATUS);
        try {
            nm.notify(id, b.build());
        } catch (Exception ex) {
            return "通知投递失败：" + ex.getMessage();
        }
        return "";
    }

    private List<Integer> seedAlertNotificationsFromSystem() {
        Map<Integer, Long> postedAt = new HashMap<>();
        for (StatusBarNotification notification : notificationManager.getActiveNotifications()) {
            int id = notification.getId();
            if (id >= NOTIFICATION_BASE_ID && id < NOTIFICATION_BASE_ID + ALERT_ID_SPAN) {
                postedAt.put(id, notification.getPostTime());
            }
        }
        List<Integer> ids = new ArrayList<>(postedAt.keySet());
        ids.sort(Comparator.<Integer>comparingLong(postedAt::get).thenComparingInt(Integer::intValue));
        return alertNotifications.reseed(ids);
    }

    private void postAlert(String kind, ReplyStateMerger.Entry state) {
        String stateKey = state.key();
        recordAlert(kind, state, viewingKey.equals(stateKey) && !viewingKey.isEmpty());
        // 正在看这条会话就不打扰（JS 只在 App 可见时上报 viewing）。
        if (!viewingKey.isEmpty() && viewingKey.equals(stateKey)) {
            return;
        }
        String title = buildReplyTitle(state, alertStatusLabel(kind, state));
        String text = state.summary;
        Intent launchIntent = getPackageManager().getLaunchIntentForPackage(getPackageName());
        if (launchIntent == null) launchIntent = new Intent(this, MainActivity.class);
        launchIntent.setFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP | Intent.FLAG_ACTIVITY_CLEAR_TOP);
        launchIntent.putExtra("nodeId", state.nodeId);
        launchIntent.putExtra("rootId", state.rootId);
        launchIntent.putExtra("sessionKey", state.sessionKey);
        int id = notificationIdFor(state);
        synchronized (alertNotifications) {
            if (alertNotifications.isEmpty()) {
                // 服务进程重启后内存集合是空的，但系统通知还在：先把它们按发布时间排好，
                // 否则第 6 条新提醒只会顶掉本进程刚发的，旧的 5 条仍挂在通知栏。
                for (Integer evicted : seedAlertNotificationsFromSystem()) {
                    notificationManager.cancel(evicted);
                }
            }
            for (Integer evicted : alertNotifications.add(id)) {
                notificationManager.cancel(evicted);
            }
        }
        PendingIntent pi = PendingIntent.getActivity(this, id, launchIntent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
        Notification.Builder b = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
                ? new Notification.Builder(this, ALERT_CHANNEL_ID)
                : new Notification.Builder(this);
        b.setSmallIcon(R.drawable.ic_stat_mindfs_notification)
         .setContentTitle(title)
         .setContentText(text)
         .setContentIntent(pi)
         .setAutoCancel(true)
         .setOngoing(false)
         .setShowWhen(true)
         .setVisibility(Notification.VISIBILITY_PUBLIC)
         .setCategory(Notification.CATEGORY_STATUS)
         .setStyle(new Notification.BigTextStyle().bigText(text));
        if (!TextUtils.isEmpty(text)) b.setTicker(text);
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) {
            b.setSound(replyAlertSoundUri(this));
        }
        if ("done".equals(kind) && Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            // 完成提示 6 小时后自动从通知栏消失（等待回答类提醒不设，仍需用户处理）。
            b.setTimeoutAfter(COMPLETION_ALERT_TTL_MS);
        }
        notificationManager.notify(id, b.build());
    }

    private void updateForegroundNotification(List<ReplyStateMerger.Entry> live) {
        // 「N 个会话回复中」只统计用户正盯着的那层会话。子代理的续轮已被服务端补标
        // subSession，这里也必须排除，否则父任务还在跑时通知栏会凭空多出一串子会话。
        List<ReplyStateMerger.Entry> visible = new ArrayList<>();
        if (live != null) {
            for (ReplyStateMerger.Entry entry : live) {
                if (!entry.subSession) visible.add(entry);
            }
        }
        if (visible.isEmpty()) {
            // 极简静默
            try { startForegroundCompat(FOREGROUND_ID, buildIdleNotification()); }
            catch (RuntimeException ex) { notificationManager.notify(FOREGROUND_ID, buildIdleNotification()); }
            return;
        }
        // 常驻通知只报状态，不带项目/会话名：它整天挂在通知栏，名字属于隐私噪音。
        String text = visible.size() == 1 ? "有会话正在回复" : visible.size() + " 个会话回复中";
        // 恰好一个 live 会话才直达；零个或多个不替用户选（target 为 null 时只拉起 App）。
        ReplyStateMerger.Entry target = visible.size() == 1 ? visible.get(0) : null;
        Notification n = buildIdleNotification(text, target);
        try { startForegroundCompat(FOREGROUND_ID, n); }
        catch (RuntimeException ex) { notificationManager.notify(FOREGROUND_ID, n); }
    }

    private Notification buildIdleNotification() { return buildIdleNotification("后台同步", null); }

    // 常驻通知始终可点。恰好一个 live 会话时带上该会话的 extras，点一下直达；
    // 零个或多个时不替用户选，只把 App 拉起来。extras 只在 target 非空时写，
    // PendingIntent 每次都用 UPDATE_CURRENT 重发，计数变化后不会残留上一轮的目标。
    private Notification buildIdleNotification(String text, ReplyStateMerger.Entry target) {
        Intent launchIntent = getPackageManager().getLaunchIntentForPackage(getPackageName());
        if (launchIntent == null) launchIntent = new Intent(this, MainActivity.class);
        launchIntent.setFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP | Intent.FLAG_ACTIVITY_CLEAR_TOP);
        if (target != null) {
            launchIntent.putExtra("nodeId", target.nodeId);
            launchIntent.putExtra("rootId", target.rootId);
            launchIntent.putExtra("sessionKey", target.sessionKey);
        }
        PendingIntent contentIntent = PendingIntent.getActivity(
                this,
                FOREGROUND_ID,
                launchIntent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
        Notification.Builder b = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
                ? new Notification.Builder(this, SERVICE_CHANNEL_ID)
                : new Notification.Builder(this);
        b.setSmallIcon(R.drawable.ic_stat_mindfs_notification)
         .setContentTitle(text == null || text.isEmpty() ? "后台同步" : text)
         .setContentText("")
         .setContentIntent(contentIntent)
         .setOngoing(true)
         .setOnlyAlertOnce(true)
         .setShowWhen(false)
         .setVisibility(Notification.VISIBILITY_SECRET)
         .setCategory(Notification.CATEGORY_SERVICE);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            b.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE);
        }
        return b.build();
    }

    private void showReplyNotifications(List<ReplyState> states) {
        if (states == null || states.isEmpty()) {
            return;
        }
        sortMostRecentFirst(states);
        if (states.size() == 1) {
            showSingleReplyNotification(states.get(0));
            return;
        }
        boolean hasReplying = hasReplyingState(states);
        if (notificationMode != NotificationMode.GROUP) {
            notificationManager.cancel(FOREGROUND_ID);
            notificationSignatures.remove(FOREGROUND_ID);
        }
        notificationMode = NotificationMode.GROUP;
        Notification summary = buildReplyGroupSummaryNotification(states);
        boolean foregroundStarted = false;
        if (!hasReplying) {
            notifyIfChanged(FOREGROUND_ID, summary, buildGroupSummarySignature(states));
        } else {
            try {
                startForegroundIfChanged(FOREGROUND_ID, summary, buildGroupSummarySignature(states));
                foregroundStarted = true;
            } catch (RuntimeException ex) {
                Log.w(TAG, "start foreground failed, posting notification only", ex);
                notifyIfChanged(FOREGROUND_ID, summary, buildGroupSummarySignature(states));
            }
        }
        for (ReplyState state : states) {
            notifyIfChanged(state.notificationId, buildReplyChildNotification(state), buildStateSignature(state, true));
        }
        if (!foregroundStarted && hasReplying) {
            notifyIfChanged(FOREGROUND_ID, summary, buildGroupSummarySignature(states));
        }
    }

    private void showSingleReplyNotification(ReplyState state) {
        if (notificationMode != NotificationMode.SINGLE) {
            for (ReplyState item : states.values()) {
                notificationManager.cancel(item.notificationId);
                notificationSignatures.remove(item.notificationId);
            }
        }
        notificationMode = NotificationMode.SINGLE;
        boolean replying = state.status == ReplyStatus.REPLYING;
        Notification notification = buildReplyNotification(state);
        String signature = buildStateSignature(state, false);
        if (!replying) {
            notifyIfChanged(FOREGROUND_ID, notification, signature);
            return;
        }
        try {
            startForegroundIfChanged(FOREGROUND_ID, notification, signature);
        } catch (RuntimeException ex) {
            Log.w(TAG, "start foreground failed, posting notification only", ex);
            notifyIfChanged(FOREGROUND_ID, notification, signature);
        }
    }

    private void notifyIfChanged(int notificationId, Notification notification, String signature) {
        if (signature.equals(notificationSignatures.get(notificationId))) {
            return;
        }
        notificationManager.notify(notificationId, notification);
        notificationSignatures.put(notificationId, signature);
    }

    private void startForegroundIfChanged(int notificationId, Notification notification, String signature) {
        if (signature.equals(notificationSignatures.get(notificationId))) {
            return;
        }
        startForegroundCompat(notificationId, notification);
        notificationSignatures.put(notificationId, signature);
    }

    private String buildGroupSummarySignature(List<ReplyState> states) {
        StringBuilder builder = new StringBuilder(hasReplyingState(states) ? "group:replying" : "group:done");
        builder.append(':').append(states.size());
        for (ReplyState state : states) {
            builder.append('|').append(buildStateSignature(state, true));
        }
        return builder.toString();
    }

    private String buildStateSignature(ReplyState state, boolean grouped) {
        return (grouped ? "child" : "single") +
            ":" + state.sessionKey +
            ":" + state.rootId +
            ":" + state.rootTitle +
            ":" + state.sessionTitle +
            ":" + state.summary +
            ":" + state.status.name();
    }

    private List<ReplyState> visibleStates() {
        List<ReplyState> items = new ArrayList<>();
        for (ReplyState state : states.values()) {
            if (state.status == ReplyStatus.REPLYING || state.status == ReplyStatus.COMPLETED) {
                items.add(state);
            }
        }
        return items;
    }

    private void sortMostRecentFirst(List<ReplyState> items) {
        Collections.sort(items, new Comparator<ReplyState>() {
            @Override
            public int compare(ReplyState left, ReplyState right) {
                return right.updatedAt.compareTo(left.updatedAt);
            }
        });
    }

    private boolean hasReplyingState(List<ReplyState> states) {
        for (ReplyState state : states) {
            if (state.status == ReplyStatus.REPLYING) {
                return true;
            }
        }
        return false;
    }

    private Notification buildReplyGroupSummaryNotification(List<ReplyState> states) {
        ReplyState target = states.get(0);
        Intent launchIntent = getPackageManager().getLaunchIntentForPackage(getPackageName());
        if (launchIntent == null) {
            launchIntent = new Intent(this, MainActivity.class);
        }
        launchIntent.setFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP | Intent.FLAG_ACTIVITY_CLEAR_TOP);
        launchIntent.putExtra("rootId", target.rootId);
        launchIntent.putExtra("sessionKey", target.sessionKey);

        PendingIntent contentIntent = PendingIntent.getActivity(
            this,
            FOREGROUND_ID,
            launchIntent,
            PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE
        );

        boolean hasReplying = hasReplyingState(states);
        String status = hasReplying ? "回复中" : "回复完成";
        String title = "后台同步";
        // 回复中的汇总常驻通知不点名；回复完成的那次保留明细。
        String text = hasReplying
            ? (states.size() == 1 ? "有会话正在回复" : states.size() + " 个会话回复中")
            : buildAggregateLine(target);
        Notification.Builder builder = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
            ? new Notification.Builder(this, hasReplying ? VISIBLE_PROGRESS_CHANNEL_ID : ALERT_CHANNEL_ID)
            : new Notification.Builder(this);
        builder
            .setSmallIcon(R.drawable.ic_stat_mindfs_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setContentIntent(contentIntent)
            .setOngoing(hasReplying)
            .setOnlyAlertOnce(hasReplying)
            .setShowWhen(false)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setCategory(hasReplying ? Notification.CATEGORY_SERVICE : Notification.CATEGORY_STATUS)
            .setGroup(REPLY_GROUP_KEY)
            .setGroupSummary(true)
            .setGroupAlertBehavior(Notification.GROUP_ALERT_SUMMARY)
            .setStyle(new Notification.InboxStyle().setSummaryText(status));
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O && !hasReplying) {
            builder.setSound(replyAlertSoundUri(this));
        }
        if (hasReplying) {
            builder.setStyle(new Notification.BigTextStyle().bigText(text));
        } else {
            Notification.InboxStyle style = new Notification.InboxStyle();
            for (ReplyState state : states) {
                style.addLine(buildAggregateLine(state));
            }
            style.setSummaryText(status);
            builder.setStyle(style);
        }
        if (!TextUtils.isEmpty(text)) {
            builder.setTicker(text);
        }
        return builder.build();
    }

    private String buildAggregateText(List<ReplyState> states) {
        StringBuilder builder = new StringBuilder();
        for (int i = 0; i < states.size(); i++) {
            if (i > 0) {
                builder.append('\n');
            }
            builder.append(buildAggregateLine(states.get(i)));
        }
        return builder.toString();
    }

    private String buildAggregateLine(ReplyState state) {
        String title = buildReplyTitle(state, state.status == ReplyStatus.COMPLETED ? "完成" : "回复中");
        if (state.summary.isEmpty()) {
            return title;
        }
        return title + ": " + state.summary;
    }

    private Notification buildReplyPlaceholderNotification() {
        Notification.Builder builder = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
            ? new Notification.Builder(this, VISIBLE_PROGRESS_CHANNEL_ID)
            : new Notification.Builder(this);
        builder
            .setSmallIcon(R.drawable.ic_stat_mindfs_notification)
            .setContentTitle("后台同步")
            .setContentText("正在检查后台回复")
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setShowWhen(false)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setCategory(Notification.CATEGORY_SERVICE);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            builder.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE);
        }
        return builder.build();
    }

    private Notification buildReplyNotification(ReplyState state) {
        boolean replying = state.status == ReplyStatus.REPLYING;
        Intent launchIntent = getPackageManager().getLaunchIntentForPackage(getPackageName());
        if (launchIntent == null) {
            launchIntent = new Intent(this, MainActivity.class);
        }
        launchIntent.setFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP | Intent.FLAG_ACTIVITY_CLEAR_TOP);
        launchIntent.putExtra("rootId", state.rootId);
        launchIntent.putExtra("sessionKey", state.sessionKey);

        PendingIntent contentIntent = PendingIntent.getActivity(
            this,
            state.notificationId,
            launchIntent,
            PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE
        );

        // 回复中 = 常驻（会被抬成前台服务通知）：只写状态，不写项目/会话名。
        // 完成那次是一次性提醒，保留名称便于辨认。
        String title = replying ? "回复中" : buildReplyTitle(state, "完成");
        String text = replying ? "有会话正在回复" : state.summary;
        Notification.Builder builder = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
            ? new Notification.Builder(this, replying ? VISIBLE_PROGRESS_CHANNEL_ID : ALERT_CHANNEL_ID)
            : new Notification.Builder(this);
        builder
            .setSmallIcon(R.drawable.ic_stat_mindfs_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setContentIntent(contentIntent)
            .setOngoing(replying)
            .setOnlyAlertOnce(replying)
            .setShowWhen(false)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setCategory(replying ? Notification.CATEGORY_SERVICE : Notification.CATEGORY_STATUS)
            .setStyle(new Notification.BigTextStyle().bigText(text));
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O && !replying) {
            builder.setSound(replyAlertSoundUri(this));
        }
        if (!TextUtils.isEmpty(text)) {
            builder.setTicker(text);
        }
        return builder.build();
    }

    private Notification buildReplyChildNotification(ReplyState state) {
        boolean replying = state.status == ReplyStatus.REPLYING;
        Intent launchIntent = getPackageManager().getLaunchIntentForPackage(getPackageName());
        if (launchIntent == null) {
            launchIntent = new Intent(this, MainActivity.class);
        }
        launchIntent.setFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP | Intent.FLAG_ACTIVITY_CLEAR_TOP);
        launchIntent.putExtra("rootId", state.rootId);
        launchIntent.putExtra("sessionKey", state.sessionKey);

        PendingIntent contentIntent = PendingIntent.getActivity(
            this,
            state.notificationId,
            launchIntent,
            PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE
        );

        String title = buildReplyTitle(state, replying ? "回复中" : "完成");
        String text = state.summary;
        Notification.Builder builder = Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
            ? new Notification.Builder(this, replying ? VISIBLE_PROGRESS_CHANNEL_ID : ALERT_CHANNEL_ID)
            : new Notification.Builder(this);
        builder
            .setSmallIcon(R.drawable.ic_stat_mindfs_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setContentIntent(contentIntent)
            .setOngoing(replying)
            .setOnlyAlertOnce(replying)
            .setShowWhen(false)
            .setVisibility(Notification.VISIBILITY_PUBLIC)
            .setCategory(replying ? Notification.CATEGORY_SERVICE : Notification.CATEGORY_STATUS)
            .setGroup(REPLY_GROUP_KEY)
            .setGroupSummary(false)
            .setGroupAlertBehavior(Notification.GROUP_ALERT_SUMMARY)
            .setStyle(new Notification.BigTextStyle().bigText(text));
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O && !replying) {
            builder.setSound(replyAlertSoundUri(this));
        }
        if (!TextUtils.isEmpty(text)) {
            builder.setTicker(text);
        }
        return builder.build();
    }

    // 提醒标题不再带项目名 / MindFS 前缀：那只是重复的标识，还会把「mindfs」字样带进文案。
    private String alertStatusLabel(String alertKind, ReplyStateMerger.Entry state) {
        return AlertLabels.statusLabel(alertKind, state.taskSession, state.kind);
    }

    private String buildReplyTitle(ReplyState state, String status) {
        return buildReplyItemTitle(state, status);
    }

    private String buildReplyTitle(ReplyStateMerger.Entry state, String status) {
        String title = state.sessionTitle.isEmpty() ? "会话" : state.sessionTitle;
        return title + " · " + status;
    }

    private String buildReplyItemTitle(ReplyState state, String status) {
        String title = state.sessionTitle.isEmpty() ? "会话" : state.sessionTitle;
        return title + " · " + status;
    }

    private void createChannels() {
        ensureChannels(this);
    }

    // 渠道必须在能发通知的每个入口都建好：只在 Service.onCreate 建的话，
    // 服务没跑过时（新装/刚更新、还没切过后台）测试提醒与提醒本身都会投进不存在的渠道，
    // 系统直接静默丢弃，表现为「权限开了但什么都收不到」。
    static void ensureChannels(Context context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) {
            return;
        }
        NotificationManager notificationManager =
            (NotificationManager) context.getSystemService(Context.NOTIFICATION_SERVICE);
        if (notificationManager == null) {
            return;
        }
        NotificationChannel service = new NotificationChannel(
            SERVICE_CHANNEL_ID,
            "后台同步",
            NotificationManager.IMPORTANCE_MIN
        );
        service.setDescription("后台回复检查");
        service.setSound(null, null);
        service.enableVibration(false);
        service.setShowBadge(false);
        service.setLockscreenVisibility(Notification.VISIBILITY_SECRET);
        notificationManager.createNotificationChannel(service);

        NotificationChannel alert = new NotificationChannel(
            ALERT_CHANNEL_ID,
            "任务提醒",
            NotificationManager.IMPORTANCE_HIGH
        );
        alert.setDescription("任务完成 / 需要回答提醒");
        alert.enableVibration(true);
        alert.setVibrationPattern(ALERT_VIBRATION_PATTERN);
        alert.setSound(
            replyAlertSoundUri(context),
            new AudioAttributes.Builder()
                .setUsage(AudioAttributes.USAGE_NOTIFICATION)
                .setContentType(AudioAttributes.CONTENT_TYPE_SONIFICATION)
                .build()
        );
        alert.setLockscreenVisibility(Notification.VISIBILITY_PUBLIC);
        notificationManager.createNotificationChannel(alert);
    }

    private static Uri replyAlertSoundUri(Context context) {
        return Uri.parse("android.resource://" + context.getPackageName() + "/" + R.raw.mindfs_reply_alert);
    }

    private void startForegroundCompat(int notificationId, Notification notification) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            // Android 14+ 只认 manifest 声明的类型；specialUse 没有 dataSync 的 6 小时限制。
            startForeground(notificationId, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            // Q–13 没有 specialUse 语义，沿用 dataSync（manifest 里两种类型都声明了）。
            startForeground(notificationId, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC);
        } else {
            startForeground(notificationId, notification);
        }
    }

    private void stopForegroundCompat() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
            stopForeground(Service.STOP_FOREGROUND_REMOVE);
        } else {
            stopForeground(true);
        }
    }

    private void stopForegroundDetachCompat() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
            stopForeground(Service.STOP_FOREGROUND_DETACH);
        } else {
            stopForeground(false);
        }
    }

    private void vibrateReplyCompletion() {
        Vibrator vibrator = getReplyVibrator();
        if (vibrator == null || !vibrator.hasVibrator()) {
            return;
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            vibrator.vibrate(VibrationEffect.createWaveform(ALERT_VIBRATION_PATTERN, -1));
        } else {
            vibrator.vibrate(ALERT_VIBRATION_PATTERN, -1);
        }
    }

    private Vibrator getReplyVibrator() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
            VibratorManager manager = (VibratorManager) getSystemService(Context.VIBRATOR_MANAGER_SERVICE);
            if (manager != null) {
                return manager.getDefaultVibrator();
            }
        }
        return (Vibrator) getSystemService(Context.VIBRATOR_SERVICE);
    }

    private static String readAll(InputStream stream) throws Exception {
        if (stream == null) {
            return "";
        }
        StringBuilder builder = new StringBuilder();
        try (BufferedReader reader = new BufferedReader(new InputStreamReader(stream, StandardCharsets.UTF_8))) {
            String line;
            while ((line = reader.readLine()) != null) {
                builder.append(line);
            }
        }
        return builder.toString();
    }

    static String safe(String value) {
        return value == null ? "" : value.trim();
    }

    // 每会话一条通知：id 必须把节点也算进去，否则两台机器上同名 root/session 会互相覆盖。
    static int notificationIdFor(String nodeId, String rootId, String sessionKey) {
        return NOTIFICATION_BASE_ID + Math.abs(compositeKey(nodeId, rootId, sessionKey).hashCode() % ALERT_ID_SPAN);
    }

    private static int notificationIdFor(ReplyStateMerger.Entry entry) {
        return notificationIdFor(entry.nodeId, entry.rootId, entry.sessionKey);
    }

    private enum ReplyStatus {
        REPLYING,
        COMPLETED
    }

    private enum NotificationMode {
        NONE,
        SINGLE,
        GROUP
    }

    private static final class ReplyState {
        final String key;        // nodeId␟rootId␟sessionKey，跨节点的唯一身份
        final String nodeId;
        final String sessionKey;
        final int notificationId;
        String rootId = "";
        String rootTitle = "";
        String sessionTitle = "";
        String summary = "";
        String updatedAt = "";
        boolean replying = true;
        boolean awaiting = false;
        ReplyStatus status = ReplyStatus.REPLYING;

        ReplyState(String key, String nodeId, String rootId, String sessionKey) {
            this.key = key;
            this.nodeId = nodeId == null ? "" : nodeId;
            this.rootId = rootId == null ? "" : rootId;
            this.sessionKey = sessionKey == null ? "" : sessionKey;
            this.notificationId = notificationIdFor(this.nodeId, this.rootId, this.sessionKey);
        }
    }
}
