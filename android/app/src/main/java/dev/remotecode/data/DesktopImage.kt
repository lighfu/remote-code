package dev.remotecode.data

import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.Rect
import android.graphics.RectF
import java.io.IOException
import kotlin.math.min

private const val TileSize = 512
private fun tileCount(extent: Int) = (extent + TileSize - 1) / TileSize
private fun tileExtent(extent: Int, offset: Int) = min(TileSize, extent - offset)

private inline fun <T> tileOrigin(index: Int, columns: Int, read: (x: Int, y: Int) -> T): T =
    read(index % columns * TileSize, index / columns * TileSize)

internal inline fun forEachDesktopTile(
    columns: Int, x: Int, y: Int, width: Int, height: Int, visit: (index: Int, x: Int, y: Int) -> Unit,
) {
    for (row in y / TileSize..(y + height - 1) / TileSize) {
        for (column in x / TileSize..(x + width - 1) / TileSize) {
            visit(row * columns + column, column * TileSize, row * TileSize)
        }
    }
}

internal data class DesktopRegion(val x: Int, val y: Int, val width: Int, val height: Int, val sourceX: Int = 0, val sourceY: Int = 0) {
    fun fits(frameWidth: Int, frameHeight: Int): Boolean =
        width > 0 && height > 0 && fitsAt(x, y, frameWidth, frameHeight)

    fun fitsSource(w: Int, h: Int) = fitsAt(sourceX, sourceY, w, h)

    private fun fitsAt(left: Int, top: Int, frameWidth: Int, frameHeight: Int) =
        left >= 0 && top >= 0 && left.toLong() + width <= frameWidth && top.toLong() + height <= frameHeight

    companion object {
        fun parse(single: String?, atlas: String?): List<DesktopRegion> {
            if (single == null && atlas == null) return emptyList()
            if (single != null && atlas != null) throw IOException("Ambiguous desktop regions")
            val parts = if (single != null) listOf(single) else checkNotNull(atlas).split(';', limit = 9)
            if (atlas != null && parts.size !in 2..8) throw IOException("Invalid desktop atlas")
            val result = ArrayList<DesktopRegion>(parts.size)
            for (part in parts) {
                val v = part.split(',', limit = 7).map { it.toIntOrNull() ?: throw IOException("Invalid desktop region") }
                if (v.size != if (single != null) 4 else 6) throw IOException("Invalid desktop region")
                val region = DesktopRegion(v[0], v[1], v[2], v[3], v.getOrElse(4) { 0 }, v.getOrElse(5) { 0 })
                if (!region.fits(16_384, 16_384) || !region.fitsSource(16_384, 16_384) ||
                    result.any { region.intersects(it) || region.intersects(it, source = true) }) throw IOException("Invalid desktop rectangles")
                result.add(region)
            }
            return result
        }
    }

    fun covers(other: DesktopRegion) = x <= other.x && y <= other.y &&
        x + width >= other.x + other.width && y + height >= other.y + other.height

    // Keep the visible pieces and their corresponding coordinates in the original atlas.
    fun uncoveredBy(updates: List<DesktopRegion>): List<DesktopRegion> {
        if (updates.any { it.covers(this) }) return emptyList()
        var pieces = listOf(this)
        for (cut in updates) {
            if (pieces.none { it.intersects(cut) }) continue
            pieces = buildList {
                for (piece in pieces) {
                    val overlaps = piece.intersects(cut) { left, top, right, bottom ->
                        fun keep(x: Int, y: Int, r: Int, b: Int) {
                            if (r > x && b > y) add(DesktopRegion(x, y, r - x, b - y,
                                piece.sourceX + x - piece.x, piece.sourceY + y - piece.y))
                        }
                        keep(piece.x, piece.y, piece.x + piece.width, top)
                        keep(piece.x, bottom, piece.x + piece.width, piece.y + piece.height)
                        keep(piece.x, top, left, bottom)
                        keep(right, top, piece.x + piece.width, bottom)
                    }
                    if (!overlaps) add(piece)
                }
            }
        }
        return pieces
    }

