package dev.remotecode.data

import dev.remotecode.R
import dev.remotecode.i18n.appString
import android.content.Context
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.longOrNull
import okhttp3.OkHttpClient
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit

sealed interface ConnState {
    data object Idle : ConnState
    data object Connecting : ConnState
    data object Connected : ConnState
    data class Failed(val message: String) : ConnState
}

data class Timeline(
    val entries: List<Entry> = emptyList(),
    val loaded: Boolean = false,
    val loading: Boolean = false,
    val error: String? = null,
    internal val retryableError: Boolean = false,
)

data class EntryEvent(val sessionId: String, val entry: Entry, val server: ServerConfig)

internal data class ComposerDeliveryEvent(val sessionId: String, val clientMessageId: String, val accepted: Boolean, val server: ServerConfig)

private inline fun <reified T> JsonObject.eventPayload(name: String): T = AppJson.decodeFromJsonElement(this[name]!!)

/** アプリ全体で接続と会話状態を共有する。 */
class Repository(context: Context, private val scope: CoroutineScope) {
    private data class ReadKey(val server: ConnectionIdentity?, val operation: String)
    private val reads = SharedRequests<ReadKey>(scope)
    private val timelineSync = TimelineSync()
    val api = Api(OkHttpClient.Builder()
        .dns(networkScopedDns(context))
        .connectTimeout(8, TimeUnit.SECONDS)
        .readTimeout(60, TimeUnit.SECONDS)
        .pingInterval(20, TimeUnit.SECONDS)
        .eventListenerFactory(HttpTraceFactory)
        .build())
    private val currentConnection get() = api.server?.connectionIdentity()
    internal fun serverAt(identity: ConnectionIdentity?) = api.server?.takeIf { it.connectionIdentity() == identity }
    private val apiIdentity = MutableStateFlow<ConnectionIdentity?>(null)
    internal val activeServerIdentity = apiIdentity.asStateFlow()
    private val detailEvents = MutableSharedFlow<DetailChange>(extraBufferCapacity = 16, onBufferOverflow = BufferOverflow.DROP_OLDEST)
    internal fun detailChanges(id: String, field: SessionDetailField) =
        detailEvents.filter { change -> session(id)?.let { change.affects(it, field) } == true }.map { Unit }

    private fun detailChanged(id: String, fields: Set<SessionDetailField>, cwd: String?) {
        if (fields.isNotEmpty()) detailEvents.tryEmit(DetailChange(id, cwd, fields))
    }

    private val gitSnapshots = GitSnapshots(scope)
    val git: StateFlow<Map<String, GitStatus>> = gitSnapshots.values
    val settingsStore = SettingsStore(context)

    private val _settings = MutableStateFlow<AppSettings?>(null)
    val settings: StateFlow<AppSettings?> = _settings.asStateFlow()

    internal fun activeHost(token: String?): ServerConfig? =
        _settings.value?.server?.takeIf { it.token == token && api.server?.token == token }

    private val sessionSnapshots = SessionSnapshots(gitSnapshots::forget)
    val sessions: StateFlow<List<SessionInfo>> = sessionSnapshots.values

    private val _conn = MutableStateFlow<ConnState>(ConnState.Idle)
    val connection: StateFlow<ConnState> = _conn.asStateFlow()

    private val _route = MutableStateFlow<String?>(null)
    val route: StateFlow<String?> = _route.asStateFlow()

    private val _meta = MutableStateFlow<Meta?>(null)
    val meta: StateFlow<Meta?> = _meta.asStateFlow()
    private val metadataRefresh = MetadataRefresh()

    private inline fun <T : Any> applyOnServer(identity: ConnectionIdentity?, apply: () -> T): T? =
        synchronized(this) { if (currentConnection == identity) apply() else null }

    private suspend inline fun <T> applyAfterCall(call: () -> T, at: ConnectionIdentity? = currentConnection, apply: (T) -> Unit) {
        call().let { result -> applyOnServer(at) { apply(result) } }
    }

    private suspend inline fun withReadTarget(expected: ServerConfig?, read: (ServerConfig, ConnectionIdentity) -> Unit) {
        val target = expected ?: api.server ?: return
        val identity = target.connectionIdentity()
        if (serverAt(identity) != null) read(target, identity)
    }

