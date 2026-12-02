package dev.remotecode.data

import okhttp3.Response

/** serverMs はサーバー側の計測値。 */
data class NetTiming(
    val headersMs: Long,
    val bodyMs: Long,
    val serverMs: Double? = null,
    val serverVersion: String? = null,
    val serverStartedAt: Long? = null,
    val serverInstance: String? = null,
    val wireBytes: Long? = null,
    val cacheHit: Boolean = false,
    val queueMs: Long? = null,
    val dnsMs: Long? = null,
    /** TLS を含む。tlsMs は内訳。 */
    val connectMs: Long? = null,
    val tlsMs: Long? = null,
    val connectionWaitMs: Long? = null,
    val reusedConnection: Boolean? = null,
    val serverHandlerMs: Double? = null,
    val serverJsonMs: Double? = null,
    val serverGzipMs: Double? = null,
) {
    companion object {
        private val noClientTiming = NetTiming(0, 0)

        fun fromResponse(response: Response, headersMs: Long, bodyMs: Long): NetTiming {
            val cacheHit = response.cacheResponse != null && response.networkResponse == null
            // 304 の古い計測値を避け、今回のネットワーク応答を使う。
            val received = response.networkResponse ?: response.takeUnless { cacheHit }
            val timings = received?.header("Server-Timing").serverMetrics()
            val trace = response.request.tag(HttpTrace::class.java)?.snapshot() ?: noClientTiming
            return trace.copy(
                headersMs = headersMs.coerceAtLeast(0),
                bodyMs = bodyMs.coerceAtLeast(0),
                serverMs = timings.duration("app"),
                serverVersion = received?.header("X-Remote-Code-Version"),
                serverStartedAt = received?.header("X-Remote-Code-Started-At")?.toLongOrNull()?.takeIf { it > 0 },
                serverInstance = received?.header("X-Remote-Code-Instance"),
                wireBytes = if (cacheHit) 0 else response.networkResponse?.header("Content-Length")?.toLongOrNull()?.takeIf { it >= 0 },
                cacheHit = cacheHit,
                serverHandlerMs = timings.duration("handler"),
                serverJsonMs = timings.duration("json"),
                serverGzipMs = timings.duration("gzip"),
            )
        }
    }
}

/** 引用符内の区切り文字は無視する。 */
private fun splitTimingHeader(value: String, separator: Char): List<String> {
    val parts = mutableListOf<String>()
    var quoted = false
    var escaped = false
    var start = 0
    value.forEachIndexed { index, c ->
        when {
            escaped -> escaped = false
            quoted && c == '\\' -> escaped = true
            c == '"' -> quoted = !quoted
            !quoted && c == separator -> { parts += value.substring(start, index).trim(); start = index + 1 }
        }
    }
    parts += value.substring(start).trim()
    return parts
}

internal fun serverDurationMs(header: String?, name: String = "app"): Double? = header.serverMetrics().duration(name)

private fun String?.serverMetrics(): List<List<String>> =
    if (isNullOrBlank()) emptyList() else splitTimingHeader(this, ',').map { splitTimingHeader(it, ';') }

private fun List<List<String>>.duration(name: String): Double? = asSequence()
    .filter { it.first().equals(name, ignoreCase = true) }
    .flatMap { it.asSequence().drop(1) }
    .firstOrNull { it.substringBefore('=').trim().equals("dur", ignoreCase = true) }
    ?.substringAfter('=', "")?.trim()?.removeSurrounding("\"")?.toDoubleOrNull()?.takeIf { it.isFinite() && it >= 0 }
