package com.pritesh.nucflix.phone.data

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.Context
import android.util.Log
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import com.pritesh.nucflix.phone.BuildConfig
import com.pritesh.nucflix.update.ApkUpdater
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import java.util.concurrent.atomic.AtomicBoolean

/**
 * In-app updates for the sideloaded phone app: checks docs/updates.json (its "android" entry) when the app comes to
 * the front, at most about once a day, and drives the update dialog (ui/UpdateDialog.kt). The download, checks and
 * installer hand-off are the shared ApkUpdater (NucFlixFireTV/shared), the same code the TV app uses.
 */
class AppUpdate(context: Context) {
    sealed interface State {
        data object Idle : State
        data class Available(val release: ApkUpdater.Release) : State
        data class NeedsPermission(val release: ApkUpdater.Release) : State
        data class Downloading(val release: ApkUpdater.Release, val done: Long, val total: Long) : State
        data class Failed(val message: String) : State
    }

    private val updater = ApkUpdater(context, BuildConfig.UPDATE_MANIFEST, "android")
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)
    private var checkJob: Job? = null
    private var cancel: AtomicBoolean? = null
    /** The user went to the "install unknown apps" setting for this release. */
    private var awaitingPermission: ApkUpdater.Release? = null
    /** Downloaded while the app was in the background: installed on the next resume. */
    private var readyApk: File? = null

    var state by mutableStateOf<State>(State.Idle)
        private set

    val installedVersionName: String get() = updater.installedVersionName()

    init {
        scope.launch(Dispatchers.IO) { updater.cleanup() }
    }

    /** From MainActivity.onResume. */
    fun onResume(activity: Activity) {
        readyApk?.let {
            readyApk = null
            install(activity, it)
            return
        }
        awaitingPermission?.let {
            awaitingPermission = null
            if (updater.canInstall()) startDownload(activity, it) else state = State.NeedsPermission(it)
            return
        }
        if (state != State.Idle || checkJob?.isActive == true || !updater.isCheckDue()) return
        checkJob = scope.launch {
            val release = try {
                withContext(Dispatchers.IO) { updater.fetchNewer() }
            } catch (e: Exception) {
                Log.i(TAG, "Update check failed: $e")
                null
            }
            if (release != null && state == State.Idle) state = State.Available(release)
        }
    }

    fun later() {
        state = State.Idle
    }

    fun update(activity: Activity, release: ApkUpdater.Release) {
        if (updater.canInstall()) startDownload(activity, release) else state = State.NeedsPermission(release)
    }

    /** Opens the "install unknown apps" setting for NucFlix; the update carries on when the user comes back. */
    fun openPermissionSettings(activity: Activity, release: ApkUpdater.Release) {
        val intent = updater.permissionSettingsIntent() ?: return
        try {
            awaitingPermission = release
            state = State.Idle
            activity.startActivity(intent)
        } catch (e: ActivityNotFoundException) {
            awaitingPermission = null
            state = State.Failed("Couldn't open the setting. Allow NucFlix in Settings → Apps → Special app access → Install unknown apps.")
        }
    }

    fun cancelDownload() {
        cancel?.set(true)
        state = State.Idle
    }

    private fun startDownload(activity: Activity, release: ApkUpdater.Release) {
        val cancelled = AtomicBoolean()
        cancel = cancelled
        state = State.Downloading(release, 0, release.size)
        scope.launch {
            try {
                var lastPost = 0L
                val apk = withContext(Dispatchers.IO) {
                    updater.download(release, { done, total ->
                        val now = System.currentTimeMillis()
                        if (now - lastPost >= 100 || done == total) {
                            lastPost = now
                            scope.launch { if (!cancelled.get()) state = State.Downloading(release, done, total) }
                        }
                    }, cancelled)
                }
                if (cancelled.get()) return@launch
                state = State.Idle
                if (activity.isResumedCompat()) install(activity, apk) else readyApk = apk
            } catch (e: Exception) {
                Log.w(TAG, "Update download failed", e)
                if (!cancelled.get()) state = State.Failed(e.message ?: e.toString())
            } finally {
                if (cancel === cancelled) cancel = null
            }
        }
    }

    private fun install(activity: Activity, apk: File) {
        try {
            activity.startActivity(updater.installIntent(apk))
        } catch (e: ActivityNotFoundException) {
            state = State.Failed("This phone couldn't open its app installer.")
        }
    }

    fun dismissError() {
        state = State.Idle
    }

    private fun Activity.isResumedCompat(): Boolean =
        !isFinishing && !isDestroyed && (this as? androidx.lifecycle.LifecycleOwner)
            ?.lifecycle?.currentState?.isAtLeast(androidx.lifecycle.Lifecycle.State.RESUMED) != false

    private companion object {
        const val TAG = "NucFlixUpdate"
    }
}
