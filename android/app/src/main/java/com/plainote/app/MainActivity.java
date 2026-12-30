package com.plainote.app;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.Network;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.DocumentsContract;
import android.provider.Settings;
import android.util.TypedValue;
import android.view.Gravity;
import android.webkit.JavascriptInterface;
import android.webkit.JsPromptResult;
import android.webkit.JsResult;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.InetAddress;
import java.net.URL;
import java.util.ArrayList;
import java.util.List;

public class MainActivity extends Activity {
    private static final int REQ_STORAGE_LEGACY = 1001;
    private static final int REQ_PICK_DIR = 1002;
    private static final int REQ_FILE_CHOOSER = 1003;
    private static final int REQ_EXPORT_ZIP = 1004;

    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private android.widget.FrameLayout rootContainer;
    private WebView webView;
    private Process coreProcess;
    private String serverUrl;
    private boolean pageLoaded = false;
    private boolean usePrivateFallback = false;
    private String pendingShareText = null;
    private String pendingExportPath = null;
    private ValueCallback<Uri[]> fileChooserCallback = null;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        captureShareIntent(getIntent());
        checkPermissionAndStart();
    }

    @Override
    protected void onResume() {
        super.onResume();
        if (serverUrl == null && hasAllFilesPermission()) {
            startCoreAndLoadUI();
        } else if (pageLoaded && webView != null) {
            webView.evaluateJavascript("window.plainoteOnResume && window.plainoteOnResume()", null);
        }
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        captureShareIntent(intent);
        deliverPendingShare();
    }

    private void captureShareIntent(Intent intent) {
        if (intent == null) return;
        if (Intent.ACTION_SEND.equals(intent.getAction()) && "text/plain".equals(intent.getType())) {
            String txt = intent.getStringExtra(Intent.EXTRA_TEXT);
            if (txt != null && !txt.trim().isEmpty()) {
                pendingShareText = txt.trim();
            }
        }
    }

    private boolean hasAllFilesPermission() {
        if (Build.VERSION.SDK_INT >= 30) {
            return Environment.isExternalStorageManager();
        }
        return checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE) == PackageManager.PERMISSION_GRANTED;
    }

    private void checkPermissionAndStart() {
        if (hasAllFilesPermission() || usePrivateFallback) {
            startCoreAndLoadUI();
        } else {
            showPermissionScreen();
        }
    }

    private void showPermissionScreen() {
        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setGravity(Gravity.CENTER);
        root.setBackgroundColor(Color.parseColor("#F4F1EA"));
        int pad = dp(28);
        root.setPadding(pad, pad, pad, pad);

        TextView title = new TextView(this);
        title.setText("Plainote 需要文件访问权限");
        title.setTextColor(Color.parseColor("#2B2620"));
        title.setTextSize(TypedValue.COMPLEX_UNIT_SP, 22);
        title.setPadding(0, 0, 0, dp(14));
        root.addView(title);

        TextView desc = new TextView(this);
        desc.setText("Plainote 的笔记直接保存为手机存储里的普通 Markdown 文件夹（默认 Documents/Plainote/我的想法），方便你随时用 WebDAV、坚果云、Syncthing 或文件管理器同步和备份。\n\n请开启「所有文件访问权限」后返回本应用。");
        desc.setTextColor(Color.parseColor("#5C554C"));
        desc.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
        desc.setLineSpacing(dp(4), 1f);
        desc.setPadding(0, 0, 0, dp(24));
        root.addView(desc);

        Button grantBtn = new Button(this);
        grantBtn.setText("去开启所有文件访问权限");
        grantBtn.setTextColor(Color.WHITE);
        grantBtn.setBackgroundColor(Color.parseColor("#3E6B4F"));
        grantBtn.setPadding(dp(20), dp(12), dp(20), dp(12));
        grantBtn.setOnClickListener(v -> requestAllFilesPermission());
        root.addView(grantBtn);

        Button fallbackBtn = new Button(this);
        fallbackBtn.setText("暂不授权，先用应用私有目录试用");
        fallbackBtn.setTextColor(Color.parseColor("#8A8175"));
        fallbackBtn.setBackgroundColor(Color.TRANSPARENT);
        fallbackBtn.setPadding(dp(12), dp(16), dp(12), dp(12));
        fallbackBtn.setOnClickListener(v -> {
            usePrivateFallback = true;
            startCoreAndLoadUI();
        });
        root.addView(fallbackBtn);

        setContentView(root);
    }

    private void requestAllFilesPermission() {
        if (Build.VERSION.SDK_INT >= 30) {
            try {
                Intent i = new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION);
                i.setData(Uri.parse("package:" + getPackageName()));
                startActivity(i);
            } catch (Exception e) {
                Intent i = new Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION);
                startActivity(i);
            }
        } else {
            requestPermissions(new String[]{
                Manifest.permission.READ_EXTERNAL_STORAGE,
                Manifest.permission.WRITE_EXTERNAL_STORAGE
            }, REQ_STORAGE_LEGACY);
        }
    }

    @Override
    public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grantResults) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults);
        if (requestCode == REQ_STORAGE_LEGACY) {
            checkPermissionAndStart();
        }
    }

    private String getSystemDnsCsv() {
        try {
            ConnectivityManager cm = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
            if (cm == null) return "";
            Network net = cm.getActiveNetwork();
            if (net == null) return "";
            LinkProperties lp = cm.getLinkProperties(net);
            if (lp == null) return "";
            List<String> ips = new ArrayList<>();
            for (InetAddress addr : lp.getDnsServers()) {
                String ip = addr.getHostAddress();
                if (ip != null && !ip.contains(":")) {
                    ips.add(ip);
                }
            }
            return String.join(",", ips);
        } catch (Exception ignored) {
            return "";
        }
    }

    private void startCoreAndLoadUI() {
        if (webView == null) {
            setupWebView();
        }
        if (serverUrl != null) {
            return;
        }

        final String dnsCsv = getSystemDnsCsv();
        new Thread(() -> {
            try {
                File bin = new File(getApplicationInfo().nativeLibraryDir, "libplainotecore.so");
                if (!bin.exists()) {
                    showFatalError("找不到内置核心文件：" + bin.getAbsolutePath());
                    return;
                }

                File dataDir = new File(getFilesDir(), "plainote-data");
                dataDir.mkdirs();

                File defaultVault;
                if (hasAllFilesPermission()) {
                    File docs = Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOCUMENTS);
                    defaultVault = new File(new File(docs, "Plainote"), "我的想法");
                } else {
                    defaultVault = new File(new File(getFilesDir(), "vaults"), "我的想法");
                }
                defaultVault.mkdirs();

                File portFile = new File(getCacheDir(), "plainote.url");
                if (portFile.exists()) portFile.delete();

                List<String> cmd = new ArrayList<>();
                cmd.add(bin.getAbsolutePath());
                cmd.add("-data-dir");
                cmd.add(dataDir.getAbsolutePath());
                cmd.add("-default-vault");
                cmd.add(defaultVault.getAbsolutePath());
                cmd.add("-port-file");
                cmd.add(portFile.getAbsolutePath());
                if (!dnsCsv.isEmpty()) {
                    cmd.add("-dns");
                    cmd.add(dnsCsv);
                }

                ProcessBuilder pb = new ProcessBuilder(cmd);
                pb.environment().put("TMPDIR", getCacheDir().getAbsolutePath());
                pb.redirectErrorStream(true);
                coreProcess = pb.start();

                new Thread(() -> {
                    try (BufferedReader br = new BufferedReader(new InputStreamReader(coreProcess.getInputStream()))) {
                        while (br.readLine() != null) { /* consume */ }
                    } catch (Exception ignored) {}
                }).start();

                String url = null;
                long deadline = System.currentTimeMillis() + 8000;
                while (System.currentTimeMillis() < deadline) {
                    if (portFile.exists() && portFile.length() > 0) {
                        try (BufferedReader r = new BufferedReader(new InputStreamReader(new FileInputStream(portFile)))) {
                            String line = r.readLine();
                            if (line != null && line.startsWith("http://")) {
                                url = line.trim();
                                break;
                            }
                        }
                    }
                    Thread.sleep(60);
                }

                if (url == null) {
                    showFatalError("本地核心启动超时，请重试。");
                    return;
                }
                serverUrl = url;
                final String finalUrl = url;
                mainHandler.post(() -> webView.loadUrl(finalUrl));
            } catch (Exception e) {
                showFatalError("启动失败：" + e.getMessage());
            }
        }).start();
    }

    private void showFatalError(String msg) {
        mainHandler.post(() -> {
            TextView tv = new TextView(this);
            tv.setText(msg);
            tv.setPadding(dp(24), dp(48), dp(24), dp(24));
            tv.setTextColor(Color.parseColor("#B3402E"));
            tv.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
            setContentView(tv);
        });
    }

    private void setupWebView() {
        webView = new WebView(this);
        WebSettings ws = webView.getSettings();
        ws.setJavaScriptEnabled(true);
        ws.setDomStorageEnabled(true);
        ws.setAllowFileAccess(true);
        ws.setBuiltInZoomControls(false);
        ws.setDisplayZoomControls(false);

        webView.addJavascriptInterface(new NativeBridge(), "PlainoteNative");
        webView.setWebViewClient(new WebViewClient() {
            @Override
            public void onPageFinished(WebView view, String url) {
                pageLoaded = true;
                deliverPendingShare();
            }

            @Override
            public boolean shouldOverrideUrlLoading(WebView view, android.webkit.WebResourceRequest request) {
                String u = request.getUrl().toString();
                if (serverUrl != null && u.startsWith(serverUrl)) {
                    return false;
                }
                try {
                    startActivity(new Intent(Intent.ACTION_VIEW, request.getUrl()));
                } catch (Exception ignored) {}
                return true;
            }
        });

        webView.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onShowFileChooser(WebView wv, ValueCallback<Uri[]> cb, FileChooserParams params) {
                if (fileChooserCallback != null) {
                    fileChooserCallback.onReceiveValue(null);
                }
                fileChooserCallback = cb;
                Intent i = new Intent(Intent.ACTION_OPEN_DOCUMENT);
                i.addCategory(Intent.CATEGORY_OPENABLE);
                i.setType("*/*");
                startActivityForResult(Intent.createChooser(i, "选择备份 zip 文件"), REQ_FILE_CHOOSER);
                return true;
            }

            @Override
            public boolean onJsPrompt(WebView view, String url, String message, String defaultValue, JsPromptResult result) {
                final EditText input = new EditText(MainActivity.this);
                input.setText(defaultValue);
                new AlertDialog.Builder(MainActivity.this)
                    .setMessage(message)
                    .setView(input)
                    .setPositiveButton("确定", (d, w) -> result.confirm(input.getText().toString()))
                    .setNegativeButton("取消", (d, w) -> result.cancel())
                    .setOnCancelListener(d -> result.cancel())
                    .show();
                return true;
            }

            @Override
            public boolean onJsAlert(WebView view, String url, String message, JsResult result) {
                new AlertDialog.Builder(MainActivity.this)
                    .setMessage(message)
                    .setPositiveButton("确定", (d, w) -> result.confirm())
                    .setOnCancelListener(d -> result.cancel())
                    .show();
                return true;
            }
        });

        rootContainer = new android.widget.FrameLayout(this);
        rootContainer.addView(webView, new android.widget.FrameLayout.LayoutParams(
            android.widget.FrameLayout.LayoutParams.MATCH_PARENT,
            android.widget.FrameLayout.LayoutParams.MATCH_PARENT
        ));
        rootContainer.setOnApplyWindowInsetsListener((v, insets) -> {
            if (Build.VERSION.SDK_INT >= 30) {
                android.graphics.Insets sys = insets.getInsets(
                    android.view.WindowInsets.Type.systemBars() | android.view.WindowInsets.Type.displayCutout()
                );
                android.graphics.Insets ime = insets.getInsets(android.view.WindowInsets.Type.ime());
                int bottom = Math.max(sys.bottom, ime.bottom);
                v.setPadding(sys.left, sys.top, sys.right, bottom);
                return android.view.WindowInsets.CONSUMED;
            } else {
                v.setPadding(
                    insets.getSystemWindowInsetLeft(),
                    insets.getSystemWindowInsetTop(),
                    insets.getSystemWindowInsetRight(),
                    insets.getSystemWindowInsetBottom()
                );
                return insets.consumeSystemWindowInsets();
            }
        });
        setContentView(rootContainer);
        applySystemBarTheme(false);
        rootContainer.requestApplyInsets();
    }

    private void applySystemBarTheme(boolean dark) {
        int bg = Color.parseColor(dark ? "#1E201C" : "#FBF9F4");
        if (rootContainer != null) {
            rootContainer.setBackgroundColor(bg);
        }
        getWindow().setStatusBarColor(bg);
        getWindow().setNavigationBarColor(Color.parseColor(dark ? "#171814" : "#F4F1EA"));
        if (Build.VERSION.SDK_INT >= 30) {
            android.view.WindowInsetsController ctrl = getWindow().getInsetsController();
            if (ctrl != null) {
                int mask = android.view.WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                    | android.view.WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
                ctrl.setSystemBarsAppearance(dark ? 0 : mask, mask);
            }
        } else {
            int flags = getWindow().getDecorView().getSystemUiVisibility();
            if (dark) {
                flags &= ~android.view.View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR;
            } else {
                flags |= android.view.View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR;
            }
            getWindow().getDecorView().setSystemUiVisibility(flags);
        }
    }

    private void deliverPendingShare() {
        if (!pageLoaded || pendingShareText == null || webView == null) return;
        final String text = pendingShareText;
        pendingShareText = null;
        String jsArg = JSONObject.quote(text);
        mainHandler.post(() -> webView.evaluateJavascript("window.plainoteReceiveShare && window.plainoteReceiveShare(" + jsArg + ")", null));
    }

    private class NativeBridge {
        @JavascriptInterface
        public void pickDirectory(String title) {
            mainHandler.post(() -> {
                Intent i = new Intent(Intent.ACTION_OPEN_DOCUMENT_TREE);
                i.putExtra(Intent.EXTRA_TITLE, title);
                startActivityForResult(i, REQ_PICK_DIR);
            });
        }

        @JavascriptInterface
        public void exportZip(String relUrl) {
            pendingExportPath = relUrl;
            mainHandler.post(() -> {
                Intent i = new Intent(Intent.ACTION_CREATE_DOCUMENT);
                i.addCategory(Intent.CATEGORY_OPENABLE);
                i.setType("application/zip");
                i.putExtra(Intent.EXTRA_TITLE, "Plainote-backup.zip");
                startActivityForResult(i, REQ_EXPORT_ZIP);
            });
        }

        @JavascriptInterface
        public void setThemeDark(boolean dark) {
            mainHandler.post(() -> applySystemBarTheme(dark));
        }

        @JavascriptInterface
        public void copyText(String text) {
            mainHandler.post(() -> {
                ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
                if (cm != null) {
                    cm.setPrimaryClip(ClipData.newPlainText("Plainote", text));
                }
            });
        }

        @JavascriptInterface
        public void installUpdate(String apkUrl, String expectedSha256, String version) {
            new Thread(() -> {
                try {
                    reportUpdateProgress("正在下载 Plainote v" + version + " APK…", false);
                    File outApk = new File(getCacheDir(), "update.apk");
                    File tmpApk = new File(getCacheDir(), "update.apk.tmp");
                    HttpURLConnection conn = (HttpURLConnection) new URL(apkUrl).openConnection();
                    conn.setInstanceFollowRedirects(true);
                    conn.setConnectTimeout(15000);
                    conn.setReadTimeout(60000);
                    int code = conn.getResponseCode();
                    if (code < 200 || code >= 300) {
                        reportUpdateProgress("下载 APK 失败：HTTP " + code, true);
                        return;
                    }
                    java.security.MessageDigest md = java.security.MessageDigest.getInstance("SHA-256");
                    try (InputStream in = conn.getInputStream();
                         java.io.FileOutputStream fos = new java.io.FileOutputStream(tmpApk)) {
                        byte[] buf = new byte[16384];
                        int n;
                        while ((n = in.read(buf)) > 0) {
                            fos.write(buf, 0, n);
                            md.update(buf, 0, n);
                        }
                    }
                    if (expectedSha256 != null && !expectedSha256.trim().isEmpty()) {
                        StringBuilder hex = new StringBuilder();
                        for (byte b : md.digest()) hex.append(String.format("%02x", b));
                        if (!hex.toString().equalsIgnoreCase(expectedSha256.trim())) {
                            tmpApk.delete();
                            reportUpdateProgress("APK SHA256 校验失败，已取消安装", true);
                            return;
                        }
                    }
                    if (outApk.exists()) outApk.delete();
                    tmpApk.renameTo(outApk);

                    mainHandler.post(() -> {
                        if (Build.VERSION.SDK_INT >= 26 && !getPackageManager().canRequestPackageInstalls()) {
                            reportUpdateProgress("请先在系统设置中允许 Plainote「安装未知应用」，返回后再点一次一键升级。", false);
                            Intent perm = new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + getPackageName()));
                            startActivity(perm);
                            return;
                        }
                        Uri contentUri = Uri.parse("content://" + ApkFileProvider.AUTHORITY + "/update.apk");
                        Intent install = new Intent(Intent.ACTION_VIEW);
                        install.setDataAndType(contentUri, "application/vnd.android.package-archive");
                        install.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION | Intent.FLAG_ACTIVITY_NEW_TASK);
                        startActivity(install);
                        reportUpdateProgress("✅ 已下载并校验完成，请在系统弹窗中点击「更新」完成覆盖安装。", false);
                    });
                } catch (Exception e) {
                    reportUpdateProgress("下载更新失败：" + e.getMessage(), true);
                }
            }).start();
        }
    }

    private void reportUpdateProgress(String msg, boolean isError) {
        String jsMsg = JSONObject.quote(msg);
        mainHandler.post(() -> {
            if (webView != null) {
                webView.evaluateJavascript("window.plainoteUpdateProgress && window.plainoteUpdateProgress(" + jsMsg + "," + isError + ")", null);
            }
        });
    }

    private String resolveTreeUriToPath(Uri treeUri) {
        try {
            String docId = DocumentsContract.getTreeDocumentId(treeUri);
            String[] parts = docId.split(":", 2);
            String volume = parts[0];
            String rel = parts.length > 1 ? parts[1] : "";
            if ("primary".equalsIgnoreCase(volume)) {
                File base = Environment.getExternalStorageDirectory();
                return rel.isEmpty() ? base.getAbsolutePath() : new File(base, rel).getAbsolutePath();
            }
            return "/storage/" + volume + (rel.isEmpty() ? "" : "/" + rel);
        } catch (Exception e) {
            return "";
        }
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQ_FILE_CHOOSER) {
            Uri[] results = null;
            if (resultCode == RESULT_OK && data != null && data.getData() != null) {
                results = new Uri[]{ data.getData() };
            }
            if (fileChooserCallback != null) {
                fileChooserCallback.onReceiveValue(results);
                fileChooserCallback = null;
            }
        } else if (requestCode == REQ_PICK_DIR) {
            String path = "";
            if (resultCode == RESULT_OK && data != null && data.getData() != null) {
                path = resolveTreeUriToPath(data.getData());
            }
            String jsArg = JSONObject.quote(path);
            if (webView != null) {
                webView.evaluateJavascript("window.plainoteOnDirPicked && window.plainoteOnDirPicked(" + jsArg + ")", null);
            }
        } else if (requestCode == REQ_EXPORT_ZIP) {
            if (resultCode == RESULT_OK && data != null && data.getData() != null && serverUrl != null && pendingExportPath != null) {
                final Uri targetUri = data.getData();
                final String downloadUrl = serverUrl + pendingExportPath;
                new Thread(() -> {
                    try {
                        HttpURLConnection conn = (HttpURLConnection) new URL(downloadUrl).openConnection();
                        try (InputStream in = conn.getInputStream();
                             OutputStream out = getContentResolver().openOutputStream(targetUri)) {
                            byte[] buf = new byte[8192];
                            int n;
                            while ((n = in.read(buf)) > 0) {
                                out.write(buf, 0, n);
                            }
                        }
                        mainHandler.post(() -> Toast.makeText(this, "备份 zip 已保存", Toast.LENGTH_SHORT).show());
                    } catch (Exception e) {
                        mainHandler.post(() -> Toast.makeText(this, "导出失败：" + e.getMessage(), Toast.LENGTH_LONG).show());
                    }
                }).start();
            }
        }
    }

    @Override
    public void onBackPressed() {
        if (pageLoaded && webView != null) {
            webView.evaluateJavascript("window.plainoteHandleBack ? window.plainoteHandleBack() : false", value -> {
                if ("true".equals(value)) {
                    return;
                }
                if (webView.canGoBack()) {
                    webView.goBack();
                } else {
                    moveTaskToBack(true);
                }
            });
        } else {
            moveTaskToBack(true);
        }
    }

    @Override
    protected void onDestroy() {
        super.onDestroy();
        if (coreProcess != null) {
            coreProcess.destroy();
            coreProcess = null;
        }
    }

    private int dp(int v) {
        return Math.round(v * getResources().getDisplayMetrics().density);
    }
}
