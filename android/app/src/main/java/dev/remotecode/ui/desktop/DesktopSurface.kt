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
import dev.remotecode.data.DesktopCursor
import dev.remotecode.data.DesktopDisplay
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

    fun followNearEdge(point: DesktopPoint, viewWidth: Int, viewHeight: Int): DesktopViewport {
        fun follow(origin: Float, content: Float, view: Int, coordinate: Double): Float {
            if (content <= view) return origin
            val position = origin + coordinate.toFloat() * content
            val visible = position.coerceIn(view * 0.2f, view * 0.8f)
            return (origin + (visible - position)).coerceIn(view - content, 0f)
        }
        return copy(left = follow(left, width, viewWidth, point.x), top = follow(top, height, viewHeight, point.y))
    }

    fun easeFollow(point: DesktopPoint, viewWidth: Int, viewHeight: Int, elapsedMs: Long): DesktopViewport {
        val target = followNearEdge(point, viewWidth, viewHeight)
        val fraction = (1.0 - exp(-elapsedMs.coerceIn(1L, 48L) / 55.0)).toFloat()
        fun advance(origin: Float, goal: Float, content: Float, view: Int, coordinate: Double): Float {
            if (content <= view) return origin
            val next = if (abs(goal - origin) <= 0.5f) goal else origin + (goal - origin) * fraction
            val position = next + coordinate.toFloat() * content
            if (position in 0f..view.toFloat()) return next
            return (next + position.coerceIn(0f, view.toFloat()) - position).coerceIn(view - content, 0f)
        }
        return copy(left = advance(left, target.left, width, viewWidth, point.x),
            top = advance(top, target.top, height, viewHeight, point.y))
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
    private data class Contact(val start: DesktopFinger, val at: Long, var last: DesktopFinger = start,
                               var moved: Boolean = false, var held: Boolean = false, val afterPair: Boolean = false)
    private data class Tap(val finger: DesktopFinger, val at: Long)
    private data class Drag(val id: String?, var refreshAt: Long)
    private enum class PairMotion { Pending, Pan, Pinch, Wheel }
    private var first: Contact? = null
    private var second: Contact? = null
    private var previousPair: FingerPair? = null
    private var startingPair: FingerPair? = null
    private var pairFirstY = 0f
    private var pairMotion = PairMotion.Pending
    private var wheelRemainder = 0f
    private var pending: Tap? = null
    private var doubleTap: Tap? = null
    private var drag: Drag? = null
    private var twoFingerTap = false

    // All deadlines use the same uptime clock as motion events.
    fun nextDeadline(): Long? {
        pending?.let { return it.at + doubleTimeout }
        val contact = first ?: return null
        if (second != null || contact.held) return null
        if (touchpad && doubleTap != null) {
            val active = drag ?: return contact.at + DesktopDragHoldMs
            return active.id?.let { active.refreshAt }
        }
        return if (!touchpad && !contact.moved && doubleTap == null) contact.at + longTimeout else null
    }

    fun advance(now: Long) {
        pending?.takeIf { now >= it.at + doubleTimeout }?.let {
            pending = null
            click("click", "cursorClick", it.finger)
        }
        val contact = first ?: return
        if (second != null || contact.held) return
        if (touchpad && doubleTap != null) {
            val active = drag
            if (active == null && now >= contact.at + DesktopDragHoldMs) {
                beginDrag(now)
            } else if (active?.id != null && now >= active.refreshAt) {
                active.refreshAt = now + DesktopDragRefreshMs
                emit(DesktopInput("cursorDragMove", DesktopPoint(0.0, 0.0), dragId = active.id))
            }
        } else if (!touchpad && doubleTap == null && !contact.moved && now >= contact.at + longTimeout) {
            contact.held = true
            click("rightClick", "cursorRightClick", contact.start)
        }
    }

    fun down(finger: DesktopFinger, time: Long) {
        advance(time)
        val prior = pending
        pending = null
        cancel()
        if (prior != null && finger.distance(prior.finger) <= doubleSlop && time - prior.at < doubleTimeout) {
            doubleTap = prior
        } else if (prior != null) {
            click("click", "cursorClick", prior.finger)
        }
        first = Contact(finger, time)
    }

    fun secondDown(firstNow: DesktopFinger, next: DesktopFinger, time: Long) {
        val one = first ?: return
        if (firstNow.id != one.start.id || second != null) {
            cancel()
            return
        }
        val hadDrag = drag != null
        finishDrag()
        // Keep a preceding single tap if the next gesture did not start a drag.
        if (!hadDrag) doubleTap?.let { click("click", "cursorClick", it.finger) }
        doubleTap = null
        twoFingerTap = !hadDrag && !one.moved && !one.held && firstNow.distance(one.start) <= slop && time - one.at < doubleTimeout
        one.last = firstNow
        second = Contact(next, time)
        val pair = FingerPair.of(firstNow.x, firstNow.y, next.x, next.y)
        previousPair = pair
        startingPair = pair
        pairFirstY = firstNow.y
        pairMotion = PairMotion.Pending
        wheelRemainder = 0f
    }

    fun move(finger: DesktopFinger, other: DesktopFinger? = null, time: Long? = null) {
        val one = first ?: return
        val two = second
        if (two != null) {
            fun update(f: DesktopFinger) {
                val contact = if (f.id == one.start.id) one else two
                contact.last = f
                if (f.distance(contact.start) > slop) twoFingerTap = false
            }
            update(finger)
            if (other != null) {
                update(other)
                handlePairMove(one, two)
            }
            return
        }
        if (finger.id != one.start.id) return
        val motionSlop = if (touchpad) slop * 0.5f else slop
        if (touchpad && doubleTap != null) {
            val now = time ?: one.at
            if (drag == null && finger.distance(one.start) <= motionSlop && now < one.at + DesktopDragHoldMs) return
            val active = drag ?: beginDrag(now)
            if (active.id == null) {
                previewDrag(relativeDelta(one.start, finger))
            } else {
                relativeDelta(one.last, finger)?.let { emit(DesktopInput("cursorDragMove", it, dragId = active.id)) }
            }
            if (one.last != finger) one.moved = true
            one.last = finger
            return
        }
        if (!one.moved && finger.distance(one.start) <= motionSlop) return
        one.moved = true
        if (touchpad && !one.held) {
            relativeDelta(one.last, finger)?.let { emit(DesktopInput("moveBy", it)) }
        }
        one.last = finger
    }

    fun pointerUp(lifted: DesktopFinger, remaining: DesktopFinger, time: Long) {
        move(lifted, remaining, time)
        if (!touchpad || second == null || twoFingerTap) return
        first = Contact(remaining, time, moved = true, afterPair = true)
        second = null
        previousPair = null
        startingPair = null
    }

    private fun beginDrag(now: Long): Drag {
        val active = Drag(if (liveDrag) UUID.randomUUID().toString() else null, now + DesktopDragRefreshMs)
        drag = active
        active.id?.let { emit(DesktopInput("cursorDragStart", dragId = it)) }
        return active
    }

    private fun finishDrag() {
        val active = drag ?: return
        drag = null
        if (active.id == null) previewDrag(null)
        else emit(DesktopInput("cursorDragEnd", dragId = active.id))
    }

    private fun handlePairMove(one: Contact, two: Contact) {
        val start = startingPair ?: return
        val previous = previousPair ?: return
        val next = FingerPair.of(one.last.x, one.last.y, two.last.x, two.last.y)
        if (twoFingerTap || previous == next) return
        val oldMotion = pairMotion
        if (oldMotion == PairMotion.Pending || oldMotion == PairMotion.Pan) {
            val dx = abs(next.centerX - start.centerX)
            val dy = abs(next.centerY - start.centerY)
            val spanChange = abs(next.span - start.span)
            val parallelY = (one.last.y - pairFirstY) * (two.last.y - two.start.y) > 0f
            pairMotion = when {
                spanChange > slop && (!touchpad || spanChange >= max(dx, dy)) -> PairMotion.Pinch
                oldMotion == PairMotion.Pan -> PairMotion.Pan
                touchpad && parallelY && dy > slop && dy > dx -> PairMotion.Wheel
                dx > slop && dx >= dy || !touchpad && dy > slop -> PairMotion.Pan
                else -> return
            }
        }
        twoFingerTap = false
        when (pairMotion) {
            PairMotion.Wheel -> {
                val pixelsPerTick = (slop * 3f).coerceAtLeast(1f)
                val dy = next.centerY - previous.centerY
                if (oldMotion != PairMotion.Wheel) {
                    // The first notch starts at the gesture threshold. Keep full spacing after it.
                    val lead = pixelsPerTick - slop
                    wheelRemainder = if (dy > 0f) lead else -lead
                }
                wheelRemainder += dy
                var ticks = (wheelRemainder / pixelsPerTick).toInt()
                wheelRemainder -= ticks * pixelsPerTick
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
            PairMotion.Pending -> return
        }
        previousPair = next
    }

    fun up(finger: DesktopFinger, time: Long): Boolean {
        val one = first ?: return false
        move(finger, time = time)
        val activeDrag = drag
        val canGlide = touchpad && second == null && !one.afterPair && !one.held && activeDrag == null && doubleTap == null &&
            one.moved && finger.distance(one.start) >= slop * 2f
        when {
            second != null -> if (twoFingerTap && time - one.at <= doubleTimeout) {
                click("rightClick", "cursorRightClick", one.start)
            }
            one.held -> Unit
            activeDrag != null -> {
                finishDrag()
                if (activeDrag.id == null) {
                    val delta = relativeDelta(one.start, finger)
                    if (delta != null) emit(DesktopInput("cursorDragBy", delta))
                    else if (!one.moved) click("click", "cursorClick", finger)
                }
            }
            one.moved && !touchpad -> {
                val box = viewport()
                val start = box.point(one.start.x, one.start.y)
                val end = box.point(finger.x, finger.y)
                if (start != null && end != null) emit(DesktopInput("drag", point = start, end = end))
            }
            one.moved -> Unit
            doubleTap != null -> click("doubleClick", "cursorDoubleClick", finger)
            touchpad && time - one.at >= longTimeout -> Unit
            else -> pending = Tap(finger, time)
        }
        first = null
        second = null
        doubleTap = null
        previousPair = null
        startingPair = null
        twoFingerTap = false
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
        finishDrag()
        first = null
        second = null
        pending = null
        doubleTap = null
        previousPair = null
        startingPair = null
        twoFingerTap = false
    }
}

internal const val MaxDesktopZoom = 32f
private const val GlideReleasePauseMs = 70L

internal class DesktopSurface(context: Context) : View(context) {
    var send: (DesktopInput, Boolean, DesktopPoint?) -> Boolean = { _, _, _ -> false }
    var discardPendingGlide: () -> DesktopGlideRollback? = { null }
    var onZoomChanged: (Float) -> Unit = {}
    var onFrameDrawn: (DesktopImage) -> Unit = {}
    private var image: DesktopImage? = null
    private var reportFrame = false
    private val paint = Paint(Paint.FILTER_BITMAP_FLAG)
    var pixelated: Boolean = false
        set(value) {
            if (value == field) return
            field = value
            postInvalidateOnAnimation()
        }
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
            if (delta != null && !dispatch(DesktopInput("moveBy", delta), gliding = true)) {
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
    var touchpad: Boolean
        get() = gestures.touchpad
        set(value) {
            if (value != gestures.touchpad) {
                stopCursorGlide()
                clearTouchVelocity()
                gestures.touchpad = value
                followingPointer = value
                if (value) followPointer() else stopFollowing()
            }
        }
    var pointerSpeed: Float
        get() = gestures.pointerSpeed
        set(value) {
            val next = value.coerceIn(0.25f, 4f)
            if (next == gestures.pointerSpeed) return
            stopCursorGlide()
            clearTouchVelocity()
            gestures.pointerSpeed = next
        }
    var liveDrag: Boolean
        get() = gestures.liveDrag
        set(value) {
            if (value == gestures.liveDrag) return
            stopCursorGlide()
            clearTouchVelocity()
            gestures.liveDrag = value
            scheduleTick()
        }

    fun cancelGestures() {
        stopCursorGlide()
        stopFollowing()
        clearTouchVelocity()
        gestures.cancel()
        scheduleTick()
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
    private var touchClick: DesktopInput? = null

    init { isClickable = true }

    fun update(image: DesktopImage, cursor: DesktopCursor) {
        val previous = pointer.position
        val embedded = pointer.embedded
        pointer.sample(cursor)
        if (pointer.location == null) dragPosition = null
        val newImage = this.image !== image
        if (newImage) {
            val previousImage = this.image
            val previousBox = previousImage?.takeIf { it.width != image.width || it.height != image.height }?.let { viewport() }
            this.image = image
            if (previousBox != null) panTo(previousBox.keepCenterIn(viewport(), width, height))
            if (previousImage == null) onZoomChanged(zoom)
            reportFrame = true
        }
        followPointer()
        if (newImage || previous != pointer.position || embedded != pointer.embedded) postInvalidateOnAnimation()
    }

    fun setDisplays(display: String, displays: List<DesktopDisplay>) {
        pointer.setDisplays(display, displays)
    }

    fun settleCursor(revision: Long?, moreQueued: Boolean) {
        val previous = pointer.position
        pointer.settle(revision, moreQueued)
        followPointer()
        if (previous != pointer.position) postInvalidateOnAnimation()
    }

    fun resetCursorPrediction() {
        stopCursorGlide()
        stopFollowing()
        clearTouchVelocity()
        dragPosition = null
        pointer.reset()
        postInvalidateOnAnimation()
    }

    fun fit() {
        stopCursorGlide()
        stopFollowing()
        clearTouchVelocity()
        followingPointer = touchpad
        zoom = 1f
        panX = 0f
        panY = 0f
        onZoomChanged(zoom)
        invalidate()
    }

    fun zoomBy(factor: Float) {
        if (!factor.isFinite() || factor <= 0f) return
        stopCursorGlide()
        clearTouchVelocity()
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
        dragPosition = point
        if (point != null) followingPointer = true
        followPointer()
        postInvalidateOnAnimation()
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        stopCursorGlide()
        clearTouchVelocity()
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
            onFrameDrawn(frame)
        }
    }

    private fun drawPointer(canvas: Canvas, box: DesktopViewport, point: DesktopPoint) {
        val save = canvas.save()
        canvas.clipRect(destination)
        canvas.translate(box.left + point.x.toFloat() * box.width, box.top + point.y.toFloat() * box.height)
        val scale = resources.displayMetrics.density
        canvas.scale(scale, scale)
        pointerPaint.style = Paint.Style.STROKE
        pointerPaint.color = Color.BLACK
        if (pointer.embedded) {
            // Custom Windows cursors are part of the image. Mark pending motion with a ring.
            pointerPaint.strokeWidth = 3f
            canvas.drawCircle(0f, 0f, 6f, pointerPaint)
            pointerPaint.strokeWidth = 1.4f
            pointerPaint.color = Color.WHITE
            canvas.drawCircle(0f, 0f, 6f, pointerPaint)
        } else {
            pointerPaint.strokeWidth = 2f
            canvas.drawPath(arrow, pointerPaint)
            pointerPaint.style = Paint.Style.FILL
            pointerPaint.color = Color.WHITE
            canvas.drawPath(arrow, pointerPaint)
        }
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
        if (input.type == "click" || input.type == "cursorClick") {
            touchClick = input
            performClick()
            touchClick = null
        } else dispatch(input)
    }

    private fun dispatch(input: DesktopInput, gliding: Boolean = false): Boolean {
        val precise = pointer.quantize(input) ?: return true
        if (!send(precise, gliding, pointer.location.takeIf { gliding })) return false
        val previous = pointer.position
        pointer.queued(precise)
        if (touchpad && precise.point?.let { it.x != 0.0 || it.y != 0.0 } == true &&
            (precise.type == "moveBy" || precise.type == "cursorDragBy" || precise.type == "cursorDragMove")) {
            followingPointer = true
        }
        followPointer()
        if (previous != pointer.position) postInvalidateOnAnimation()
        return true
    }

    override fun performClick(): Boolean {
        super.performClick()
        stopCursorGlide()
        val action = touchClick ?: if (touchpad) DesktopInput("cursorClick")
            else viewport().point(width / 2f, height / 2f)?.let { DesktopInput("click", it) }
        if (action != null) dispatch(action)
        return true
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
                minSpeed, viewport(), pointerSpeed, time,
            )
            if (glide != null) postOnAnimation(glideTick)
        }
        clearTouchVelocity()
    }

    override fun onTouchEvent(event: MotionEvent): Boolean {
        val time = event.eventTime
        when (event.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                stopCursorGlide()
                clearTouchVelocity()
                val finger = event.finger(0)
                if (touchpad && event.getToolType(0) == MotionEvent.TOOL_TYPE_FINGER) {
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
        stopCursorGlide()
        stopFollowing()
        clearTouchVelocity()
        gestures.cancel()
        removeCallbacks(tick)
        scheduled = null
        send = { _, _, _ -> false }
        discardPendingGlide = { null }
        onZoomChanged = {}
        onFrameDrawn = {}
        image = null
        pointer.reset()
        super.onDetachedFromWindow()
    }
}
