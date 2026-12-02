package dev.remotecode.ui.desktop

import dev.remotecode.data.DesktopInput
import dev.remotecode.data.DesktopPoint
import org.junit.Assert.*
import org.junit.Test

class DesktopTouchGesturesTest {
    private val inputs = mutableListOf<DesktopInput>()
    private val transforms = mutableListOf<Float?>()
    private val previews = mutableListOf<DesktopPoint?>()
    private val gestures = DesktopTouchGestures(4f, 40f, 300, 500,
        viewport = { DesktopViewport(0f, 0f, 200f, 100f) },
        emit = { inputs.add(it) }, transform = { _, _, scale -> transforms.add(scale) }, previewDrag = { previews.add(it) })
    private fun finger(x: Int, y: Int, id: Int = 0) = DesktopFinger(id, x.toFloat(), y.toFloat())

    @Test fun fingerMovesCursorBeforeLiftingAndCannotProduceAClick() {
        gestures.down(finger(50, 50), 0)
        gestures.move(finger(52, 50))
        assertTrue(inputs.isEmpty())
        gestures.move(finger(75, 50))
        assertEquals(listOf(DesktopInput("moveBy", DesktopPoint(0.125, 0.0))), inputs)
        gestures.move(finger(75, 25))
        assertTrue(gestures.up(finger(75, 25), 100))
        gestures.advance(800)
        assertEquals(listOf("moveBy", "moveBy"), inputs.map { it.type })
        assertEquals(DesktopPoint(0.0, -0.25), inputs.last().point)
    }

    @Test fun aSmallTouchpadMovementStartsBeforeTheFullTouchSlop() {
        gestures.down(finger(50, 50), 0)
        gestures.move(finger(53, 50), time = 50)
        assertFalse(gestures.up(finger(53, 50), 80))
        gestures.advance(500)
        assertEquals("moveBy", inputs.single().type)
        assertEquals(0.015, inputs.single().point!!.x, 0.0001)
    }

    @Test fun oneAndTwoFingerTapsClickAtTheCurrentCursor() {
        val a = finger(11, 12)
        val b = finger(31, 14, 7)
        gestures.down(a, 10)
        assertFalse(gestures.up(a, 50))
        assertEquals(350L, gestures.nextDeadline())
        gestures.advance(349)
        assertTrue(inputs.isEmpty())
        gestures.advance(350)
        assertNull(gestures.nextDeadline())
        gestures.down(a, 400)
        gestures.secondDown(a, b, 420)
        gestures.move(b, a) // pointer index order can change
        gestures.move(finger(8, 12), finger(34, 14, 7)) // Both contacts remain within tap slop.
        gestures.pointerUp(finger(8, 12), finger(34, 14, 7), 500)
        assertFalse(gestures.up(b, 510))
        gestures.advance(850)
        assertEquals(listOf(DesktopInput("cursorClick"), DesktopInput("cursorRightClick")), inputs)
        assertTrue(transforms.isEmpty())
    }

    @Test fun aRemainingFingerCanMoveThePointerAfterPinchWithoutClickingOrGliding() {
        val a = finger(10, 20)
        val b = finger(90, 20, 1)
        gestures.down(a, 0)
        gestures.secondDown(a, b, 10)
        gestures.move(finger(0, 20), finger(100, 20, 1), 30)
        gestures.pointerUp(finger(0, 20), finger(100, 20, 1), 50)
        gestures.move(finger(110, 20, 1), time = 70)
        assertFalse(gestures.up(finger(110, 20, 1), 80))
        gestures.advance(500)
        assertEquals(1, transforms.size)
        val move = inputs.single()
        assertEquals("moveBy", move.type)
        assertEquals(0.05, move.point!!.x, 0.000001)
        assertEquals(0.0, move.point.y, 0.0)
    }

    @Test fun directTouchUsesTheLocationOfTheFirstFingerForTwoFingerTap() {
        gestures.touchpad = false
        val a = finger(50, 25)
        val b = finger(105, 35, 1)
        gestures.down(a, 0)
        gestures.secondDown(a, b, 15)
        gestures.up(b, 60)
        assertEquals(listOf(DesktopInput("rightClick", DesktopPoint(0.25, 0.25))), inputs)
    }

    @Test fun pinchesPansAndThirdFingersNeverBecomeClicks() {
        val a = finger(10, 10)
        val b = finger(30, 30, 1)
        gestures.down(a, 0)
        gestures.secondDown(a, b, 10)
        gestures.move(finger(0, 0), finger(40, 40, 1))
        gestures.move(a, b)
        gestures.up(a, 150)
        assertEquals(2, transforms.size)
        gestures.down(a, 500)
        gestures.secondDown(a, b, 505)
        gestures.move(finger(20, 20), finger(40, 40, 1))
        gestures.up(b, 550)
        assertEquals(3, transforms.size)
        gestures.down(a, 600)
        gestures.secondDown(a, b, 620)
        gestures.cancel() // third pointer or Android ACTION_CANCEL
        gestures.up(a, 650)
        gestures.advance(1500)
        assertTrue(inputs.isEmpty())
    }

