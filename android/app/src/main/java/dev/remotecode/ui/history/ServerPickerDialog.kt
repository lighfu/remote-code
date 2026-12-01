package dev.remotecode.ui.history

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.DeleteOutline
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.R
import dev.remotecode.ui.common.TextButtonDialog
import dev.remotecode.data.ServerConfig
import dev.remotecode.i18n.appString
import dev.remotecode.ui.common.hapticArea
import java.net.URI
import dev.remotecode.ui.common.rememberUiSubmission

internal fun ServerConfig.pickerHost(): String? = candidates.asReversed().firstNotNullOfOrNull { url ->
    val uri = runCatching { URI(url) }.getOrNull()
    uri?.host?.let { host -> if (uri.port < 0) host else "$host:${uri.port}" }
}

internal inline fun ServerConfig.pickerName(host: () -> String? = { pickerHost() }, fallback: () -> String): String =
    name.ifBlank { host() ?: fallback() }

@Composable
internal fun ServerPickerDialog(
    servers: List<ServerConfig>,
    active: ServerConfig,
    onDismiss: () -> Unit,
    onAdd: () -> Unit,
    onSelect: suspend (ServerConfig) -> Boolean,
    onForget: suspend (ServerConfig) -> Boolean,
) {
    val genericError = stringResource(R.string.server_picker_failed)
    val changeServer = rememberUiSubmission()
    var error by remember { mutableStateOf<String?>(null) }
    var confirmForget by remember { mutableStateOf<ServerConfig?>(null) }
    fun change(action: suspend () -> Boolean, after: () -> Unit = {}) {
        changeServer.launch(onStart = { error = null }, onError = { error = genericError }) {
            if (action()) after() else error = genericError
        }
    }

    TextButtonDialog(
        onDismiss = { if (!changeServer.running) onDismiss() },
        title = stringResource(R.string.server_picker_title),
        modifier = hapticArea(),
        confirmLabel = R.string.server_picker_add, dismissLabel = R.string.core_close,
        onConfirm = onAdd, enabled = !changeServer.running, dismissEnabled = !changeServer.running,
    ) {
        Column {
            Column(Modifier.fillMaxWidth().heightIn(max = 320.dp).verticalScroll(rememberScrollState()).selectableGroup()) {
                for (server in servers) {
                    val current = server.token == active.token
                    val host = server.pickerHost()
                    val name = server.pickerName(host = { host }) { appString(R.string.server_picker_default_pc) }
                    ListItem(
                        headlineContent = { Text(name, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        supportingContent = if (host != null && host != name) ({ Text(host, maxLines = 1, overflow = TextOverflow.Ellipsis) }) else null,
                        leadingContent = { RadioButton(selected = current, onClick = null) },
                        trailingContent = if (!current) ({
                            IconButton(onClick = { confirmForget = server }, enabled = !changeServer.running) {
                                Icon(Icons.Rounded.DeleteOutline, stringResource(R.string.server_picker_forget, name))
                            }
                        }) else null,
                        modifier = Modifier.selectable(
                            selected = current,
                            enabled = !changeServer.running && !current,
                            role = Role.RadioButton,
                            onClick = { change({ onSelect(server) }, after = onDismiss) },
                        ),
                    )
                }
            }
            error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
        }
    }

    confirmForget?.let { server ->
        TextButtonDialog(
            onDismiss = { confirmForget = null }, title = stringResource(R.string.server_picker_forget_title),
            modifier = hapticArea(),
            confirmLabel = R.string.server_picker_forget_title, dismissLabel = R.string.core_cancel,
            onConfirm = {
                confirmForget = null
                change({ onForget(server) })
            },
        ) { Text(stringResource(R.string.server_picker_forget, server.pickerName { appString(R.string.server_picker_default_pc) })) }
    }
}
