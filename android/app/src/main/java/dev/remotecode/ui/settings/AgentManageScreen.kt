package dev.remotecode.ui.settings

import dev.remotecode.R

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.SettingField
import dev.remotecode.data.SettingFile
import dev.remotecode.ui.common.hapticArea
import dev.remotecode.ui.theme.Mono

@Composable
fun AgentManageScreen(provider: String, onBack: () -> Unit) = ProviderManageScreen(provider, onBack)


@Composable
internal fun SettingsTab(provider: String, reload: Int, actions: ManagementActions) {
    val api = RemoteCodeApp.instance.repository.api
    var editing by remember { mutableStateOf<SettingField?>(null) }
    var file by remember { mutableStateOf<SettingFile?>(null) }
    ManagedRows(reload, load = { api.agentSettings(provider) }) { s ->
        item { SettingsHeading(stringResource(R.string.screen_agent_manage_010), Modifier) }
        items(s.fields, key = { it.key }) { f ->
            ManagedItemRow(onClick = if (f.type == "bool") null else ({ editing = f })) {
                Column(Modifier.weight(1f)) {
                    Text(f.label, style = MaterialTheme.typography.titleSmall)
                    if (f.description.isNotBlank()) Text(f.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Spacer(Modifier.size(8.dp))
                if (f.type == "bool") {
                    Switch(checked = f.value == "true", onCheckedChange = { on -> actions.update(R.string.screen_agent_manage_011) { api.agentSettingSet(provider, f.key, on.toString()) } })
                } else {
                    val shown = f.options.firstOrNull { it.id == f.value }?.label ?: f.value ?: appString(R.string.screen_agent_manage_012)
                    Text(shown, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, maxLines = 2, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(0.6f, fill = false))
                }
            }
        }
        item { SettingsHeading(stringResource(R.string.screen_agent_manage_013), Modifier.padding(top = 12.dp)) }
        items(s.files, key = { it.id }) { f ->
            ManagedItemRow(onClick = { file = f }) {
                Icon(Icons.Rounded.Description, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
                Spacer(Modifier.size(12.dp))
                Column(Modifier.weight(1f)) {
                    Text(f.label, style = MaterialTheme.typography.titleSmall)
                    Text(f.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    Text(if (f.exists) f.path else appString(R.string.screen_agent_manage_014, f.path), style = MaterialTheme.typography.labelSmall.copy(fontFamily = Mono), color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }
        }
    }
    editing?.let { f ->
        SettingDialog(f, onDismiss = { editing = null }) { v ->
            editing = null
            actions.update(R.string.screen_agent_manage_015, f.label) { api.agentSettingSet(provider, f.key, v) }
        }
    }
    file?.let { f ->
        FileEditorSheet(
            key = provider to f.id,
            name = f.label,
            subtitle = { Text(f.path, style = MaterialTheme.typography.labelSmall.copy(fontFamily = Mono), color = MaterialTheme.colorScheme.onSurfaceVariant) },
            load = { api.agentFileRead(provider, f.id).let { FileEditorText(it.text, !it.masked) } },
            onDismiss = { file = null },
            onSave = { text ->
                actions.update(R.string.screen_agent_manage_016, f.label) { api.agentFileWrite(provider, f.id, text) }
            },
            kind = ManagedFileKind.Setting,
        )
    }
}

@Composable
private fun SettingDialog(f: SettingField, onDismiss: () -> Unit, onSet: (String?) -> Unit) {
    var text by remember { mutableStateOf(f.value.orEmpty()) }
    AlertDialog(
        modifier = hapticArea(),
        onDismissRequest = onDismiss,
        title = { Text(f.label) },
        text = {
            ManagedForm {
                if (f.description.isNotBlank()) Hint(f.description)
                if (f.type == "choice") {
                    ChoiceChips(f.options, { f.value == it.id }, { it.label }) { onSet(it.id) }
                } else {
                    ManagedFormField(text, { text = it })
                }
            }
        },
        confirmButton = {
            if (f.type != "choice") Button(onClick = { onSet(text.trim().ifEmpty { null }) }) { Text(stringResource(R.string.screen_agent_manage_017)) }
        },
        dismissButton = {
            Row {
                if (f.value != null) TextButton(onClick = { onSet(null) }) { Text(stringResource(R.string.screen_agent_manage_018)) }
                TextButton(onClick = onDismiss) { Text(stringResource(R.string.screen_agent_manage_008)) }
            }
        },
    )
}

@Composable
internal fun AgentPluginsTab(provider: String, reload: Int, actions: ManagementActions) {
    val api = RemoteCodeApp.instance.repository.api
    val target = rememberSaveable { mutableStateOf("") }
    ManagedRows(reload, load = { api.agentPlugins(provider) }) { list ->
        pluginSourceForm(R.string.screen_agent_manage_044, R.string.screen_agent_manage_045, R.string.screen_agent_manage_046, target) { submitted ->
            actions.submit { api.agentPluginAction(provider, submitted, "install") }
        }
        item { SettingsHeading(stringResource(R.string.screen_agent_manage_047, list.size), Modifier.padding(top = 8.dp)) }
        if (list.isEmpty()) item { Hint(appString(R.string.screen_agent_manage_048)) }
        items(list, key = { it.id }) { p ->
            val title = p.name.ifBlank { p.id }
            val subtitle = listOf(p.source, p.version.take(16)).filter { it.isNotBlank() }.joinToString(" · ")
            PluginCard(title, subtitle, p.description, control = {
                if (p.canToggle) {
                    ManagedSwitch(p.enabled) { on -> actions.submit { api.agentPluginAction(provider, p.id, if (on) "enable" else "disable") } }
                } else if (!p.enabled) {
                    Text(stringResource(R.string.screen_agent_manage_049), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.outline)
                }
            }) {
                PluginActionButton(Icons.Rounded.Delete, R.string.screen_agent_manage_052) {
                    actions.confirm(appString(R.string.screen_agent_manage_050, title), appString(R.string.screen_agent_manage_051), R.string.screen_agent_manage_052) {
                        api.agentPluginAction(provider, p.id, "uninstall")
                    }
                }
            }
        }
    }
}
