package dev.remotecode.data

import dev.remotecode.R
import dev.remotecode.i18n.AppStringResolver
import dev.remotecode.i18n.applicationStrings
import dev.remotecode.i18n.text
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.withContext
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonObjectBuilder
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.HttpUrl
import okhttp3.CacheControl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.IOException
import java.util.concurrent.TimeUnit

class ApiException(message: String, val code: Int = 0) : Exception(message)

private const val MAX_FILE_PAGE_BYTES = 1024 * 1024

val AppJson = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    // 不正な null は既定値へ補正する。
    coerceInputValues = true
    encodeDefaults = true
}

class Api(private val client: OkHttpClient, private val strings: AppStringResolver = applicationStrings) {
    private fun localString(id: Int, vararg args: Any) = strings.text(id, *args)

    @Volatile
    var server: ServerConfig? = null

    internal val desktop by lazy { DesktopApi(client, strings) { server } }

    private data class CachedRead(val server: ConnectionIdentity, val id: String, val useCache: Boolean)
    private val mediaTransfers = SharedValues<CachedRead, ByteArray>(CoroutineScope(SupervisorJob() + Dispatchers.IO))
    private val contextTransfers = SharedValues<CachedRead, ContextDetail>(CoroutineScope(SupervisorJob() + Dispatchers.IO))
    private val mediaClient: OkHttpClient by lazy {
        mediaHttpClient(client, java.io.File(dev.remotecode.RemoteCodeApp.instance.cacheDir, "media-http"))
    }

    private val jsonType = "application/json; charset=utf-8".toMediaType()

    private fun base(): ServerConfig = server ?: throw ApiException(localString(R.string.core_server_not_configured))

    /** 時間のかかる管理操作用。 */
    private val slowClient: OkHttpClient by lazy { client.newBuilder().readTimeout(6, TimeUnit.MINUTES).build() }
    /** 接続先を固定し、リダイレクトと自動再送を行わない。 */
    private val directClient: OkHttpClient by lazy { client.newDirectBuilder().build() }
    private val projectActionClient: OkHttpClient by lazy {
        directClient.newBuilder().readTimeout(6, TimeUnit.MINUTES).callTimeout(6, TimeUnit.MINUTES).build()
    }
    private val fileUploadClient: OkHttpClient by lazy {
        directClient.newBuilder()
            .writeTimeout(2, TimeUnit.MINUTES).readTimeout(2, TimeUnit.MINUTES)
            .callTimeout(5, TimeUnit.MINUTES).build()
    }
    private val attachmentUpload by lazy { AttachmentUpload(fileUploadClient, strings) { server } }

    private fun execute(client: OkHttpClient, request: Request, log: HttpRequestLog, loggedBody: String? = null): Response = try {
        client.newCall(request).execute()
    } catch (e: IOException) {
        throw log.connectionFailure(strings.connectionError(e), loggedBody)
    }

    private enum class Download(val logPath: String, val errorLabel: Int) {
        Image("/api/media/…", R.string.core_image_http_error),
        Apk("/api/app/apk", R.string.core_app_download_http_error),
        File("/api/file/raw", R.string.core_file_http_error),
    }

    private inline fun <T> Download.read(start: (HttpRequestLog) -> Response, transfer: (Response, HttpRequestLog, Long) -> T): T {
        val log = HttpRequestLog("GET", logPath)
        start(log).use { response ->
            val headers = log.elapsedMs
            if (response.isSuccessful && (this != Download.File || response.code == 200)) return transfer(response, log, headers)
            val detail = when (this) {
                Download.Image -> null
                Download.Apk -> runCatching { response.body.string().serverError() }.getOrNull()
                Download.File -> response.peekServerError()
            }
            val failure = strings.httpError(response.code, errorLabel, detail)
            if (this == Download.File) log.record(response.code, error = failure.message, ms = headers)
            else log.finished(response, headers, error = failure.message, ms = if (this == Download.Image) headers else log.elapsedMs)
            throw failure
        }
    }

