package com.pritesh.nucflix.phone

import android.content.Intent
import android.os.Bundle
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.fragment.app.FragmentActivity
import com.pritesh.nucflix.phone.ui.NucFlixTheme
import com.pritesh.nucflix.phone.ui.Root
import com.pritesh.nucflix.phone.ui.UpdateDialog
import com.pritesh.nucflix.phone.ui.pairCodeFrom
import com.pritesh.nucflix.phone.ui.signInCodeFrom

/** A FragmentActivity so the biometric prompt ("Forgot PIN?") can attach to it. */
class MainActivity : FragmentActivity() {
    private val cloud get() = (application as NucFlixApp).cloud

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        handle(intent)
        // Picks up downloads that were queued or running when the app last stopped.
        (application as NucFlixApp).downloads.resumeAll()
        setContent {
            NucFlixTheme {
                Root(cloud, (application as NucFlixApp).library)
                UpdateDialog((application as NucFlixApp).updates)
            }
        }
    }

    override fun onResume() {
        super.onResume()
        // Checks for a newer APK (at most about once a day) and offers it.
        (application as NucFlixApp).updates.onResume(this)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handle(intent)
    }

    /**
     * nucflix://pair?code=... opened from a TV's QR code (camera, Lens, any scanner), or nucflix://signin?code=...
     * from another phone's "sign in with another device" QR code.
     */
    private fun handle(intent: Intent?) {
        pairCodeFrom(intent?.dataString)?.let { cloud.scannedPairCode = it }
        signInCodeFrom(intent?.dataString)?.let { cloud.scannedSignInCode = it }
    }
}
