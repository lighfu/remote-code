package dev.remotecode.data

import dev.remotecode.R
import dev.remotecode.i18n.appString
import dev.remotecode.i18n.AppStringResolver
import dev.remotecode.i18n.applicationStrings
import dev.remotecode.i18n.text
import android.content.Context
import android.net.Uri
import android.provider.OpenableColumns
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import okhttp3.MediaType
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody
import okio.BufferedSink
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream

internal const val ATTACHMENT_MIB = 1024L * 1024
internal const val LEGACY_ATTACHMENT_BYTES = 50 * ATTACHMENT_MIB
internal const val MAX_ATTACHMENT_BYTES = 512 * ATTACHMENT_MIB
internal const val MAX_FILE_ATTACHMENTS = 10
internal const val ATTACHMENT_CONTENT_TYPE = "application/octet-stream"

internal fun oneShotBody(type: MediaType, length: Long, write: (BufferedSink) -> Unit): RequestBody = object : RequestBody() {
    override fun contentType() = type
    override fun contentLength() = length
    override fun isOneShot() = true
    override fun writeTo(sink: BufferedSink) = write(sink)
}

internal inline fun InputStream.copyTransferTo(
    output: OutputStream,
    bufferSize: Int = 64 * 1024,
    canRead: () -> Boolean = { true },
    skipEmpty: Boolean = false,
    checkSize: (Long) -> Unit = {},
    onWritten: (Long) -> Unit = {},
): Long {
    val buffer = ByteArray(bufferSize)
    var total = 0L
    while (canRead()) {
        val count = read(buffer)
        if (count < 0) break
        if (skipEmpty && count == 0) continue
        total += count
        checkSize(total)
        output.write(buffer, 0, count)
        onWritten(total)
    }
    return total
}

@Serializable
data class UploadedFile(val id: String = "", val name: String = "", val size: Long = 0, val mime: String = ATTACHMENT_CONTENT_TYPE)

/** 本体は送信時に読み取る。 */
internal class SelectedFile(val uri: Uri, val name: String, val size: Long?, val mime: String) {
    var uploadedFor: ConnectionIdentity? = null
    var uploaded: UploadedFile? = null
}

internal suspend fun readSelectedFile(context: Context, uri: Uri): SelectedFile = withContext(Dispatchers.IO) {
    var name: String? = null
    var size: Long? = null
    context.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { cursor ->
        if (cursor.moveToFirst()) {
            fun column(key: String) = cursor.getColumnIndex(key).takeIf { it >= 0 && !cursor.isNull(it) }
            name = column(OpenableColumns.DISPLAY_NAME)?.let(cursor::getString)
            size = column(OpenableColumns.SIZE)?.let(cursor::getLong)?.takeIf { it >= 0 }
        }
    }
    val displayName = name?.takeIf { it.isNotBlank() } ?: uri.lastPathSegment?.substringAfterLast('/')?.takeIf { it.isNotBlank() } ?: appString(R.string.core_file)
    if ((size ?: 0L) > MAX_ATTACHMENT_BYTES) {
        throw IOException(appString(R.string.core_attachment_named_too_large, displayName, MAX_ATTACHMENT_BYTES / ATTACHMENT_MIB))
    }
    SelectedFile(uri, displayName, size, context.contentResolver.getType(uri)?.takeIf { it.isNotBlank() } ?: ATTACHMENT_CONTENT_TYPE)
}

/** サイズの申告値に頼らず、読み取り中に上限を検証する。 */
internal fun fileUploadBody(
    open: () -> InputStream, onProgress: (Long) -> Unit, checkActive: () -> Unit = {},
    maximum: Long = MAX_ATTACHMENT_BYTES, length: Long = -1, strings: AppStringResolver = applicationStrings,
): RequestBody = oneShotBody(ATTACHMENT_CONTENT_TYPE.toMediaType(), length) { sink ->
    var lastProgress = 0L
    val total = open().use { input ->
        input.copyTransferTo(sink.outputStream(), 16 * 1024, canRead = { checkActive(); true }, skipEmpty = true,
            checkSize = { if (it > maximum) throw IOException(strings.text(R.string.core_attachment_too_large, maximum / ATTACHMENT_MIB)) },
        ) { received ->
            val now = System.nanoTime()
            if (now - lastProgress >= 100_000_000L) { onProgress(received); lastProgress = now }
        }
    }
    onProgress(total)
}