    private suspend fun <T> callAs(
        method: String, path: String, body: JsonElement? = null, cfg: ServerConfig = base(),
        privatePayload: Boolean = false, composerKey: String? = null, activeClient: OkHttpClient = client,
        decode: (String) -> T,
    ): T {
        val log = HttpRequestLog(method, path)
        val trace = HttpTrace()
        return withContext(Dispatchers.IO) {
            trace.dispatched()
            val sent = body?.toString()
            val logBodies = !privatePayload
            val loggedRequest = if (logBodies) sent else null
            val rb = sent?.toRequestBody(jsonType)
            val req = cfg.request(path)
                .apply { if (composerKey != null) header("X-Remote-Code-Composer-Key", composerKey) }
                .tag(HttpTrace::class.java, trace)
                .method(method, rb ?: if (method == "GET" || method == "DELETE") null else "{}".toRequestBody(jsonType))
                .build()
            val res = execute(activeClient, req, log, loggedRequest)
            val headersMs = log.elapsedMs
            res.use {
                if (it.isCloudflareForbidden) {
                    log.record(403, error = localString(R.string.core_access_denied), request = loggedRequest, timing = log.timing(it, headersMs, headersMs))
                    throw ApiException(if (cfg.hasAccess) localString(R.string.core_access_token_rejected) else localString(R.string.core_access_token_required), 403)
                }
                val text = it.body.string()
                val loggedResponse = if (logBodies) text else null
                val timing = log.timing(it, headersMs)
                val decoded = if (it.isSuccessful) {
                    readOrElse(onError = { Result.failure(it) }) { Result.success(withContext(Dispatchers.Default) { decode(text) }) }
                } else {
                    val detail = text.serverError()?.let { detail -> if (composerKey == null) detail else detail.replace(composerKey, "[redacted]") }
                    Result.failure(strings.httpError(it.code, R.string.core_http_error, detail))
                }
                val failure = decoded.exceptionOrNull()
                val message = when {
                    failure == null -> null
                    !it.isSuccessful -> if (composerKey == null) failure.message else localString(R.string.core_http_error, it.code)
                    logBodies -> localString(R.string.core_response_decode_error_details, failure.message.orEmpty())
                    else -> localString(R.string.core_response_decode_error)
                }
                val size = if (it.isSuccessful) text.toByteArray().size else text.length
                log.record(it.code, size.toLong(), message, loggedRequest, loggedResponse, timing)
                decoded.getOrThrow()
            }
        }
    }

    private suspend inline fun <reified T> legacyJson(
        path: String, vararg fields: Pair<String, String?>, method: String = "POST", expectedServer: ServerConfig? = null,
        activeClient: () -> OkHttpClient = { client }, body: JsonObjectBuilder.() -> Unit = {},
    ): T = requestJson(path, method = method, body = jsonBody(*fields, build = body), target = checkedTarget(expectedServer),
        activeClient = activeClient(), legacy = true)

    private suspend fun patchSession(id: String, expectedServer: ServerConfig? = null, body: JsonObjectBuilder.() -> Unit): SessionInfo =
        legacyJson("/api/sessions/$id", method = "PATCH", expectedServer = expectedServer, body = body)

    private suspend inline fun <reified T> requestJson(
        path: String, target: ServerConfig? = null, revalidate: TargetCheck? = null,
        method: String = "GET", body: JsonObject? = null, privatePayload: Boolean = false, activeClient: OkHttpClient = client,
        legacy: Boolean = false, composerKey: String? = null,
    ): T {
        val cfg = revalidate?.let { checkedTarget(target, it) } ?: target ?: base()
        return callAs(method, path, body, cfg, privatePayload, composerKey, activeClient) { text ->
            if (legacy) AppJson.decodeFromJsonElement<T>(text.decodeJsonOrNull<JsonElement>() ?: JsonObject(emptyMap()))
            else AppJson.decodeFromString<T>(text)
        }.also { if (revalidate != null) checkedTarget(cfg, revalidate) }
    }

    private suspend fun action(
        path: String, vararg fields: Pair<String, String?>, method: String = "POST", privatePayload: Boolean = false,
        activeClient: OkHttpClient = client, expectedServer: ServerConfig? = null, check: TargetCheck = TargetCheck.Session,
        body: (JsonObjectBuilder.() -> Unit)? = null,
    ) {
        val payload = if (body != null || fields.isNotEmpty()) jsonBody(*fields) { body?.invoke(this) } else null
        callAs(method, path, payload, checkedTarget(expectedServer, check), privatePayload, activeClient = activeClient) {}
    }

    suspend fun check(cfg: ServerConfig): Meta {
        withContext(Dispatchers.IO) { cfg.url.trimEnd('/').toHttpUrl() }
        return requestJson("/api/meta", target = cfg, legacy = true)
    }

    suspend fun controlPaths(): ControlPathsSnapshot = requestJson("/api/control-paths")

    private enum class TargetCheck(val message: Int, val code: Int = 409) {
        Session(R.string.core_server_changed), Project(R.string.core_project_server_changed),
        Dependency(R.string.server_dependencies_changed), AppUpdate(R.string.core_update_server_changed, 0),
        Send(R.string.core_send_server_changed_retry),
    }

    private fun checkedTarget(expectedServer: ServerConfig?, check: TargetCheck = TargetCheck.Session): ServerConfig {
        val current = base()
        return expectedServer?.also { strings.requireConnection(it, current, check.message, check.code) } ?: current
    }

    suspend fun dependencies(expectedServer: ServerConfig? = null): ServerDependencies =
        requestJson("/api/dependencies", expectedServer, TargetCheck.Dependency)

    suspend fun installDependency(dependency: String, expectedServer: ServerConfig? = null): ServerDependencies {
        if (dependency !in serverDependencyTargets) throw ApiException(localString(R.string.server_dependencies_unknown), 400)
        return requestJson("/api/dependencies/$dependency/install", expectedServer,
            TargetCheck.Dependency, method = "POST", activeClient = directClient)
    }

    suspend fun sessions(): List<SessionInfo> = requestJson("/api/sessions")

