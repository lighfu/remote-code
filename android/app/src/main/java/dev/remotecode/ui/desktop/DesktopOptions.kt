package dev.remotecode.ui.desktop

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.unit.dp
import dev.remotecode.R
import dev.remotecode.data.DesktopDisplay
import dev.remotecode.ui.settings.ChoiceChips
import java.text.NumberFormat
import kotlin.math.roundToInt

@Composable
internal fun DesktopOptionsSheet(onDismiss: () -> Unit, content: @Composable ColumnScope.() -> Unit) {
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)) {
        Column(
            Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 16.dp).padding(bottom = 20.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(stringResource(R.string.desktop_options), style = MaterialTheme.typography.headlineSmall)
            content()
        }
    }
}

@Composable
internal fun OptionGroup(@StringRes title: Int, icon: ImageVector, content: @Composable ColumnScope.() -> Unit) {
    Surface(shape = MaterialTheme.shapes.large, color = MaterialTheme.colorScheme.surfaceContainerHigh) {
        Column(Modifier.fillMaxWidth().padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Icon(icon, null, tint = MaterialTheme.colorScheme.primary)
                Text(stringResource(title), style = MaterialTheme.typography.titleMedium, color = MaterialTheme.colorScheme.primary)
            }
            content()
        }
    }
}

@Composable
internal fun Detail(text: String) {
    Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
internal fun OptionSwitch(@StringRes label: Int, icon: ImageVector, value: Boolean, enabled: Boolean = true, change: (Boolean) -> Unit) {
    Row(
        Modifier.fillMaxWidth().toggleable(value = value, enabled = enabled, role = Role.Switch, onValueChange = change)
            .heightIn(min = 48.dp),
        verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Icon(icon, null, Modifier.size(20.dp))
        Text(stringResource(label), Modifier.weight(1f))
        Switch(value, onCheckedChange = null, enabled = enabled)
    }
}

@Composable
internal fun DesktopIconAction(@StringRes label: Int, icon: ImageVector, enabled: Boolean = true, action: () -> Unit) =
    IconButton(onClick = action, enabled = enabled) { Icon(icon, stringResource(label)) }

@Composable
internal fun DesktopZoomActions(canZoomOut: Boolean, canZoomIn: Boolean, zoomBy: (Float) -> Unit, label: @Composable () -> Unit = {}) {
    DesktopIconAction(R.string.desktop_zoom_out, Icons.Rounded.ZoomOut, canZoomOut) { zoomBy(0.5f) }
    label()
    DesktopIconAction(R.string.desktop_zoom_in, Icons.Rounded.ZoomIn, canZoomIn) { zoomBy(2f) }
}

@Composable
internal fun OptionAction(@StringRes label: Int, icon: ImageVector, enabled: Boolean = true, action: () -> Unit) {
    OutlinedButton(onClick = action, enabled = enabled) {
        Icon(icon, null, Modifier.size(18.dp))
        Spacer(Modifier.width(6.dp))
        Text(stringResource(label))
    }
}

@Composable
internal fun <T> Choices(@StringRes title: Int, choices: List<T>, selected: T, label: @Composable (T) -> String,
                        enabled: Boolean = true, available: (T) -> Boolean = { true }, change: (T) -> Unit) {
    Text(stringResource(title), style = MaterialTheme.typography.labelLarge)
    ChoiceChips(choices, { it == selected }, label, { enabled && available(it) },
        icon = { if (it == selected) Icons.Rounded.Check else null }, iconSize = 16.dp, onSelect = change)
}

@Composable
internal fun displayName(monitor: DesktopDisplay?) = when {
    monitor == null -> stringResource(R.string.desktop_all_displays)
    monitor.primary -> stringResource(R.string.desktop_primary_display, monitor.name)
    else -> monitor.name
}


@Composable
internal fun VideoSlider(@StringRes title: Int, value: Int, range: IntRange, unit: String? = null, change: (Int) -> Unit) {
    val label = stringResource(title)
    var draft by remember(value) { mutableIntStateOf(value) }
    val number = NumberFormat.getIntegerInstance().format(draft)
    val amount = if (unit == null) number else "$number $unit"
    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
        Text(label, Modifier.weight(1f), style = MaterialTheme.typography.labelLarge)
        Text(amount, style = MaterialTheme.typography.labelLarge)
    }
    Slider(
        value = draft.toFloat(),
        onValueChange = { draft = it.roundToInt() },
        onValueChangeFinished = { if (draft != value) change(draft) },
        valueRange = range.first.toFloat()..range.last.toFloat(),
        steps = range.last - range.first - 1,
        modifier = Modifier.fillMaxWidth().semantics {
            contentDescription = label
            stateDescription = amount
        },
        colors = SliderDefaults.colors(activeTickColor = Color.Transparent, inactiveTickColor = Color.Transparent),
    )
}
