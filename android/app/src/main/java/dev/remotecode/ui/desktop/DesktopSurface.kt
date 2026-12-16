package dev.remotecode.ui.desktop

import android.content.Context
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Path
import android.graphics.RectF
import android.os.SystemClock
import android.view.MotionEvent
import android.view.VelocityTracker
import android.view.View
import android.view.ViewConfiguration
import dev.remotecode.data.DesktopDisplay
import dev.remotecode.data.DesktopFrame
import dev.remotecode.data.DesktopImage
import dev.remotecode.data.DesktopInput
import dev.remotecode.data.DesktopPoint
import java.util.UUID
import kotlin.math.abs
import kotlin.math.exp
import kotlin.math.max
import kotlin.math.hypot
import kotlin.math.min

/** The same rectangle is used for rendering and hit testing, including the letterbox. */
internal data class DesktopViewport(val left: Float, val top: Float, val width: Float, val height: Float) {
    fun filterBitmap(pixelated: Boolean, sourceWidth: Int, sourceHeight: Int): Boolean =
        !pixelated || (width < sourceWidth && height < sourceHeight)

    fun point(x: Float, y: Float): DesktopPoint? {
        if (width <= 0f || height <= 0f || x < left || y < top || x > left + width || y > top + height) return null
        return DesktopPoint(((x - left) / width).toDouble(), ((y - top) / height).toDouble())
    }

    fun transform(from: FingerPair, to: FingerPair, factor: Float, cursor: DesktopPoint?,
                  viewWidth: Int, viewHeight: Int): DesktopViewport {
        val resized = copy(width = width * factor, height = height * factor)
        if (cursor != null) return resized.centeredOn(cursor, viewWidth, viewHeight)
        return resized.copy(left = to.centerX - (from.centerX - left) * factor,
            top = to.centerY - (from.centerY - top) * factor)
    }

    fun centeredOn(point: DesktopPoint, viewWidth: Int, viewHeight: Int): DesktopViewport {
        fun origin(view: Int, content: Float, coordinate: Double): Float {
            val spare = view - content
            if (spare >= 0f) return spare / 2f
            return (view / 2f - coordinate.toFloat() * content).coerceIn(spare, 0f)
        }
        return copy(left = origin(viewWidth, width, point.x), top = origin(viewHeight, height, point.y))
    }

    fun keepCenterIn(next: DesktopViewport, viewWidth: Int, viewHeight: Int): DesktopViewport =
        point(viewWidth / 2f, viewHeight / 2f)?.let { next.centeredOn(it, viewWidth, viewHeight) } ?: next

    fun followNearEdge(point: DesktopPoint, viewWidth: Int, viewHeight: Int): DesktopViewport =
        follow(point, viewWidth, viewHeight, fraction = null)

    fun easeFollow(point: DesktopPoint, viewWidth: Int, viewHeight: Int, elapsedMs: Long): DesktopViewport {
        val fraction = (1.0 - exp(-elapsedMs.coerceIn(1L, 48L) / 55.0)).toFloat()
        return follow(point, viewWidth, viewHeight, fraction)
    }

    private fun follow(point: DesktopPoint, viewWidth: Int, viewHeight: Int, fraction: Float?): DesktopViewport {
        fun advance(origin: Float, content: Float, view: Int, coordinate: Double): Float {
            if (content <= view) return origin
            val position = origin + coordinate.toFloat() * content
            val visible = position.coerceIn(view * 0.2f, view * 0.8f)
            val goal = (origin + (visible - position)).coerceIn(view - content, 0f)
            if (fraction == null) return goal
            val next = if (abs(goal - origin) <= 0.5f) goal else origin + (goal - origin) * fraction
            val nextPosition = next + coordinate.toFloat() * content
            if (nextPosition in 0f..view.toFloat()) return next
            return (next + nextPosition.coerceIn(0f, view.toFloat()) - nextPosition).coerceIn(view - content, 0f)
        }
        return copy(left = advance(left, width, viewWidth, point.x), top = advance(top, height, viewHeight, point.y))
    }

