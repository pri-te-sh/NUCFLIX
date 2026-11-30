package com.pritesh.nucflix;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ActivityNotFoundException;
import android.content.Context;
import android.content.DialogInterface;
import android.content.Intent;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.os.SystemClock;
import android.util.Log;
import android.util.TypedValue;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ProgressBar;
import android.widget.TextView;

import com.pritesh.nucflix.update.ApkUpdater;

import java.io.File;
import java.util.Locale;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * The TV app's in-app updates: checks docs/updates.json when the app comes to the front (at most about once a day),
 * then offers the update in a remote-friendly dialog ("Update now" focused, "Later"), shows the download's progress
 * and hands the verified APK to Android's installer. If NucFlix isn't allowed to install apps yet, it explains where
 * to turn that on and carries on when the user comes back.
 */
final class UpdatePrompt {
    private static final String TAG = "NucFlixUpdate";

    private final ApkUpdater updater;
    private final Handler main = new Handler(Looper.getMainLooper());
    private Activity resumed;
    private AlertDialog dialog;
    private Activity dialogOwner;
    private boolean checking;
    private AtomicBoolean downloading;
    /** Found while no activity was in front: offered on the next resume. */
    private ApkUpdater.Release pending;
    /** The user went to the "install unknown apps" setting for this release. */
    private ApkUpdater.Release awaitingPermission;
    /** Downloaded while the app was in the background: installed on the next resume. */
    private File readyApk;

    UpdatePrompt(Context context, String manifestUrl) {
        updater = new ApkUpdater(context, manifestUrl, "tv");
        new Thread(updater::cleanup, "nucflix-update-cleanup").start();
    }

    void onResumed(Activity activity) {
        resumed = activity;
        if (readyApk != null) {
            File apk = readyApk;
            readyApk = null;
            install(apk);
            return;
        }
        if (awaitingPermission != null) {
            ApkUpdater.Release r = awaitingPermission;
            awaitingPermission = null;
            dismiss();
            if (updater.canInstall()) startDownload(r);
            else showPermission(r);
            return;
        }
        if (pending != null && dialog == null) {
            ApkUpdater.Release r = pending;
            pending = null;
            offer(r);
            return;
        }
        if (checking || downloading != null || dialog != null || !updater.isCheckDue()) return;
        checking = true;
        new Thread(() -> {
            ApkUpdater.Release found = null;
            try {
                found = updater.fetchNewer();
            } catch (Exception e) {
                Log.i(TAG, "Update check failed: " + e);
            }
            ApkUpdater.Release r = found;
            main.post(() -> {
                checking = false;
                if (r == null) return;
                Log.i(TAG, "Update available: " + r.versionName + " (" + r.versionCode + ")");
                if (resumed != null && dialog == null && downloading == null) offer(r);
                else pending = r;
            });
        }, "nucflix-update-check").start();
    }

    void onPaused(Activity activity) {
        if (resumed == activity) resumed = null;
    }

    void onDestroyed(Activity activity) {
        if (dialogOwner == activity) {
            dismiss();
            if (downloading != null) downloading.set(true);
        }
    }

    private void offer(ApkUpdater.Release r) {
        StringBuilder msg = new StringBuilder("NucFlix ").append(r.versionName).append(" is ready to install. You have ")
                .append(updater.installedVersionName()).append('.');
        if (!r.notes.isEmpty()) msg.append("\n\n").append(r.notes);
        msg.append("\n\nThe update keeps your TV paired and your profiles.");
        AlertDialog d = builder()
                .setTitle("Update available")
                .setMessage(msg)
                .setPositiveButton("Update now", (x, w) -> update(r))
                .setNegativeButton("Later", null)
                .create();
        show(d);
    }

    private void update(ApkUpdater.Release r) {
        if (updater.canInstall()) startDownload(r);
        else showPermission(r);
    }

    private void showPermission(ApkUpdater.Release r) {
        if (resumed == null) {
            pending = r;
            return;
        }
        boolean fireTv = "Amazon".equalsIgnoreCase(Build.MANUFACTURER);
        String where = fireTv
                ? "Settings → My Fire TV → Developer options → Install unknown apps → NucFlix"
                : "Settings → Apps → Security & restrictions → Unknown sources → NucFlix";
        Intent settings = updater.permissionSettingsIntent();
        String msg = settings != null
                ? "To install updates, NucFlix needs your OK to install apps.\n\nChoose Open settings, turn NucFlix on, "
                        + "then press Back to come back here. The update starts by itself."
                : "To install updates, NucFlix needs your OK to install apps.\n\nTurn it on in " + where
                        + ", then come back to NucFlix. The update starts by itself.";
        AlertDialog.Builder b = builder().setTitle("Allow NucFlix to install updates").setMessage(msg)
                .setNegativeButton("Later", null);
        if (settings != null) {
            b.setPositiveButton("Open settings", (x, w) -> {
                awaitingPermission = r;
                try {
                    if (resumed != null) resumed.startActivity(settings);
                } catch (ActivityNotFoundException | SecurityException e) {
                    awaitingPermission = null;
                    showError("Couldn't open the setting. Turn it on in " + where + ", then come back to NucFlix.");
                }
            });
        } else {
            b.setPositiveButton("OK", (x, w) -> awaitingPermission = r);
        }
        show(b.create());
    }