    suspend fun session(id: String, expectedServer: ServerConfig? = null): SessionDetail =
        requestJson("/api/sessions/$id?limit=600", expectedServer, TargetCheck.Session)

    internal suspend fun claudeWorkflow(id: String, expectedServer: ServerConfig?): List<Entry> =
        requestJson("/api/sessions/$id/workflow", expectedServer, TargetCheck.Project, privatePayload = true)

    internal suspend fun openAgentChat(id: String, provider: String, entryId: String, title: String?, expectedServer: ServerConfig): SessionInfo {
        val route = when (provider) {
            Providers.CLAUDE -> "workflow/agent/open"
            Providers.CODEX -> "agent/open"
            else -> throw IllegalArgumentException("Unsupported subagent provider: $provider")
        }
        return requestJson("/api/sessions/$id/$route", expectedServer, TargetCheck.Session,
            method = "POST", privatePayload = true, body = buildJsonObject {
                put("entryId", entryId)
                if (!title.isNullOrBlank()) put("title", title)
            })
    }

    private suspend inline fun <reified T> projectPost(
        endpoint: String, root: String, path: String, expectedServer: ServerConfig?, privatePayload: Boolean = false,
        activeClient: () -> OkHttpClient = { directClient }, body: JsonObjectBuilder.() -> Unit,
    ): T {
        val target = checkedTarget(expectedServer, TargetCheck.Project)
        return requestJson(endpoint, target, method = "POST", body = jsonBody("root" to root, "path" to path, build = body),
            privatePayload = privatePayload, activeClient = activeClient())
    }

    suspend fun projectFiles(sessionId: String, path: String = "", expectedServer: ServerConfig? = null, query: String = ""): ProjectDirectory =
        requestJson("/api/sessions/$sessionId/project/files?path=${queryValue(path)}&query=${queryValue(query)}", expectedServer, TargetCheck.Project)

    suspend fun projectFile(sessionId: String, path: String, expectedServer: ServerConfig? = null): ProjectDocument =
        requestJson("/api/sessions/$sessionId/project/file?path=${queryValue(path)}", expectedServer, TargetCheck.Project, privatePayload = true)

    suspend fun saveProjectFile(sessionId: String, document: ProjectDocument, text: String, expectedServer: ServerConfig? = null): ProjectDocument =
        projectPost("/api/sessions/$sessionId/project/file", document.root, document.path, expectedServer, privatePayload = true) {
            put("text", text)
            put("revision", document.revision)
        }

    suspend fun createProjectEntry(sessionId: String, root: String, path: String, kind: String, expectedServer: ServerConfig? = null): ProjectCreateResult =
        projectPost("/api/sessions/$sessionId/project/create", root, path, expectedServer) { put("kind", kind) }

    suspend fun projectEntry(sessionId: String, path: String, expectedServer: ServerConfig? = null): ProjectEntryInfo =
        requestJson("/api/sessions/$sessionId/project/entry?path=${queryValue(path)}", expectedServer, TargetCheck.Project)

    suspend fun projectAction(sessionId: String, entry: ProjectEntryInfo, action: String, destination: String? = null, expectedServer: ServerConfig? = null): ProjectActionResult =
        projectPost("/api/sessions/$sessionId/project/action", entry.root, entry.path, expectedServer, activeClient = { projectActionClient }) {
            put("version", entry.version)
            put("action", action)
            putIfPresent("destination", destination)
            if (action == "delete") put("confirm", true)
        }

    suspend fun gitStatus(id: String, force: Boolean = false): GitStatus =
        requestJson("/api/sessions/$id/git" + if (force) "?force=1" else "")

    suspend fun gitDiff(id: String, path: String, staged: Boolean = false, expectedServer: ServerConfig? = null): GitDiff =
        requestJson("/api/sessions/$id/git/diff?path=${queryValue(path)}" + if (staged) "&staged=1" else "", expectedServer, TargetCheck.Project)

    suspend fun gitLog(id: String): List<GitLogEntry> = requestJson("/api/sessions/$id/git/log")

    suspend fun gitBranches(id: String): List<GitBranch> = requestJson("/api/sessions/$id/git/branches")

    suspend fun gitAction(
        id: String, action: String, paths: List<String> = emptyList(), message: String = "",
        branch: String = "", remote: String? = null, setUpstream: Boolean = false, cwd: String? = null,
    ): GitActionResult = legacyJson("/api/sessions/$id/git/$action", activeClient = { directClient }) {
        putIfPresent("cwd", cwd)
        when (action) {
            "stage", "unstage" -> put("paths", AppJson.encodeToJsonElement(paths))
            "commit" -> put("message", message)
            "checkout" -> put("branch", branch)
            "branch" -> put("name", branch)
            "push" -> {
                putIfPresent("remote", remote)
                put("setUpstream", setUpstream)
            }
            "fetch", "pull" -> Unit
            else -> throw IllegalArgumentException("Failed requirement.")
        }
    }