    companion object {
        fun fit(viewWidth: Int, viewHeight: Int, bitmapWidth: Int, bitmapHeight: Int): DesktopViewport {
            val scale = min(viewWidth.toFloat() / bitmapWidth, viewHeight.toFloat() / bitmapHeight)
            val width = scale * bitmapWidth
            val height = scale * bitmapHeight
            return DesktopViewport((viewWidth - width) / 2, (viewHeight - height) / 2, width, height)
        }
    }
}

internal data class FingerPair(val centerX: Float, val centerY: Float, val span: Float) {
    companion object {
        fun of(x1: Float, y1: Float, x2: Float, y2: Float) =
            FingerPair((x1 + x2) / 2, (y1 + y2) / 2, hypot(x2 - x1, y2 - y1))
    }
}

internal data class DesktopFinger(val id: Int, val x: Float, val y: Float) {
    fun distance(other: DesktopFinger) = hypot(x - other.x, y - other.y)
}

private const val DesktopDragHoldMs = 180L
// Refresh the server's short lease so a disconnected client releases the button.
private const val DesktopDragRefreshMs = 1250L

/** Touches are classified before emitting PC input. A two-finger gesture never holds a Windows mouse button. */
internal class DesktopTouchGestures(
    private val slop: Float,
    private val doubleSlop: Float,
    private val doubleTimeout: Long,
    private val longTimeout: Long,
    private val viewport: () -> DesktopViewport,
    private val emit: (DesktopInput) -> Unit,
    private val transform: (from: FingerPair, to: FingerPair, scale: Float?) -> Unit,
    private val previewDrag: (DesktopPoint?) -> Unit = {},
) {
    var touchpad = true
        set(value) {
            if (field != value) cancel()
            field = value
        }
    var liveDrag = false
        set(value) {
            if (field != value) cancel()
            field = value
        }
    var pointerSpeed = 1f
    private enum class ContactPhase { Tap, Moved, Held, AfterPair }
    private class Contact(
        val start: DesktopFinger, val at: Long, var phase: ContactPhase = ContactPhase.Tap, var precedingTap: Tap? = null,
    ) {
        var last = start
        var pair: ContactPair? = null
        var drag: Drag? = null
    }
    private data class Tap(val finger: DesktopFinger, val at: Long)
    private data class Drag(val id: String?, var refreshAt: Long)
    private enum class PairMotion { Tap, Pending, Pan, Pinch, Wheel }
    private class ContactPair(first: DesktopFinger, val second: Contact, tap: Boolean) {
        val firstY = first.y
        val start = FingerPair.of(first.x, first.y, second.start.x, second.start.y)
        var previous = start
        var motion = if (tap) PairMotion.Tap else PairMotion.Pending
        val tap get() = motion == PairMotion.Tap
        var wheelRemainder = 0f
    }
    private var first: Contact? = null
    private var pending: Tap? = null

    // All deadlines use the same uptime clock as motion events.
    fun nextDeadline(): Long? = timedTransition(null)

    fun advance(now: Long) { timedTransition(now) }

    private inline fun fireAt(deadline: Long, now: Long?, fire: (Long) -> Unit): Long {
        if (now != null && now >= deadline) fire(now)
        return deadline
    }

    private fun timedTransition(now: Long?): Long? {
        pending?.let {
            val deadline = fireAt(it.at + doubleTimeout, now) { _ ->
                pending = null
                click("click", "cursorClick", it.finger)
            }
            if (now == null) return deadline
        }
        val contact = first ?: return null
        if (contact.pair != null || contact.phase == ContactPhase.Held) return null
        val active = contact.drag
        return when {
            touchpad && contact.precedingTap != null -> when {
                active == null -> fireAt(contact.at + DesktopDragHoldMs, now) { contact.beginDrag(it) }
                active.id != null -> fireAt(active.refreshAt, now) {
                    active.refreshAt = it + DesktopDragRefreshMs
                    emit(DesktopInput("cursorDragMove", DesktopPoint(0.0, 0.0), dragId = active.id))
                }
                else -> null
            }
            !touchpad && contact.phase == ContactPhase.Tap && contact.precedingTap == null -> fireAt(contact.at + longTimeout, now) {
                contact.phase = ContactPhase.Held
                click("rightClick", "cursorRightClick", contact.start)
            }
            else -> null
        }
    }

    fun down(finger: DesktopFinger, time: Long) {
        advance(time)
        val prior = pending
        cancel()
        val precedingTap = prior?.takeIf { finger.distance(it.finger) <= doubleSlop && time - it.at < doubleTimeout }
        if (precedingTap == null && prior != null) click("click", "cursorClick", prior.finger)
        first = Contact(finger, time, precedingTap = precedingTap)
    }

    fun secondDown(firstNow: DesktopFinger, next: DesktopFinger, time: Long) {
        val one = first ?: return
        if (firstNow.id != one.start.id || one.pair != null) {
            cancel()
            return
        }
        val hadDrag = one.drag != null
        one.finishDrag()
        // Keep a preceding single tap if the next gesture did not start a drag.
        if (!hadDrag) one.precedingTap?.let { click("click", "cursorClick", it.finger) }
        one.precedingTap = null
        val tap = !hadDrag && one.phase == ContactPhase.Tap && firstNow.distance(one.start) <= slop && time - one.at < doubleTimeout
        one.last = firstNow
        one.pair = ContactPair(firstNow, Contact(next, time), tap)
    }

    fun move(finger: DesktopFinger, other: DesktopFinger? = null, time: Long? = null) {
        val one = first ?: return
        val paired = one.pair
        if (paired != null) {
            fun update(f: DesktopFinger) {
                val contact = if (f.id == one.start.id) one else paired.second
                contact.last = f
                if (paired.tap && f.distance(contact.start) > slop) paired.motion = PairMotion.Pending
            }
            update(finger)
            if (other != null) {
                update(other)
                handlePairMove(one, paired)
            }
            return
        }
        if (finger.id != one.start.id || one.phase == ContactPhase.Held) return
        val motionSlop = if (touchpad) slop * 0.5f else slop
        if (touchpad && one.precedingTap != null) {
            val now = time ?: one.at
            if (one.drag == null && finger.distance(one.start) <= motionSlop && now < one.at + DesktopDragHoldMs) return
            val active = one.drag ?: one.beginDrag(now)
            if (active.id == null) {
                previewDrag(relativeDelta(one.start, finger))
            } else {
                relativeDelta(one.last, finger)?.let { emit(DesktopInput("cursorDragMove", it, dragId = active.id)) }
            }
            if (one.last != finger) one.phase = ContactPhase.Moved
        } else {
            if (one.phase == ContactPhase.Tap) {
                if (finger.distance(one.start) <= motionSlop) return
                one.phase = ContactPhase.Moved
            }
            if (touchpad) relativeDelta(one.last, finger)?.let { emit(DesktopInput("moveBy", it)) }
        }
        one.last = finger
    }

    fun pointerUp(lifted: DesktopFinger, remaining: DesktopFinger, time: Long) {
        move(lifted, remaining, time)
        if (!touchpad || first?.pair?.tap != false) return
        first = Contact(remaining, time, phase = ContactPhase.AfterPair)
    }

    private fun Contact.beginDrag(now: Long): Drag {
        val active = Drag(if (liveDrag) UUID.randomUUID().toString() else null, now + DesktopDragRefreshMs)
        drag = active
        active.id?.let { emit(DesktopInput("cursorDragStart", dragId = it)) }
        return active
    }

    private fun Contact.finishDrag() {
        val active = drag ?: return
        drag = null
        if (active.id == null) previewDrag(null)
        else emit(DesktopInput("cursorDragEnd", dragId = active.id))
    }

    private fun handlePairMove(one: Contact, pair: ContactPair) {
        val two = pair.second
        val start = pair.start
        val previous = pair.previous
        val next = FingerPair.of(one.last.x, one.last.y, two.last.x, two.last.y)
        if (pair.tap || previous == next) return
        val oldMotion = pair.motion
        if (oldMotion == PairMotion.Pending || oldMotion == PairMotion.Pan) {
            val dx = abs(next.centerX - start.centerX)
            val dy = abs(next.centerY - start.centerY)
            val spanChange = abs(next.span - start.span)
            val parallelY = (one.last.y - pair.firstY) * (two.last.y - two.start.y) > 0f
            pair.motion = when {
                spanChange > slop && (!touchpad || spanChange >= max(dx, dy)) -> PairMotion.Pinch
                oldMotion == PairMotion.Pan -> PairMotion.Pan
                touchpad && parallelY && dy > slop && dy > dx -> PairMotion.Wheel
                dx > slop && dx >= dy || !touchpad && dy > slop -> PairMotion.Pan
                else -> return
            }
        }
        when (pair.motion) {
            PairMotion.Wheel -> {
                val pixelsPerTick = (slop * 3f).coerceAtLeast(1f)
                val dy = next.centerY - previous.centerY
                if (oldMotion != PairMotion.Wheel) {
                    // The first notch starts at the gesture threshold. Keep full spacing after it.
                    val lead = pixelsPerTick - slop
                    pair.wheelRemainder = if (dy > 0f) lead else -lead
                }
                pair.wheelRemainder += dy
                var ticks = (pair.wheelRemainder / pixelsPerTick).toInt()
                pair.wheelRemainder -= ticks * pixelsPerTick
                while (ticks != 0) {
                    val batch = ticks.coerceIn(-MaxDesktopWheelTicks, MaxDesktopWheelTicks)
                    emit(DesktopInput("cursorScroll", delta = batch))
                    ticks -= batch
                }
            }
            PairMotion.Pinch -> {
                val reference = if (oldMotion == PairMotion.Pinch) previous.span else start.span
                if (reference >= 1f && next.span >= 1f) transform(previous, next, next.span / reference)
            }
            PairMotion.Pan -> transform(previous, next, null)
            PairMotion.Pending, PairMotion.Tap -> return
        }
        pair.previous = next
    }

    fun up(finger: DesktopFinger, time: Long): Boolean {
        val one = first ?: return false
        move(finger, time = time)
        val activeDrag = one.drag
        val paired = one.pair
        val canGlide = touchpad && paired == null && activeDrag == null && one.precedingTap == null &&
            one.phase == ContactPhase.Moved && finger.distance(one.start) >= slop * 2f
        when {
            paired != null -> if (paired.tap && time - one.at <= doubleTimeout) {
                click("rightClick", "cursorRightClick", one.start)
            }
            one.phase == ContactPhase.Held -> Unit
            activeDrag != null -> {
                one.finishDrag()
                if (activeDrag.id == null) {
                    val delta = relativeDelta(one.start, finger)
                    if (delta != null) emit(DesktopInput("cursorDragBy", delta))
                    else if (one.phase == ContactPhase.Tap) click("click", "cursorClick", finger)
                }
            }
            one.phase != ContactPhase.Tap -> if (!touchpad) {
                val box = viewport()
                val start = box.point(one.start.x, one.start.y)
                val end = box.point(finger.x, finger.y)
                if (start != null && end != null) emit(DesktopInput("drag", point = start, end = end))
            }
            one.precedingTap != null -> click("doubleClick", "cursorDoubleClick", finger)
            touchpad && time - one.at >= longTimeout -> Unit
            else -> pending = Tap(finger, time)
        }
        first = null
        return canGlide
    }

    private fun relativeDelta(from: DesktopFinger, to: DesktopFinger): DesktopPoint? {
        val box = viewport()
        if (box.width <= 0 || box.height <= 0) return null
        val dx = ((to.x - from.x) * pointerSpeed / box.width).toDouble().coerceIn(-1.0, 1.0)
        val dy = ((to.y - from.y) * pointerSpeed / box.height).toDouble().coerceIn(-1.0, 1.0)
        return if (dx != 0.0 || dy != 0.0) DesktopPoint(dx, dy) else null
    }

    private fun click(direct: String, cursor: String, finger: DesktopFinger) {
        if (touchpad) emit(DesktopInput(cursor))
        else viewport().point(finger.x, finger.y)?.let { emit(DesktopInput(direct, it)) }
    }

    fun cancel() {
        first?.finishDrag()
        pending = null
        first = null
    }
}

