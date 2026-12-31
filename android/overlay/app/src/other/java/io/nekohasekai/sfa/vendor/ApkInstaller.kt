package io.nekohasekai.sfa.vendor

// scripts/android-update.sh checks the upstream API before copying this file.
// Start the system installer on the main thread without stopping the VPN.
// Android stops the app when installation begins. Shizuku and root retain
// the upstream silent installation path.
// "Silent Install" decides: upstream installs through root whenever its Xposed
// module is active, even with the setting off.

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
        if (!Settings.silentInstallEnabled) {
            return InstallMethod.PACKAGE_INSTALLER
        }
        if (HookStatusClient.status.value?.active == true ||
            XposedActivation.isActivated(Application.application)
        ) {
            return InstallMethod.ROOT
        }
        return InstallMethod.valueOf(Settings.silentInstallMethod)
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
