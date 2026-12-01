package dev.remotecode.ui.common

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.MutableState
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.DpOffset

@Composable
fun AppDropdownMenu(
    expanded: Boolean,
    onDismissRequest: () -> Unit,
    modifier: Modifier = Modifier,
    offset: DpOffset = DpOffset.Zero,
    content: @Composable ColumnScope.() -> Unit,
) {
    DropdownMenu(
        expanded = expanded,
        onDismissRequest = onDismissRequest,
        modifier = modifier,
        offset = offset,
        shape = RoundedCornerShape(20.dp),
        content = content,
    )
}

internal fun MutableState<Boolean>.closeMenuThen(action: () -> Unit): () -> Unit = {
    value = false
    action()
}

@Composable
internal fun MutableState<Boolean>.ActionMenu(
    modifier: Modifier = Modifier, offset: DpOffset = DpOffset.Zero,
    content: @Composable ColumnScope.() -> Unit,
) = AppDropdownMenu(value, { value = false }, modifier, offset, content)

@Composable
internal fun MutableState<Boolean>.ActionMenuItem(
    label: String, icon: ImageVector? = null, enabled: Boolean = true,
    summary: String? = null, iconLabel: String? = null, iconTint: Color? = null,
    modifier: Modifier = Modifier, leading: (@Composable () -> Unit)? = null, trailing: (@Composable () -> Unit)? = null,
    closeOnClick: Boolean = true, onClick: () -> Unit,
) {
    val leadingContent: (@Composable () -> Unit)? = if (icon == null) leading else ({
        Icon(icon, iconLabel, tint = iconTint ?: LocalContentColor.current)
    })
    DropdownMenuItem(
        text = {
            if (summary == null) Text(label) else Column {
                Text(label)
                Text(summary, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        },
        leadingIcon = leadingContent, trailingIcon = trailing, enabled = enabled, modifier = modifier,
        onClick = if (closeOnClick) closeMenuThen(onClick) else onClick,
    )
}
