package io.nekohasekai.sfa.vendor

// sing-box-ut: replaces upstream's checker (scripts/android-update.sh copies
// it into the client). Upstream asks SagerNet/sing-box, whose APKs carry
// another signature and cannot update this build. This one asks the
// repository the APK was built from. It has one release line, so the track
// setting is ignored, and it reads the list rather than releases/latest: the
// newest release may lack an APK. The
// version comes from the release's sing-box_android_arm64.json
// ({"version_code": N}), not from the tag: libbox's compareSemver ignores the
// "-ut.N" part, so ut.2 and ut.3 of one tag would compare equal.
// libbox calls as in upstream's checker (sing-ffi bindings since 1.15.0-beta.3).

import io.nekohasekai.libbox.newHTTPClient
import io.nekohasekai.sfa.BuildConfig
import io.nekohasekai.sfa.update.UpdateInfo
import io.nekohasekai.sfa.update.UpdateTrack
import io.nekohasekai.sfa.utils.HTTPClient
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.io.Closeable

class GitHubUpdateChecker : Closeable {
    companion object {
        // @UT_REPOSITORY@ is replaced at build time with $GITHUB_REPOSITORY.
        private const val RELEASES_URL = "https://api.github.com/repos/@UT_REPOSITORY@/releases?per_page=30"

        // Releases signed with a throwaway key end in _throwaway-key.apk and
        // are skipped: they cannot update an installed APK.
        private const val APK_SUFFIX = "_android_arm64.apk"
        private const val METADATA_SUFFIX = "_android_arm64.json"
    }

    private val client = checkNotNull(newHTTPClient()).apply {
        modernTLS()
        keepAlive()
    }

    private val json = Json { ignoreUnknownKeys = true }

    @Suppress("UNUSED_PARAMETER")
    fun checkUpdate(track: UpdateTrack, githubToken: String): UpdateInfo? {
        val content = checkNotNull(client.newRequest()).use { request ->
            request.setURL(RELEASES_URL)
            request.setHeader("Accept", "application/vnd.github+json")
            val token = githubToken.trim()
            if (token.isNotEmpty()) {
                request.setHeader("Authorization", "Bearer $token")
            }
            request.setUserAgent(HTTPClient.userAgent)
            checkNotNull(request.execute()).use { it.getContent() }
        }
        val releases = json.decodeFromString<List<GitHubRelease>>(content)

        // Newest first; GitHub lists the releases of one day by tag as text,
        // ut.9 before ut.13. The first release with a usable APK is the newest
        // build: a release without one (its APK failed, a backfill pending)
        // is passed over.
        for (release in releases.sortedByDescending { it.publishedAt.orEmpty() }) {
            if (release.draft) continue
            val apkAsset = release.assets.find { it.name.endsWith(APK_SUFFIX) } ?: continue
            val metadataAsset = release.assets.find { it.name.endsWith(METADATA_SUFFIX) } ?: continue
            val metadata = downloadMetadata(metadataAsset)
            if (metadata.versionCode <= BuildConfig.VERSION_CODE) {
                return null
            }
            return UpdateInfo(
                versionCode = metadata.versionCode,
                versionName = release.version,
                downloadUrl = apkAsset.browserDownloadUrl,
                releaseUrl = release.htmlUrl,
                releaseNotes = release.body?.let { plainNotes(it) },
                isPrerelease = release.prerelease,
                fileSize = apkAsset.size,
            )
        }
        return null
    }

    // The update dialog renders markdown, and our release notes are written
    // for GitHub: code spans (versions, commits, file names) and the commit
    // message in a ```text block become grey boxes there that look redacted.
    // Drop fence lines and backticks; the text stays.
    private fun plainNotes(body: String): String =
        body.lineSequence()
            .filterNot { it.trimStart().startsWith("```") }
            .joinToString("\n") { it.replace("`", "") }

    private fun downloadMetadata(asset: GitHubAsset): VersionMetadata {
        val content = checkNotNull(client.newRequest()).use { request ->
            request.setURL(asset.browserDownloadUrl)
            request.setUserAgent(HTTPClient.userAgent)
            checkNotNull(request.execute()).use { it.getContent() }
        }
        return json.decodeFromString<VersionMetadata>(content)
    }

    override fun close() {
        client.use { it.goClose() }
    }

    @Serializable
    data class GitHubRelease(
        @SerialName("tag_name") val tagName: String = "",
        val name: String = "",
        val body: String? = null,
        val draft: Boolean = false,
        val prerelease: Boolean = false,
        @SerialName("html_url") val htmlUrl: String = "",
        // ISO 8601 in UTC: sorts as text. Null in a draft.
        @SerialName("published_at") val publishedAt: String? = null,
        val assets: List<GitHubAsset> = emptyList(),
    ) {
        val version: String get() = tagName.removePrefix("v")
    }

    @Serializable
    data class GitHubAsset(
        val name: String = "",
        @SerialName("browser_download_url") val browserDownloadUrl: String = "",
        val size: Long = 0,
    )

    @Serializable
    data class VersionMetadata(
        @SerialName("version_code") val versionCode: Int = 0,
    )
}