    /** インストール後も再接続せず、利用可能なプロバイダーを更新する。 */
    suspend fun refreshMeta(expectedServer: ServerConfig? = null, fresh: Boolean = false) = withReadTarget(expectedServer) { target, identity ->
        val ticket = metadataRefresh.ticket(fresh)
        reads.run(ReadKey(identity, "meta:$ticket")) {
            val next = api.check(target)
            val accepted = metadataRefresh.publish(ticket) { applyOnServer(identity) { _meta.value = next } }
            if (accepted != null) rememberPublicUrl(target, next.publicUrl)
        }
    }

    private val _usage = MutableStateFlow<UsageInfo?>(null)
    val usage: StateFlow<UsageInfo?> = _usage.asStateFlow()

    suspend fun refreshUsage(force: Boolean = false, expectedServer: ServerConfig? = null, live: Boolean = false) = withReadTarget(expectedServer) { target, server ->
        reads.run(ReadKey(server, usageEndpoint(force, live))) {
            runCatching { api.usage(force, expectedServer = target, live = live) }.onSuccess { usage ->
                applyOnServer(server) { _usage.update { mergeUsage(it, usage) } }
            }
        }
    }

    /** 選択画面用の永続キャッシュ。 */
    private val modelPrefs = context.getSharedPreferences("models_cache", Context.MODE_PRIVATE)
    private val _models = MutableStateFlow<Map<String, List<ModelOption>>>(emptyMap())
    val models: StateFlow<Map<String, List<ModelOption>>> = _models.asStateFlow()
    private val modelRefresh = ModelRefresh()

    private fun loadCachedModels(server: ServerConfig?): Map<String, List<ModelOption>> {
        val id = server?.pairedServerId() ?: return emptyMap()
        return Providers.all.mapNotNull { provider ->
            val saved = modelPrefs.getString("$id:$provider", null) ?: return@mapNotNull null
            saved.decodeJsonOrNull<List<ModelOption>>()?.let { provider to it }
        }.toMap()
    }

    /** 接続先別に 10 分再利用。force は再取得。 */
    suspend fun refreshModels(provider: String, force: Boolean = false) {
        val target = api.server ?: return
        val server = target.connectionIdentity()
        if (!modelRefresh.needed(server, provider, force)) return
        reads.run(ReadKey(server, "models:$provider:$force")) {
            if (!modelRefresh.needed(server, provider, force)) return@run
            applyAfterCall({ api.models(provider, expectedServer = target) }, at = server) { list ->
                modelRefresh.fetched(server, provider)
                _models.update { it + (provider to list) }
                modelPrefs.edit().putString("${target.pairedServerId()}:$provider", AppJson.encodeToString(list)).apply()
            }
        }
    }

    private val btwSnapshots = BtwSnapshots(scope)
    val btw: StateFlow<Map<String, List<BtwItem>>> = btwSnapshots.values

    suspend fun loadBtw(sessionId: String, force: Boolean = false) {
        val server = currentConnection
        readOrNull {
            btwSnapshots.load(sessionId, server, { connection.value is ConnState.Connected }, force) {
                val list = api.btwList(sessionId)
                if (currentConnection != server) throw CancellationException(appString(R.string.core_server_changed))
                list
            }
        }
    }

    suspend fun askBtw(sessionId: String, question: String) =
        applyAfterCall({ api.btwAsk(sessionId, question) }) { btwSnapshots.receive(sessionId, it) }

    /** 削除後、配信待ちの古い問答を再表示しない。 */
    suspend fun removeBtw(sessionId: String, itemId: String? = null) =
        applyAfterCall({ api.btwRemove(sessionId, itemId) }) { btwSnapshots.remove(sessionId, itemId) }

    private val _events = MutableSharedFlow<EntryEvent>(extraBufferCapacity = 64)
    val events: SharedFlow<EntryEvent> = _events
    private val _composerDeliveries = MutableSharedFlow<ComposerDeliveryEvent>(extraBufferCapacity = 16)
    internal val composerDeliveries = _composerDeliveries.asSharedFlow()

