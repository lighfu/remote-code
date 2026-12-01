package dev.remotecode.data

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import dev.remotecode.R
import dev.remotecode.i18n.AppStringResolver
import dev.remotecode.i18n.text
import java.io.IOException
import java.util.concurrent.atomic.AtomicReference
import okhttp3.Headers
import okio.BufferedSource

internal fun BufferedSource.readDesktopFrameBytes(length: Long): ByteArray =
    if (length < 0) readByteArray() else ByteArray(length.toInt()).also { readFully(it) }

internal fun BufferedSource.fitsDesktopFrameLength(length: Long, limit: Long, allowUnknown: Boolean = false): Boolean =
    if (length >= 0) length <= limit else allowUnknown && !request(limit + 1)

private const val desktopHeaderPrefix = "X-Remote-Code-Desktop-"
internal const val desktopImageMediaType = "image"

internal fun Headers.desktopCursorRevision(): Long? =
    this[desktopHeaderPrefix + "Cursor-Revision"]?.toLongOrNull()?.takeIf { it >= 0 }

internal data class DesktopCursor(val position: DesktopPoint? = null, val embedded: Boolean = false, val revision: Long? = null)

internal data class FrameHeaders(
    val layout: String,
    val capture: String,
    val etag: String?,
    val cursor: DesktopCursor,
    val captureMs: Long?,
    val frameAt: Long?,
    val paused: Boolean = false,
    val validatedAtMs: Long = 0, // Local elapsed time, independent of the PC's capture timestamp.
) {
    fun validates(previous: FrameHeaders?, validator: String? = etag) = validator != null && validator == previous?.etag && layout == previous.layout
}

internal fun Headers.desktopFrameHeaders(validatedAtMs: Long = 0): FrameHeaders {
    val layout = this[desktopHeaderPrefix + "Layout"]?.takeIf { it.isNotBlank() } ?: throw IOException("Missing desktop layout")
    val revision = desktopCursorRevision()
    fun coordinate(value: String) = value.toDoubleOrNull()?.takeIf { it in 0.0..1.0 } ?: throw IOException("Invalid desktop cursor")
    fun point(value: String) = DesktopPoint(coordinate(value.substringBefore(',')), coordinate(value.substringAfter(',', "")))
    val cursor = when (val mode = this[desktopHeaderPrefix + "Cursor"]) {
        null, "embedded" -> DesktopCursor(this[desktopHeaderPrefix + "Cursor-Position"]?.let(::point), embedded = true, revision = revision)
        "hidden" -> DesktopCursor(revision = revision)
        else -> DesktopCursor(point(mode), revision = revision)
    }
    return FrameHeaders(layout, this[desktopHeaderPrefix + "Capture"] ?: "gdi", this["ETag"], cursor,
        this[desktopHeaderPrefix + "Frame-Ms"]?.toDoubleOrNull()?.takeIf { it.isFinite() && it >= 0 }?.toLong(),
        this[desktopHeaderPrefix + "Frame-At"]?.toLongOrNull()?.takeIf { it > 0 },
        paused = this[desktopHeaderPrefix + "Paused"] == "1", validatedAtMs = validatedAtMs)
}

internal data class DesktopFrame(
    val image: DesktopImage, val headers: FrameHeaders, val codec: String, val decodeMs: Long,
    // Stream total (including skipped frames), or this response's body size when polling.
    val receivedPayloadBytes: Long,
    val decodeColor: DesktopDecodeColor,
    val compression: DesktopCompression? = null,
) {
    val layout get() = headers.layout
    val captureMethod get() = headers.capture
}

// Large virtual desktops can span several 4K monitors. Check the area before allocating pixels.
internal fun supportsFrameDimensions(width: Int, height: Int, native: Boolean): Boolean {
    val edge = if (native) 16_384 else 4096
    return width in 1..edge && height in 1..edge && width.toLong() * height <= 32L * 1024 * 1024
}

internal fun DesktopCapture.byteLimit(): Long {
    val limitMiB = when {
        resolution == DesktopResolution.Native -> 132L  // Includes row filters and PNG framing for 32 M pixels at 4 bytes/pixel.
        codec == "png" -> 32L
        else -> 12L
    }
    return minOf(limitMiB * 1024 * 1024, Runtime.getRuntime().maxMemory() / 2)
}

internal data class EncodedDesktopFrame(
    val bytes: ByteArray, val headers: FrameHeaders,
    val regions: List<DesktopRegion> = emptyList(), val baseETag: String? = null,
    val receivedPayloadBytes: Long = bytes.size.toLong(),
) {
    // Both packets have already passed wire ETag validation. An independent keyframe or
    // a patch replacing every affected pixel makes decoding the older packet redundant.
    fun replacedBy(next: EncodedDesktopFrame): EncodedDesktopFrame? = when {
        bytes === next.bytes -> copy(headers = next.headers, receivedPayloadBytes = next.receivedPayloadBytes)
        next.regions.isEmpty() -> next
        regions.isNotEmpty() && next.baseETag == headers.etag && next.headers.layout == headers.layout &&
            regions.all { old -> next.regions.any { it.covers(old) } } -> next.copy(baseETag = baseETag)
        else -> null
    }
}

// One reader publishes into the bounded channel, and one decoder takes the slot.
// Until the decoder takes it, a newer replacement can stay current without waiting
// for a slow decode or growing a queue of already-obsolete images on the socket.
internal class DesktopPacketSlot(first: EncodedDesktopFrame) {
    private val pending = AtomicReference<EncodedDesktopFrame?>(first)