    suspend fun createSession(
        provider: String,
        cwd: String,
        mode: String,
        text: String,
        images: List<ImagePayload>,
        thinking: String = ThinkingModes.FULL,
        model: String? = null,
        effort: String? = null,
        fastMode: Boolean? = null,
    ): SessionInfo = legacyJson("/api/sessions",
        "provider" to provider, "cwd" to cwd, "mode" to mode, "thinking" to thinking, "model" to model, "effort" to effort,
    ) {
        putIfPresent("fastMode", fastMode)
        put("text", text)
        put("images", AppJson.encodeToJsonElement(images))
    }

    /** now: 実行中の作業を中断して送る。 */
    suspend fun send(
        id: String,
        text: String,
        images: List<ImagePayload>,
        now: Boolean = false,
        files: List<String> = emptyList(),
        expectedServer: ServerConfig? = null,
        quotedCode: Boolean = false,
        clientMessageId: String? = null,
        manualClaudeComposer: Boolean = false,
    ): Boolean {
        val target = checkedTarget(expectedServer, TargetCheck.Send)
        val current = server ?: target
        val composerKey = if (manualClaudeComposer && target.composerCredential != null) {
            if (target.composerCredential != current.composerCredential || target.connectionIdentity() != current.connectionIdentity()) {
                throw ApiException(localString(R.string.core_send_server_changed_retry))
            }
            target.composerKeyForSend() ?: throw ApiException(localString(R.string.chat_claude_composer_pair_again))
        } else null
        val privatePayload = quotedCode || composerKey != null
        val sendClient = when {
            files.isNotEmpty() -> fileUploadClient
            privatePayload -> directClient
            else -> client
        }
        val result = requestJson<JsonElement>("/api/sessions/$id/messages", target, method = "POST", body = buildJsonObject {
            put("text", text)
            put("images", AppJson.encodeToJsonElement(images))
            if (now) put("now", true)
            if (files.isNotEmpty()) put("files", AppJson.encodeToJsonElement(files))
            putIfPresent("clientMessageId", clientMessageId)
        }, privatePayload = privatePayload, composerKey = composerKey, activeClient = sendClient, legacy = true)
        if (composerKey == null) return false
        val accepted = result.primitiveField("ok")?.booleanOrNull == true
        val queued = result.primitiveField("queued")?.booleanOrNull
        if (!accepted || queued == null) throw ApiException(localString(R.string.core_response_decode_error))
        return queued
    }

    internal suspend fun uploadFile(context: android.content.Context, file: SelectedFile, cfg: ServerConfig, onProgress: (Long) -> Unit): UploadedFile =
        attachmentUpload.upload(
            cfg, file.name, file.mime, file.size,
            open = { context.contentResolver.openInputStream(file.uri) ?: throw IOException(localString(R.string.core_open_file_error, file.name)) },
            onProgress = onProgress,
        )

    /** cached: 保存済み内訳を返し、古ければ裏で更新する。 */
    suspend fun contextDetail(id: String, cached: Boolean = false, expectedServer: ServerConfig? = null): ContextDetail {
        val target = checkedTarget(expectedServer, TargetCheck.Project)
        return contextTransfers.get(CachedRead(target.connectionIdentity(), id, cached)) {
            requestJson("/api/sessions/$id/context" + if (cached) "?cached=1" else "", target, TargetCheck.Project)
        }
    }

    suspend fun cacheDetail(id: String, expectedServer: ServerConfig? = null): CacheDetail =
        requestJson("/api/sessions/$id/cache", expectedServer, TargetCheck.Project)

    /** null はモデル既定の長さ。 */
    suspend fun setCompactWindow(id: String, tokens: Long?) =
        action("/api/sessions/$id/compact-window") { put("tokens", tokens) }

    suspend fun compact(id: String, instructions: String) =
        action("/api/sessions/$id/compact", "instructions" to instructions)

    suspend fun setUltra(id: String, on: Boolean): SessionInfo = patchSession(id) { put("ultra", on) }

    /** 会話に残らない /btw の問答。 */
    suspend fun btwList(id: String): List<BtwItem> = requestJson("/api/sessions/$id/btw")

    /** pending を返し、回答は WebSocket で受け取る。 */
    suspend fun btwAsk(id: String, question: String): BtwItem =
        legacyJson("/api/sessions/$id/btw", "question" to question)

    /** itemId が null なら全件削除。 */
    suspend fun btwRemove(id: String, itemId: String? = null) =
        action("/api/sessions/$id/btw" + (itemId?.let { "/$it" } ?: ""), method = "DELETE")

    suspend fun rewind(id: String, entryId: String, files: Boolean): RewindResult =
        legacyJson("/api/sessions/$id/rewind", "entryId" to entryId) { put("files", files) }

    suspend fun interrupt(id: String) = action("/api/sessions/$id/interrupt")

    suspend fun takeover(id: String) = action("/api/sessions/$id/takeover")

    suspend fun detach(id: String, expectedServer: ServerConfig? = null) =
        action("/api/sessions/$id/detach", expectedServer = expectedServer)