    /** 通知の抑制対象。 */
    val visibleSession = MutableStateFlow<String?>(null)
    val appForeground = MutableStateFlow(false)
    private data class SessionWatch(val id: String, val server: ConnectionIdentity, val cwd: String? = null)

    private val holders = ConcurrentHashMap.newKeySet<String>()
    private var socket: EventSocket? = null
    private var retryJob: Job? = null
    private var attempt = 0
    private var candidateIndex = 0

    init {
        scope.launch {
            settingsStore.settings.collect(::applySettings)
        }
        val foregroundSession = combine(visibleSession, appForeground, _conn, sessions, apiIdentity) { id, foreground, connection, sessions, server ->
            if (!foreground || connection !is ConnState.Connected || server == null) null
            else sessions.firstOrNull { it.id == id }?.let { it to server }
        }
        scope.launch {
            foregroundSession.map { it?.let { (session, server) -> SessionWatch(session.id, server, session.cwd) } }
                .pollForegroundSession(
                    intervalMs = { if (session(it.id)?.isRunning == true) 10_000L else 30_000L },
                    changes = { detailChanges(it.id, SessionDetailField.Git) },
                ) { watch, changed ->
                    if (changed) gitSnapshots.invalidate(watch.id)
                    refreshGit(watch.id, force = changed)
                }
        }
        scope.launch {
            foregroundSession.map { active ->
                active?.takeIf { it.first.provider == Providers.CODEX }?.let { (session, server) -> SessionWatch(session.id, server) }
            }.pollForegroundSession(intervalMs = { 30_000 }, changes = { detailChanges(it.id, SessionDetailField.Context) }) { watch, _ ->
                val target = serverAt(watch.server) ?: return@pollForegroundSession
                // ローカル記録の増分を読み、利用量・キャッシュを session 配信で受け取る。
                api.contextDetail(watch.id, expectedServer = target)
            }
        }
        scope.launch {
            combine(appForeground, _conn, apiIdentity, _meta) { foreground, connection, server, meta ->
                val rates = meta?.usdRates
                if (foreground && connection is ConnState.Connected && server != null && rates != null) {
                    server to (rates.size > 2)
                } else null
            }.pollForegroundSession(
                // The PC can finish its first exchange-rate fetch after the WebSocket connects.
                intervalMs = { (_, hasRates) -> if (hasRates) 30 * 60_000L else 5 * 60_000L },
                initialDelayMs = { (_, hasRates) -> if (hasRates) 30 * 60_000L else 15_000L },
            ) { (server, _), _ ->
                val target = serverAt(server) ?: throw CancellationException()
                refreshMeta(target)
            }
        }
    }

    @Synchronized
    private fun applySettings(settings: AppSettings) {
        val previous = _settings.value?.server
        val next = settings.server
        val serverChanged = previous?.token != next?.token || previous?.url != next?.url
        if (serverChanged) {
            closeSocket()
            candidateIndex = 0
            attempt = 0
            if (previous?.token != next?.token) {
                visibleSession.value = null
                _models.value = loadCachedModels(next)
            }
            sessionSnapshots.reset(dropValues = true)
            _meta.value = null
            _usage.value = null
            btwSnapshots.reset(dropValues = true)
            modelRefresh.clear()
            timelineSync.reset(dropValues = true)
            gitSnapshots.reset(dropValues = true)
        }
        _settings.value = settings
        if (previous == next) return
        applyServer()
        if (holders.isNotEmpty() && (serverChanged || _conn.value !is ConnState.Connected)) reconnectNow()
    }

    /** Publish the selected route and tell the retry loop if it is still trying alternatives. */
    private fun applyServer(): Boolean {
        val server = _settings.value?.server
        val candidates = server?.candidates.orEmpty()
        val slot = if (server == null) 0 else candidateIndex % candidates.size
        api.server = server?.copy(url = candidates[slot])
        apiIdentity.value = currentConnection
        return slot != 0
    }

    private suspend fun rememberPublicUrl(source: ServerConfig, url: String) {
        val current = _settings.value?.server ?: return
        val normalized = url.trimEnd('/')
        if (current.token == source.token && isPublicUrl(normalized) && normalized != current.publicUrl.trimEnd('/')) {
            settingsStore.savePublicUrl(source.token, normalized)
        }
    }