    @Test fun driftingRemainingFingerAndSlowTwoFingerHoldsAreNotRightClicks() {
        val a = finger(20, 25)
        val b = finger(55, 20, 1)
        gestures.down(a, 0)
        gestures.secondDown(a, b, 10)
        gestures.move(b, a)
        gestures.move(finger(75, 20, 1))
        gestures.up(b, 100)
        gestures.down(a, 400)
        gestures.secondDown(a, b, 410)
        gestures.up(b, 800)
        assertTrue(inputs.isEmpty())
    }

    @Test fun parallelPanKeepsScaleAndDeliberatePinchIncludesTheInitialSpanChange() {
        val one = finger(10, 20)
        val two = finger(90, 20, 1)
        gestures.down(one, 0)
        gestures.secondDown(one, two, 10)
        gestures.move(finger(22, 20), finger(104, 20, 1))
        gestures.move(finger(25, 20), finger(109, 20, 1))
        assertEquals(listOf(null, null), transforms)
        gestures.move(finger(10, 20), finger(110, 20, 1))
        gestures.move(finger(20, 20), finger(100, 20, 1))
        assertEquals(100f / 80f, transforms[2]!!, 0.0001f)
        assertEquals(80f / 100f, transforms[3]!!, 0.0001f)
        gestures.up(one, 200)
        assertTrue(inputs.isEmpty())
    }

    @Test fun twoFingerVerticalDragAccumulatesWheelTicksAndLocksOutPinchAndRightClick() {
        val a = finger(10, 20)
        val b = finger(80, 20, 1)
        gestures.down(a, 0)
        gestures.secondDown(a, b, 10)
        gestures.move(finger(11, 28), finger(82, 26, 1))
        assertEquals(listOf(1), inputs.map { it.delta })
        gestures.move(finger(12, 34), finger(82, 32, 1))
        assertEquals(listOf(1), inputs.map { it.delta })
        gestures.move(finger(12, 59), finger(82, 57, 1))
        // Still scrolling even if the fingers spread apart near the end.
        gestures.move(finger(0, 11), finger(130, 9, 1))
        gestures.up(a, 210)
        gestures.advance(600)
        assertEquals(listOf(1, 2, -3), inputs.map { it.delta })
        assertTrue(inputs.all { it.type == "cursorScroll" })
        assertTrue(transforms.isEmpty())
    }

    @Test fun smallTwoFingerScrollSendsTheFirstNotchBeforeReleaseInEitherDirection() {
        val a = finger(10, 20)
        val b = finger(80, 20, 1)
        for ((index, direction) in listOf(-1, 1).withIndex()) {
            val at = index * 500L
            gestures.down(a, at)
            gestures.secondDown(a, b, at + 10)
            gestures.move(finger(10, 20 + direction * 4), finger(80, 20 + direction * 4, 1))
            assertEquals(index, inputs.size)
            val moved = finger(10, 20 + direction * 5)
            gestures.move(moved, finger(80, 20 + direction * 5, 1))
            assertEquals(index + 1, inputs.size)
            assertEquals(DesktopInput("cursorScroll", delta = direction), inputs.last())
            gestures.up(moved, at + 100)
        }
        assertEquals(listOf(-1, 1), inputs.map { it.delta })
        assertTrue(transforms.isEmpty())
    }

    @Test fun pinchNeverEmitsWheelAndDirectModeCanPanVertically() {
        val a = finger(25, 20)
        val b = finger(75, 20, 1)
        gestures.down(a, 0)
        gestures.secondDown(a, b, 10)
        gestures.move(finger(15, 25), finger(85, 28, 1))
        gestures.move(finger(15, 75), finger(85, 78, 1))
        gestures.up(b, 150)
        assertTrue(transforms.all { it != null })
        gestures.touchpad = false
        gestures.down(a, 500)
        gestures.secondDown(a, b, 505)
        gestures.move(finger(25, 70), finger(75, 70, 1))
        gestures.up(b, 550)
        assertEquals(3, transforms.size)
        assertNull(transforms.last())
        assertTrue(inputs.isEmpty())
    }

    @Test fun fastWheelSwipeSplitsIntoValidWindowsInputBatches() {
        val a = finger(10, 20)
        val b = finger(60, 20, 1)
        gestures.down(a, 0)
        gestures.secondDown(a, b, 5)
        gestures.move(finger(10, 332), finger(60, 332, 1))
        assertEquals(listOf(12, 12, 2), inputs.map { it.delta })
    }