    suspend fun respond(
        id: String, requestId: String, choice: String? = null, answers: Map<String, List<String>>? = null,
        message: String? = null, expectedServer: ServerConfig? = null,
    ) = action("/api/sessions/$id/respond", "requestId" to requestId, "choice" to choice, "message" to message, expectedServer = expectedServer) {
        putIfPresent("answers", answers)
    }

    suspend fun patch(
        id: String, title: String? = null, mode: String? = null, archived: Boolean? = null,
        fastMode: Boolean? = null, expectedServer: ServerConfig? = null,
    ): SessionInfo = patchSession(id, expectedServer) {
        putStrings("title" to title, "mode" to mode)
        putIfPresent("archived", archived)
        putIfPresent("fastMode", fastMode)
    }

    suspend fun setThinking(id: String, thinking: String): SessionInfo = patchSession(id) { put("thinking", thinking) }

    /** null は PC の設定に従う。 */
    suspend fun setModel(id: String, model: String?, effort: String?, fastMode: Boolean? = null): SessionInfo = patchSession(id) {
        put("model", model)
        put("effort", effort)
        putIfPresent("fastMode", fastMode)
    }

    suspend fun models(provider: String, expectedServer: ServerConfig? = null): List<ModelOption> =
        requestJson("/api/models/$provider", expectedServer, TargetCheck.Session)

    suspend fun commands(provider: String, sessionId: String?): List<CommandInfo> =
        requestJson("/api/commands/$provider" + (sessionId?.let { "?session=$it" } ?: ""))

    suspend fun runCommand(id: String, name: String, args: String, expectedServer: ServerConfig? = null) =
        action("/api/sessions/$id/command", "name" to name, "args" to args, expectedServer = expectedServer)

    suspend fun usage(force: Boolean, expectedServer: ServerConfig? = null, live: Boolean = false): UsageInfo =
        requestJson(usageEndpoint(force, live), expectedServer, TargetCheck.Session)

    suspend fun dirs(): DirsInfo = requestJson("/api/dirs")

    suspend fun favorite(path: String, on: Boolean) = action("/api/favorites", "path" to path) { put("on", on) }

    suspend fun mkdir(parent: String, name: String): String =
        legacyJson<JsonElement>("/api/fs/mkdir", "parent" to parent, "name" to name).str("path") ?: ""

    suspend fun media(id: String, fresh: Boolean = false, expectedServer: ServerConfig? = null): ByteArray {
        val cfg = checkedTarget(expectedServer, TargetCheck.Project)
        return mediaTransfers.get(CachedRead(cfg.connectionIdentity(), id, useCache = !fresh)) {
            val req = cfg.request(mediaPath(id))
                .apply { if (fresh) cacheControl(CacheControl.FORCE_NETWORK) }
                .build()
            Download.Image.read({ mediaClient.newCall(req).execute() }) { response, log, headersMs ->
                response.body.bytes().also { bytes -> log.finished(response, headersMs, bytes.size.toLong()) }
            }
        }
    }

    internal fun mediaPlayback(id: String): MediaPlaybackSource = mediaPlaybackSource(base(), id)

    /** 動画をメモリへ展開せず保存し、画面終了時に通信を中断する。 */
    internal suspend fun copyMediaTo(id: String, destination: java.io.OutputStream): Long =
        copyMediaTo(mediaPlayback(id), destination, client)

    internal suspend fun copyMediaTo(source: MediaPlaybackSource, destination: java.io.OutputStream): Long =
        copyMediaTo(source, destination, directClient)

    private suspend fun copyMediaTo(source: MediaPlaybackSource, destination: java.io.OutputStream, transferClient: OkHttpClient): Long {
        val request = Request.Builder().url(source.url).apply { source.headers.forEach { (name, value) -> header(name, value) } }
            .cacheControl(CacheControl.FORCE_NETWORK).build()
        val log = HttpRequestLog("GET", Download.Image.logPath)
        return transferClient.newCall(request).readResponse({ error ->
            ApiException(localString(R.string.core_video_save_error_details, error.message.orEmpty()))
        }) { response, isActive ->
            val headersMs = log.elapsedMs
            if (!response.isSuccessful) throw strings.httpError(response.code, R.string.core_video_save_http_error)
            val bytes = response.body.byteStream().copyTransferTo(destination, canRead = isActive)
            if (isActive()) log.finished(response, headersMs, bytes)
            bytes
        }
    }

    suspend fun delete(id: String, expectedServer: ServerConfig? = null) =
        action("/api/sessions/$id", method = "DELETE", expectedServer = expectedServer)


    private suspend fun managementMessage(
        path: String, vararg fields: Pair<String, String?>, transport: OkHttpClient = slowClient,
    ): String = (legacyJson<JsonElement>(path, *fields, activeClient = { transport }) as? JsonObject)?.str("message")
        ?: localString(R.string.core_done)

    suspend fun plugins(): PluginsOverview = requestJson("/api/claude/plugins", activeClient = slowClient)