internal const val MaxDesktopZoom = 32f
private const val GlideReleasePauseMs = 70L

internal class DesktopSurface(context: Context) : View(context) {
    var send: (DesktopInput, Boolean, DesktopPoint?) -> Boolean = { _, _, _ -> false }
    var discardPendingGlide: () -> DesktopGlideRollback? = { null }
    var canGlide: () -> Boolean = { false }
    var onZoomChanged: (Float) -> Unit = {}
    var onFrameDrawn: () -> Unit = {}
    private var image: DesktopImage? = null
    private var reportFrame = false
    private val paint = Paint(Paint.FILTER_BITMAP_FLAG)
    private var pixelated = false
    private val destination = RectF()
    private val pointer = DesktopPointerPreview()
    private val pointerPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply { strokeJoin = Paint.Join.ROUND }
    private val arrow = Path().apply {
        moveTo(0f, 0f)
        lineTo(0f, 17f)
        lineTo(4.5f, 13f)
        lineTo(8f, 20f)
        lineTo(11f, 18.5f)
        lineTo(7.5f, 11.5f)
        lineTo(14.5f, 11.5f)
        close()
    }
    private var followingPointer = true
    private var dragPosition: DesktopPoint? = null
    private var zoom = 1f
    private var panX = 0f
    private var panY = 0f
    private val configuration = ViewConfiguration.get(context)
    private var velocityTracker: VelocityTracker? = null
    private var lastTrackedFinger: DesktopFinger? = null
    private var lastMotionAt = -1L
    private var glide: DesktopCursorGlide? = null
    private var pointerGlide = false
    private var followedAt: Long? = null
    private val followTick = Runnable {
        val previous = followedAt
        followedAt = null
        val point = followingPoint()
        if (previous != null && point != null) {
            val next = viewport().easeFollow(point, width, height, SystemClock.uptimeMillis() - previous)
            panTo(next)
            invalidate()
            followPointer()
        }
    }
    private val glideTick = object : Runnable {
        override fun run() {
            val motion = glide ?: return
            val delta = motion.advance(SystemClock.uptimeMillis())
            if (delta != null && canGlide() && !dispatch(DesktopInput("moveBy", delta), gliding = true)) {
                stopCursorGlide()
                return
            }
            if (motion.finished) glide = null
            else postOnAnimation(this)
        }
    }
    private val gestures = DesktopTouchGestures(
        configuration.scaledTouchSlop.toFloat(), configuration.scaledDoubleTapSlop.toFloat(),
        ViewConfiguration.getDoubleTapTimeout().toLong(), ViewConfiguration.getLongPressTimeout().toLong(),
        ::viewport, ::sendGesture, { from, to, scale -> transformView(from, to, scale) }, ::previewDrag,
    )
    private val touchpad get() = gestures.touchpad

