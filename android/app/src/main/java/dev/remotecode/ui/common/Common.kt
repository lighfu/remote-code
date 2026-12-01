package dev.remotecode.ui.common

import androidx.annotation.StringRes
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonGroupDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.SegmentedListItem
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.ToggleButton
import androidx.compose.material3.ToggleButtonDefaults
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.rememberModalBottomSheetState
import dev.remotecode.R
import dev.remotecode.i18n.appString

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.material3.MaterialShapes
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.toShape
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.luminance
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

private val CodexBlue = androidx.compose.ui.graphics.Color(0xFF3143FF)
private val CodexBlueLight = androidx.compose.ui.graphics.Color(0xFF7D88FF)
private val ClaudeOrange = androidx.compose.ui.graphics.Color(0xFFD97757)

private val AntigravityViolet = androidx.compose.ui.graphics.Color(0xFF6F6BF2)
private val AntigravityGradient = listOf(androidx.compose.ui.graphics.Color(0xFF9A6BFF), androidx.compose.ui.graphics.Color(0xFF3D8BFF))

/** The enclosing button owns the click and reads its label. */
@Composable
internal fun ButtonIconLabel(
    icon: ImageVector, label: String, spacing: Dp = 8.dp,
    maxLines: Int = Int.MAX_VALUE, overflow: TextOverflow = TextOverflow.Clip,
) {
    Icon(icon, null, Modifier.size(18.dp))
    Spacer(Modifier.size(spacing))
    Text(label, maxLines = maxLines, overflow = overflow)
}

@Composable
internal fun ShapedDecorativeIcon(
    icon: ImageVector, shape: Shape, size: Dp, container: Color, tint: Color,
    modifier: Modifier = Modifier,
    iconModifier: Modifier = Modifier,
) {
    Box(modifier.size(size).clip(shape).background(container), contentAlignment = Alignment.Center) {
        Icon(icon, null, iconModifier, tint = tint)
    }
}

@Composable
fun brandColor(provider: String): androidx.compose.ui.graphics.Color = when (provider) {
    "codex" -> if (MaterialTheme.colorScheme.surface.luminance() < 0.5f) CodexBlueLight else CodexBlue
    "antigravity" -> AntigravityViolet
    else -> ClaudeOrange
}

@Composable
fun BrandIcon(provider: String, size: Dp, modifier: Modifier = Modifier) {
    Box(modifier.size(size), contentAlignment = Alignment.Center) {
        when (provider) {
            "antigravity" -> androidx.compose.foundation.Image(
                androidx.compose.ui.res.painterResource(dev.remotecode.R.drawable.brand_antigravity),
                contentDescription = "Antigravity",
                modifier = Modifier
                    .size(size * 0.9f)
                    .graphicsLayer { compositingStrategy = androidx.compose.ui.graphics.CompositingStrategy.Offscreen }
                    .drawWithContent {
                        drawContent()
                        drawRect(
                            androidx.compose.ui.graphics.Brush.linearGradient(AntigravityGradient),
                            blendMode = androidx.compose.ui.graphics.BlendMode.SrcIn,
                        )
                    },
            )
            else -> {
                val codex = provider == "codex"
                androidx.compose.foundation.Image(
                    androidx.compose.ui.res.painterResource(if (codex) dev.remotecode.R.drawable.brand_openai_white else dev.remotecode.R.drawable.brand_claude_mark),
                    contentDescription = if (codex) "Codex" else "Claude",
                    colorFilter = androidx.compose.ui.graphics.ColorFilter.tint(brandColor(provider)),
                    modifier = Modifier.size(size * if (codex) 0.84f else 0.94f),
                )
            }
        }
    }
}

@Composable
fun ProviderBadge(provider: String, running: Boolean, waiting: Boolean, modifier: Modifier = Modifier, size: Dp = 48.dp) {
    Box(modifier.size(size), contentAlignment = Alignment.Center) {
        if (running) {
            androidx.compose.material3.CircularProgressIndicator(
                color = brandColor(provider),
                strokeWidth = size * 0.06f,
                modifier = Modifier.size(size),
            )
            BrandIcon(provider, size * 0.72f)
        } else {
            BrandIcon(provider, size * 0.86f)
        }
        if (waiting) {
            Box(
                Modifier
                    .align(Alignment.TopEnd)
                    .size(size * 0.28f)
                    .clip(MaterialShapes.Circle.toShape())
                    .background(MaterialTheme.colorScheme.error),
            )
        }
    }
}

