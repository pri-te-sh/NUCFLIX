package com.pritesh.nucflix;

import android.app.Activity;
import android.app.Application;
import android.os.Bundle;

/**
 * Runs the in-app update check (UpdatePrompt) alongside the activity's lifecycle, without MainActivity having to
 * know about it.
 */
public class NucFlixApp extends Application implements Application.ActivityLifecycleCallbacks {
    private UpdatePrompt updates;

    @Override
    public void onCreate() {
        super.onCreate();
        updates = new UpdatePrompt(this, getString(R.string.update_manifest_url));
        registerActivityLifecycleCallbacks(this);
    }

    @Override public void onActivityResumed(Activity activity) { updates.onResumed(activity); }
    @Override public void onActivityPaused(Activity activity) { updates.onPaused(activity); }
    @Override public void onActivityDestroyed(Activity activity) { updates.onDestroyed(activity); }
    @Override public void onActivityCreated(Activity activity, Bundle savedInstanceState) { }
    @Override public void onActivityStarted(Activity activity) { }
    @Override public void onActivityStopped(Activity activity) { }
    @Override public void onActivitySaveInstanceState(Activity activity, Bundle outState) { }
}
