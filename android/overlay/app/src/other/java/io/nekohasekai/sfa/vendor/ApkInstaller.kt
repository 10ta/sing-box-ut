package io.nekohasekai.sfa.vendor

// sing-box-ut: upstream's ApkInstaller (scripts/android-update.sh copies it
// into the client and checks upstream's still has the same API), with one
// change: the "package installer" method no longer stops the VPN first and
// runs on the main thread. It only opens the system installer, which needs
// the network for nothing; stopping the service there cut the proxy and, on
// the user's phone, the installer never came up (2026-12-21). Android stops
// the app, VPN included, when the install starts. Shizuku and root install
// silently in place and keep upstream's stop.

import android.content.Context
import io.nekohasekai.sfa.Application
import io.nekohasekai.sfa.bg.BoxService
import io.nekohasekai.sfa.bg.RootClient
import io.nekohasekai.sfa.database.Settings
import io.nekohasekai.sfa.utils.HookStatusClient
import io.nekohasekai.sfa.xposed.XposedActivation
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import java.io.File

enum class InstallMethod {
    PACKAGE_INSTALLER,
    SHIZUKU,
    ROOT,
}

object ApkInstaller {

    private suspend fun stopServiceIfRunning() {
        val commandSocket = File(Application.application.filesDir, "command.sock")
        if (!commandSocket.exists()) {
            return
        }
        BoxService.stop()
        repeat(20) {
            delay(100)
            if (!commandSocket.exists()) {
                return
            }
        }
    }

    fun getConfiguredMethod(): InstallMethod {
        if (HookStatusClient.status.value?.active == true ||
            XposedActivation.isActivated(Application.application)
        ) {
            return InstallMethod.ROOT
        }
        return if (Settings.silentInstallEnabled) {
            InstallMethod.valueOf(Settings.silentInstallMethod)
        } else {
            InstallMethod.PACKAGE_INSTALLER
        }
    }

    suspend fun install(context: Context, apkFile: File, method: InstallMethod = getConfiguredMethod()) {
        when (method) {
            InstallMethod.SHIZUKU -> {
                stopServiceIfRunning()
                ShizukuInstaller.install(apkFile)
            }
            InstallMethod.ROOT -> {
                stopServiceIfRunning()
                RootInstaller.install(apkFile)
            }
            InstallMethod.PACKAGE_INSTALLER -> withContext(Dispatchers.Main) {
                SystemPackageInstaller.install(context, apkFile)
            }
        }
    }

    fun canSystemSilentInstall(): Boolean = SystemPackageInstaller.canSystemSilentInstall()

    suspend fun canSilentInstall(): Boolean {
        val method = getConfiguredMethod()
        return when (method) {
            InstallMethod.PACKAGE_INSTALLER -> canSystemSilentInstall()
            InstallMethod.SHIZUKU -> ShizukuInstaller.isAvailable() && ShizukuInstaller.checkPermission()
            InstallMethod.ROOT -> RootClient.checkRootAvailable()
        }
    }
}
