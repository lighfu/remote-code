package dev.remotecode.data

import java.io.IOException
import java.net.SocketTimeoutException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.withTimeoutOrNull
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString

internal class DesktopMotionStream(
    factory: WebSocket.Factory,
    request: Request,
    private val checkTarget: () -> Unit,
    private val responseError: (Int, String?) -> Exception,
) {
    @Serializable
    private data class Reply(val sequence: Long, val revision: Long? = null, val status: Int? = null, val error: String? = null)

    private class Pending(val sequence: Long, val reply: CompletableDeferred<Long> = CompletableDeferred())

    private val lock = Any()
    private val pending = ArrayDeque<Pending>()
    private var socket: WebSocket? = null
    private var opened = false
    private var failure: Exception? = null
    private var sequence = 0L

    val ready: Boolean get() = synchronized(lock) { opened && failure == null }

    init {
        val connection = factory.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                synchronized(lock) {
                    if (failure != null) return
                    socket = webSocket
                    opened = true
                }
            }

            override fun onMessage(webSocket: WebSocket, text: String) = receive(text)

            override fun onMessage(webSocket: WebSocket, bytes: ByteString) = fail(invalidReply())

            override fun onClosing(webSocket: WebSocket, code: Int, reason: String) = close()

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) = close()

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                val status = response?.code
                fail(if (status != null && status >= 300) responseError(status, null)
                    else IOException("Desktop motion connection failed", t))
            }
        })
        val disconnected = synchronized(lock) {
            if (failure == null) socket = connection
            failure != null
        }
        if (disconnected) connection.cancel()
    }

    suspend fun send(display: String, layout: String, input: DesktopInput, frameAt: Long?): Long? {
        require(input.type in MotionTypes)
        require(frameAt != null && frameAt > 0)
        validateTarget()
        // Enqueue before the first suspension. An earlier caller can wait for its reply while
        // later callers send, and the lock keeps writes and their sequence numbers in order.
        val (ack, sent) = synchronized(lock) {
            failure?.let { throw it }
            val connection = socket?.takeIf { opened } ?: throw IOException("Desktop motion connection is not open")
            if (pending.size >= MaxPending) throw IOException("Too many desktop motions waiting for replies")
            val request = Pending(++sequence)
            val payload = buildJsonObject {
                for ((key, value) in input.payload(display, layout, frameAt)) put(key, value)
                put("sequence", request.sequence)
            }
            pending.addLast(request)
            request.reply to connection.send(payload.toString())
        }
        if (!sent) {
            val error = IOException("Desktop motion connection rejected a write")
            fail(error)
            throw error
        }
        val revision = try {
            withTimeoutOrNull(AckTimeoutMs) { ack.await() } ?: run {
                val error = SocketTimeoutException("Desktop motion reply timed out")
                fail(error)
                throw error
            }
        } catch (e: CancellationException) {
            close()
            throw e
        }
        validateTarget()
        return revision
    }

    fun close() = fail(IOException("Desktop motion connection closed"))

    private fun validateTarget() {
        try {
            checkTarget()
        } catch (e: ApiException) {
            fail(e)
            throw e
        }
    }

    private fun receive(text: String) {
        val reply = text.takeIf { it.length <= MaxReplyChars }
            ?.let { runCatching { AppJson.decodeFromString<Reply>(it) }.getOrNull() }
        val revision = reply?.revision
        val status = reply?.status
        if (reply == null || (status == null && (revision == null || revision < 0 || reply.error != null)) ||
            (status != null && (status !in 400..599 || revision != null))) {
            fail(invalidReply())
            return
        }
        val request = synchronized(lock) {
            if (failure != null) return
            val first = pending.firstOrNull()?.takeIf { it.sequence == reply.sequence }
            if (first != null && status == null) pending.removeFirst()
            first
        }
        when {
            request == null -> fail(invalidReply())
            status != null -> fail(responseError(status, reply.error))
            else -> request.reply.complete(checkNotNull(revision))
        }
    }

    private fun fail(error: Exception) {
        val (connection, requests) = synchronized(lock) {
            if (failure != null) return
            failure = error
            val current = socket
            socket = null
            val waiting = pending.toList()
            pending.clear()
            current to waiting
        }
        connection?.cancel()
        for (request in requests) request.reply.completeExceptionally(error)
    }

    private fun invalidReply() = IOException("Invalid desktop motion reply")

    companion object {
        const val MaxPending = 8
        private const val AckTimeoutMs = 3_000L
        private const val MaxReplyChars = 4096
        private val MotionTypes = setOf("moveBy", "cursorDragMove", "cursorScroll")
    }
}