    fun replace(next: EncodedDesktopFrame): Boolean {
        val old = pending.get() ?: return false
        val replacement = old.replacedBy(next) ?: return false
        return pending.compareAndSet(old, replacement)
    }

    fun take(): EncodedDesktopFrame = checkNotNull(pending.getAndSet(null))
}

internal fun <T> allocateDesktopFrame(strings: AppStringResolver, block: () -> T): T = try {
    block()
} catch (_: OutOfMemoryError) {
    throw ApiException(strings.text(R.string.desktop_frame_too_large))
}

internal fun DesktopCapture.decodeFrame(
    bytes: ByteArray, headers: FrameHeaders, strings: AppStringResolver,
    regions: List<DesktopRegion> = emptyList(), previous: DesktopImage? = null, receivedPayloadBytes: Long = bytes.size.toLong(),
): DesktopFrame {
    val start = System.nanoTime()
    val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    BitmapFactory.decodeByteArray(bytes, 0, bytes.size, options)
    if (options.outMimeType != "$desktopImageMediaType/$codec" || options.outWidth <= 0 || options.outHeight <= 0)
        throw ApiException(strings.text(R.string.desktop_invalid_frame))
    val highColor = decodeColor.uses32Bit(codec, resolution)
    val pixelBytes = options.outWidth.toLong() * options.outHeight * if (highColor) 4 else 2
    if (!supportsFrameDimensions(options.outWidth, options.outHeight, resolution == DesktopResolution.Native) ||
        pixelBytes > Runtime.getRuntime().maxMemory() / 2)
        throw ApiException(strings.text(R.string.desktop_frame_too_large))
    if (regions.isNotEmpty() && (previous == null ||
        regions.any { !it.fits(previous.width, previous.height) || !it.fitsSource(options.outWidth, options.outHeight) } ||
        (regions.size == 1 && (regions[0].width != options.outWidth || regions[0].height != options.outHeight))))
        throw IOException("Desktop patch dimensions do not match the frame")
    options.inJustDecodeBounds = false
    options.inPreferredConfig = if (highColor) Bitmap.Config.ARGB_8888 else Bitmap.Config.RGB_565
    val image = allocateDesktopFrame(strings) {
        val bitmap = BitmapFactory.decodeByteArray(bytes, 0, bytes.size, options) ?: throw IOException("Invalid desktop image")
        if (regions.isEmpty()) DesktopImage.full(bitmap) else checkNotNull(previous).patch(regions, bitmap)
    }
    return DesktopFrame(image, headers, codec, (System.nanoTime() - start) / 1_000_000, receivedPayloadBytes, decodeColor, compression)
}

/** A keyframe, an ordered region update, or a fresh validation of the last image. */
internal class DesktopFrameReader(
    private val source: BufferedSource, private val boundary: String, private val codec: String, private val limit: Long,
    private val allowRegions: Boolean = false, private val onPayloadBytes: (Int) -> Unit = {},
) {
    private var previous: EncodedDesktopFrame? = null

    fun next(now: () -> Long): EncodedDesktopFrame {
        if (previous != null && source.readUtf8LineStrict(2).isNotEmpty()) throw IOException("Invalid desktop frame separator")
        if (source.readUtf8LineStrict(100) != "--$boundary") throw IOException("Desktop stream ended")
        val builder = Headers.Builder()
        var headerBytes = 0
        while (true) {
            val line = source.readUtf8LineStrict(2048)
            if (line.isEmpty()) break
            headerBytes += line.length + 2
            if (headerBytes > 8192 || ':' !in line) throw IOException("Invalid desktop frame headers")
            builder.add(line.substringBefore(':'), line.substringAfter(':').trim())
        }
        val headers = builder.build()
        val meta = headers.desktopFrameHeaders()
        val regions = DesktopRegion.parse(headers[desktopHeaderPrefix + "Region"], headers[desktopHeaderPrefix + "Regions"])
        val baseETag = headers[desktopHeaderPrefix + "Base-ETag"]
        if (regions.isNotEmpty()) {
            if (!allowRegions || baseETag.isNullOrBlank() || !meta.validates(previous?.headers, baseETag) ||
                meta.etag.isNullOrBlank() || meta.etag == baseETag)
                throw IOException("Desktop patch requires its preceding image")
        } else if (baseETag != null) throw IOException("Unexpected desktop patch validator")
        val length = headers["Content-Length"]?.toLongOrNull() ?: throw IOException("Missing desktop frame length")
        if (!source.fitsDesktopFrameLength(length, limit)) throw IOException("Invalid desktop frame length")
        if (meta.paused && length != 0L) throw IOException("Paused desktop stream included an image")
        if (previous?.headers?.paused == true && !meta.paused && (length == 0L || regions.isNotEmpty()))
            throw IOException("Desktop stream resumed without a full image")
        val receivedAt = now()
        val bytes = when {
            length > 0 && headers["Content-Type"] == "$desktopImageMediaType/$codec" -> source.readDesktopFrameBytes(length)
            length == 0L && regions.isEmpty() && headers["Content-Type"] == "application/octet-stream" && meta.validates(previous?.headers) -> previous!!.bytes
            else -> throw IOException("Invalid desktop frame")
        }
        val total = (previous?.receivedPayloadBytes ?: 0L) + length
        if (length > 0) onPayloadBytes(length.toInt())
        return EncodedDesktopFrame(bytes, meta.copy(validatedAtMs = receivedAt), regions, baseETag, total).also { previous = it }
    }
}
