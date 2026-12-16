package dev.remotecode.ui.chat

import androidx.annotation.StringRes
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.gestures.detectVerticalDragGestures
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.ArrowDownward
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SmallFloatingActionButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.dp
import dev.remotecode.R
import dev.remotecode.data.Entry
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlin.math.roundToInt

internal val ChatMinimapWidth = 40.dp
internal val ChatScrollbarWidth = 28.dp

/** entries は古い順、LazyColumn は逆順。 */
internal class ConversationIndex(val list: LazyListState, private val entries: List<Entry>, private val offset: Int) {
    val size get() = entries.size
    val userMarks = entries.mapIndexedNotNull { i, entry -> i.takeIf { entry.kind == "user" } }
    private fun reverseIndex(index: Int) = offset + size - 1 - index

    fun listIndex(entryId: String): Int? = entries.indexOfFirst { it.id == entryId }.takeIf { it >= 0 }?.let(::reverseIndex)

    val visibleEntries by derivedStateOf {
        var oldest = size
        var newest = -1
        for (item in list.layoutInfo.visibleItemsInfo) {
            val entry = reverseIndex(item.index)
            if (entry in entries.indices) {
                oldest = minOf(oldest, entry)
                newest = maxOf(newest, entry)
            }
        }
        oldest..newest
    }

    val top get() = visibleEntries.takeUnless { it.isEmpty() }?.first ?: size - 1

    fun fromFraction(fraction: Float) = (fraction * size).toInt().coerceIn(0, size - 1)
    fun entryAt(index: Int): Entry = entries[index]

    fun turnAt(conv: Int) = userMarks.binarySearch(conv).let { if (it >= 0) it + 1 else -it - 1 }

    fun promptAt(conv: Int): Entry? = userMarks.getOrNull((turnAt(conv) - 1).coerceAtLeast(0))?.let(entries::get)

    suspend fun jumpTo(conv: Int) {
        if (conv == size - 1) {
            list.scrollToItem(0)
            return
        }
        val index = reverseIndex(conv)
        list.scrollToItem(index)
        // The list already shows the oldest available history when the initial jump hits that edge.
        if (!list.canScrollForward) return
        val layout = list.layoutInfo
        val row = layout.visibleItemsInfo.firstOrNull { it.index == index } ?: return
        val contentEnd = layout.viewportEndOffset - layout.afterContentPadding
        val shift = row.offset + row.size - contentEnd
        if (shift != 0) list.scrollBy(shift.toFloat())
    }
}

@Composable
internal fun ScrollHaptics(index: ConversationIndex) {
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    val list = index.list
    LaunchedEffect(index) {
        var lastTurn: Int? = null
        var lastEdge: Boolean? = null
        androidx.compose.runtime.snapshotFlow {
            index.turnAt(index.top) to (!list.canScrollForward || !list.canScrollBackward)
        }.collect { (turn, edge) ->
            if (list.isScrollInProgress) {
                if (lastTurn != null && turn != lastTurn) haptics.tick()
                if (lastEdge == false && edge) haptics.edge()
            }
            lastTurn = turn
            lastEdge = edge
        }
    }
}

