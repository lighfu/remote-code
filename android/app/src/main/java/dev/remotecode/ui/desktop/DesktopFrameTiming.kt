package dev.remotecode.ui.desktop

import dev.remotecode.data.ApiException
import dev.remotecode.data.DesktopPausedStatus
import dev.remotecode.data.DesktopStreamHttpError
import dev.remotecode.ui.common.runUiRequest
import java.io.IOException
import javax.net.ssl.SSLHandshakeException
import javax.net.ssl.SSLPeerUnverifiedException

internal val UnavailableDesktopFeatureStatuses = setOf(401, 403, 404, 501)
internal const val InitialDesktopRetryMs = 1_000L

internal class DesktopBackoff(private val limitMs: Long = 30_000L) {
    private var delayMs = InitialDesktopRetryMs
    fun reset() { delayMs = InitialDesktopRetryMs }
    fun nextDelay(): Long = delayMs.also { delayMs = (it * 2).coerceAtMost(limitMs) }
}

/** Retry after normal completion or a recoverable error. The caller selects the pacing. */
internal suspend inline fun repeatDesktopRequest(
    onError: (Exception) -> Boolean, waitForNext: () -> Unit, request: () -> Unit,
) {
    while (runUiRequest(onError = onError) { request(); true }) waitForNext()
}

internal fun desktopFailureStatus(error: Exception): Int = when (error) {
    is ApiException -> error.code
    is DesktopStreamHttpError -> error.status
    else -> 0
}

internal fun temporaryDesktopFailure(error: Exception): Boolean = when (desktopFailureStatus(error)) {
    0 -> (error.cause ?: error).let {
        it is IOException && it !is SSLHandshakeException && it !is SSLPeerUnverifiedException
    }
    408, DesktopPausedStatus, 425, 429, 500, in 502..504, in 520..524, 530 -> true
    else -> false
}

internal data class RejectedDesktopFrame(val layout: String?, val receivedAt: Long, val frameAt: Long?) {
    fun supersededBy(nextLayout: String, nextReceivedAt: Long, nextFrameAt: Long?): Boolean {
        if (layout != nextLayout) return true
        return if (frameAt != null && nextFrameAt != null) nextFrameAt > frameAt else nextReceivedAt > receivedAt
    }
}

/** Poll single frames until another stream attempt is due. */
internal class DesktopStreamRetry(supported: Boolean) {
    private var nextAt = if (supported) 0L else Long.MAX_VALUE
    private val backoff = DesktopBackoff()
    private var firstFrameAt: Long? = null
    val streamReady: Boolean get() = firstFrameAt != null

    fun due(now: Long) = now >= nextAt
    fun waitSeconds(now: Long) = ((nextAt - now).coerceAtLeast(0) + 999L) / 1000L
    // Leave time for a single frame, but don't let polling hold the next stream attempt for a minute.
    fun pollBudgetMs(now: Long): Long? = if (nextAt == Long.MAX_VALUE) null else (nextAt - now).coerceAtLeast(3_000L)
    fun received(now: Long) {
        val first = firstFrameAt ?: now.also { firstFrameAt = it }
        if (now - first >= 10_000L) backoff.reset()
    }
    fun unsupported() { nextAt = Long.MAX_VALUE }
    fun interrupted(now: Long) {
        firstFrameAt = null
        nextAt = now + backoff.nextDelay()
    }
}

/** Request-to-request pacing, including the capture, transfer and decode time. */
internal fun nextFrameDelay(startMs: Long, nowMs: Long, fps: Int): Long {
    val period = (1000L + fps - 1) / fps
    return (period - (nowMs - startMs)).coerceAtLeast(0)
}

/** A two-second rolling count of decoded frames. Both methods run on the UI dispatcher. */
internal class ReceivedFrameRate(private val startMs: Long) {
    private val arrivals = ArrayDeque<Long>()

    fun record(nowMs: Long) {
        prune(nowMs)
        arrivals.addLast(nowMs)
    }

    fun fps(nowMs: Long): Float? {
        prune(nowMs)
        val window = (nowMs - startMs).coerceAtMost(2000L)
        return if (window < 1000L) null else arrivals.size * 1000f / window
    }

    private fun prune(nowMs: Long) {
        while (arrivals.isNotEmpty() && arrivals.first() <= nowMs - 2000L) arrivals.removeFirst()
    }
}