    fun acquire(reason: String) {
        holders.add(reason)
        connect()
    }

    fun release(reason: String) {
        holders.remove(reason)
        // 短い画面離脱では切断しない。
        if (holders.isEmpty()) after(30_000) { if (holders.isEmpty()) closeSocket() }
    }

    fun reconnectNow() = connect(restart = true)

    @Synchronized
    private fun connect(restart: Boolean = false) {
        if (restart) {
            attempt = 0
            closeSocket()
        }
        val cfg = api.server ?: return
        if (socket?.config == cfg) return
        retryJob?.cancel()
        _conn.value = ConnState.Connecting
        NetLog.socket("connecting", true, "${routeLabel(cfg.url)} · ${cfg.url}")
        socket = EventSocket(cfg)
    }

    @Synchronized
    private fun closeSocket() {
        retryJob?.cancel()
        socket?.connection?.cancel()
        socket = null
        _route.value = null
        _conn.value = ConnState.Idle
    }

    private fun scheduleRetry(soon: Boolean = false) {
        if (holders.isEmpty() || api.server == null) return
        retryJob?.cancel()
        // サーバー復帰を検知できるよう、再試行間隔を制限する。
        val wait = if (soon) 300L else listOf(1_000L, 2_000L, 3_000L, 5_000L, 8_000L)[attempt.coerceAtMost(4)]
        if (!soon) attempt++
        retryJob = after(wait) { connect() }
    }

    private fun after(waitMs: Long, action: () -> Unit) = scope.launch {
        delay(waitMs)
        action()
    }

