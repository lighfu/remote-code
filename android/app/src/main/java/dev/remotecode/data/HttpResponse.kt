package dev.remotecode.data

import dev.remotecode.R
import dev.remotecode.i18n.AppStringResolver
import dev.remotecode.i18n.localizedServerMessage
import dev.remotecode.i18n.text
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.Call
import okhttp3.Callback
import okhttp3.OkHttpClient
import okhttp3.Response
import java.io.IOException

internal fun AppStringResolver.connectionError(error: IOException): ApiException =
    ApiException(text(R.string.core_pc_connection_error, error.localizedMessage ?: error.javaClass.simpleName)).apply { initCause(error) }

internal fun AppStringResolver.httpErrorText(status: Int, fallback: Int, detail: String? = null): String =
    detail?.let { localizedServerMessage(it, this) } ?: text(fallback, status)

internal fun AppStringResolver.httpError(status: Int, fallback: Int, detail: String? = null) =
    ApiException(httpErrorText(status, fallback, detail), status)

internal fun OkHttpClient.newDirectBuilder(): OkHttpClient.Builder =
    newBuilder().retryOnConnectionFailure(false).followRedirects(false).followSslRedirects(false)

internal val Response?.isCloudflareForbidden: Boolean get() = this != null && code == 403 && header("cf-ray") != null

internal inline fun <reified T> String.decodeJsonOrNull(): T? = runCatching { AppJson.decodeFromString<T>(this) }.getOrNull()

internal fun JsonElement?.primitiveField(key: String): JsonPrimitive? = (this as? JsonObject)?.get(key) as? JsonPrimitive

internal fun String.serverError(): String? = (decodeJsonOrNull<JsonElement>() as? JsonObject)?.str("error")

internal fun Response.peekServerError(): String? =
    runCatching { peekBody(2048).string().serverError() }.getOrNull()

internal fun Call.enqueueResponse(fail: (IOException) -> Unit, receive: (Response) -> Unit) = enqueue(object : Callback {
    override fun onFailure(call: Call, e: IOException) = fail(e)
    override fun onResponse(call: Call, response: Response) = receive(response)
})

/** Decode with the socket still bound to the waiting caller's cancellation. */
internal suspend fun <T> Call.readResponse(
    connectionFailure: (IOException) -> Exception,
    read: (Response, isActive: () -> Boolean) -> T,
): T = suspendCancellableCoroutine { continuation ->
    continuation.invokeOnCancellation { cancel() }
    enqueueResponse({ if (continuation.isActive) continuation.resumeWith(Result.failure(connectionFailure(it))) }) { response ->
        val result = runCatching { response.use { read(it) { continuation.isActive } } }
        if (continuation.isActive) continuation.resumeWith(result)
    }
}