    @Test fun doubleTapAndDragAreMutuallyExclusiveAndCancellationDropsPendingInput() {
        val start = finger(30, 30)
        gestures.down(start, 0)
        gestures.up(start, 50)
        gestures.down(start, 100)
        gestures.up(start, 120)
        assertEquals(listOf(DesktopInput("cursorDoubleClick")), inputs)
        gestures.down(start, 500)
        gestures.up(start, 510)
        gestures.down(start, 560)
        gestures.move(finger(55, 55))
        assertEquals(DesktopPoint(0.125, 0.25), previews.last())
        assertEquals(1, inputs.size)
        gestures.up(finger(80, 80), 1100)
        assertNull(previews.last())
        assertEquals(DesktopInput("cursorDragBy", DesktopPoint(0.25, 0.5)), inputs.last())
        gestures.down(start, 1200)
        gestures.up(start, 1240)
        gestures.cancel()
        gestures.advance(1800)
        assertEquals(2, inputs.size)
    }

    @Test fun holdingTheSecondTapStartsTheDragAndMovementReachesThePcBeforeRelease() {
        gestures.liveDrag = true
        val start = finger(30, 30)
        gestures.down(start, 0)
        gestures.up(start, 60)
        gestures.down(start, 140)
        assertEquals(320L, gestures.nextDeadline())
        gestures.advance(319)
        assertTrue(inputs.isEmpty())
        gestures.advance(320)
        gestures.move(finger(31, 30), time = 340)
        gestures.move(start, time = 360)
        assertEquals(listOf("cursorDragStart", "cursorDragMove", "cursorDragMove"), inputs.map { it.type })
        assertEquals(0.005, inputs[1].point!!.x, 0.0001)
        assertEquals(-0.005, inputs[2].point!!.x, 0.0001)
        assertEquals(1570L, gestures.nextDeadline())
        gestures.advance(1569)
        assertEquals(3, inputs.size)
        gestures.advance(1570)
        assertEquals(2820L, gestures.nextDeadline())
        assertEquals(DesktopPoint(0.0, 0.0), inputs.last().point)
        assertFalse(gestures.up(start, 1580))
        assertEquals("cursorDragEnd", inputs.last().type)
        assertTrue(inputs.first().dragId.orEmpty().isNotEmpty())
        assertTrue(inputs.all { it.dragId == inputs.first().dragId })
        assertNull(gestures.nextDeadline())
    }

    @Test fun draggingTheSecondTapCanStartImmediatelyAndCancelReleasesTheButton() {
        gestures.liveDrag = true
        val start = finger(30, 30)
        gestures.down(start, 0)
        gestures.up(start, 60)
        gestures.down(start, 140)
        gestures.move(finger(33, 30), time = 150)
        gestures.cancel()
        gestures.up(start, 170)
        assertEquals(listOf("cursorDragStart", "cursorDragMove", "cursorDragEnd"), inputs.map { it.type })
        assertTrue(inputs.all { it.dragId == inputs.first().dragId })
    }

    @Test fun aSecondFingerReleasesTheActiveDragWithoutAlsoRightClicking() {
        gestures.liveDrag = true
        val start = finger(30, 30)
        gestures.down(start, 0)
        gestures.up(start, 60)
        gestures.down(start, 140)
        gestures.advance(320)
        gestures.secondDown(start, finger(80, 30, 2), 330)
        gestures.up(start, 360)
        gestures.advance(1800)
        assertEquals(listOf("cursorDragStart", "cursorDragEnd"), inputs.map { it.type })
        assertEquals(inputs.first().dragId, inputs.last().dragId)
    }

    @Test fun directTouchKeepsDragAndLongPress() {
        val start = finger(20, 20)
        gestures.touchpad = false
        gestures.down(start, 0)
        assertEquals(500L, gestures.nextDeadline())
        gestures.advance(499)
        assertTrue(inputs.isEmpty())
        gestures.advance(500)
        assertNull(gestures.nextDeadline())
        gestures.up(start, 700)
        gestures.down(start, 1000)
        gestures.move(finger(90, 55))
        assertFalse(gestures.up(finger(110, 75), 1400))
        assertEquals(listOf("rightClick", "drag"), inputs.map { it.type })
        assertEquals(DesktopPoint(0.55f.toDouble(), 0.75), inputs.last().end)
    }

    @Test fun aDirectHoldStillAllowsTwoFingerPanWithoutAnotherClick() {
        gestures.touchpad = false
        val moved = finger(25, 20)
        gestures.down(finger(20, 20), 0)
        gestures.advance(500)
        gestures.move(moved, time = 520)
        gestures.secondDown(moved, finger(65, 20, 1), 530)
        gestures.move(finger(35, 20), finger(75, 20, 1), 550)
        gestures.up(finger(35, 20), 580)
        assertEquals(listOf("rightClick"), inputs.map { it.type })
        assertEquals(listOf<Float?>(null), transforms)
    }
}