    fun configure(pixelated: Boolean, touchpad: Boolean, liveDrag: Boolean, pointerSpeed: Float, pointerGlide: Boolean) {
        if (this.pixelated != pixelated) {
            this.pixelated = pixelated
            postInvalidateOnAnimation()
        }
        val speed = pointerSpeed.coerceIn(0.25f, 4f)
        if (this.touchpad == touchpad && gestures.liveDrag == liveDrag && gestures.pointerSpeed == speed &&
            this.pointerGlide == pointerGlide) return
        stopMotion()
        this.pointerGlide = pointerGlide
        if (this.touchpad != touchpad) {
            gestures.touchpad = touchpad
            followingPointer = touchpad
            if (touchpad) followPointer() else stopFollowing()
        }
        if (gestures.liveDrag != liveDrag) {
            gestures.liveDrag = liveDrag
            scheduleTick()
        }
        gestures.pointerSpeed = speed
    }

    private fun cancelGestures() = stopMotion(stopFollow = true, cancelTouches = true)

    private fun stopMotion(stopFollow: Boolean = false, cancelTouches: Boolean = false) {
        stopCursorGlide()
        if (stopFollow) stopFollowing()
        clearTouchVelocity()
        if (cancelTouches) {
            gestures.cancel()
            scheduleTick()
        }
    }

