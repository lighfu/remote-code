package dev.remotecode.ui.chat

import androidx.annotation.StringRes

import dev.remotecode.R
import androidx.compose.ui.res.stringResource

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.gestures.detectVerticalDragGestures
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.KeyboardArrowDown
import androidx.compose.material.icons.rounded.KeyboardArrowUp
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SmallFloatingActionButton
import androidx.compose.material.icons.rounded.KeyboardDoubleArrowDown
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
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.dp
import dev.remotecode.data.Entry
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlin.math.roundToInt

/** entries は古い順、LazyColumn は逆順。 */
internal class ConversationIndex(val list: LazyListState, private val entries: List<Entry>, private val offset: Int) {
    val size get() = entries.size
    val userMarks = entries.mapIndexedNotNull { i, entry -> i.takeIf { entry.kind == "user" } }
    private fun reverseIndex(index: Int) = offset + size - 1 - index

    fun listIndex(entryId: String): Int? = entries.indexOfFirst { it.id == entryId }.takeIf { it >= 0 }?.let(::reverseIndex)

    val top by derivedStateOf {
        val visibleTop = list.layoutInfo.visibleItemsInfo.maxOfOrNull { it.index } ?: return@derivedStateOf size - 1
        reverseIndex(visibleTop).coerceIn(0, (size - 1).coerceAtLeast(0))
    }

    fun fromFraction(fraction: Float) = (fraction * (size - 1)).roundToInt()

    fun turnAt(conv: Int) = userMarks.binarySearch(conv).let { if (it >= 0) it + 1 else -it - 1 }

    fun promptAt(conv: Int): Entry? = userMarks.getOrNull((turnAt(conv) - 1).coerceAtLeast(0))?.let(entries::get)