    private inner class EventSocket(val config: ServerConfig) : WebSocketListener() {
        val connection = api.openSocket("/api/events", this, target = config)

        private inline fun whileCurrent(stale: () -> Unit = {}, action: () -> Unit) = synchronized(this@Repository) {
            if (socket === this) action() else stale()
        }

        private inline fun lost(reason: () -> String, after: (String) -> Unit) = whileCurrent {
            socket = null
            val message = reason()
            _conn.value = ConnState.Failed(message)
            _route.value = null
            after(message)
        }

        override fun onOpen(webSocket: WebSocket, response: Response) {
            whileCurrent(stale = { webSocket.cancel(); return }) {
                sessionSnapshots.reset()
                timelineSync.reset()
                btwSnapshots.reset()
                gitSnapshots.reset()
                attempt = 0
                _route.value = config.url
                _conn.value = ConnState.Connected
            }
            NetLog.socket("connected", true, routeLabel(config.url))
            scope.launch { refreshAfterConnect(config) }
        }

        override fun onMessage(webSocket: WebSocket, text: String) {
            if (synchronized(this@Repository) { socket !== this }) return
            runCatching {
                val obj = AppJson.parseToJsonElement(text).jsonObject
                val type = obj.str("type") ?: "?"
                val note = if (type == "entry") (obj["entry"] as? JsonObject)?.str("kind") else null
                NetLog.event(type, text.length.toLong(), note, body = text)
                whileCurrent { handle(type, obj, config) }
            }
        }

        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) = lost(reason = {
            when {
                response?.code == 401 -> appString(R.string.core_token_invalid)
                response.isCloudflareForbidden -> appString(R.string.core_access_denied)
                config.url.contains("trycloudflare.com") -> appString(R.string.core_public_url_unreachable)
                else -> appString(R.string.core_route_connection_error, routeLabel(config.url), t.message ?: appString(R.string.core_connection_lost))
            }
        }) { message ->
            NetLog.socket("failed", false, message)
            if (response?.code == 401) return@lost
            candidateIndex++
            scheduleRetry(soon = applyServer())
        }

        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) =
            lost(reason = { appString(R.string.core_connection_closed) }) {
                NetLog.socket("closed", false, appString(R.string.core_connection_closed_code, code))
                scheduleRetry()
            }
    }

    private suspend fun refreshAfterConnect(source: ServerConfig) = coroutineScope {
        if (serverAt(source.connectionIdentity()) == null) return@coroutineScope
        launch { runCatching { refreshMeta(source) } }
        launch { refreshUsage(expectedServer = source) }
        // 表示中の会話を先に復元する。
        visibleSession.value?.let { id ->
            launch { loadTimeline(id, force = true, expectedServer = source) }
            if (btw.value.containsKey(id)) launch { loadBtw(id) }
        }
        launch {
            val crash = dev.remotecode.RemoteCodeApp.instance.crashFile
            if (crash.exists()) runCatching { api.reportCrash(crash.readText()) }.onSuccess { crash.delete() }
        }
    }

    private fun handle(type: String, obj: JsonObject, source: ServerConfig) {
        when (type) {
            "hello" -> sessionSnapshots.replaceFromSocket(obj.eventPayload("sessions"))
            "session" -> {
                val s = obj.eventPayload<SessionInfo>("session")
                val previous = if (s.id == visibleSession.value) session(s.id) else null
                sessionSnapshots.receive(s)
                if (previous != null) detailChanged(s.id, changedDetails(previous, s), s.cwd)
            }
            "usage" -> {
                val p = obj.str("provider") ?: return
                val u = obj.eventPayload<ProviderUsage>("usage")
                val incoming = when (p) {
                    "codex" -> UsageInfo(codex = u)
                    "antigravity" -> UsageInfo(antigravity = u)
                    else -> UsageInfo(claude = u)
                }
                _usage.update { mergeUsage(it, incoming) }
            }
            "url" -> {
                val url = obj.str("url") ?: return
                scope.launch { rememberPublicUrl(source, url) }
            }
            "session_removed" -> {
                val id = obj.str("id") ?: return
                sessionSnapshots.remove(id)
                timelineSync.forget(id)
                btwSnapshots.forget(id)
            }
            else -> handleSessionEvent(type, obj, source)
        }
    }

    private fun handleSessionEvent(type: String, obj: JsonObject, source: ServerConfig) {
        val sid = obj.str("sessionId") ?: return
        val timelineRevision = obj.primitiveField("timelineRevision")?.longOrNull
        when (type) {
            "session_details" -> {
                val names = (obj["fields"] as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull }.orEmpty()
                detailChanged(sid, SessionDetailField.entries.filterTo(mutableSetOf()) { it.wireName in names }, obj.str("cwd"))
            }
            "btw" -> btwSnapshots.receive(sid, obj.eventPayload("item"))
            "btw_removed" -> btwSnapshots.remove(sid, obj.str("itemId"))
            "composer_delivery" -> {
                val id = obj.str("clientMessageId") ?: return
                val accepted = when (obj.str("status")) {
                    "accepted" -> true
                    "rejected" -> false
                    else -> return
                }
                _composerDeliveries.tryEmit(ComposerDeliveryEvent(sid, id, accepted, source))
            }
            "entries_removed" -> {
                if (!timelineSync.invalidate(sid, timelineRevision, obj.str("fromId"))) return
                if (visibleSession.value == sid) {
                    scope.launch {
                        if (visibleSession.value == sid) loadTimeline(sid, expectedServer = source)
                    }
                }
            }
            "entry" -> {
                val e = obj.eventPayload<Entry>("entry")
                timelineSync.receive(sid, timelineRevision, TimelineChange.Put(e))
                if (visibleSession.value == sid) detailChanged(sid, entryDetails(e), session(sid)?.cwd)
                if (e.isPendingAsk || e.kind == "result" || e.kind == "user" && e.clientMessageId != null) {
                    _events.tryEmit(EntryEvent(sid, e, source))
                }
            }
            "delta" -> {
                val eid = obj.str("entryId") ?: return
                val field = obj.str("field") ?: "text"
                val text = obj.str("text") ?: return
                timelineSync.receive(sid, timelineRevision, TimelineChange.Append(eid, field, text))
            }
        }
    }

    fun session(id: String): SessionInfo? = sessions.value.firstOrNull { it.id == id }

    internal suspend fun openAgentChat(id: String, provider: String, entry: Entry, target: ServerConfig): SessionInfo {
        val started = sessionSnapshots.beginRead()
        val child = api.openAgentChat(id, provider, entry.id, entry.title, target)
        return applyOnServer(target.connectionIdentity()) {
            sessionSnapshots.applyRead(started, child)
            // Opening a mirror can hydrate it even when the earlier view cached an empty timeline.
            timelineSync.invalidate(child.id, null)
            child
        } ?: throw ApiException(appString(R.string.core_server_changed))
    }

    suspend fun refreshGit(id: String, force: Boolean = false) {
        val server = currentConnection ?: return
        val cwd = session(id)?.cwd ?: return
        if (connection.value !is ConnState.Connected) return
        gitSnapshots.load(id, server, cwd, force,
            valid = { currentConnection == server && session(id)?.cwd == cwd },
            fetch = { api.gitStatus(id, force) },
        )
    }

    suspend fun gitAction(
        id: String, action: String, paths: List<String> = emptyList(), message: String = "", branch: String = "",
        remote: String? = null, setUpstream: Boolean = false,
    ): GitActionResult {
        if (action !in setOf("stage", "unstage", "commit", "push", "fetch", "pull", "checkout", "branch")) throw ApiException(appString(R.string.core_git_action_invalid))
        val server = currentConnection ?: throw ApiException(appString(R.string.core_server_not_configured))
        val cwd = session(id)?.cwd ?: throw ApiException(appString(R.string.core_session_not_found))
        if (connection.value !is ConnState.Connected) throw ApiException(appString(R.string.core_connect_before_action))
        gitSnapshots.invalidate(id)
        try {
            // 書き込みは共有・再送しない。
            return api.gitAction(id, action, paths, message, branch, remote, setUpstream, cwd = cwd)
        } finally {
            if (currentConnection == server && session(id)?.cwd == cwd) {
                gitSnapshots.invalidate(id)
                refreshGit(id, force = true)
            }
        }
    }

    @Synchronized fun timeline(id: String): StateFlow<Timeline> = timelineSync.timeline(id)

    suspend fun loadTimeline(
        id: String, force: Boolean = false, retryTransientErrors: Boolean = false, expectedServer: ServerConfig? = null,
    ) {
        val target = expectedServer ?: api.server ?: return
        val server = target.connectionIdentity()
        val flow = synchronized(this) { timelineSync.timeline(id) }
        fun activeTimeline() = currentConnection == server && timelineSync[id] === flow
        fun socketHistoryCurrent(): Boolean? =
            if (flow.value.error == null && connection.value is ConnState.Connected) timelineSync.isCurrent(id) else null
        fun shouldRetry() = synchronized(this) { activeTimeline() && (flow.value.retryableError || flow.value.loading) }
        retryTransientTimelineRead { initial ->
            if (!initial && !shouldRetry()) return@retryTransientTimelineRead false
            retrySnapshotRead { first ->
                reads.run(ReadKey(server, "timeline:$id")) {
                    val (read, sessionRead) = synchronized(this@Repository) {
                        if (!activeTimeline()) return@run
                        if (!(force && initial && first) && flow.value.loaded && socketHistoryCurrent() == true) return@run
                        flow.update { it.copy(loading = true, error = null, retryableError = false) }
                        timelineSync.begin(id) to sessionSnapshots.beginRead()
                    }
                    try {
                        val d = api.session(id, expectedServer = target)
                        synchronized(this@Repository) {
                            if (activeTimeline() && timelineSync.isReading(read)) {
                                timelineSync.install(read, d.entries, d.timelineRevision)
                                sessionSnapshots.applyRead(sessionRead, d.session)
                            }
                        }
                    } catch (e: Exception) {
                        if (e is CancellationException) throw e
                        synchronized(this@Repository) {
                            if (activeTimeline() && timelineSync.isReading(read)) {
                                flow.update { it.copy(error = e.message ?: e.javaClass.simpleName, retryableError = e.isTransientTimelineError()) }
                            }
                        }
                    } finally {
                        synchronized(this@Repository) { timelineSync.end(read) }
                    }
                }
                synchronized(this) { activeTimeline() && socketHistoryCurrent() == false }
            }
            retryTransientErrors && shouldRetry()
        }
    }

    suspend fun refreshSessions() = applyAfterCall({ sessionSnapshots.beginRead() to api.sessions() }) { (started, snapshot) ->
        sessionSnapshots.applyRead(started, snapshot)
    }
}