    fun stopCursorGlide() {
        if (glide != null) {
            glide = null
            removeCallbacks(glideTick)
        }
        discardPendingGlide()?.let {
            pointer.rewindGlide(it)
            postInvalidateOnAnimation()
        }
    }

    private fun clearTouchVelocity() {
        velocityTracker?.recycle()
        velocityTracker = null
        lastTrackedFinger = null
        lastMotionAt = -1L
    }

    private val tick = Runnable {
        scheduled = null
        gestures.advance(SystemClock.uptimeMillis())
        scheduleTick()
    }
    private var scheduled: Long? = null

    init { isClickable = true }

    fun showFrame(frame: DesktopFrame, display: String, displays: List<DesktopDisplay>) {
        pointer.setDisplays(display, displays)
        val image = frame.image
        val previousImage = this.image
        val newImage = previousImage !== image
        updatePointer(redraw = newImage) {
            pointer.sample(frame.headers.cursor)
            if (pointer.location == null) dragPosition = null
            if (newImage) {
                val previousBox = previousImage?.takeIf { it.width != image.width || it.height != image.height }?.let { viewport() }
                this.image = image
                if (previousBox != null) panTo(previousBox.keepCenterIn(viewport(), width, height))
                if (previousImage == null) onZoomChanged(zoom)
                reportFrame = true
            }
        }
    }

