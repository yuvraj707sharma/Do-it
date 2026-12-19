package company.duit.app.engine

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request
import java.io.IOException
import java.net.URI
import java.util.concurrent.TimeUnit

data class LocalPageSummary(
    val url: String,
    val title: String,
    val excerpt: String,
    val charCount: Int
)

/**
 * Abstraction for lightweight single-core on-device web extraction.
 * Isolated behind an interface so a Rust (cargo-ndk / uniffi) native library
 * can replace the JVM parser with zero UI or ViewModel changes.
 */
interface WebReaderEngine {
    suspend fun fetchReadable(rawUrl: String): Result<LocalPageSummary>
}

class LocalWebEngine(
    private val http: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(15, TimeUnit.SECONDS)
        .followRedirects(true)
        .build()
) : WebReaderEngine {

    override suspend fun fetchReadable(rawUrl: String): Result<LocalPageSummary> =
        withContext(Dispatchers.IO) {
            runCatching {
                val normalized = normalizePublicUrl(rawUrl)
                val req = Request.Builder()
                    .url(normalized)
                    .header("User-Agent", "DUIT-MobileReader/1.0 (Android)")
                    .get()
                    .build()
                http.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        throw IOException("HTTP ${resp.code} fetching $normalized")
                    }
                    val html = resp.body?.string().orEmpty()
                    extractReadableSummary(normalized, html)
                }
            }
        }

    companion object {
        private val scriptRegex = Regex("(?is)<script\\b[^>]*>.*?</script>")
        private val styleRegex = Regex("(?is)<style\\b[^>]*>.*?</style>")
        private val chromeRegex = Regex("(?is)<(?:nav|footer|aside|noscript|svg)\\b[^>]*>.*?</(?:nav|footer|aside|noscript|svg)>")
        private val titleRegex = Regex("(?is)<title\\b[^>]*>(.*?)</title>")
        private val tagRegex = Regex("(?s)<[^>]+>")
        private val wsRegex = Regex("\\s+")

        private val explicitSchemeRegex = Regex("^[a-zA-Z][a-zA-Z0-9+.-]*:")

        fun normalizePublicUrl(raw: String): String {
            val trimmed = raw.trim()
            val candidate = if (trimmed.startsWith("http://", true) || trimmed.startsWith("https://", true)) {
                trimmed
            } else if (explicitSchemeRegex.containsMatchIn(trimmed)) {
                throw IllegalArgumentException("Only http and https URLs are supported")
            } else {
                "https://$trimmed"
            }
            val uri = URI(candidate)
            val scheme = uri.scheme?.lowercase() ?: ""
            if (scheme != "http" && scheme != "https") {
                throw IllegalArgumentException("Only http and https URLs are supported")
            }
            if (uri.host.isNullOrBlank()) {
                throw IllegalArgumentException("URL host is required")
            }
            return uri.toString()
        }

        fun extractReadableSummary(url: String, rawHtml: String, maxChars: Int = 3500): LocalPageSummary {
            val rawTitle = titleRegex.find(rawHtml)?.groupValues?.getOrNull(1).orEmpty()
            val cleanTitle = decodeBasicEntities(tagRegex.replace(rawTitle, ""))
                .replace(wsRegex, " ")
                .trim()
                .ifBlank { url }

            var stripped = scriptRegex.replace(rawHtml, " ")
            stripped = styleRegex.replace(stripped, " ")
            stripped = chromeRegex.replace(stripped, " ")
            stripped = tagRegex.replace(stripped, " ")
            stripped = decodeBasicEntities(stripped)
            stripped = wsRegex.replace(stripped, " ").trim()

            val excerpt = if (stripped.length > maxChars) {
                stripped.substring(0, maxChars).trimEnd() + "…"
            } else {
                stripped
            }
            return LocalPageSummary(
                url = url,
                title = cleanTitle,
                excerpt = excerpt,
                charCount = stripped.length
            )
        }

        private fun decodeBasicEntities(input: String): String =
            input
                .replace("&amp;", "&")
                .replace("&lt;", "<")
                .replace("&gt;", ">")
                .replace("&quot;", "\"")
                .replace("&#39;", "'")
                .replace("&nbsp;", " ")
    }
}
