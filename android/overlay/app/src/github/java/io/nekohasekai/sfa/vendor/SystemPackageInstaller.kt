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
// Before that it checks what can fail without a word from the system: the
// file must be an APK of a newer version than the installed one (upstream's
// Vendor reuses a download cached by an earlier offer, even once that version
// is installed), and the app must be allowed to install apps (otherwise some
// systems drop the request silently; we open that setting). Every failure is
// an exception, which the update dialog shows; each step is logged under the
// tag UTUpdate.
//
// It is not silent, so canSystemSilentInstall() is false: the background
// UpdateWorker then leaves the update for the next launch instead of
// installing where no screen can be shown. ApkInstaller calls install on the
// main thread.

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.util.Log
import android.widget.Toast
import androidx.core.content.FileProvider
import io.nekohasekai.sfa.BuildConfig
import io.nekohasekai.sfa.database.Settings
import io.nekohasekai.sfa.update.UpdateState
import java.io.File

object SystemPackageInstaller {

    private const val TAG = "UTUpdate"

    fun canSystemSilentInstall(): Boolean = false

    fun install(context: Context, apkFile: File) {
        Log.i(TAG, "install ${apkFile.absolutePath} (${apkFile.length()} bytes)")
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.N) {
            // content:// install URIs need Android 7; only the legacy flavor (not built) runs below it.
            throw IllegalStateException("Android 7 or later is needed to install the update here; open the release page instead")
        }
        checkArchive(context, apkFile)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O &&
            !context.packageManager.canRequestPackageInstalls()
        ) {
            Log.w(TAG, "not allowed to install apps; opening the setting")
            runCatching {
                context.startActivity(
                    Intent(
                        android.provider.Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:${context.packageName}"),
                    ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                )
            }
            throw IllegalStateException("Allow \"Install unknown apps\" for this app, then tap Update again")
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
        Log.i(TAG, "system installer started for $uri")
        Toast.makeText(context, "Opening the system installer…", Toast.LENGTH_SHORT).show()
    }

    // A truncated download, or a cached APK of the installed (or an older)
    // version: delete it, so the next tap downloads again.
    private fun checkArchive(context: Context, apkFile: File) {
        val problem = archiveProblem(context, apkFile) ?: return
        Log.w(TAG, "$problem; deleting ${apkFile.absolutePath}")
        apkFile.delete()
        UpdateState.cachedApkFile.value = null
        Settings.cachedApkPath = ""
        throw IllegalStateException("$problem. It was deleted: tap Update again to download it anew.")
    }

    private fun archiveProblem(context: Context, apkFile: File): String? {
        @Suppress("DEPRECATION")
        val info = context.packageManager.getPackageArchiveInfo(apkFile.absolutePath, 0)
            ?: return "the downloaded file is not a valid APK"
        val code = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            info.longVersionCode
        } else {
            @Suppress("DEPRECATION")
            info.versionCode.toLong()
        }
        if (info.packageName != context.packageName) {
            return "the downloaded APK is ${info.packageName}, not this app"
        }
        if (code <= BuildConfig.VERSION_CODE) {
            return "the downloaded APK (${info.versionName}, $code) is not newer than this app (${BuildConfig.VERSION_NAME}, ${BuildConfig.VERSION_CODE})"
        }
        Log.i(TAG, "APK ${info.versionName} ($code) checked")
        return null
    }
}
