package dev.remotecode.ui.desktop

import dev.remotecode.data.DesktopPoint
import kotlin.math.exp
import kotlin.math.hypot
import kotlin.math.min

/** A short, frame-rate-independent continuation of a released touchpad movement. */
internal class DesktopCursorGlide private constructor(
    private val velocity: DesktopPoint,
    private val releasedAt: Long,
) {
    var finished = false
        private set
    private var previousAt = releasedAt

    fun advance(now: Long): DesktopPoint? {
        if (finished) return null
        if (now < previousAt || now - previousAt > MaxTickGapMs) {
            finished = true
            return null
        }
        if (now == previousAt) return null
        val from = (previousAt - releasedAt).toDouble()
        val to = min((now - releasedAt).toDouble(), DurationMs.toDouble())
        previousAt = now
        finished = to >= DurationMs
        val seconds = TimeConstantSeconds * (exp(-from / TimeConstantMs) - exp(-to / TimeConstantMs))
        return DesktopPoint(velocity.x * seconds, velocity.y * seconds)
    }

    companion object {
        private const val TimeConstantMs = 110.0
        private const val TimeConstantSeconds = TimeConstantMs / 1000.0
        private const val DurationMs = 380L
        private const val MaxTickGapMs = 120L
        private const val MaxDistance = 0.50

        fun start(
            velocityX: Float,
            velocityY: Float,
            minSpeed: Float,
            viewport: DesktopViewport,
            pointerSpeed: Float,
            releasedAt: Long,
        ): DesktopCursorGlide? {
            if (!velocityX.isFinite() || !velocityY.isFinite() || !minSpeed.isFinite() || minSpeed < 0f ||
                !viewport.width.isFinite() || !viewport.height.isFinite() || viewport.width <= 0f || viewport.height <= 0f ||
                !pointerSpeed.isFinite() || pointerSpeed <= 0f || releasedAt < 0L) return null
            val speed = hypot(velocityX.toDouble(), velocityY.toDouble())
            if (speed == 0.0 || speed < minSpeed) return null
            val x = velocityX.toDouble() * pointerSpeed / viewport.width
            val y = velocityY.toDouble() * pointerSpeed / viewport.height
            val distance = hypot(x, y) * TimeConstantSeconds * (1.0 - exp(-DurationMs / TimeConstantMs))
            val scale = min(1.0, MaxDistance / distance)
            return DesktopCursorGlide(DesktopPoint(x * scale, y * scale), releasedAt)
        }
    }
}
