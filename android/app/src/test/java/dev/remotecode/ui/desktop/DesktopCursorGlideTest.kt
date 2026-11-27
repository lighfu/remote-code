package dev.remotecode.ui.desktop

import dev.remotecode.data.DesktopPoint
import kotlin.math.hypot
import org.junit.Assert.*
import org.junit.Test

class DesktopCursorGlideTest {
    private val viewport = DesktopViewport(0f, 0f, 1000f, 500f)
    private fun start(x: Float = 1000f, y: Float = 0f, speed: Float = 1f) =
        DesktopCursorGlide.start(x, y, 200f, viewport, speed, 1000L)!!

    private fun travel(glide: DesktopCursorGlide, times: List<Long>): DesktopPoint {
        var x = 0.0
        var y = 0.0
        for (time in times) {
            glide.advance(1000L + time)?.let { x += it.x; y += it.y }
        }
        return DesktopPoint(x, y)
    }

    @Test fun movementKeepsDirectionAndDecaysUntilItFinishes() {
        val glide = start(1000f, -500f)
        assertNull(glide.advance(1000L))
        val first = glide.advance(1016L)!!
        assertNull(glide.advance(1016L))
        val second = glide.advance(1032L)!!
        assertTrue(first.x > second.x && second.x > 0.0)
        assertTrue(first.y < second.y && second.y < 0.0)
        assertEquals(-first.x, first.y, 0.000001)
        travel(glide, listOf(100, 200, 300, 380))
        assertTrue(glide.finished)
        assertNull(glide.advance(1400L))
    }

    @Test fun frameCadenceDoesNotChangeTotalTravel() {
        val regular = travel(start(800f, -250f), (16L..368L step 16).toList() + 380L)
        val irregular = travel(start(800f, -250f), listOf(9, 38, 99, 181, 221, 309, 380))
        assertEquals(regular.x, irregular.x, 0.000000001)
        assertEquals(regular.y, irregular.y, 0.000000001)
        val faster = travel(start(800f, -250f, speed = 2f), listOf(100, 200, 300, 380))
        assertEquals(regular.x * 2.0, faster.x, 0.000000001)
        assertEquals(regular.y * 2.0, faster.y, 0.000000001)
    }

    @Test fun extremeSpeedHasABoundedTrajectoryWithoutChangingDirection() {
        val total = travel(start(Float.MAX_VALUE, -Float.MAX_VALUE), listOf(100, 200, 300, 380))
        assertTrue(total.x.isFinite() && total.y.isFinite())
        assertEquals(0.50, hypot(total.x, total.y), 0.000000001)
        assertEquals(-2.0, total.y / total.x, 0.000000001)
    }

    @Test fun delayedOrReversedClockStopsWithoutALateJump() {
        val delayed = start()
        assertNotNull(delayed.advance(1016L))
        assertNull(delayed.advance(1137L))
        assertTrue(delayed.finished)
        assertNull(delayed.advance(1150L))
        val reversed = start()
        assertNull(reversed.advance(999L))
        assertTrue(reversed.finished)
        assertNull(reversed.advance(1016L))
    }

    @Test fun onlyFiniteInputsAboveTheReleaseThresholdCanStart() {
        fun attempt(x: Float = 1000f, y: Float = 0f, threshold: Float = 200f,
                    box: DesktopViewport = viewport, speed: Float = 1f, at: Long = 0L) =
            DesktopCursorGlide.start(x, y, threshold, box, speed, at)
        assertNull(attempt(x = 199f))
        assertNotNull(attempt(x = 200f))
        assertNull(attempt(x = 0f, threshold = 0f))
        assertNull(attempt(x = Float.NaN))
        assertNull(attempt(y = Float.POSITIVE_INFINITY))
        assertNull(attempt(threshold = Float.NaN))
        assertNull(attempt(threshold = -1f))
        assertNull(attempt(box = viewport.copy(width = 0f)))
        assertNull(attempt(box = viewport.copy(height = Float.NaN)))
        assertNull(attempt(speed = 0f))
        assertNull(attempt(speed = Float.POSITIVE_INFINITY))
        assertNull(attempt(at = -1L))
    }
}