    suspend fun pluginSearch(q: String): List<PluginHit> =
        requestJson("/api/claude/plugins/search?q=${queryValue(q)}", activeClient = slowClient)

    suspend fun pluginInstall(id: String, acceptCommand: String? = null): InstallResult =
        legacyJson("/api/claude/plugins/install", "id" to id, "acceptCommand" to acceptCommand, activeClient = { slowClient })

    suspend fun pluginAction(id: String, action: String, scope: String? = null): String =
        managementMessage("/api/claude/plugins/action", "id" to id, "action" to action, "scope" to scope)

    suspend fun marketplaceAdd(source: String): String = managementMessage("/api/claude/marketplaces/add", "source" to source)

    suspend fun marketplaceAction(name: String, action: String): String =
        managementMessage("/api/claude/marketplaces/action", "name" to name, "action" to action)

    private fun agentPath(provider: String, path: String) = "/api/manage/$provider$path"

    suspend fun agentSettings(p: String): AgentSettings = requestJson(agentPath(p, "/settings"))

    suspend fun agentSettingSet(p: String, key: String, value: String?) = action(agentPath(p, "/settings/set"), "key" to key) {
        put("value", value)
    }

    suspend fun agentFileRead(p: String, id: String): SettingFileText =
        legacyJson(agentPath(p, "/file/read"), "id" to id)

    suspend fun agentFileWrite(p: String, id: String, text: String) =
        action(agentPath(p, "/file/write"), "id" to id, "text" to text)

    suspend fun mcpList(provider: String): List<McpServerInfo> =
        requestJson(managementRoute(provider, "/mcp"), activeClient = managementClient(provider))

    suspend fun mcpGet(provider: String, name: String): McpDetail =
        legacyJson(managementRoute(provider, "/mcp/get"), "name" to name, activeClient = { managementClient(provider) })

    suspend fun mcpAdd(provider: String, body: JsonObject) =
        callAs("POST", managementRoute(provider, "/mcp/add"), body, activeClient = managementClient(provider)) {}

    suspend fun mcpRemove(provider: String, name: String, scope: String? = null) =
        managementAction(provider, "/mcp/remove", "name" to name, "scope" to scope.takeIf { provider == Providers.CLAUDE })

    suspend fun agentMcpEnable(p: String, name: String, on: Boolean) =
        action(agentPath(p, "/mcp/enable"), "name" to name) { put("enabled", on) }

    private fun managementRoute(provider: String, path: String) =
        if (provider == Providers.CLAUDE) "/api/claude$path" else agentPath(provider, path)

    private fun managementClient(provider: String) = if (provider == Providers.CLAUDE) slowClient else client

    private suspend fun managementAction(provider: String, path: String, vararg fields: Pair<String, String?>) =
        action(managementRoute(provider, path), *fields, activeClient = managementClient(provider))

    suspend fun skills(provider: String): List<AgentSkill> =
        requestJson(managementRoute(provider, "/skills"), activeClient = managementClient(provider))

    suspend fun skillRead(provider: String, path: String): SkillText =
        legacyJson(managementRoute(provider, "/skills/read"), "path" to path, activeClient = { managementClient(provider) })

    suspend fun skillCreate(provider: String, name: String, description: String, body: String) =
        managementAction(provider, "/skills/create", "name" to name, "description" to description, "body" to body)

    suspend fun skillWrite(provider: String, path: String, text: String) =
        managementAction(provider, "/skills/write", "path" to path, "text" to text)

    suspend fun skillDelete(provider: String, path: String) =
        managementAction(provider, "/skills/delete", "path" to path)

    suspend fun agentSkillEnable(p: String, path: String, on: Boolean) =
        action(agentPath(p, "/skills/enable"), "path" to path) { put("enabled", on) }

    suspend fun agentPlugins(p: String): List<AgentPlugin> = requestJson(agentPath(p, "/plugins"))

    suspend fun agentPluginAction(p: String, id: String, action: String): String =
        managementMessage(agentPath(p, "/plugins/action"), "id" to id, "action" to action, transport = client)

    suspend fun reportCrash(text: String) = action("/api/client/crash", "text" to text.take(60_000))

    suspend fun appUpdate(expectedServer: ServerConfig? = null): AppUpdateInfo =
        requestJson("/api/app", expectedServer, TargetCheck.AppUpdate)

    /** onProgress は 0〜1。 */
    suspend fun downloadApk(dest: java.io.File, onProgress: (Float) -> Unit, expectedServer: ServerConfig = base()): String = withContext(Dispatchers.IO) {
        val cfg = checkedTarget(expectedServer, TargetCheck.AppUpdate)
        val coroutineContext = currentCoroutineContext()
        val req = cfg.request(Download.Apk.logPath).build()
        Download.Apk.read({ execute(client, req, it) }) { response, log, headersMs ->
            val total = response.body.contentLength().takeIf { n -> n > 0 } ?: -1L
            val digest = java.security.MessageDigest.getInstance("SHA-256")
            response.body.byteStream().use { input ->
                java.security.DigestOutputStream(dest.outputStream(), digest).use { out ->
                    input.copyTransferTo(out, canRead = { coroutineContext.ensureActive(); true }) { done ->
                        if (total > 0) onProgress(done.toFloat() / total)
                    }
                }
            }
            log.finished(response, headersMs, dest.length())
            val got = digest.digest().toHexString()
            coroutineContext.ensureActive()
            checkedTarget(cfg, TargetCheck.AppUpdate)
            val expected = response.header("x-apk-sha256")
            if (expected != null && !expected.equals(got, ignoreCase = true)) {
                dest.delete()
                throw ApiException(localString(R.string.core_app_download_corrupt))
            }
            got
        }
    }