fun shortPath(path: String, keep: Int = 2): String {
    val parts = path.replace('\\', '/').trimEnd('/').split('/').filter { it.isNotEmpty() }
    if (parts.size <= keep) return path
    return "…/" + parts.takeLast(keep).joinToString("/")
}

fun relativeTime(ms: Long, now: Long = System.currentTimeMillis()): String {
    if (ms <= 0) return ""
    val d = (now - ms) / 1000
    return when {
        d < 45 -> appString(R.string.screen_common_001)
        d < 3600 -> appString(R.string.screen_common_002, d / 60)
        d < 86400 -> appString(R.string.screen_common_003, d / 3600)
        d < 86400 * 7 -> appString(R.string.screen_common_004, d / 86400)
        else -> SimpleDateFormat("M/d", Locale.JAPAN).format(Date(ms))
    }
}

fun statusLabel(status: String, pending: Int): String = when {
    pending > 0 || status == "waiting" -> appString(R.string.screen_common_005)
    status == "running" -> appString(R.string.screen_common_006)
    status == "error" -> appString(R.string.screen_common_007)
    else -> appString(R.string.screen_common_008)
}

@Composable
internal fun AppModalBottomSheet(onDismiss: () -> Unit, content: @Composable ColumnScope.() -> Unit) {
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        modifier = hapticArea(),
        sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
        content = content,
    )
}

@Composable
internal fun BackTopBar(
    onBack: () -> Unit, @StringRes backLabel: Int, title: @Composable () -> Unit,
    enabled: Boolean = true, actions: @Composable RowScope.() -> Unit = {},
) = TopAppBar(
    title = title,
    navigationIcon = { IconButton(onClick = onBack, enabled = enabled) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(backLabel)) } },
    actions = actions,
)

@Composable
internal fun BackScaffold(
    @StringRes title: Int, onBack: () -> Unit, @StringRes backLabel: Int,
    actions: @Composable RowScope.() -> Unit = {}, bottomBar: @Composable () -> Unit = {},
    content: @Composable (PaddingValues) -> Unit,
) = BackScaffold(onBack, backLabel, { Text(stringResource(title)) }, actions = actions, bottomBar = bottomBar, content = content)

@Composable
internal fun BackScaffold(
    onBack: () -> Unit, @StringRes backLabel: Int, title: @Composable () -> Unit,
    modifier: Modifier = Modifier, enabled: Boolean = true, snackbar: SnackbarHostState? = null,
    actions: @Composable RowScope.() -> Unit = {}, bottomBar: @Composable () -> Unit = {},
    floatingActionButton: @Composable () -> Unit = {}, content: @Composable (PaddingValues) -> Unit,
) = Scaffold(
    modifier = modifier,
    topBar = { BackTopBar(onBack, backLabel, title, enabled = enabled, actions = actions) },
    snackbarHost = { if (snackbar != null) SnackbarHost(snackbar) },
    floatingActionButton = floatingActionButton,
    bottomBar = bottomBar, content = content,
)

@Composable
internal fun ConfirmationDialog(
    title: String,
    confirm: String,
    cancel: String,
    onDismiss: () -> Unit,
    onConfirm: () -> Unit,
    enabled: Boolean = true,
    modifier: Modifier = hapticArea(),
    icon: (@Composable () -> Unit)? = null,
    titleContent: @Composable (String) -> Unit = { Text(it) },
    confirmContent: @Composable (String) -> Unit = { Text(it) },
    content: @Composable () -> Unit,
) {
    AlertDialog(
        modifier = modifier,
        onDismissRequest = onDismiss,
        icon = icon,
        title = { titleContent(title) },
        text = content,
        confirmButton = { Button(onClick = onConfirm, enabled = enabled) { confirmContent(confirm) } },
        dismissButton = { TextButton(onClick = onDismiss) { Text(cancel) } },
    )
}

