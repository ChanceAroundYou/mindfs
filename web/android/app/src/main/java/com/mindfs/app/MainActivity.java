package com.mindfs.app;

import android.Manifest;
import android.app.DownloadManager;
import android.content.ActivityNotFoundException;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.drawable.ColorDrawable;
import android.net.Uri;
import android.net.http.SslError;
import android.os.Build;
import android.os.Bundle;
import android.util.Log;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.CookieManager;
import android.webkit.JavascriptInterface;
import android.webkit.SslErrorHandler;
import android.webkit.WebSettings;
import android.webkit.WebView;
import androidx.core.app.ActivityCompat;
import androidx.core.content.ContextCompat;
import androidx.core.view.ViewCompat;
import androidx.core.view.WindowCompat;
import androidx.core.view.WindowInsetsCompat;
import androidx.core.view.WindowInsetsControllerCompat;
import androidx.core.graphics.Insets;
import com.getcapacitor.Bridge;
import com.getcapacitor.BridgeActivity;
import com.getcapacitor.BridgeWebViewClient;
import org.json.JSONArray;
import org.json.JSONObject;

public class MainActivity extends BridgeActivity {
    private volatile String pendingOpenSessionJSON = "";
    private static final String TAG = "MindFS";
    private static final int POST_NOTIFICATIONS_REQUEST_CODE = 19031;
    private boolean notificationPermissionRequested = false;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        registerPlugin(NativeDownloadPlugin.class);
        registerPlugin(NativeCacheControlPlugin.class);
        registerPlugin(LauncherNodeSyncPlugin.class);
        registerPlugin(ReplyPollerPlugin.class);
        super.onCreate(savedInstanceState);
        getBridge().setWebViewClient(new MindFSWebViewClient(getBridge()));
        WebView.setWebContentsDebuggingEnabled(BuildConfig.DEBUG);
        CookieManager.getInstance().setAcceptCookie(true);
        getBridge().getWebView().getSettings().setMixedContentMode(
            WebSettings.MIXED_CONTENT_COMPATIBILITY_MODE
        );
        getBridge().getWebView().addJavascriptInterface(
            new NativeDownloadBridge(),
            "MindFSNativeDownload"
        );
        getBridge().getWebView().addJavascriptInterface(
            new ExternalBrowserBridge(),
            "MindFSExternalBrowser"
        );
        getBridge().getWebView().addJavascriptInterface(
            new ReplyPollerBridge(),
            "MindFSReplyPoller"
        );
        getBridge().getWebView().addJavascriptInterface(
            new AppInfoBridge(),
            "MindFSAppInfo"
        );
        getBridge().getWebView().addJavascriptInterface(
            new ThemeBackgroundBridge(),
            "MindFSThemeBackground"
        );
        clearPendingWebViewCacheIfNeeded();
        requestPostNotificationsIfNeeded();
        WindowCompat.setDecorFitsSystemWindows(getWindow(), false);
        applySystemBarStyle();
        installEdgeToEdgeInsetsOverride();
        fixWebViewMargin();
        dispatchReplySessionIntent(getIntent());
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        dispatchReplySessionIntent(intent);
    }

    @Override
    public void onResume() {
        super.onResume();
        requestPostNotificationsIfNeeded();
        // 前台由页面呈现提醒，服务继续轮询并保留待处理状态。
        ensureReplyPollerRunning();
        applySystemBarStyle();
        installEdgeToEdgeInsetsOverride();
        fixWebViewMargin();
    }

    @Override
    public void onPause() {
        CookieManager.getInstance().flush();
        super.onPause();
    }

    @Override
    public void onStart() {
        super.onStart();
        ReplyPollerService.setAppVisible(true);
    }

    @Override
    public void onStop() {
        ReplyPollerService.setAppVisible(false);
        // 不可见就不算「正在看」：清掉 viewing，这样切后台期间那条会话完成也会提醒。
        clearReplyViewing();
        resumeReplyPollerFromCurrentPage();
        super.onStop();
    }

    private void clearReplyViewing() {
        Intent intent = new Intent(this, ReplyPollerService.class);
        intent.setAction(ReplyPollerService.ACTION_CONFIGURE);
        intent.putExtra(ReplyPollerService.EXTRA_VIEWING, "");
        startReplyPollerService(intent);
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        applySystemBarStyle();
        notifyThemeChanged();
    }

    private void applySystemBarStyle() {
        getWindow().setStatusBarColor(Color.TRANSPARENT);
        getWindow().setNavigationBarColor(Color.TRANSPARENT);
        if (android.os.Build.VERSION.SDK_INT >= android.os.Build.VERSION_CODES.Q) {
            getWindow().setStatusBarContrastEnforced(false);
            getWindow().setNavigationBarContrastEnforced(false);
        }
        boolean darkMode =
            (getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK)
                == Configuration.UI_MODE_NIGHT_YES;
        WindowInsetsControllerCompat controller =
            WindowCompat.getInsetsController(getWindow(), getWindow().getDecorView());
        if (controller != null) {
            controller.setAppearanceLightStatusBars(!darkMode);
            controller.setAppearanceLightNavigationBars(false);
        }
    }

    private void fixWebViewMargin() {
        View webView = getBridge().getWebView();
        if (webView == null) {
            return;
        }

        View parent = (View) webView.getParent();
        if (parent != null) {
            parent.setPadding(0, 0, 0, 0);
        }

        ViewGroup.MarginLayoutParams params = (ViewGroup.MarginLayoutParams) webView.getLayoutParams();
        if (params != null) {
            params.topMargin = 0;
            params.bottomMargin = 0;
            params.leftMargin = 0;
            params.rightMargin = 0;
            webView.setLayoutParams(params);
        }

        webView.post(() -> {
            ViewCompat.requestApplyInsets(webView);
        });
    }

    private void installEdgeToEdgeInsetsOverride() {
        View webView = getBridge().getWebView();
        if (webView == null) {
            return;
        }

        View parent = (View) webView.getParent();
        if (parent == null) {
            return;
        }

        ViewCompat.setOnApplyWindowInsetsListener(parent, (view, insets) -> {
            Insets systemInsets = insets.getInsets(
                WindowInsetsCompat.Type.systemBars() | WindowInsetsCompat.Type.displayCutout()
            );
            Insets imeInsets = insets.getInsets(WindowInsetsCompat.Type.ime());
            int imeBottom = insets.isVisible(WindowInsetsCompat.Type.ime()) ? imeInsets.bottom : 0;
            view.setPadding(0, 0, 0, 0);
            webView.setPadding(0, 0, 0, 0);
            injectSafeAreaInsets(systemInsets.top, systemInsets.bottom, imeBottom);
            return new WindowInsetsCompat.Builder(insets)
                .setInsets(WindowInsetsCompat.Type.systemBars() | WindowInsetsCompat.Type.displayCutout(), androidx.core.graphics.Insets.NONE)
                .build();
        });

        parent.post(() -> ViewCompat.requestApplyInsets(parent));
    }

    private void injectSafeAreaInsets(int topPx, int bottomPx, int imeBottomPx) {
        View webView = getBridge().getWebView();
        if (webView == null) {
            return;
        }

        float density = getResources().getDisplayMetrics().density;
        float topDp = topPx / density;
        float bottomDp = bottomPx / density;
        float imeBottomDp = imeBottomPx / density;
        String script = String.format(
            java.util.Locale.US,
            "(function(){if(!document||!document.documentElement||!document.documentElement.style){return;}document.documentElement.style.setProperty('--mindfs-safe-area-top','%.2fpx');document.documentElement.style.setProperty('--mindfs-safe-area-bottom','%.2fpx');document.documentElement.style.setProperty('--mindfs-ime-bottom','%.2fpx');window.dispatchEvent(new CustomEvent('mindfs:safe-area-updated'));})();",
            topDp,
            bottomDp,
            imeBottomDp
        );
        ((WebView) webView).evaluateJavascript(script, null);
    }

    private void notifyThemeChanged() {
        View webView = getBridge().getWebView();
        if (webView == null) {
            return;
        }
        ((WebView) webView).evaluateJavascript(
            "(function(){if(!window){return;}window.dispatchEvent(new CustomEvent('mindfs:native-theme-changed'));})();",
            null
        );
    }

    private void dispatchReplySessionIntent(Intent intent) {
        if (intent == null) {
            return;
        }
        String nodeId = intent.getStringExtra("nodeId");
        String rootId = intent.getStringExtra("rootId");
        String sessionKey = intent.getStringExtra("sessionKey");
        if (rootId == null || rootId.trim().isEmpty() || sessionKey == null || sessionKey.trim().isEmpty()) {
            return;
        }
        String safeNodeId = nodeId == null ? "" : nodeId.trim();
        intent.removeExtra("nodeId");
        intent.removeExtra("rootId");
        intent.removeExtra("sessionKey");
        try {
            org.json.JSONObject o = new org.json.JSONObject();
            o.put("nodeId", safeNodeId);
            o.put("rootId", rootId.trim());
            o.put("sessionKey", sessionKey.trim());
            pendingOpenSessionJSON = o.toString();
        } catch (Exception ignored) {}
        View webView = getBridge() == null ? null : getBridge().getWebView();
        if (!(webView instanceof WebView)) {
            return;
        }
        String script = String.format(
            java.util.Locale.US,
            "(function(){var detail={nodeId:%s,rootId:%s,sessionKey:%s};window.dispatchEvent(new CustomEvent('mindfs:open-reply-session',{detail:detail}));})();",
            JSONObject.quote(safeNodeId),
            JSONObject.quote(rootId.trim()),
            JSONObject.quote(sessionKey.trim())
        );
        webView.postDelayed(() -> ((WebView) webView).evaluateJavascript(script, null), 250);
    }

    private void clearPendingWebViewCacheIfNeeded() {
        if (!NativeCacheControlPlugin.shouldClearWebViewCacheOnNextLaunch(this)) {
            return;
        }
        try {
            View webView = getBridge().getWebView();
            if (webView instanceof WebView) {
                ((WebView) webView).clearCache(true);
            }
        } finally {
            NativeCacheControlPlugin.consumeClearWebViewCacheOnNextLaunch(this);
        }
    }

    private void clearCompletedReplyNotifications() {
        Intent intent = new Intent(this, ReplyPollerService.class);
        intent.setAction(ReplyPollerService.ACTION_CLEAR_COMPLETED);
        startService(intent);
    }

    private void ensureReplyPollerRunning() {
        Intent resume = new Intent(this, ReplyPollerService.class);
        resume.setAction(ReplyPollerService.ACTION_RESUME);
        startReplyPollerService(resume);
    }

    /**
     * 拉前台服务。Android 12+ 在「后台启动前台服务」上会抛
     * ForegroundServiceStartNotAllowedException，Android 8+ 在应用已完全进后台时
     * startService 会抛 IllegalStateException。这两个异常都发生在 onStop 这条
     * 「刚切后台」的路径上，一旦抛出去就是进程级崩溃 —— 连带把常驻轮询一起带走，
     * 表现正是「切后台之后再没有任何提醒」。所以统一吞掉并记日志：能起来最好，
     * 起不来由兜底闹钟/开机广播/下次打开 App 再补。
     */
    private void startReplyPollerService(Intent intent) {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                ContextCompat.startForegroundService(this, intent);
            } else {
                startService(intent);
            }
        } catch (RuntimeException ex) {
            Log.w(TAG, "start reply poller failed action=" + intent.getAction(), ex);
        }
    }

    private void pauseReplyPoller() {
        Intent intent = new Intent(this, ReplyPollerService.class);
        intent.setAction(ReplyPollerService.ACTION_PAUSE);
        startService(intent);
    }

    private void resumeReplyPollerFromCurrentPage() {
        // 只有「从没配过」时才用原生推出来的 origin 兜底。前端通过 MindFSReplyPoller.configure
        // 上报的是带挂载前缀的完整地址（appURL("/") = Vite BASE_URL，例如 …/mindfs），
        // 而这里只能从 WebView 的 URL 拿 origin —— 过去每次切后台都用它覆盖，
        // 把 /mindfs 前缀抹掉，轮询打到 https://host/api/replying-sessions → 404，
        // 于是完成提醒永远不出现。
        if (!ReplyPollerService.hasConfiguredBase(this)) {
            String apiBaseUrl = currentHTTPOrigin();
            if (apiBaseUrl.isEmpty()) {
                Log.w(TAG, "skip reply poller resume: unable to derive API base URL");
                return;
            }
            Intent configure = new Intent(this, ReplyPollerService.class);
            configure.setAction(ReplyPollerService.ACTION_CONFIGURE);
            configure.putExtra(ReplyPollerService.EXTRA_API_BASE_URL, apiBaseUrl);
            startReplyPollerService(configure);
        }

        Intent resume = new Intent(this, ReplyPollerService.class);
        resume.setAction(ReplyPollerService.ACTION_RESUME);
        startReplyPollerService(resume);
    }

    private String currentHTTPOrigin() {
        View view = getBridge() == null ? null : getBridge().getWebView();
        if (!(view instanceof WebView)) {
            return "";
        }
        String rawURL = ((WebView) view).getUrl();
        if (rawURL == null || rawURL.trim().isEmpty()) {
            return "";
        }
        Uri uri = Uri.parse(rawURL.trim());
        String scheme = uri.getScheme();
        String authority = uri.getEncodedAuthority();
        if (
            authority == null ||
            authority.isEmpty() ||
            (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme))
        ) {
            return launcherNodeOrigin();
        }
        String host = uri.getHost();
        if ("localhost".equalsIgnoreCase(host) || "127.0.0.1".equals(host)) {
            return "";
        }
        return scheme.toLowerCase(java.util.Locale.US) + "://" + authority + relayPrefix(uri);
    }

    private String launcherNodeOrigin() {
        String raw = getSharedPreferences("mindfs_launcher_node_sync", Context.MODE_PRIVATE)
            .getString("launcher_nodes", "");
        if (raw == null || raw.trim().isEmpty()) {
            return "";
        }
        try {
            JSONArray nodes = new JSONArray(raw);
            String first = "";
            for (int i = 0; i < nodes.length(); i += 1) {
                JSONObject node = nodes.optJSONObject(i);
                if (node == null) {
                    continue;
                }
                String origin = apiBaseFromURL(node.optString("url", ""));
                if (origin.isEmpty()) {
                    continue;
                }
                if (first.isEmpty()) {
                    first = origin;
                }
                if (origin.startsWith("http://")) {
                    return origin;
                }
            }
            return first;
        } catch (Exception ex) {
            Log.w(TAG, "failed to parse launcher nodes for reply poller", ex);
            return "";
        }
    }

    private String apiBaseFromURL(String rawURL) {
        if (rawURL == null || rawURL.trim().isEmpty()) {
            return "";
        }
        Uri uri = Uri.parse(rawURL.trim());
        String scheme = uri.getScheme();
        String authority = uri.getEncodedAuthority();
        if (
            authority == null ||
            authority.isEmpty() ||
            (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme))
        ) {
            return "";
        }
        return scheme.toLowerCase(java.util.Locale.US) + "://" + authority + relayPrefix(uri);
    }

    private String relayPrefix(Uri uri) {
        String path = uri.getEncodedPath();
        if (path == null || path.isEmpty()) {
            return "";
        }
        String[] parts = path.split("/");
        if (parts.length >= 3 && "n".equals(parts[1]) && !parts[2].isEmpty()) {
            return "/n/" + parts[2];
        }
        return "";
    }

    static boolean isLocalNetworkHost(String host) {
        if (host == null) {
            return false;
        }
        String normalized = host.trim().toLowerCase(java.util.Locale.US);
        if (normalized.startsWith("[") && normalized.endsWith("]")) {
            normalized = normalized.substring(1, normalized.length() - 1);
        }
        if (
            "localhost".equals(normalized) ||
            "127.0.0.1".equals(normalized) ||
            "::1".equals(normalized)
        ) {
            return true;
        }
        if (
            normalized.startsWith("10.") ||
            normalized.startsWith("192.168.") ||
            normalized.startsWith("169.254.") ||
            normalized.startsWith("fc") ||
            normalized.startsWith("fd") ||
            normalized.startsWith("fe80:")
        ) {
            return true;
        }
        String[] parts = normalized.split("\\.");
        if (parts.length == 4) {
            try {
                int first = Integer.parseInt(parts[0]);
                int second = Integer.parseInt(parts[1]);
                return first == 172 && second >= 16 && second <= 31;
            } catch (NumberFormatException ignored) {
                return false;
            }
        }
        return normalized.endsWith(".local");
    }

    private static class MindFSWebViewClient extends BridgeWebViewClient {
        MindFSWebViewClient(Bridge bridge) {
            super(bridge);
        }

        @Override
        public void onReceivedSslError(WebView view, SslErrorHandler handler, SslError error) {
            String host = "";
            if (error != null && error.getUrl() != null) {
                host = Uri.parse(error.getUrl()).getHost();
            }
            if (MainActivity.isLocalNetworkHost(host)) {
                handler.proceed();
                return;
            }
            super.onReceivedSslError(view, handler, error);
        }
    }

    private void requestPostNotificationsIfNeeded() {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) {
            return;
        }
        if (
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS)
                == PackageManager.PERMISSION_GRANTED
        ) {
            return;
        }
        if (notificationPermissionRequested) {
            return;
        }
        notificationPermissionRequested = true;
        ActivityCompat.requestPermissions(
            this,
            new String[] { Manifest.permission.POST_NOTIFICATIONS },
            POST_NOTIFICATIONS_REQUEST_CODE
        );
    }

    /**
     * 窗口底色的唯一写入口。键盘弹出期间 WebView 让出的区域露出的是窗口背景，
     * 它默认跟随系统 DayNight（浅色 → 近白），而应用内主题可以与之相反，
     * 于是暗色界面会闪一块白。Web 端在主题生效时把底色推过来，两边始终同色。
     */
    private class ThemeBackgroundBridge {
        @JavascriptInterface
        public void setBackgroundColor(String rawColor) {
            final String value = rawColor == null ? "" : rawColor.trim();
            if (!value.matches("#[0-9a-fA-F]{6}")) {
                return;
            }
            runOnUiThread(() -> applyWindowBackground(value));
        }
    }

    private void applyWindowBackground(String hexColor) {
        int color = Color.parseColor(hexColor);
        getWindow().setBackgroundDrawable(new ColorDrawable(color));
        View webView = getBridge() == null ? null : getBridge().getWebView();
        if (webView != null) {
            webView.setBackgroundColor(color);
        }
    }

    private class ExternalBrowserBridge {
        @JavascriptInterface
        public String open(String rawURL) {
            try {
                Uri uri = Uri.parse(rawURL == null ? "" : rawURL.trim());
                String scheme = uri.getScheme();
                if (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme)) {
                    return "Only http:// and https:// URLs can be opened externally";
                }
                Intent intent = new Intent(Intent.ACTION_VIEW, uri);
                intent.addCategory(Intent.CATEGORY_BROWSABLE);
                startActivity(intent);
                return "";
            } catch (ActivityNotFoundException ex) {
                Log.w(TAG, "No activity found to open external URL: " + rawURL, ex);
                return "No browser found to open this URL";
            } catch (Exception ex) {
                Log.w(TAG, "Failed to open external URL: " + rawURL, ex);
                return "Failed to open external URL: " + ex.getMessage();
            }
        }
    }

    private class ReplyPollerBridge {
        @android.webkit.JavascriptInterface
        public String takePendingSession() {
            String v = pendingOpenSessionJSON;
            pendingOpenSessionJSON = "";
            return v == null ? "" : v;
        }
        @JavascriptInterface
        public void configure(String rawJSON) {
            try {
                JSONObject payload = new JSONObject(rawJSON == null ? "{}" : rawJSON);
                String apiBaseUrl = safeURLBase(payload.optString("apiBaseUrl", ""));
                org.json.JSONArray nodes = payload.optJSONArray("nodes");
                boolean hasViewing = payload.has("viewing");
                if (apiBaseUrl.isEmpty() && nodes == null && !hasViewing) {
                    return;
                }
                Intent intent = new Intent(MainActivity.this, ReplyPollerService.class);
                intent.setAction(ReplyPollerService.ACTION_CONFIGURE);
                if (!apiBaseUrl.isEmpty()) {
                    intent.putExtra(ReplyPollerService.EXTRA_API_BASE_URL, apiBaseUrl);
                }
                if (payload.has("waitUrl")) {
                    // 单节点兜底的长轮询地址也由前端算好（挂载前缀 + user=），原生不许自己拼。
                    intent.putExtra(ReplyPollerService.EXTRA_WAIT_URL, payload.optString("waitUrl", ""));
                }
                if (nodes != null) {
                    intent.putExtra(ReplyPollerService.EXTRA_NODES, nodes.toString());
                }
                if (hasViewing) {
                    intent.putExtra(ReplyPollerService.EXTRA_VIEWING, payload.optString("viewing", ""));
                }
                if (payload.has("token")) {
                    intent.putExtra(ReplyPollerService.EXTRA_TOKEN, payload.optString("token", ""));
                }
                intent.putExtra(ReplyPollerService.EXTRA_E2EE_REQUIRED, payload.optBoolean("e2eeRequired", false));
                intent.putExtra(ReplyPollerService.EXTRA_E2EE_NODE_ID, payload.optString("e2eeNodeId", ""));
                intent.putExtra(ReplyPollerService.EXTRA_E2EE_CLIENT_ID, payload.optString("e2eeClientId", ""));
                intent.putExtra(ReplyPollerService.EXTRA_E2EE_TRANSPORT_KEY, payload.optString("e2eeTransportKey", ""));
                startService(intent);
            } catch (Exception ex) {
                Log.w(TAG, "failed to configure reply poller from JS bridge", ex);
            }
        }
    }

    private String safeURLBase(String rawURL) {
        String value = rawURL == null ? "" : rawURL.trim().replaceAll("/+$", "");
        if (value.isEmpty()) {
            return "";
        }
        try {
            Uri uri = Uri.parse(value);
            String scheme = uri.getScheme();
            String authority = uri.getEncodedAuthority();
            if (
                authority == null ||
                authority.isEmpty() ||
                (!"http".equalsIgnoreCase(scheme) && !"https".equalsIgnoreCase(scheme))
            ) {
                return "";
            }
            return value;
        } catch (Exception ignored) {
            return "";
        }
    }

    private class NativeDownloadBridge {
        @JavascriptInterface
        public String download(String url, String filename) {
            try {
                DownloadManager downloadManager =
                    (DownloadManager) getSystemService(Context.DOWNLOAD_SERVICE);
                if (downloadManager == null) {
                    return "DownloadManager is unavailable";
                }
                String safeFilename = NativeDownloadPlugin.sanitizeFilename(filename);
                if (safeFilename.isEmpty()) {
                    safeFilename = NativeDownloadPlugin.sanitizeFilename(
                        android.webkit.URLUtil.guessFileName(url, null, null)
                    );
                }
                if (safeFilename.isEmpty()) {
                    safeFilename = "download";
                }
                NativeDownloadPlugin.enqueueDownload(downloadManager, url, safeFilename);
                return "";
            } catch (Exception ex) {
                return "Failed to enqueue download: " + ex.getMessage();
            }
        }

        @JavascriptInterface
        public String downloadAndInstallApk(String url, String filename) {
            return NativeDownloadPlugin.downloadAndInstallApk(MainActivity.this, url, filename);
        }

        @JavascriptInterface
        public String saveBase64(String dataBase64, String filename, String mimeType) {
            try {
                String safeFilename = NativeDownloadPlugin.sanitizeFilename(filename);
                if (safeFilename.isEmpty()) {
                    safeFilename = "download";
                }
                String safeMimeType = mimeType == null || mimeType.trim().isEmpty()
                    ? "application/octet-stream"
                    : mimeType.trim();
                byte[] data = android.util.Base64.decode(dataBase64, android.util.Base64.DEFAULT);
                NativeDownloadPlugin.saveBytesToDownloads(MainActivity.this, data, safeFilename, safeMimeType);
                return "";
            } catch (Exception ex) {
                return "Failed to save download: " + ex.getMessage();
            }
        }
    }

    private class AppInfoBridge {
        @JavascriptInterface
        public String getInfo() {
            try {
                android.content.pm.PackageInfo info = getPackageManager().getPackageInfo(getPackageName(), 0);
                long versionCode;
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                    versionCode = info.getLongVersionCode();
                } else {
                    versionCode = info.versionCode;
                }
                String versionName = info.versionName == null ? "" : info.versionName;
                JSONObject payload = new JSONObject();
                payload.put("version", versionName);
                payload.put("build", String.valueOf(versionCode));
                return payload.toString();
            } catch (Exception ex) {
                return "{\"version\":\"\",\"build\":\"\"}";
            }
        }
    }
}
