package dev.remotecode.data

import java.io.IOException
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Proxy
import okhttp3.Call
import okhttp3.Connection
import okhttp3.EventListener
import okhttp3.Handshake
import okhttp3.Protocol

internal class HttpTrace(private val now: () -> Long = System::nanoTime) : EventListener() {
    private val created = now()
    private var dispatched: Long? = null
    private var callStarted: Long? = null
    private var dnsStarted: Long? = null
    private var connectStarted: Long? = null
    private var tlsStarted: Long? = null
    private var acquired: Long? = null
    private var dns: Long? = null
    private var connect: Long? = null
    private var tls: Long? = null

    @Synchronized fun dispatched() { dispatched = now() }
    @Synchronized override fun callStart(call: Call) { callStarted = now() }
    @Synchronized override fun dnsStart(call: Call, domainName: String) { dns = dns ?: 0L; dnsStarted = now() }
    @Synchronized override fun dnsEnd(call: Call, domainName: String, inetAddressList: List<InetAddress>) { dnsStarted?.let { dns = (dns ?: 0L) + (now() - it) }; dnsStarted = null }
    @Synchronized override fun connectStart(call: Call, inetSocketAddress: InetSocketAddress, proxy: Proxy) { connect = connect ?: 0L; connectStarted = now() }
    @Synchronized override fun secureConnectStart(call: Call) { tls = tls ?: 0L; tlsStarted = now() }
    @Synchronized override fun secureConnectEnd(call: Call, handshake: Handshake?) { tlsStarted?.let { tls = (tls ?: 0L) + (now() - it) }; tlsStarted = null }
    @Synchronized override fun connectEnd(call: Call, inetSocketAddress: InetSocketAddress, proxy: Proxy, protocol: Protocol?) { finishConnect() }
    @Synchronized override fun connectFailed(call: Call, inetSocketAddress: InetSocketAddress, proxy: Proxy, protocol: Protocol?, ioe: IOException) { finishConnect() }
    @Synchronized override fun connectionAcquired(call: Call, connection: Connection) { acquired = now() }

    private fun finishConnect() { connectStarted?.let { connect = (connect ?: 0L) + (now() - it) }; connectStarted = null }

    @Synchronized fun snapshot(): NetTiming = NetTiming(
        headersMs = 0, bodyMs = 0,
        queueMs = dispatched?.let { ((it - created) / 1_000_000).coerceAtLeast(0) },
        dnsMs = dns?.div(1_000_000),
        connectMs = connect?.div(1_000_000),
        tlsMs = tls?.div(1_000_000),
        connectionWaitMs = acquired?.let { ((it - (callStarted ?: created) - (dns ?: 0L) - (connect ?: 0L)) / 1_000_000).coerceAtLeast(0) },
        reusedConnection = acquired?.let { connect == null },
    )
}

internal val HttpTraceFactory = EventListener.Factory { call -> call.request().tag(HttpTrace::class.java) ?: EventListener.NONE }