@Composable
internal fun ConversationMinimap(index: ConversationIndex, modifier: Modifier = Modifier, onNavigate: (toNewest: Boolean) -> Unit) {
    if (index.size < 2) return
    val colors = MaterialTheme.colorScheme
    ConversationTrack(
        index, modifier, ChatMinimapWidth, onNavigate,
        description = stringResource(R.string.chat_conversation_minimap),
    ) {
        if (size.width < 1f || size.height < 1f) return@ConversationTrack
        val radius = CornerRadius(5.dp.toPx())
        val inset = 2.dp.toPx().coerceAtMost(size.width / 4f)
        val trackWidth = size.width - inset * 2f
        drawRoundRect(colors.surfaceContainerHigh, Offset(inset, 0f), Size(trackWidth, size.height), radius)

        // Sample at a minimum of 2 dp per row so dense histories remain inexpensive to draw.
        val rows = minOf(index.size, (size.height / 2.dp.toPx()).toInt().coerceAtLeast(1))
        val rowHeight = size.height / rows
        for (row in 0 until rows) {
            val entry = index.entryAt(index.fromFraction((row + 0.5f) / rows))
            val isUser = entry.kind == "user"
            val isAssistant = entry.kind == "assistant"
            val ink = when {
                isUser -> colors.primary
                isAssistant -> colors.onSurfaceVariant
                else -> colors.tertiary
            }
            val messageHeight = minOf(rowHeight * 0.75f, (if (isUser || isAssistant) 12.dp else 5.dp).toPx())
            val width = trackWidth * when {
                isUser -> 0.58f
                isAssistant -> 0.66f
                else -> 0.36f
            }
            val x = if (isUser) size.width - inset * 2 - width else inset * 2
            val y = row * rowHeight + (rowHeight - messageHeight) / 2
            val bubbleRadius = CornerRadius(minOf(2.dp.toPx(), messageHeight / 2f))
            val textLength = entry.text?.length ?: 0
            val detail = messageHeight >= 3.dp.toPx()
            drawRoundRect(
                ink.copy(alpha = if (!detail) 0.60f else 0.20f),
                Offset(x, y), Size(width, messageHeight), bubbleRadius,
            )
            if (detail) {
                val textWidth = textLength.coerceIn(6, 60) / 60f
                val lineHeight = minOf(1.dp.toPx(), messageHeight / 5f)
                val lineX = x + width * 0.14f
                val lineY = y + messageHeight * 0.32f
                val lineRadius = CornerRadius(lineHeight / 2f)
                drawRoundRect(
                    ink.copy(alpha = 0.67f), Offset(lineX, lineY),
                    Size(width * (0.30f + textWidth * 0.40f), lineHeight), lineRadius,
                )
                if (messageHeight >= 7.dp.toPx() && textLength > 35) {
                    drawRoundRect(
                        ink.copy(alpha = 0.52f), Offset(lineX, lineY + lineHeight * 2.2f),
                        Size(width * 0.40f, lineHeight), lineRadius,
                    )
                }
            }
        }

        val window = index.visibleEntries
        if (!window.isEmpty()) {
            val start = window.first * size.height / index.size
            val end = (window.last + 1) * size.height / index.size
            val thumb = (end - start).coerceIn(minOf(10.dp.toPx(), size.height), size.height)
            val top = ((start + end - thumb) / 2).coerceIn(0f, size.height - thumb)
            drawRoundRect(colors.primary.copy(alpha = 0.17f), Offset(inset, top), Size(trackWidth, thumb), radius)
            drawRoundRect(colors.primary, Offset(size.width - inset * 2f, top), Size(inset, thumb), radius)
        }
    }
}

@Composable
internal fun ConversationRail(index: ConversationIndex, modifier: Modifier = Modifier, onNavigate: (toNewest: Boolean) -> Unit) {
    if (index.size < 8) return
    val colors = MaterialTheme.colorScheme
    val track = colors.outlineVariant.copy(alpha = 0.5f)
    val turn = colors.primary.copy(alpha = 0.7f)
    ConversationTrack(
        index, modifier, ChatScrollbarWidth, onNavigate,
        description = stringResource(R.string.settings_chat_scroll_classic),
        autoHide = true,
    ) { dragFraction ->
        val shown = dragFraction ?: index.top.toFloat() / (index.size - 1)

        fun marker(color: Color, width: Dp, length: Float, radius: Dp, top: Float = 0f) {
            val w = width.toPx().coerceAtMost(size.width)
            drawRoundRect(
                color, Offset((size.width - w) / 2, top),
                Size(w, length), CornerRadius(radius.toPx()),
            )
        }

        marker(track, 4.dp, size.height, 2.dp)
        val markerHeight = 3.dp.toPx().coerceAtMost(size.height)
        index.userMarks.forEach { entry ->
            val center = entry.toFloat() / (index.size - 1) * size.height
            marker(turn, 12.dp, markerHeight, 2.dp, (center - markerHeight / 2).coerceIn(0f, size.height - markerHeight))
        }
        val thumb = 40.dp.toPx().coerceAtMost(size.height)
        marker(colors.primary, 8.dp, thumb, 4.dp, (shown * (size.height - thumb)).roundToInt().toFloat())
    }
}