    suspend fun history(provider: String, expectedServer: ServerConfig? = null): List<HistoryItem> =
        requestJson("/api/history/$provider", expectedServer, TargetCheck.Session)

    suspend fun import(provider: String, item: HistoryItem, expectedServer: ServerConfig? = null): SessionInfo =
        legacyJson("/api/history/$provider/import", "externalId" to item.externalId, "title" to item.title, "cwd" to item.cwd,
            expectedServer = expectedServer)

    suspend fun fs(path: String): FsListing = requestJson("/api/fs?path=${queryValue(path)}")

    suspend fun fileInfo(link: String, sessionId: String, expectedServer: ServerConfig? = null): LinkFileInfo =
        requestJson("/api/file?link=${queryValue(link)}&session=$sessionId", expectedServer, TargetCheck.Project)

    private fun fileDownloadRequest(target: ServerConfig, link: String, sessionId: String): Request.Builder {
        val url = target.endpoint(Download.File.logPath).toHttpUrl().newBuilder()
            .addQueryParameter("link", link).addQueryParameter("session", sessionId).build()
        return target.request(url).header("Accept-Encoding", "identity")
    }

    internal suspend fun fileHexPage(
        link: String, sessionId: String, offset: Long, length: Int, size: Long,
        expectedServer: ServerConfig?, etag: String? = null,
    ): FileHexPage {
        val target = checkedTarget(expectedServer, TargetCheck.Project)
        require(size >= 0 && offset >= 0 && (offset < size || size == 0L && offset == 0L))
        if (size == 0L) return FileHexPage(ByteArray(0), etag)
        require(length in 1..MAX_FILE_PAGE_BYTES)
        val range = offset until (offset + minOf(size - offset, length.toLong()))
        val request = fileDownloadRequest(target, link, sessionId).header("Range", "bytes=${range.first}-${range.last}")
            .apply { if (etag != null) header("If-Match", etag) }.build()
        return directClient.newCall(request).readHexPage(range, size, etag, strings)
            .also { checkedTarget(target, TargetCheck.Project) }
    }

    internal suspend fun downloadFileTo(
        link: String, sessionId: String, size: Long, expectedServer: ServerConfig, output: java.io.OutputStream,
    ): Unit = withContext(Dispatchers.IO) {
        val target = checkedTarget(expectedServer, TargetCheck.Project)
        require(size >= 0)
        if (size > 60L * 1024 * 1024) {
            var offset = 0L
            var etag: String? = null
            while (offset < size) {
                currentCoroutineContext().ensureActive()
                val page = fileHexPage(link, sessionId, offset, MAX_FILE_PAGE_BYTES, size, target, etag)
                // A changed snapshot must never be stitched onto the preceding bytes.
                etag = page.etag?.takeIf { it.startsWith('"') && it.endsWith('"') }
                    ?: throw strings.fileChangedError()
                output.write(page.bytes)
                offset += page.bytes.size
            }
        } else {
            val request = fileDownloadRequest(target, link, sessionId).build()
            Download.File.read({ projectActionClient.newCall(request).execute() }) { response, log, headersMs ->
                val length = response.body.contentLength()
                if (length >= 0 && length != size) throw strings.fileChangedError()
                val received = response.body.byteStream().copyTransferTo(output, canRead = {
                    currentCoroutineContext().ensureActive()
                    checkedTarget(target, TargetCheck.Project)
                    true
                }, checkSize = { if (it > size) throw strings.fileChangedError() })
                if (received != size) throw strings.fileChangedError()
                log.finished(response, headersMs, received)
            }
        }
        currentCoroutineContext().ensureActive()
        checkedTarget(target, TargetCheck.Project)
    }