    suspend fun jumpTo(conv: Int) {
        val index = reverseIndex(conv)
        list.scrollToItem(index)
        val layout = list.layoutInfo
        val row = layout.visibleItemsInfo.firstOrNull { it.index == index } ?: return
        val shift = layout.viewportEndOffset - layout.viewportStartOffset - row.size - 24
        if (shift > 0) list.scrollBy(-shift.toFloat())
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
internal fun ConversationRail(index: ConversationIndex, modifier: Modifier = Modifier) {
    val scope = rememberCoroutineScope()
    var height by remember { mutableIntStateOf(1) }
    var dragging by remember { mutableStateOf(false) }
    var dragFrac by remember { mutableFloatStateOf(0f) }
    var visible by remember { mutableStateOf(false) }
    val scrolling by remember(index.list) { derivedStateOf { index.list.isScrollInProgress } }
    LaunchedEffect(scrolling, dragging) {
        if (scrolling || dragging) visible = true
        else {
            delay(1500)
            visible = false
        }
    }
    if (index.size < 8) return

    // 0 は最古、1 は最新。
    val shown = if (dragging) dragFrac else index.top.toFloat() / (index.size - 1)
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    var lastTurn by remember { mutableIntStateOf(-1) }

    fun jump(f: Float) {
        dragFrac = f.coerceIn(0f, 1f)
        val conv = index.fromFraction(dragFrac)
        val turn = index.turnAt(conv)
        if (turn != lastTurn) {
            if (lastTurn >= 0) haptics.fineTick()
            lastTurn = turn
        }
        scope.launch { index.jumpTo(conv) }
    }

    AnimatedVisibility(visible = visible, enter = fadeIn(), exit = fadeOut(), modifier = modifier) {
        Box(Modifier.fillMaxHeight().padding(vertical = 12.dp)) {
            if (dragging) {
                val near = index.promptAt(index.fromFraction(dragFrac))
                val y = (dragFrac * height).roundToInt()
                Surface(
                    color = MaterialTheme.colorScheme.inverseSurface,
                    contentColor = MaterialTheme.colorScheme.inverseOnSurface,
                    shape = RoundedCornerShape(14.dp),
                    modifier = Modifier
                        .align(Alignment.TopEnd)
                        .offset { IntOffset(-120, (y - 60).coerceAtLeast(0)) }
                        .widthIn(max = 260.dp),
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
            val track = MaterialTheme.colorScheme.outlineVariant.copy(alpha = 0.5f)
            val thumb = MaterialTheme.colorScheme.primary
            Canvas(
                Modifier
                    .align(Alignment.TopEnd)
                    .width(28.dp)
                    .fillMaxHeight()
                    .onSizeChanged { height = it.height.coerceAtLeast(1) }
                    .pointerInput(index) {
                        detectTapGestures { p -> jump(p.y / height) }
                    }
                    .pointerInput(index) {
                        detectVerticalDragGestures(
                            onDragStart = { p -> dragging = true; lastTurn = -1; haptics.context(); jump(p.y / height) },
                            onDragEnd = { dragging = false; haptics.edge() },
                            onDragCancel = { dragging = false },
                        ) { change, _ -> change.consume(); jump(change.position.y / height) }
                    },
            ) {
                fun marker(color: Color, width: Int, length: Float, radius: Float, top: Float = 0f) {
                    val w = width.dp.roundToPx().toFloat().coerceAtMost(size.width)
                    drawRoundRect(color, Offset(((size.width - w) / 2).roundToInt().toFloat(), top),
                        Size(w, length.coerceAtMost(size.height)), CornerRadius(radius.dp.toPx()))
                }
                marker(track, 4, size.height, 2f)
                val turnColor = thumb.copy(alpha = 0.7f)
                val markerHeight = 3.dp.roundToPx().toFloat()
                index.userMarks.forEach { i ->
                    val y = if (index.size <= 1) 0 else (i.toFloat() / (index.size - 1) * height).roundToInt()
                    marker(turnColor, 12, markerHeight, 2f, (y - 1.dp.roundToPx()).toFloat())
                }
                val thumbPx = 40.dp.roundToPx().toFloat()
                marker(thumb, 8, thumbPx, 4f, (shown * (height - thumbPx)).roundToInt().toFloat())
            }
        }
    }
}

@Composable
internal fun JumpToNewestButton(@StringRes description: Int, modifier: Modifier = Modifier, onClick: () -> Unit) {
    SmallFloatingActionButton(onClick = onClick, modifier = modifier) {
        Icon(Icons.Rounded.KeyboardDoubleArrowDown, stringResource(description))
    }
}

@Composable
internal fun MessageJumpButtons(index: ConversationIndex, modifier: Modifier = Modifier) {
    val scope = rememberCoroutineScope()
    if (index.userMarks.size < 2) return
    val top = index.top
    val prev = index.userMarks.getOrNull(index.turnAt(top - 1) - 1)
    val next = index.userMarks.getOrNull(index.turnAt(top))
    Surface(
        shape = RoundedCornerShape(20.dp),
        color = MaterialTheme.colorScheme.secondaryContainer,
        contentColor = MaterialTheme.colorScheme.onSecondaryContainer,
        shadowElevation = 3.dp,
        modifier = modifier,
    ) {
        Column(horizontalAlignment = Alignment.CenterHorizontally) {
            androidx.compose.material3.IconButton(onClick = { prev?.let { p -> scope.launch { index.jumpTo(p) } } }, enabled = prev != null) {
                Icon(Icons.Rounded.KeyboardArrowUp, stringResource(R.string.chat_conversation_nav_003))
            }
            Text(stringResource(R.string.chat_conversation_nav_002), style = MaterialTheme.typography.labelSmall)
            androidx.compose.material3.IconButton(onClick = { next?.let { n -> scope.launch { index.jumpTo(n) } } }, enabled = next != null) {
                Icon(Icons.Rounded.KeyboardArrowDown, stringResource(R.string.chat_conversation_nav_001))
            }
        }
    }
}