    private void startDownload(ApkUpdater.Release r) {
        if (resumed == null) {
            pending = r;
            return;
        }
        Activity a = resumed;
        int pad = dp(a, 24);
        LinearLayout box = new LinearLayout(a);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setPadding(pad, dp(a, 8), pad, 0);
        TextView label = new TextView(a);
        label.setText("Starting…");
        label.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
        ProgressBar bar = new ProgressBar(a, null, android.R.attr.progressBarStyleHorizontal);
        bar.setMax(1000);
        bar.setIndeterminate(true);
        box.addView(label);
        box.addView(bar, new LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(a, 24)));

        AtomicBoolean cancelled = new AtomicBoolean();
        downloading = cancelled;
        AlertDialog d = builder()
                .setTitle("Downloading NucFlix " + r.versionName)
                .setView(box)
                .setNegativeButton("Cancel", (x, w) -> cancelled.set(true))
                .setCancelable(false)
                .create();
        show(d);

        final long[] lastPost = {0};
        new Thread(() -> {
            try {
                File apk = updater.download(r, (done, total) -> {
                    long now = SystemClock.uptimeMillis();
                    if (now - lastPost[0] < 150 && done != total) return;
                    lastPost[0] = now;
                    main.post(() -> {
                        if (total > 0) {
                            bar.setIndeterminate(false);
                            bar.setProgress((int) (done * 1000 / total));
                            label.setText(String.format(Locale.US, "%.1f of %.1f MB", done / 1e6, total / 1e6));
                        } else {
                            label.setText(String.format(Locale.US, "%.1f MB", done / 1e6));
                        }
                    });
                }, cancelled);
                main.post(() -> {
                    downloading = null;
                    if (cancelled.get()) return;
                    dismiss();
                    if (resumed != null) install(apk);
                    else readyApk = apk;
                });
            } catch (Exception e) {
                Log.w(TAG, "Update download failed", e);
                main.post(() -> {
                    downloading = null;
                    if (dialog == d) dismiss();
                    if (!cancelled.get()) showError(e.getMessage() != null ? e.getMessage() : e.toString());
                });
            }
        }, "nucflix-update-download").start();
    }

    private void install(File apk) {
        try {
            resumed.startActivity(updater.installIntent(apk));
        } catch (ActivityNotFoundException | SecurityException e) {
            Log.w(TAG, "No package installer", e);
            showError("This TV couldn't open its app installer.");
        }
    }

    private void showError(String message) {
        if (resumed == null) return;
        show(builder().setTitle("Couldn't update NucFlix").setMessage(message).setPositiveButton("OK", null).create());
    }

    private AlertDialog.Builder builder() {
        return new AlertDialog.Builder(resumed, android.R.style.Theme_DeviceDefault_Dialog_Alert);
    }

    /** Shows a dialog with its first button focused, so the remote's OK/Select acts on it straight away. */
    private void show(AlertDialog d) {
        dismiss();
        dialog = d;
        dialogOwner = resumed;
        d.setOnShowListener(x -> {
            Button b = d.getButton(DialogInterface.BUTTON_POSITIVE);
            if (b == null || b.getVisibility() != android.view.View.VISIBLE) b = d.getButton(DialogInterface.BUTTON_NEGATIVE);
            if (b != null) {
                b.setFocusable(true);
                // ...FromTouch: a plain requestFocus() is ignored in touch mode, and the first key then lands on "Later".
                b.requestFocusFromTouch();
            }
        });
        d.setOnDismissListener(x -> {
            if (dialog == d) {
                dialog = null;
                dialogOwner = null;
            }
        });
        d.show();
    }

    private void dismiss() {
        AlertDialog d = dialog;
        dialog = null;
        dialogOwner = null;
        if (d != null && d.isShowing()) {
            try {
                d.dismiss();
            } catch (IllegalArgumentException ignored) {
                // the window was already gone with its activity
            }
        }
    }

    private static int dp(Context c, int v) {
        return Math.round(v * c.getResources().getDisplayMetrics().density);
    }
}