    fun settleCursor(revision: Long?, moreQueued: Boolean) = updatePointer { pointer.settle(revision, moreQueued) }

    private inline fun updatePointer(redraw: Boolean = false, change: () -> Unit) {
        val previous = pointer.position
        val embedded = pointer.embedded
        change()
        followPointer()
        if (redraw || previous != pointer.position || embedded != pointer.embedded) postInvalidateOnAnimation()
    }

    fun resetCursorPrediction(cancelTouches: Boolean = false) {
        stopMotion(stopFollow = true, cancelTouches = cancelTouches)
        if (cancelTouches) stopFollowing() // A cancelled drag can post a follow tick.
        dragPosition = null
        pointer.reset()
        postInvalidateOnAnimation()
    }

    fun fit() {
        stopMotion(stopFollow = true)
        followingPointer = touchpad
        zoom = 1f
        panX = 0f
        panY = 0f
        onZoomChanged(zoom)
        invalidate()
    }

    fun zoomBy(factor: Float) {
        if (!factor.isFinite() || factor <= 0f) return
        stopMotion()
        val center = FingerPair(width / 2f, height / 2f, 1f)
        transformView(center, center, factor, dragPosition ?: pointer.location)
    }

    private fun transformView(from: FingerPair, to: FingerPair, scale: Float?, cursor: DesktopPoint? = null) {
        stopFollowing()
        val next = (zoom * (scale ?: 1f)).coerceIn(1f, MaxDesktopZoom)
        val box = viewport()
        followingPointer = touchpad && cursor != null
        val result = box.transform(from, to, next / zoom, cursor, width, height)
        panTo(result)
        if (next != zoom) {
            zoom = next
            onZoomChanged(next)
        }
        postInvalidateOnAnimation()
    }

