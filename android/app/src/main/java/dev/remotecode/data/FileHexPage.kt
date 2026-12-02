package dev.remotecode.data

import dev.remotecode.R
import dev.remotecode.i18n.AppStringResolver
import dev.remotecode.i18n.text
import okhttp3.Call
import okhttp3.Response

internal data class FileHexPage(val bytes: ByteArray, val etag: String?)

internal fun AppStringResolver.fileChangedError() = httpError(412, R.string.core_file_http_error)

internal suspend fun Call.readHexPage(
    requested: LongRange, size: Long, etag: String?, strings: AppStringResolver,
): FileHexPage {
    val log = HttpRequestLog("GET", "/api/file/raw")
    return readResponse({ log.connectionFailure(strings.connectionError(it)) }) { response, isActive ->
        val headersMs = log.elapsedMs
        val page = runCatching { decodeHexPage(response, requested, size, etag, strings) }
        if (isActive()) {
            log.finished(response, headersMs, page.getOrNull()?.bytes?.size?.toLong(), page.exceptionOrNull()?.message)
        }
        page.getOrThrow()
    }
}

private fun decodeHexPage(
    response: Response, requested: LongRange, size: Long, etag: String?, strings: AppStringResolver,
): FileHexPage {
    if (!response.isSuccessful) throw strings.httpError(response.code, R.string.core_file_http_error, response.peekServerError())
    fun invalid() = ApiException(strings.text(R.string.core_response_decode_error), response.code)
    val range = response.header("Content-Range") ?: throw invalid()
    if (response.code != 206 || range.substringBefore('/') != "bytes ${requested.first}-${requested.last}") throw invalid()
    val receivedEtag = response.header("ETag")
    if (range.substringAfter('/').toLongOrNull() != size || etag != null && etag != receivedEtag) {
        throw strings.fileChangedError()
    }
    val source = response.body.source()
    val count = requested.last - requested.first + 1
    if (!source.request(count) || source.request(count + 1)) throw invalid()
    return FileHexPage(source.readByteArray(count), receivedEtag)
}
