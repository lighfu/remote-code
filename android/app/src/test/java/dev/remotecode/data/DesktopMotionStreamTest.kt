package dev.remotecode.data

import java.io.IOException
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import okhttp3.Protocol
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okio.ByteString
import org.junit.Assert.*
import org.junit.Test

class DesktopMotionStreamTest {
    @Test fun callbacksBeforeTheFactoryReturnsPreserveTheHandshakeState() {
        val opened = TestSocket { open() }
        val ready = opened.stream()
        assertTrue(ready.ready)
        ready.close()

        val closed = TestSocket { disconnect() }
        assertFalse(closed.stream().ready)
        assertTrue(closed.cancelled)
    }

    private val move = DesktopInput("moveBy", DesktopPoint(0.125, -0.25))

    @Test fun motionWritesAreOrderedWhileEarlierRepliesArePending() = runBlocking {
        val socket = TestSocket()
        val stream = socket.stream()
        assertFalse(stream.ready)
        socket.open()
        assertTrue(stream.ready)

        val first = async(start = CoroutineStart.UNDISPATCHED) { stream.send("all", "layout", move, 5L) }
        val second = async(start = CoroutineStart.UNDISPATCHED) {
            stream.send("all", "layout", DesktopInput("cursorScroll", delta = -1), 7L)
        }
        assertFalse(first.isCompleted)
        assertFalse(second.isCompleted)
        val writes = socket.writes.map { AppJson.parseToJsonElement(it).jsonObject }
        assertEquals(listOf(1L, 2L), writes.map { it.getValue("sequence").jsonPrimitive.long })
        assertEquals(move.payload("all", "layout", 5L), JsonObject(writes[0] - "sequence"))
        assertEquals("cursorScroll", writes[1].getValue("type").jsonPrimitive.content)

        socket.reply("""{"sequence":1,"revision":0}""")
        assertEquals(0L, first.await())
        assertFalse(second.isCompleted)
        socket.reply("""{"sequence":2,"revision":8}""")
        assertEquals(8L, second.await())
        stream.close()
    }

    @Test fun aRejectedMotionFailsPendingRequestsAndCannotBeReplayed() = runBlocking {
        val socket = TestSocket()
        val expired = DesktopFrameExpired("Wait for a fresh frame")
        val stream = socket.stream(responseError = { status, detail ->
            assertEquals(409, status)
            assertEquals("Desktop frame has expired", detail)
            expired
        })
        socket.open()
        val first = async(start = CoroutineStart.UNDISPATCHED) { runCatching { stream.send("all", "layout", move, 5L) } }
        val second = async(start = CoroutineStart.UNDISPATCHED) { runCatching { stream.send("all", "layout", move, 5L) } }
        socket.reply("""{"sequence":1,"status":409,"error":"Desktop frame has expired"}""")
        assertTrue(first.await().exceptionOrNull() is DesktopFrameExpired)
        assertTrue(second.await().exceptionOrNull() is DesktopFrameExpired)
        assertFalse(stream.ready)
        assertTrue(socket.cancelled)
        assertTrue(runCatching { stream.send("all", "layout", move, 5L) }.exceptionOrNull() is DesktopFrameExpired)
        assertEquals(2, socket.writes.size)
    }

    @Test fun aChangedServerInvalidatesTheReplyAndClosesTheSocket() = runBlocking {
        val socket = TestSocket()
        val changed = ApiException("Server changed")
        var current = true
        val stream = socket.stream(checkTarget = { if (!current) throw changed })
        socket.open()
        val sent = async(start = CoroutineStart.UNDISPATCHED) { runCatching { stream.send("all", "layout", move, 5L) } }
        current = false
        socket.reply("""{"sequence":1,"revision":3}""")
        assertEquals(changed.message, sent.await().exceptionOrNull()?.message)
        assertFalse(stream.ready)
        assertTrue(socket.cancelled)
    }

    @Test fun pendingMotionsAreBoundedAndAnOutOfOrderReplyClosesTheSocket() = runBlocking {
        val socket = TestSocket()
        val stream = socket.stream()
        socket.open()
        val waiting = List(DesktopMotionStream.MaxPending) {
            async(start = CoroutineStart.UNDISPATCHED) { runCatching { stream.send("all", "layout", move, 5L) } }
        }
        assertTrue(runCatching { stream.send("all", "layout", move, 5L) }.exceptionOrNull() is IOException)
        assertEquals(DesktopMotionStream.MaxPending, socket.writes.size)
        socket.reply("""{"sequence":2,"revision":5}""")
        for (reply in waiting) assertTrue(reply.await().exceptionOrNull() is IOException)
        assertTrue(socket.cancelled)
    }

    private class TestSocket(private val beforeReturn: TestSocket.() -> Unit = {}) : WebSocket, WebSocket.Factory {
        private lateinit var handshake: Request
        private lateinit var listener: WebSocketListener
        val writes = mutableListOf<String>()
        var cancelled = false
            private set

        fun stream(checkTarget: () -> Unit = {}, responseError: (Int, String?) -> Exception = ::apiError) =
            DesktopMotionStream(this, Request.Builder().url("https://example.test/api/desktop/motion").build(),
                checkTarget, responseError)

        fun open() = listener.onOpen(this, Response.Builder().request(handshake).protocol(Protocol.HTTP_1_1)
            .code(101).message("Switching Protocols").build())

        fun reply(text: String) = listener.onMessage(this, text)

        fun disconnect() = listener.onClosed(this, 1000, "")

        override fun newWebSocket(request: Request, listener: WebSocketListener): WebSocket {
            handshake = request
            this.listener = listener
            beforeReturn()
            return this
        }

        override fun request() = handshake
        override fun queueSize() = 0L
        override fun send(text: String) = writes.add(text)
        override fun send(bytes: ByteString) = false
        override fun close(code: Int, reason: String?) = false
        override fun cancel() { cancelled = true }

        companion object {
            fun apiError(status: Int, detail: String?) = ApiException(detail ?: "HTTP $status", status)
        }
    }
}