    /** PC の認証情報を付けず、先頭 256 KB だけ読む。 */
    suspend fun webPreview(url: String): WebPreview = withContext(Dispatchers.IO) {
        val plain = client.newBuilder().callTimeout(8, TimeUnit.SECONDS).build()
        val req = Request.Builder().url(url).header("User-Agent", "Mozilla/5.0 (Linux; Android) RemoteCodeLinkPreview").header("Accept", "text/html").build()
        plain.newCall(req).execute().use { res ->
            val finalUrl = res.request.url.toString()
            val ct = res.header("content-type").orEmpty()
            if (!res.isSuccessful || !ct.contains("html", true)) return@use WebPreview(null, null, res.request.url.host, finalUrl)
            val src = res.body.source()
            src.request(256 * 1024)
            val head = src.buffer.snapshot().utf8()
            fun meta(name: String): String? =
                Regex("""<meta[^>]+(?:property|name)\s*=\s*["']$name["'][^>]*>""", RegexOption.IGNORE_CASE).find(head)?.value
                    ?.let { Regex("""content\s*=\s*["']([^"']*)["']""", RegexOption.IGNORE_CASE).find(it)?.groupValues?.get(1) }
            fun clean(s: String?) = s?.let { android.text.Html.fromHtml(it, android.text.Html.FROM_HTML_MODE_LEGACY).toString().trim() }?.takeIf { it.isNotEmpty() }
            val title = clean(meta("og:title") ?: Regex("""<title[^>]*>([\s\S]*?)</title>""", RegexOption.IGNORE_CASE).find(head)?.groupValues?.get(1))
            val desc = clean(meta("og:description") ?: meta("description"))
            WebPreview(title?.take(200), desc?.take(400), clean(meta("og:site_name")) ?: res.request.url.host, finalUrl)
        }
    }

    suspend fun terminals(): List<TerminalInfo> = requestJson("/api/terminals")

    suspend fun terminalCreate(cwd: String, title: String? = null): TerminalInfo =
        legacyJson("/api/terminals", "cwd" to cwd, "title" to title)

    suspend fun openClaudeSessionList(expectedServer: ServerConfig): TerminalInfo = try {
        requestJson("/api/terminals/claude-sessions", expectedServer, TargetCheck.Session,
            method = "POST", privatePayload = true)
    } catch (e: ApiException) {
        if (e.code != 404) throw e
        throw ApiException(localString(R.string.claude_history_server_update), e.code)
    }

    suspend fun terminalResolve(tab: String, sessionId: String): String {
        val path = "/api/terminals/resolve?tab=${queryValue(tab)}&session=${queryValue(sessionId)}"
        return requestJson<JsonElement>(path, legacy = true).str("id") ?: throw ApiException(localString(R.string.core_terminal_not_found))
    }

    suspend fun terminalWrite(id: String, data: String) =
        action("/api/terminals/$id/write", "data" to data, privatePayload = true)

    suspend fun terminalRename(id: String, title: String) = action("/api/terminals/$id/rename", "title" to title)

    /** scope: command はコマンド、terminal はシェルを終了。 */
    suspend fun terminalKill(id: String, scope: String = "terminal", expectedServer: ServerConfig? = null): Int =
        requestJson<JsonElement>("/api/terminals/$id/kill", method = "POST", body = jsonBody("scope" to scope),
            target = checkedTarget(expectedServer, TargetCheck.AppUpdate), legacy = true).jsonObject["killed"]?.jsonPrimitive?.intOrNull ?: 0

    suspend fun terminalRemove(id: String, expectedServer: ServerConfig? = null) =
        action("/api/terminals/$id/remove", expectedServer = expectedServer, check = TargetCheck.AppUpdate)

    internal fun openSocket(path: String, listener: okhttp3.WebSocketListener, target: ServerConfig = base()): okhttp3.WebSocket =
        client.newWebSocket(target.socketRequest(path), listener)
}

private fun queryValue(value: String): String = java.net.URLEncoder.encode(value, "UTF-8")

internal fun usageEndpoint(force: Boolean, live: Boolean): String = when {
    force -> "/api/usage?force=1"
    live -> "/api/usage?live=1"
    else -> "/api/usage"
}

private inline fun <reified T : Any> JsonObjectBuilder.putIfPresent(key: String, value: T?) {
    if (value != null) put(key, AppJson.encodeToJsonElement(value))
}

private fun JsonObjectBuilder.putStrings(vararg fields: Pair<String, String?>) {
    for ((key, value) in fields) if (value != null) put(key, value)
}

private inline fun jsonBody(vararg fields: Pair<String, String?>, build: JsonObjectBuilder.() -> Unit = {}) = buildJsonObject {
    putStrings(*fields)
    build()
}

internal fun ServerConfig.endpoint(path: String): String = url.trimEnd('/') + path

internal fun ServerConfig.request(path: String): Request.Builder = Request.Builder().url(endpoint(path)).auth(this)

internal fun ServerConfig.request(url: HttpUrl): Request.Builder = Request.Builder().url(url).auth(this)

private fun ServerConfig.socketRequest(path: String): Request =
    Request.Builder().url(url.trimEnd('/').replaceFirst("http", "ws") + path).auth(this).build()

internal fun Request.Builder.auth(cfg: ServerConfig): Request.Builder = apply {
    cfg.forEachAuthHeader { name, value -> header(name, value) }
}

internal inline fun ServerConfig.forEachAuthHeader(add: (String, String) -> Unit) {
    add("Authorization", "Bearer $token")
    if (hasAccess) {
        add("CF-Access-Client-Id", accessId)
        add("CF-Access-Client-Secret", accessSecret)
    }
}

internal fun JsonElement.str(key: String): String? = jsonObject[key]?.jsonPrimitive?.contentOrNull