@Composable
private fun ConversationTrack(
    index: ConversationIndex,
    modifier: Modifier,
    width: Dp,
    onNavigate: (toNewest: Boolean) -> Unit,
    description: String,
    autoHide: Boolean = false,
    drawTrack: DrawScope.(dragFraction: Float?) -> Unit,
) {
    val scope = rememberCoroutineScope()
    val currentIndex by rememberUpdatedState(index)
    val navigate by rememberUpdatedState(onNavigate)
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    var height by remember { mutableIntStateOf(1) }
    var dragging by remember { mutableStateOf(false) }
    var dragFrac by remember { mutableFloatStateOf(0f) }
    var lastTurn by remember { mutableIntStateOf(-1) }
    var jumpJob by remember { mutableStateOf<Job?>(null) }

    fun entryAtFraction(target: ConversationIndex, fraction: Float): Int =
        if (autoHide) (fraction * (target.size - 1)).roundToInt() else target.fromFraction(fraction)

    fun jump(fraction: Float) {
        val target = currentIndex
        dragFrac = fraction.coerceIn(0f, 1f)
        val conversation = entryAtFraction(target, dragFrac)
        val turn = target.turnAt(conversation)
        if (turn != lastTurn) {
            if (lastTurn >= 0) haptics.fineTick()
            lastTurn = turn
        }
        jumpJob?.cancel()
        navigate(conversation == target.size - 1)
        jumpJob = scope.launch { target.jumpTo(conversation) }
    }

    @Composable
    fun Content(modifier: Modifier) {
        Box(modifier.fillMaxHeight().padding(vertical = if (autoHide) 12.dp else 10.dp)) {
            Canvas(
                Modifier.align(Alignment.TopEnd).width(width).fillMaxHeight()
                    .onSizeChanged { height = it.height.coerceAtLeast(1) }
                    .semantics { contentDescription = description }
                    .pointerInput(index.list) {
                        detectTapGestures { jump(it.y / size.height.coerceAtLeast(1)) }
                    }
                    .pointerInput(index.list) {
                        detectVerticalDragGestures(
                            onDragStart = { position ->
                                dragging = true
                                lastTurn = -1
                                haptics.context()
                                jump(position.y / size.height.coerceAtLeast(1))
                            },
                            onDragEnd = {
                                dragging = false
                                haptics.edge()
                            },
                            onDragCancel = { dragging = false },
                        ) { change, _ ->
                            change.consume()
                            jump(change.position.y / size.height.coerceAtLeast(1))
                        }
                    },
            ) {
                drawTrack(if (autoHide && dragging) dragFrac else null)
            }

            if (dragging) {
                val near = index.promptAt(entryAtFraction(index, dragFrac))
                val y = (dragFrac * height).roundToInt()
                Surface(
                    color = MaterialTheme.colorScheme.inverseSurface,
                    contentColor = MaterialTheme.colorScheme.inverseOnSurface,
                    shape = RoundedCornerShape(14.dp),
                    modifier = Modifier.align(Alignment.TopEnd).offset {
                        IntOffset(
                            -(width + 6.dp).roundToPx(),
                            (y - 24.dp.roundToPx()).coerceIn(0, (height - 60.dp.roundToPx()).coerceAtLeast(0)),
                        )
                    }.widthIn(max = 240.dp),
                ) {
                    Text(
                        near?.text?.lineSequence()?.firstOrNull { it.isNotBlank() } ?: stringResource(R.string.chat_conversation_nav_004),
                        style = MaterialTheme.typography.bodyMedium,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.padding(horizontal = 12.dp, vertical = 8.dp),
                    )
                }
            }
        }
    }

    if (autoHide) {
        val scrolling by remember(index.list) { derivedStateOf { index.list.isScrollInProgress } }
        var visible by remember(index.list) { mutableStateOf(false) }
        LaunchedEffect(scrolling, dragging) {
            if (scrolling || dragging) {
                visible = true
            } else {
                delay(1500)
                visible = false
            }
        }
        AnimatedVisibility(visible = visible, enter = fadeIn(), exit = fadeOut(), modifier = modifier) {
            Content(Modifier)
        }
    } else {
        Content(modifier)
    }
}

@Composable
internal fun JumpToNewestButton(@StringRes description: Int, modifier: Modifier = Modifier, onClick: () -> Unit) {
    SmallFloatingActionButton(onClick = onClick, modifier = modifier, shape = CircleShape) {
        Icon(Icons.Rounded.ArrowDownward, stringResource(description))
    }
}
