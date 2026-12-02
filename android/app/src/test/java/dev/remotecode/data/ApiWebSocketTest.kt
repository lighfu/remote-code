package dev.remotecode.data

import java.io.IOException
import okhttp3.OkHttpClient
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class ApiWebSocketTest {
    @Test fun terminalUsesTheCurrentServerWhileEventsKeepTheirPinnedRoute() {
        val client = OkHttpClient.Builder().addInterceptor { throw IOException("offline") }.build()
        val active = ServerConfig("http://127.0.0.1:8001", "active", "PC")
        val pinned = ServerConfig("http://127.0.0.1:8002", "pinned", "PC", "access-id", "access-secret")
        val api = Api(client, testAppStrings).apply { server = active }
        val listener = object : WebSocketListener() {}
        val sockets = mutableListOf<WebSocket>()
        try {
            val terminal = api.openSocket("/api/terminals/pty/ws", listener).also(sockets::add).request()
            val events = api.openSocket("/api/events", listener, target = pinned).also(sockets::add).request()
            assertEquals(8001, terminal.url.port)
            assertEquals("/api/terminals/pty/ws", terminal.url.encodedPath)
            assertEquals("Bearer active", terminal.header("Authorization"))
            assertNull(terminal.header("CF-Access-Client-Id"))
            assertEquals(8002, events.url.port)
            assertEquals("/api/events", events.url.encodedPath)
            assertEquals("Bearer pinned", events.header("Authorization"))
            assertEquals("access-id", events.header("CF-Access-Client-Id"))
            assertEquals("access-secret", events.header("CF-Access-Client-Secret"))
        } finally {
            sockets.forEach(WebSocket::cancel)
            client.dispatcher.executorService.shutdown()
        }
    }
}