    private inline fun intersects(other: DesktopRegion, source: Boolean = false, overlap: (Int, Int, Int, Int) -> Unit = { _, _, _, _ -> }): Boolean {
        val firstX = if (source) sourceX else x
        val firstY = if (source) sourceY else y
        val secondX = if (source) other.sourceX else other.x
        val secondY = if (source) other.sourceY else other.y
        val left = maxOf(firstX, secondX)
        val top = maxOf(firstY, secondY)
        val right = minOf(firstX + width, secondX + other.width)
        val bottom = minOf(firstY + height, secondY + other.height)
        if (left >= right || top >= bottom) return false
        overlap(left, top, right, bottom)
        return true
    }
}

// Keep recent patches as GPU-ready images. Only their still-visible pixels need to be
// baked into new immutable tiles when they exceed the decoder's memory/draw budget.
internal class DesktopImage private constructor(
    val width: Int,
    val height: Int,
    private val background: Background?,
    private val tiles: Array<Bitmap?>,
    private val overlays: List<Overlay> = emptyList(),
) {
    private val columns = tileCount(width)

    fun draw(canvas: Canvas, destination: RectF, paint: Paint) {
        if (canvas.isHardwareAccelerated) textureLimit = min(canvas.maximumBitmapWidth, canvas.maximumBitmapHeight)
        val saved = canvas.save()
        canvas.translate(destination.left, destination.top)
        canvas.scale(destination.width() / width, destination.height() / height)
        val clip = canvas.clipBounds
        val bounds = Rect()
        val backgroundTiles = background?.takeUnless { it.fits(canvas) }?.textures()
        if (background != null && backgroundTiles == null) {
            bounds.set(0, 0, width, height)
            canvas.drawBitmap(background.bitmap, null, bounds, paint)
        }
        for (index in tiles.indices) {
            val tile = tiles[index] ?: backgroundTiles?.get(index) ?: continue
            tileOrigin(index, columns) { x, y -> bounds.set(x, y, x + tile.width, y + tile.height) }
            if (!Rect.intersects(bounds, clip)) continue
            canvas.drawBitmap(tile, null, bounds, paint)
        }
        for (overlay in overlays) overlay.draw(canvas, paint, clip)
        canvas.restoreToCount(saved)
    }

    fun patch(regions: List<DesktopRegion>, bitmap: Bitmap): DesktopImage {
        val retained = ArrayDeque<Overlay>()
        for (old in overlays) {
            val visible = old.regions.flatMap { it.uncoveredBy(regions) }
            if (visible.isNotEmpty()) retained.addLast(old.copy(regions = visible))
        }
        val incoming = Overlay(Background(bitmap), regions)
        val direct = fitsTexture(bitmap)
        if (direct) retained.addLast(incoming)

        var next = tiles
        fun flatten(layer: Overlay) {
            if (next === tiles) next = tiles.clone()
            for (region in layer.regions) updateTiles(next, region, layer.source.bitmap)
        }
        var layeredBytes = retained.sumOf { it.source.bitmap.allocationByteCount.toLong() }
        var rects = retained.sumOf { it.regions.size }
        val keepLatest = if (direct) 1 else 0
        while (retained.size > keepLatest && (retained.size > MaxLayers || rects > MaxLayerRects || layeredBytes > layerBudget)) {
            val oldest = retained.removeFirst()
            flatten(oldest)
            rects -= oldest.regions.size
            layeredBytes -= oldest.source.bitmap.allocationByteCount
        }
        if (!direct) flatten(incoming)
        val remainingBackground = background?.takeIf { next === tiles || next.any { tile -> tile == null } }
        return DesktopImage(width, height, remainingBackground, next, retained)
    }

    private fun updateTiles(next: Array<Bitmap?>, region: DesktopRegion, bitmap: Bitmap) {
        val part = Rect(region.x, region.y, region.x + region.width, region.y + region.height)
        val src = Rect()
        val dst = Rect()
        forEachDesktopTile(columns, region.x, region.y, region.width, region.height) { index, x, y ->
            val w = tileExtent(width, x)
            val h = tileExtent(height, y)
            if (part.contains(x, y, x + w, y + h)) {
                next[index] = Bitmap.createBitmap(bitmap, region.sourceX + x - part.left, region.sourceY + y - part.top, w, h)
                return@forEachDesktopTile
            }
            val old = next[index] ?: checkNotNull(background).bitmap
            // Several surviving strips may touch the same tile in one update. Once a
            // private copy exists, only apply each new strip to it.
            val reuse = next[index] !== tiles[index] && old.isMutable
            val result = if (reuse) old else Bitmap.createBitmap(w, h, old.config ?: Bitmap.Config.ARGB_8888)
            val painter = Canvas(result)
            if (!reuse) {
                if (next[index] == null) src.set(x, y, x + w, y + h) else src.set(0, 0, w, h)
                dst.set(0, 0, w, h)
                painter.drawBitmap(old, src, dst, null)
            }
            dst.set(part)
            if (!dst.intersect(x, y, x + w, y + h)) return@forEachDesktopTile
            src.set(dst)
            src.offset(region.sourceX - part.left, region.sourceY - part.top)
            dst.offset(-x, -y)
            painter.drawBitmap(bitmap, src, dst, null)
            next[index] = result
        }
    }

    companion object {
        private const val CanvasByteLimit = 96 * 1024 * 1024
        private const val MaxLayers = 6
        private const val MaxLayerRects = 64
        private val layerBudget = minOf(24L * 1024 * 1024, Runtime.getRuntime().maxMemory() / 8)
        @Volatile private var textureLimit = 2048

        private fun fitsTexture(bitmap: Bitmap, maxWidth: Int = textureLimit, maxHeight: Int = textureLimit) =
            bitmap.width <= maxWidth && bitmap.height <= maxHeight &&
            bitmap.byteCount <= CanvasByteLimit

        fun full(bitmap: Bitmap): DesktopImage {
            val background = Background(bitmap)
            val tiles = arrayOfNulls<Bitmap>(background.size)
            val retained = background.takeIf { fitsTexture(bitmap) }
            if (retained == null) background.textures().copyInto(tiles)
            return DesktopImage(bitmap.width, bitmap.height, retained, tiles)
        }
    }

    private data class Overlay(val source: Background, val regions: List<DesktopRegion>) {
        fun draw(canvas: Canvas, paint: Paint, clip: Rect) {
            val src = Rect()
            val dst = Rect()
            val textures = if (source.fits(canvas)) null else source.textures()
            for (region in regions) {
                src.set(region.sourceX, region.sourceY, region.sourceX + region.width, region.sourceY + region.height)
                dst.set(region.x, region.y, region.x + region.width, region.y + region.height)
                if (!Rect.intersects(dst, clip)) continue
                if (textures == null) {
                    canvas.drawBitmap(source.bitmap, src, dst, paint)
                    continue
                }
                // A view can move to a canvas with a smaller texture limit.
                forEachDesktopTile(source.columns, region.sourceX, region.sourceY, region.width, region.height) { index, x, y ->
                    val tile = textures[index]
                    src.set(x, y, x + tile.width, y + tile.height)
                    if (!src.intersect(region.sourceX, region.sourceY, region.sourceX + region.width, region.sourceY + region.height)) return@forEachDesktopTile
                    dst.set(src)
                    dst.offset(region.x - region.sourceX, region.y - region.sourceY)
                    src.offset(-x, -y)
                    canvas.drawBitmap(tile, src, dst, paint)
                }
            }
        }
    }

    private class Background(val bitmap: Bitmap) {
        val columns = tileCount(bitmap.width)
        val size = columns * tileCount(bitmap.height)
        private var textureTiles: Array<Bitmap>? = null

        fun fits(canvas: Canvas) = !canvas.isHardwareAccelerated ||
            fitsTexture(bitmap, canvas.maximumBitmapWidth, canvas.maximumBitmapHeight)

        // Only the UI thread uses this cache. All incremental images share
        // the same base, even when that base exceeds the device texture size.
        fun textures(): Array<Bitmap> = textureTiles ?: Array(size) { index ->
            tileOrigin(index, columns) { x, y ->
                Bitmap.createBitmap(bitmap, x, y, tileExtent(bitmap.width, x), tileExtent(bitmap.height, y))
            }
        }.also { textureTiles = it }
    }
}
