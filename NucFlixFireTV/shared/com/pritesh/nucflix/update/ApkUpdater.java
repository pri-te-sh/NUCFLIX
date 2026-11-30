package com.pritesh.nucflix.update;

import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.pm.Signature;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;

import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.HashSet;
import java.util.Locale;
import java.util.Set;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * In-app updates for the sideloaded APKs (TV app and Android phone app), shared by both builds.
 *
 * The version info comes from a small JSON manifest on the project's GitHub Pages site (docs/updates.json), one entry
 * per app: {"apps": {"tv": {"versionCode", "versionName", "url", "sha256", "size", "minSdk", "notes"}, "android": …}}.
 * A downloaded APK is installed only if its SHA-256 matches the manifest, it is this app's package with exactly the
 * advertised (newer) versionCode, and it is signed with the same certificate as the installed app.
 *
 * The blocking calls (fetchNewer, download) must run off the main thread. Installing hands the APK to Android's
 * package installer through {@link UpdateFileProvider}, which needs REQUEST_INSTALL_PACKAGES and the user's
 * "install unknown apps" permission for this app ({@link #canInstall()}, {@link #permissionSettingsIntent()}).
 */
public final class ApkUpdater {
    /** The published manifest (served by GitHub Pages from docs/updates.json). */
    public static final String DEFAULT_MANIFEST = "https://pri-te-sh.github.io/NUCFLIX/updates.json";
    /** "About once a day": a little under 24 h, so opening the app at the same time every day still checks. */
    private static final long CHECK_INTERVAL_MS = 20L * 60 * 60 * 1000;
    private static final String PREFS = "nucflix_updates";
    private static final String DIR = "updates";

    /** One app's entry in the manifest. */
    public static final class Release {
        public final long versionCode;
        public final String versionName;
        public final String url;
        public final String sha256;
        public final long size;
        public final int minSdk;
        public final String notes;

        Release(JSONObject o) {
            versionCode = o.optLong("versionCode");
            versionName = o.optString("versionName", String.valueOf(versionCode));
            url = o.optString("url");
            sha256 = o.optString("sha256").toLowerCase(Locale.ROOT);
            size = o.optLong("size");
            minSdk = o.optInt("minSdk", 0);
            notes = o.optString("notes", "");
        }
    }

    public interface Progress {
        /** Called from the download thread; total is -1 when unknown. */
        void onProgress(long done, long total);
    }

    private final Context context;
    private final String manifestUrl;
    private final String appKey;
    private final SharedPreferences prefs;

    /**
     * @param appKey the app's entry in the manifest: "tv" or "android".
     */
    public ApkUpdater(Context context, String manifestUrl, String appKey) {
        this.context = context.getApplicationContext();
        this.manifestUrl = manifestUrl;
        this.appKey = appKey;
        this.prefs = this.context.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
    }

    public long installedVersionCode() {
        PackageInfo info = ownPackage(0);
        if (info == null) return 0;
        return Build.VERSION.SDK_INT >= 28 ? info.getLongVersionCode() : info.versionCode;
    }

    public String installedVersionName() {
        PackageInfo info = ownPackage(0);
        return info != null && info.versionName != null ? info.versionName : "";
    }

    /** True when the last check that reached the server was long enough ago (or never happened). */
    public boolean isCheckDue() {
        long last = prefs.getLong("lastCheck", 0);
        long now = System.currentTimeMillis();
        return now - last >= CHECK_INTERVAL_MS || now < last;
    }

    /**
     * Downloads the manifest and returns this app's release when it is newer than the installed version (and runs on
     * this Android version), else null. Records the check time whenever the server answered, so a missing or broken
     * manifest isn't re-fetched on every launch; network errors throw and leave the check due.
     */
    public Release fetchNewer() throws IOException {
        HttpURLConnection conn = open(manifestUrl);
        try {
            int code = conn.getResponseCode();
            prefs.edit().putLong("lastCheck", System.currentTimeMillis()).apply();
            if (code != 200) throw new IOException("Update manifest: HTTP " + code);
            byte[] body = readAll(conn.getInputStream(), 256 * 1024);
            JSONObject apps = new JSONObject(new String(body, "UTF-8")).getJSONObject("apps");
            JSONObject entry = apps.optJSONObject(appKey);
            if (entry == null) return null;
            Release r = new Release(entry);
            if (r.versionCode <= installedVersionCode() || r.url.isEmpty() || r.sha256.length() != 64) return null;
            if (Build.VERSION.SDK_INT < r.minSdk) return null;
            return r;
        } catch (org.json.JSONException e) {
            throw new IOException("Update manifest: " + e.getMessage(), e);
        } finally {
            conn.disconnect();
        }
    }

    /**
     * Downloads the release's APK into the app's cache and checks it (SHA-256, package, version, signing certificate).
     * Returns the verified file, or throws with a message that can be shown to the user.
     */
    public File download(Release r, Progress progress, AtomicBoolean cancelled) throws IOException {
        File dir = new File(context.getCacheDir(), DIR);
        if (!dir.isDirectory() && !dir.mkdirs()) throw new IOException("Couldn't create the download folder");
        File part = new File(dir, "NucFlix-" + r.versionCode + ".apk.part");
        File apk = new File(dir, "NucFlix-" + r.versionCode + ".apk");
        MessageDigest sha;
        try {
            sha = MessageDigest.getInstance("SHA-256");
        } catch (NoSuchAlgorithmException e) {
            throw new IOException(e);
        }
        HttpURLConnection conn = open(r.url);
        try {
            int code = conn.getResponseCode();
            if (code != 200) throw new IOException("Download failed (HTTP " + code + ")");
            long total = conn.getContentLength() > 0 ? conn.getContentLength() : (r.size > 0 ? r.size : -1);
            long done = 0;
            byte[] buf = new byte[64 * 1024];
            try (InputStream in = conn.getInputStream(); FileOutputStream out = new FileOutputStream(part)) {
                int n;
                while ((n = in.read(buf)) > 0) {
                    if (cancelled != null && cancelled.get()) throw new IOException("Cancelled");
                    out.write(buf, 0, n);
                    sha.update(buf, 0, n);
                    done += n;
                    if (progress != null) progress.onProgress(done, total);
                }
                out.getFD().sync();
            }
        } catch (IOException e) {
            part.delete();
            throw e;
        } finally {
            conn.disconnect();
        }
        String got = hex(sha.digest());
        if (!got.equals(r.sha256)) {
            part.delete();
            throw new IOException("The download is damaged (checksum doesn't match). Try again later.");
        }
        apk.delete();
        if (!part.renameTo(apk)) throw new IOException("Couldn't save the download");
        try {
            verifyApk(apk, r);
        } catch (IOException e) {
            apk.delete();
            throw e;
        }
        return apk;
    }

    /** Whether Android lets this app install APKs ("install unknown apps" for NucFlix). */
    public boolean canInstall() {
        return Build.VERSION.SDK_INT < 26 || context.getPackageManager().canRequestPackageInstalls();
    }

    /**
     * The settings screen where the user allows this app to install apps (null before Android 8). Some TVs don't have
     * it, so starting it can throw ActivityNotFoundException: then show the path to the setting instead.
     */
    public Intent permissionSettingsIntent() {
        if (Build.VERSION.SDK_INT < 26) return null;
        return new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, Uri.parse("package:" + context.getPackageName()));
    }

    /** Opens Android's package installer for a verified APK from {@link #download}. Start it from an activity. */
    public Intent installIntent(File apk) {
        Uri uri = new Uri.Builder().scheme("content").authority(UpdateFileProvider.authority(context))
                .appendPath(apk.getName()).build();
        Intent intent = new Intent(Intent.ACTION_VIEW);
        intent.setDataAndType(uri, UpdateFileProvider.APK_TYPE);
        intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
        return intent;
    }

    /** Deletes downloads that are no longer needed (already installed, or left over from a failed download). */
    public void cleanup() {
        File[] files = new File(context.getCacheDir(), DIR).listFiles();
        if (files == null) return;
        long installed = installedVersionCode();
        for (File f : files) {
            String name = f.getName();
            long vc = -1;
            if (name.startsWith("NucFlix-") && name.endsWith(".apk")) {
                try { vc = Long.parseLong(name.substring(8, name.length() - 4)); } catch (NumberFormatException ignored) { }
            }
            if (vc <= installed) f.delete();
        }
    }

    private void verifyApk(File apk, Release r) throws IOException {
        PackageManager pm = context.getPackageManager();
        String pkg = context.getPackageName();
        int flags = Build.VERSION.SDK_INT >= 28 ? PackageManager.GET_SIGNING_CERTIFICATES : PackageManager.GET_SIGNATURES;
        PackageInfo info = pm.getPackageArchiveInfo(apk.getPath(), flags);
        if (info == null) throw new IOException("The download isn't a valid app package.");
        if (!pkg.equals(info.packageName)) throw new IOException("The download is a different app (" + info.packageName + ").");
        long vc = Build.VERSION.SDK_INT >= 28 ? info.getLongVersionCode() : info.versionCode;
        if (vc != r.versionCode || vc <= installedVersionCode()) {
            throw new IOException("The download is version " + vc + ", not the expected " + r.versionCode + ".");
        }
        Set<String> theirs = signers(info);
        Set<String> ours = signers(ownPackage(flags));
        // Android 8.x may not report an archive's signatures; the installer still refuses a different key then.
        if (theirs != null && ours != null && !theirs.equals(ours)) {
            throw new IOException("The download isn't signed by NucFlix's key, so it wasn't installed.");
        }
    }

    private static Set<String> signers(PackageInfo info) {
        if (info == null) return null;
        Signature[] sigs;
        if (Build.VERSION.SDK_INT >= 28) {
            if (info.signingInfo == null) return null;
            sigs = info.signingInfo.getApkContentsSigners();
        } else {
            sigs = info.signatures;
        }
        if (sigs == null || sigs.length == 0) return null;
        Set<String> out = new HashSet<>();
        for (Signature s : sigs) {
            try {
                out.add(hex(MessageDigest.getInstance("SHA-256").digest(s.toByteArray())));
            } catch (NoSuchAlgorithmException e) {
                return null;
            }
        }
        return out;
    }

    private PackageInfo ownPackage(int flags) {
        try {
            return context.getPackageManager().getPackageInfo(context.getPackageName(), flags);
        } catch (PackageManager.NameNotFoundException e) {
            return null;
        }
    }

    private HttpURLConnection open(String url) throws IOException {
        HttpURLConnection conn = (HttpURLConnection) new URL(url).openConnection();
        conn.setConnectTimeout(15000);
        conn.setReadTimeout(30000);
        conn.setInstanceFollowRedirects(true); // GitHub release downloads redirect to its file host
        conn.setRequestProperty("Cache-Control", "no-cache");
        conn.setRequestProperty("User-Agent", "NucFlix-" + appKey + "/" + installedVersionName());
        return conn;
    }

    private static byte[] readAll(InputStream in, int limit) throws IOException {
        try (InputStream s = in) {
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            byte[] buf = new byte[8192];
            int n;
            while ((n = s.read(buf)) > 0) {
                out.write(buf, 0, n);
                if (out.size() > limit) throw new IOException("Update manifest is too large");
            }
            return out.toByteArray();
        }
    }

    private static String hex(byte[] bytes) {
        StringBuilder sb = new StringBuilder(bytes.length * 2);
        for (byte b : bytes) sb.append(String.format(Locale.ROOT, "%02x", b & 0xff));
        return sb.toString();
    }
}
