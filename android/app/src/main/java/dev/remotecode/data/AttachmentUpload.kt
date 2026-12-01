package dev.remotecode.data

import dev.remotecode.R
import dev.remotecode.i18n.AppStringResolver
import dev.remotecode.i18n.text
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.isActive
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.longOrNull
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.ByteArrayInputStream
import java.io.IOException
import java.io.InputStream
import java.util.concurrent.TimeUnit
import kotlin.coroutines.CoroutineContext

private const val STREAM_PATH = "/api/uploads"
private const val CHUNK_PATH = "/api/uploads/chunked"
internal const val ATTACHMENT_CHUNK_BYTES = 4 * 1024 * 1024
private val chunkUploadId = Regex("[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}")
private val emptyBinary = ByteArray(0).toRequestBody(ATTACHMENT_CONTENT_TYPE.toMediaType())

internal class AttachmentUpload(
    private val client: OkHttpClient,
    private val strings: AppStringResolver,
    private val activeServer: () -> ServerConfig?,
) {
    suspend fun upload(
        cfg: ServerConfig, name: String, mime: String, size: Long?,
        open: () -> InputStream, onProgress: (Long) -> Unit,
    ): UploadedFile = withContext(Dispatchers.IO) {
        try {
            requireCurrent(cfg)
            if (size != null && size > MAX_ATTACHMENT_BYTES) throw tooLarge(MAX_ATTACHMENT_BYTES)
            if (size == null || size > LEGACY_ATTACHMENT_BYTES) {
                val initUrl = endpoint(cfg, CHUNK_PATH, name, mime)
                    .apply { if (size != null) addQueryParameter("size", size.toString()) }.build()
                val id = try {
                    request(cfg, "POST", initUrl).decodeJsonOrNull<JsonElement>().primitiveField("id")?.contentOrNull
                        ?.takeIf(chunkUploadId::matches) ?: throw decodeError()
                } catch (e: ApiException) {
                    if (e.code != 404 && e.code != 405) throw e
                    if (size != null) throw ApiException(strings.text(R.string.core_large_upload_server_update_required), e.code)
                    null
                }
                if (id != null) {
                    val url = initUrl.newBuilder().query(null).addPathSegment(id).build()
                    return@withContext uploadChunks(cfg, url, id, size, open, onProgress)
                }
            }

            val body = uploadBody(currentCoroutineContext(), onProgress = onProgress, open = {
                try { open() } catch (e: SecurityException) { throw IOException(strings.text(R.string.core_file_access_revoked), e) }
            })
            val url = endpoint(cfg, STREAM_PATH, name, mime).build()
            decodeFile(request(cfg, "POST", url, body, logPath = STREAM_PATH), LEGACY_ATTACHMENT_BYTES)
        } catch (e: IOException) {
            throw uploadError(e)
        } catch (_: SecurityException) {
            throw ApiException(strings.text(R.string.core_file_access_revoked))
        }
    }

    private suspend fun uploadChunks(
        cfg: ServerConfig, url: HttpUrl, id: String, size: Long?, open: () -> InputStream, onProgress: (Long) -> Unit,
    ): UploadedFile {
        val context = currentCoroutineContext()
        var offset = 0L
        suspend fun putChunk(body: RequestBody = emptyBinary, finish: Boolean = false): String =
            request(cfg, "PUT", url.newBuilder().addQueryParameter("offset", offset.toString())
                .apply { if (finish) addQueryParameter("final", "true") }.build(), body)

        val file = try {
            open().use { input ->
                val buffer = ByteArray(ATTACHMENT_CHUNK_BYTES)
                while (true) {
                    requireCurrent(cfg)
                    val count = readChunk(input, buffer, context)
                    if (count == 0) break
                    val next = offset + count
                    if (next > MAX_ATTACHMENT_BYTES) throw tooLarge(MAX_ATTACHMENT_BYTES)
                    if (size != null && next > size) throw sizeChanged()
                    val body = uploadBody(context, length = count.toLong(),
                        open = { ByteArrayInputStream(buffer, 0, count) },
                        onProgress = { onProgress(offset + it) },
                    )
                    if (putChunk(body).decodeJsonOrNull<JsonElement>().primitiveField("offset")?.longOrNull != next) throw decodeError()
                    offset = next
                }
            }
            if (size != null && offset != size) throw sizeChanged()
            decodeFile(putChunk(finish = true), MAX_ATTACHMENT_BYTES)
                .takeIf { it.id == id && it.size == offset } ?: throw decodeError()
        } catch (failure: Throwable) {
            abort(cfg, url)
            throw failure
        }
        onProgress(offset)
        return file
    }

    // OkHttp reports cancellation from its request-body writer as IOException.
    private fun uploadBody(
        context: CoroutineContext, length: Long = -1,
        open: () -> InputStream, onProgress: (Long) -> Unit,
    ) = fileUploadBody(open, onProgress, { if (!context.isActive) throw IOException("Canceled") },
        if (length < 0) LEGACY_ATTACHMENT_BYTES else length, length, strings)

    private fun readChunk(input: InputStream, buffer: ByteArray, context: CoroutineContext): Int {
        var count = 0
        while (count < buffer.size) {
            context.ensureActive()
            val read = input.read(buffer, count, minOf(64 * 1024, buffer.size - count))
            count += read.takeIf { it >= 0 } ?: break
        }
        return count
    }

    private fun endpoint(cfg: ServerConfig, path: String, name: String, mime: String): HttpUrl.Builder =
        cfg.endpoint(path).toHttpUrl().newBuilder().addQueryParameter("name", name).addQueryParameter("mime", mime)

    private suspend fun request(cfg: ServerConfig, method: String, url: HttpUrl, body: RequestBody = emptyBinary, logPath: String = CHUNK_PATH): String {
        currentCoroutineContext().ensureActive()
        requireCurrent(cfg)
        val log = HttpRequestLog(method, logPath)
        val trace = HttpTrace().apply { dispatched() }
        val req = cfg.request(url).tag(HttpTrace::class.java, trace).method(method, body).build()
        return client.newCall(req).readResponse({ log.connectionFailure(uploadError(it)) }) { response, _ ->
            val headersMs = log.elapsedMs
            val text = response.peekBody(16L * 1024).string()
            val timing = log.timing(response, headersMs)
            val message = when {
                response.isSuccessful -> null
                response.code == 404 && logPath == STREAM_PATH -> strings.text(R.string.core_upload_server_update_required)
                response.isCloudflareForbidden -> strings.text(R.string.core_upload_access_denied)
                else -> strings.httpErrorText(response.code, R.string.core_upload_http_error, response.peekServerError())
            }
            log.record(response.code, text.toByteArray().size.toLong(), message, timing = timing)
            if (message != null) throw ApiException(message, response.code)
            text
        }
    }

    private suspend fun abort(cfg: ServerConfig, url: HttpUrl): Unit = withContext(NonCancellable) {
        // 接続先が変更されても、部分アップロードだけは元のサーバーで片付ける。
        runCatching {
            val call = client.newCall(cfg.request(url).delete().build())
            call.timeout().timeout(5, TimeUnit.SECONDS)
            call.readResponse(connectionFailure = { it }) { _, _ -> Unit }
        }
    }

    private fun requireCurrent(cfg: ServerConfig) = strings.requireConnection(cfg, activeServer(), R.string.core_send_server_changed)

    private fun decodeFile(body: String, maximum: Long): UploadedFile {
        val file = try { AppJson.decodeFromString(UploadedFile.serializer(), body) }
        catch (_: SerializationException) { throw decodeError() }
        if (file.id.isBlank() || file.size !in 0..maximum) throw decodeError()
        return file
    }

    private fun decodeError() = ApiException(strings.text(R.string.core_upload_decode_error))

    private fun uploadError(error: IOException) =
        ApiException(error.message ?: strings.text(R.string.core_upload_error)).apply { initCause(error) }
    private fun tooLarge(maximum: Long) = ApiException(strings.text(R.string.core_attachment_too_large, maximum / ATTACHMENT_MIB), 413)
    private fun sizeChanged() = ApiException(strings.text(R.string.core_upload_size_changed))

}