@Composable
internal fun SettingsSegment(
    title: String,
    leading: @Composable () -> Unit,
    index: Int = 0,
    count: Int = 1,
    supporting: (@Composable () -> Unit)? = null,
    trailing: (@Composable () -> Unit)? = null,
    prominent: Boolean = false,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    onClick: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    SegmentedRow(
        title, index, count, onClick, leading, titleLines = null,
        containerColor = if (prominent) colors.primaryContainer else colors.surfaceContainer,
        supportingContent = supporting, trailingContent = trailing, modifier = modifier, enabled = enabled,
    )
}

@Composable
internal fun SegmentedRow(
    title: String, index: Int, count: Int, onClick: () -> Unit, leadingContent: @Composable () -> Unit,
    titleLines: Int? = 1, containerColor: Color = MaterialTheme.colorScheme.surfaceContainer,
    onLongClick: (() -> Unit)? = null, onLongClickLabel: String? = null,
    overlineContent: (@Composable () -> Unit)? = null,
    supportingContent: (@Composable () -> Unit)? = null, trailingContent: (@Composable () -> Unit)? = null,
    modifier: Modifier = Modifier, enabled: Boolean = true,
) = SegmentedListItem(
    onClick = onClick, onLongClick = onLongClick, onLongClickLabel = onLongClickLabel, modifier = modifier, enabled = enabled,
    shapes = ListItemDefaults.segmentedShapes(index, count),
    colors = ListItemDefaults.segmentedColors(containerColor = containerColor),
    leadingContent = leadingContent, overlineContent = overlineContent, supportingContent = supportingContent, trailingContent = trailingContent,
) {
    Text(title, maxLines = titleLines ?: Int.MAX_VALUE, overflow = if (titleLines == null) TextOverflow.Clip else TextOverflow.Ellipsis)
}

@Composable
internal fun <T> ConnectedToggleGroup(
    options: List<T>, selected: (T) -> Boolean, onSelect: (T) -> Unit,
    modifier: Modifier = Modifier,
    buttonModifier: RowScope.(T) -> Modifier = { Modifier.weight(1f) },
    padding: PaddingValues = ToggleButtonDefaults.contentPaddingFor(ToggleButtonDefaults.size),
    content: @Composable RowScope.(T) -> Unit,
) {
    Row(modifier, horizontalArrangement = Arrangement.spacedBy(ButtonGroupDefaults.ConnectedSpaceBetween)) {
        options.forEachIndexed { index, option ->
            ToggleButton(
                checked = selected(option),
                onCheckedChange = { onSelect(option) },
                shapes = when (index) {
                    0 -> ButtonGroupDefaults.connectedLeadingButtonShapes()
                    options.lastIndex -> ButtonGroupDefaults.connectedTrailingButtonShapes()
                    else -> ButtonGroupDefaults.connectedMiddleButtonShapes()
                },
                modifier = buttonModifier(option),
                contentPadding = padding,
            ) { content(option) }
        }
    }
}

@Composable
internal fun FullWidthDialog(onDismiss: () -> Unit, decorFitsSystemWindows: Boolean = true, content: @Composable () -> Unit) {
    Dialog(onDismiss, DialogProperties(usePlatformDefaultWidth = false, decorFitsSystemWindows = decorFitsSystemWindows), content)
}

@Composable
internal fun TextButtonDialog(
    onDismiss: () -> Unit, title: String? = null, modifier: Modifier = Modifier,
    @StringRes confirmLabel: Int = R.string.core_close, @StringRes dismissLabel: Int? = null,
    onConfirm: () -> Unit = onDismiss, enabled: Boolean = true,
    icon: (@Composable () -> Unit)? = null, dismissEnabled: Boolean = true,
    onCancel: () -> Unit = onDismiss, content: @Composable () -> Unit,
) {
    val heading: (@Composable () -> Unit)? = if (title == null) null else ({ Text(title) })
    val dismiss: (@Composable () -> Unit)? = if (dismissLabel == null) null else ({
        TextButton(onClick = onCancel, enabled = dismissEnabled) { Text(stringResource(dismissLabel)) }
    })
    AlertDialog(
        onDismissRequest = onDismiss, modifier = modifier, title = heading, text = content, icon = icon,
        confirmButton = { TextButton(onClick = onConfirm, enabled = enabled) { Text(stringResource(confirmLabel)) } },
        dismissButton = dismiss,
    )
}

internal fun Context.copyPlainText(label: String, value: String) {
    getSystemService(ClipboardManager::class.java)?.setPrimaryClip(ClipData.newPlainText(label, value))
}
