package dev.remotecode.ui.desktop

import dev.remotecode.data.DesktopInput
import dev.remotecode.data.DesktopPoint
import kotlinx.coroutines.channels.Channel

// The Windows input API accepts at most twelve wheel notches per request.
internal const val MaxDesktopWheelTicks = 12

internal val DesktopInput.isRelativePointerStep: Boolean get() = type == "moveBy" || type == "cursorDragMove"

internal val DesktopInput.relativePointerMovement: DesktopPoint?
    get() = point?.takeIf { (isRelativePointerStep || type == "cursorDragBy") && (it.x != 0.0 || it.y != 0.0) }

internal fun DesktopInput.absolutePointerTarget(forScrollAnchor: Boolean = false): DesktopPoint? = when (type) {
    "move" -> point.takeUnless { forScrollAnchor }
    "drag" -> end ?: point.takeIf { forScrollAnchor }
    "click", "doubleClick", "rightClick", "scroll" -> if (forScrollAnchor) end ?: point else point
    else -> null
}

internal data class DesktopCommand(val input: DesktopInput, val layout: String, val capturedAt: Long, val frameAt: Long? = null,
                                  val glide: Boolean = false, val glideOrigin: DesktopPoint? = null, val accepted: () -> Unit)

internal data class DesktopGlideRollback(val origin: DesktopPoint?, val remaining: List<DesktopInput>, val awaitingInput: Boolean)

/** Main-thread queue. Combine adjacent touchpad moves while a previous HTTP action is in flight. */
internal class DesktopInputQueue(private val mergeRelativeMotion: Boolean = true) {
    private val pending = ArrayDeque<DesktopCommand>()
    private val available = Channel<Unit>(Channel.CONFLATED)
    var closed = false
        private set
    private var delivering = 0
    val hasPending: Boolean get() = pending.isNotEmpty()
    val hasLaterInput: Boolean get() = hasPending || delivering > 1
    val canGlide: Boolean get() = !closed && !hasPending && delivering == 0

    fun beginDelivery() { delivering++ }
    fun finishDelivery() { delivering-- }

    fun offer(cmd: DesktopCommand): Boolean {
        if (closed || cmd.glide && !canGlide) return false
        val last = pending.lastOrNull()
        if (last != null && cmd.layout == last.layout && cmd.glide == last.glide && last.input.type == cmd.input.type &&
            last.input.dragId == cmd.input.dragId) {
            val merged = when {
                mergeRelativeMotion && cmd.input.isRelativePointerStep -> {
                    val a = requireNotNull(last.input.point)
                    val b = requireNotNull(cmd.input.point)
                    val delta = DesktopPoint(a.x + b.x, a.y + b.y)
                    // Reversing direction at a monitor edge must preserve the return movement.
                    if (a.x * b.x >= 0.0 && a.y * b.y >= 0.0 && delta.x in -1.0..1.0 && delta.y in -1.0..1.0) {
                        last.copy(input = last.input.copy(point = delta))
                    } else null
                }
                cmd.input.type == "cursorScroll" -> {
                    val a = requireNotNull(last.input.delta)
                    val b = requireNotNull(cmd.input.delta)
                    val sum = a + b
                    if ((a > 0) == (b > 0) && sum in -MaxDesktopWheelTicks..MaxDesktopWheelTicks) {
                        last.copy(input = last.input.copy(delta = sum),
                            accepted = { last.accepted(); cmd.accepted() })
                    } else null
                }
                else -> null
            }
            if (merged != null) {
                pending[pending.lastIndex] = merged
                return true
            }
        }
        // Leave one slot to release an already pressed button during a burst of input.
        val limit = if (cmd.input.type == "cursorDragEnd") 17 else 16
        if (pending.size >= limit) return false
        pending.addLast(cmd)
        available.trySend(Unit)
        return true
    }

    suspend fun next(): DesktopCommand? {
        while (pending.isEmpty()) {
            if (available.receiveCatching().isClosed) return null
        }
        return pending.removeFirst()
    }

    fun cancelPendingGlide(): DesktopGlideRollback? {
        val index = pending.indexOfFirst { it.glide }
        if (index < 0) return null
        val origin = pending[index].glideOrigin
        val remaining = pending.drop(index + 1).filterNot { it.glide }.map { it.input }
        pending.removeAll { it.glide }
        return DesktopGlideRollback(origin, remaining, hasPending || delivering > 0)
    }

    fun close() {
        closed = true
        pending.clear()
        available.close()
    }
}