    private fun panTo(box: DesktopViewport) {
        panX = box.left - (width - box.width) / 2f
        panY = box.top - (height - box.height) / 2f
    }

    private fun viewport(): DesktopViewport {
        val frame = image ?: return DesktopViewport(0f, 0f, 0f, 0f)
        val fitted = DesktopViewport.fit(width, height, frame.width, frame.height)
        val w = fitted.width * zoom
        val h = fitted.height * zoom
        val maxX = ((w - width) / 2).coerceAtLeast(0f)
        val maxY = ((h - height) / 2).coerceAtLeast(0f)
        panX = panX.coerceIn(-maxX, maxX)
        panY = panY.coerceIn(-maxY, maxY)
        return DesktopViewport((width - w) / 2 + panX, (height - h) / 2 + panY, w, h)
    }

    // Keep the zoomed image still during precise movement and pan only near an edge.
    private fun followingPoint(): DesktopPoint? =
        if (touchpad && followingPointer && zoom > 1f && width > 0 && height > 0) dragPosition ?: pointer.location else null

    private fun followPointer() {
        if (followedAt != null) return
        val point = followingPoint() ?: return
        val box = viewport()
        if (box != box.followNearEdge(point, width, height)) {
            followedAt = SystemClock.uptimeMillis()
            postOnAnimation(followTick)
        }
    }

    private fun stopFollowing() {
        if (followedAt == null) return
        followedAt = null
        removeCallbacks(followTick)
    }

    private fun previewDrag(delta: DesktopPoint?) {
        val point = delta?.let(pointer::relativePosition)
        if (point == dragPosition) return
        updatePointer(redraw = true) {
            dragPosition = point
            if (point != null) followingPointer = true
        }
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        stopMotion()
        followPointer()
    }

    override fun onDraw(canvas: Canvas) {
        canvas.drawColor(Color.BLACK)
        val frame = image ?: return
        val box = viewport()
        destination.set(box.left, box.top, box.left + box.width, box.top + box.height)
        paint.isFilterBitmap = box.filterBitmap(pixelated, frame.width, frame.height)
        frame.draw(canvas, destination, paint)
        (dragPosition ?: pointer.position)?.let { drawPointer(canvas, box, it) }
        if (reportFrame) {
            reportFrame = false
            onFrameDrawn()
        }
    }

    private fun drawPointer(canvas: Canvas, box: DesktopViewport, point: DesktopPoint) {
        val save = canvas.save()
        canvas.clipRect(destination)
        canvas.translate(box.left + point.x.toFloat() * box.width, box.top + point.y.toFloat() * box.height)
        val scale = resources.displayMetrics.density
        canvas.scale(scale, scale)
        // Custom Windows cursors are part of the image. Mark pending motion with a ring.
        val ring = pointer.embedded
        fun draw() = if (ring) canvas.drawCircle(0f, 0f, 6f, pointerPaint) else canvas.drawPath(arrow, pointerPaint)
        pointerPaint.style = Paint.Style.STROKE
        pointerPaint.color = Color.BLACK
        pointerPaint.strokeWidth = if (ring) 3f else 2f
        draw()
        pointerPaint.color = Color.WHITE
        if (ring) pointerPaint.strokeWidth = 1.4f else pointerPaint.style = Paint.Style.FILL
        draw()
        canvas.restoreToCount(save)
    }

    private fun scheduleTick() {
        val deadline = gestures.nextDeadline()
        if (deadline == scheduled) return
        removeCallbacks(tick)
        scheduled = deadline
        if (deadline != null) postDelayed(tick, max(0L, deadline - SystemClock.uptimeMillis()))
    }

