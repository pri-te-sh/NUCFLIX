package com.pritesh.nucflix.phone.ui

import android.app.Activity
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.DialogProperties
import com.pritesh.nucflix.phone.data.AppUpdate
import java.util.Locale

/** The in-app update dialogs: offer, "allow installs" explanation, download progress, errors. */
@Composable
fun UpdateDialog(updates: AppUpdate) {
    val activity = LocalContext.current as? Activity ?: return
    when (val s = updates.state) {
        AppUpdate.State.Idle -> Unit
        is AppUpdate.State.Available -> AlertDialog(
            onDismissRequest = updates::later,
            title = { Text("Update available") },
            text = {
                val notes = s.release.notes.takeIf { it.isNotBlank() }?.let { "\n\n$it" } ?: ""
                Text("NucFlix ${s.release.versionName} is ready to install. You have ${updates.installedVersionName}.$notes")
            },
            confirmButton = { TextButton({ updates.update(activity, s.release) }) { Text("Update now") } },
            dismissButton = { TextButton(updates::later) { Text("Later") } }
        )
        is AppUpdate.State.NeedsPermission -> AlertDialog(
            onDismissRequest = updates::later,
            title = { Text("Allow NucFlix to install updates") },
            text = {
                Text("To install updates, Android needs your OK for NucFlix to install apps. Tap Open settings, turn on " +
                    "\"Allow from this source\", then come back. The update starts by itself.")
            },
            confirmButton = { TextButton({ updates.openPermissionSettings(activity, s.release) }) { Text("Open settings") } },
            dismissButton = { TextButton(updates::later) { Text("Later") } }
        )
        is AppUpdate.State.Downloading -> AlertDialog(
            onDismissRequest = {},
            properties = DialogProperties(dismissOnBackPress = false, dismissOnClickOutside = false),
            title = { Text("Downloading NucFlix ${s.release.versionName}") },
            text = {
                Column {
                    val mb = if (s.total > 0) String.format(Locale.US, "%.1f of %.1f MB", s.done / 1e6, s.total / 1e6)
                    else String.format(Locale.US, "%.1f MB", s.done / 1e6)
                    Text(mb)
                    if (s.total > 0) {
                        LinearProgressIndicator({ (s.done.toFloat() / s.total).coerceIn(0f, 1f) },
                            Modifier.fillMaxWidth().padding(top = 12.dp), color = NucColors.Red)
                    } else {
                        LinearProgressIndicator(Modifier.fillMaxWidth().padding(top = 12.dp), color = NucColors.Red)
                    }
                }
            },
            confirmButton = {},
            dismissButton = { TextButton(updates::cancelDownload) { Text("Cancel") } }
        )
        is AppUpdate.State.Failed -> AlertDialog(
            onDismissRequest = updates::dismissError,
            title = { Text("Couldn't update NucFlix") },
            text = { Text(s.message) },
            confirmButton = { TextButton(updates::dismissError) { Text("OK") } }
        )
    }
}
