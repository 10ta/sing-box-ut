package io.nekohasekai.sfa.vendor

// sing-box-ut: replaces upstream's installer (scripts/android-update.sh copies
// it into the client). Upstream commits a PackageInstaller session and, when
// the system asks for confirmation, starts the confirmation screen from a
// BroadcastReceiver; in practice the download finished and nothing else
// happened. This one hands the downloaded APK to the system installer
// (ACTION_VIEW on a content:// URI of the existing FileProvider for the cache
// directory, authority <applicationId>.cache), started from the screen the
// user tapped "Update" on: one confirmation, and the system installer shows
// its own error when an install fails. Root and Shizuku keep upstream's code.
//
// It is not silent, so canSystemSilentInstall() is false: the background
// UpdateWorker then leaves the update for the next launch instead of
// installing where no screen can be shown.

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.os.Build
import androidx.core.content.FileProvider
import io.nekohasekai.sfa.BuildConfig
import java.io.File

object SystemPackageInstaller {

    fun canSystemSilentInstall(): Boolean = false

    fun install(context: Context, apkFile: File) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.N) {
            // content:// install URIs need Android 7; only the legacy flavor (not built) runs below it.
            throw IllegalStateException("Android 7 or later is needed to install the update here; open the release page instead")
        }
        val uri = FileProvider.getUriForFile(context, "${BuildConfig.APPLICATION_ID}.cache", apkFile)
        val intent = Intent(Intent.ACTION_VIEW).apply {
            setDataAndType(uri, "application/vnd.android.package-archive")
            addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
        }
        try {
            context.startActivity(intent)
        } catch (e: ActivityNotFoundException) {
            throw IllegalStateException("No app on this device installs APK files; open the release page instead", e)
        }
    }
}