    private fun sendGesture(input: DesktopInput) {
        if (input.type == "click" || input.type == "cursorClick") dispatchClick(input)
        else dispatch(input)
    }

    private fun dispatch(input: DesktopInput, gliding: Boolean = false): Boolean {
        val precise = pointer.quantize(input) ?: return true
        if (!send(precise, gliding, pointer.location.takeIf { gliding })) return false
        updatePointer {
            pointer.queued(precise)
            if (touchpad && precise.relativePointerMovement != null) followingPointer = true
        }
        return true
    }

    override fun performClick(): Boolean {
        dispatchClick(null)
        return true
    }

    private fun dispatchClick(input: DesktopInput?) {
        super.performClick()
        stopCursorGlide()
        val action = input ?: if (touchpad) DesktopInput("cursorClick")
            else viewport().point(width / 2f, height / 2f)?.let { DesktopInput("click", it) }
        if (action != null) dispatch(action)
    }

    private fun MotionEvent.finger(index: Int) = DesktopFinger(getPointerId(index), getX(index), getY(index))

    private fun finishTouch(finger: DesktopFinger, time: Long) {
        val eligible = gestures.up(finger, time)
        val tracker = velocityTracker
        if (eligible && tracker != null && lastMotionAt >= 0 && time - lastMotionAt in 0..GlideReleasePauseMs) {
            // MOVE includes Android's batched samples. A stationary ACTION_UP must not replace them.
            tracker.computeCurrentVelocity(1000, configuration.scaledMaximumFlingVelocity.toFloat())
            val minSpeed = max(configuration.scaledMinimumFlingVelocity * 3f, 300f * resources.displayMetrics.density)
            glide = DesktopCursorGlide.start(
                tracker.getXVelocity(finger.id), tracker.getYVelocity(finger.id),
                minSpeed, viewport(), gestures.pointerSpeed, time,
            )
            if (glide != null) postOnAnimation(glideTick)
        }
        clearTouchVelocity()
    }

    override fun onTouchEvent(event: MotionEvent): Boolean {
        val time = event.eventTime
        when (event.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                stopMotion()
                val finger = event.finger(0)
                if (pointerGlide && touchpad && event.getToolType(0) == MotionEvent.TOOL_TYPE_FINGER) {
                    velocityTracker = VelocityTracker.obtain().also { it.addMovement(event) }
                    lastTrackedFinger = finger
                }
                gestures.down(finger, time)
            }
            MotionEvent.ACTION_POINTER_DOWN -> {
                clearTouchVelocity()
                if (event.pointerCount == 2) {
                    gestures.secondDown(event.finger(1 - event.actionIndex), event.finger(event.actionIndex), time)
                } else gestures.cancel()
            }
            MotionEvent.ACTION_MOVE -> if (event.pointerCount <= 2) {
                val finger = event.finger(0)
                if (event.pointerCount == 1) {
                    velocityTracker?.let {
                        it.addMovement(event)
                        if (lastTrackedFinger != finger) lastMotionAt = time
                        lastTrackedFinger = finger
                    }
                }
                gestures.move(finger, if (event.pointerCount == 2) event.finger(1) else null, time)
            }
            MotionEvent.ACTION_POINTER_UP -> if (event.pointerCount == 2) {
                gestures.pointerUp(event.finger(event.actionIndex), event.finger(1 - event.actionIndex), time)
            }
            MotionEvent.ACTION_UP -> finishTouch(event.finger(0), time)
            MotionEvent.ACTION_CANCEL -> cancelGestures()
        }
        scheduleTick()
        return true
    }

    override fun onDetachedFromWindow() {
        cancelGestures()
        send = { _, _, _ -> false }
        discardPendingGlide = { null }
        canGlide = { false }
        onZoomChanged = {}
        onFrameDrawn = {}
        image = null
        pointer.reset()
        super.onDetachedFromWindow()
    }
}
