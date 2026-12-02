package dev.remotecode.ui.settings

import dev.remotecode.ui.common.BackTopBar
import dev.remotecode.ui.common.ButtonIconLabel
import dev.remotecode.ui.common.ConfirmationDialog
import dev.remotecode.ui.common.runUiRequest
import dev.remotecode.ui.common.rememberUiSubmission
import dev.remotecode.ui.common.AppModalBottomSheet
import dev.remotecode.R

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.SystemUpdateAlt
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.PrimaryScrollableTabRow
import androidx.compose.material3.PrimaryTabRow
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Tab
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.State
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.TextStyle
import androidx.compose.foundation.background
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ConfirmCommand
import dev.remotecode.data.McpServerInfo
import dev.remotecode.data.PluginHit
import dev.remotecode.data.PluginsOverview
import dev.remotecode.data.AgentSkill
import dev.remotecode.data.Providers
import dev.remotecode.ui.common.rememberHaptics
import dev.remotecode.ui.theme.Mono
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

internal class Confirm(val title: String, val action: String, val submit: () -> Unit, val content: @Composable () -> Unit)

@Composable
private fun Confirm.Show(@StringRes cancelLabel: Int, dismiss: () -> Unit) =
    ConfirmationDialog(title, action, stringResource(cancelLabel), dismiss, { dismiss(); submit() }, content = content)

internal class ManagementActions(val submit: (suspend () -> String) -> Unit, private val ask: (Confirm) -> Unit) {
    fun update(@StringRes success: Int, vararg arguments: Any?, write: suspend () -> Unit) =
        submit(withSuccessMessage(success, arguments, write))

    fun confirm(title: String, text: String, @StringRes label: Int, request: suspend () -> String) =
        ask(Confirm(title, appString(label), { submit(request) }) { Text(text) })

    fun confirm(title: String, text: String, @StringRes label: Int, @StringRes success: Int, vararg arguments: Any?, write: suspend () -> Unit) =
        confirm(title, text, label, withSuccessMessage(success, arguments, write))

    private fun withSuccessMessage(@StringRes message: Int, arguments: Array<out Any?>, write: suspend () -> Unit): suspend () -> String = {
        write()
        appString(message, *arguments)
    }
}

private fun Boolean.managementLabel(claude: Int, agent: Int): Int = if (this) claude else agent

@Composable
fun ManageScreen(onBack: () -> Unit) = ProviderManageScreen(null, onBack)

@Composable
internal fun ProviderManageScreen(agent: String?, onBack: () -> Unit) {
    val provider = agent ?: Providers.CLAUDE
    val claude = agent == null
    val title = if (claude) stringResource(R.string.screen_manage_006)
        else stringResource(R.string.screen_agent_manage_005, if (provider == Providers.CODEX) "Codex" else "Antigravity")
    val tabs = if (claude) listOf(appString(R.string.screen_manage_002), "MCP", appString(R.string.screen_manage_003), appString(R.string.screen_manage_004), appString(R.string.screen_manage_005))
        else listOf(appString(R.string.screen_agent_manage_002), "MCP", appString(R.string.screen_agent_manage_003), appString(R.string.screen_agent_manage_004))
    val submission = rememberUiSubmission()
    val snackbar = remember { SnackbarHostState() }
    val haptics = rememberHaptics()
    var tab by rememberSaveable { mutableStateOf(0) }
    var confirm by remember { mutableStateOf<Confirm?>(null) }
    var reload by remember { mutableStateOf(0) }

    fun act(block: suspend () -> String) = submission.launch<Unit>(
        catchCancellation = true,
        onError = { e ->
            haptics.reject()
            snackbar.showSnackbar(e.message ?: appString(claude.managementLabel(R.string.screen_manage_001, R.string.screen_agent_manage_001)))
        },
        onResult = { reload++ },
    ) {
        val message = block()
        haptics.confirm()
        snackbar.showSnackbar(message)
    }

    Scaffold(
        topBar = {
            Column {
                BackTopBar(onBack, R.string.screen_manage_007, { Text(title) }) {
                    IconButton(onClick = { reload++ }) { Icon(Icons.Rounded.Refresh, stringResource(R.string.screen_manage_008)) }
                }
                val tabItems: @Composable () -> Unit = {
                    tabs.forEachIndexed { i, t -> Tab(selected = tab == i, onClick = { haptics.tick(); tab = i }, text = { Text(t) }) }
                }
                if (claude) PrimaryScrollableTabRow(selectedTabIndex = tab, edgePadding = 8.dp, tabs = tabItems)
                else PrimaryTabRow(selectedTabIndex = tab, tabs = tabItems)
                if (submission.running) LinearProgressIndicator(Modifier.fillMaxWidth())
            }
        },
        snackbarHost = { SnackbarHost(snackbar) },
    ) { pad ->
        Box(Modifier.padding(pad).fillMaxSize()) {
            val actions = ManagementActions(::act) { confirm = it }
            when {
                tab == 0 -> SettingsTab(provider, reload, actions)
                tab == 1 -> McpTab(provider, reload, actions)
                !claude && tab != 2 -> AgentPluginsTab(provider, reload, actions)
                claude && tab == 2 -> PluginsTab(reload, actions)
                claude && tab == 3 -> MarketTab(reload, actions)
                else -> SkillsTab(provider, reload, actions)
            }
        }
    }

    confirm?.Show(claude.managementLabel(R.string.screen_manage_009, R.string.screen_agent_manage_008)) { confirm = null }
    LaunchedEffect(Unit) { snackbar.showSnackbar(appString(claude.managementLabel(R.string.screen_manage_010, R.string.screen_agent_manage_009))) }
}

@Composable
internal fun <T> ManagedRows(
    reload: Int, key: Any? = null, load: suspend () -> T, top: Dp = 12.dp, bottom: Dp = 32.dp,
    rows: LazyListScope.(T) -> Unit,
) {
    val result by loadManagedContent(key, reload, load)
    ManagedContent(result, errorModifier = Modifier.padding(24.dp), loading = {
        Box(Modifier.fillMaxWidth().padding(48.dp), contentAlignment = Alignment.Center) { LoadingIndicator() }
    }) { value ->
        LazyColumn(contentPadding = PaddingValues(16.dp, top, 16.dp, bottom), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            rows(value)
        }
    }
}

@Composable
private fun <T> loadManagedContent(key: Any?, reload: Int = 0, load: suspend () -> T): State<Result<T>?> {
    val state = remember(key) { mutableStateOf<Result<T>?>(null) }
    LaunchedEffect(key, reload) {
        val cached = state.value?.takeIf { it.isSuccess }
        state.value = cached
        state.value = runUiRequest(onError = { cached ?: Result.failure(it) }) { Result.success(load()) }
    }
    return state
}

@Composable
private fun <T> ManagedContent(
    result: Result<T>?,
    errorModifier: Modifier = Modifier,
    loading: @Composable () -> Unit = { LoadingIndicator() },
    content: @Composable (T) -> Unit,
) {
    if (result == null) loading() else result.fold(
        onSuccess = { content(it) },
        onFailure = { Text(it.message ?: appString(R.string.screen_manage_011), modifier = errorModifier, color = MaterialTheme.colorScheme.error) },
    )
}

@Composable
internal fun ItemCard(onClick: (() -> Unit)? = null, content: @Composable ColumnScope.() -> Unit) {
    val colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer)
    val shape = RoundedCornerShape(20.dp)
    if (onClick != null) Card(onClick = onClick, colors = colors, shape = shape, modifier = Modifier.fillMaxWidth(), content = content)
    else Card(colors = colors, shape = shape, modifier = Modifier.fillMaxWidth(), content = content)
}

@Composable
internal fun ManagedItemRow(
    onClick: (() -> Unit)? = null,
    padding: PaddingValues = PaddingValues(14.dp),
    content: @Composable RowScope.() -> Unit,
) = ItemCard(onClick) {
    Row(Modifier.padding(padding), verticalAlignment = Alignment.CenterVertically, content = content)
}

@Composable
internal fun Hint(text: String, modifier: Modifier = Modifier.padding(horizontal = 4.dp)) =
    Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = modifier)

@Composable
private fun <T> ManagedList(
    reload: Int,
    provider: String,
    load: suspend () -> List<T>,
    key: (T) -> Any,
    addLabel: Int,
    header: Int? = null,
    emptyHint: Int? = null,
    details: @Composable (T, () -> Unit) -> Unit,
    add: @Composable (() -> Unit) -> Unit,
    row: @Composable (T, () -> Unit) -> Unit,
) {
    var selected by remember(provider) { mutableStateOf<T?>(null) }
    var adding by remember(provider) { mutableStateOf(false) }
    Box(Modifier.fillMaxSize()) {
        ManagedRows(reload, key = provider, load = load, bottom = 96.dp) { entries ->
            if (header != null) item { Hint(appString(header)) }
            if (entries.isEmpty() && emptyHint != null) item { Hint(appString(emptyHint)) }
            items(entries, key = key) { entry -> row(entry) { selected = entry } }
        }
        ExtendedFloatingActionButton(
            onClick = { adding = true },
            icon = { Icon(Icons.Rounded.Add, null) },
            text = { Text(stringResource(addLabel)) },
            modifier = Modifier.align(Alignment.BottomEnd).padding(16.dp),
        )
    }
    selected?.let { details(it) { selected = null } }
    if (adding) add { adding = false }
}

@Composable
private fun McpTab(provider: String, reload: Int, actions: ManagementActions) {
    val api = RemoteCodeApp.instance.repository.api
    val isClaude = provider == Providers.CLAUDE
    ManagedList(
        reload, provider, load = { api.mcpList(provider) }, key = McpServerInfo::name,
        addLabel = R.string.screen_manage_013,
        header = R.string.screen_manage_012.takeIf { isClaude },
        emptyHint = R.string.screen_agent_manage_023.takeUnless { isClaude },
        details = { server, dismiss -> McpDetailSheet(provider, server, actions, dismiss) },
        add = { dismiss ->
            val scopeHint = appString(when (provider) {
                Providers.CLAUDE -> R.string.screen_manage_021
                Providers.CODEX -> R.string.screen_agent_manage_031
                else -> R.string.screen_agent_manage_032
            })
            McpAddDialog(dismiss, scopeHint, isClaude) { body ->
                dismiss()
                actions.update(R.string.screen_manage_018) { api.mcpAdd(provider, body) }
            }
        },
    ) { server, open ->
        val padding = if (isClaude) PaddingValues(14.dp) else PaddingValues(14.dp, 10.dp, 8.dp, 10.dp)
        ManagedItemRow(onClick = open, padding = padding) {
            val dot = when {
                server.ok -> MaterialTheme.colorScheme.primary
                !isClaude || server.disabled -> MaterialTheme.colorScheme.outline
                else -> MaterialTheme.colorScheme.error
            }
            Box(Modifier.size(10.dp).clip(CircleShape).background(dot))
            Spacer(Modifier.size(12.dp))
            Column(Modifier.weight(1f)) {
                Text(server.name, style = MaterialTheme.typography.titleSmall)
                Text(server.target, style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono),
                    color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            if (isClaude) {
                Spacer(Modifier.size(8.dp))
                Column(horizontalAlignment = Alignment.End) {
                    Text(server.status, style = MaterialTheme.typography.labelSmall, color = dot)
                    if (server.connector) Text("claude.ai", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            } else {
                ManageProviderToggle(server.ok, server.name, actions) { api.agentMcpEnable(provider, server.name, it) }
            }
        }
    }
}

@Composable
private fun ManageProviderToggle(checked: Boolean, name: String, actions: ManagementActions, toggle: suspend (Boolean) -> Unit) {
    ManagedSwitch(checked) { on ->
        actions.update(if (on) R.string.screen_agent_manage_024 else R.string.screen_agent_manage_025, name) { toggle(on) }
    }
}

@Composable
private fun McpDetailSheet(provider: String, server: McpServerInfo, actions: ManagementActions, onDismiss: () -> Unit) {
    val api = RemoteCodeApp.instance.repository.api
    val isClaude = provider == Providers.CLAUDE
    val result by loadManagedContent(server.name) { api.mcpGet(provider, server.name) }
    fun askRemove() {
        val scopeName = result?.getOrNull()?.scope
        onDismiss()
        val title = appString(isClaude.managementLabel(R.string.screen_manage_014, R.string.screen_agent_manage_027), server.name)
        val message = appString(isClaude.managementLabel(R.string.screen_manage_015, R.string.screen_agent_manage_028))
        actions.confirm(title, message, R.string.screen_manage_016, isClaude.managementLabel(R.string.screen_manage_017, R.string.screen_agent_manage_030), server.name) {
            api.mcpRemove(provider, server.name, scopeName)
        }
    }
    AppModalBottomSheet(onDismiss) {
        Column(Modifier.padding(horizontal = 24.dp).padding(bottom = 32.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Text(server.name, style = MaterialTheme.typography.titleLarge)
            ManagedContent(result) { detail -> ManagedCodePreview(detail.text, 360.dp) }
            Hint(appString(isClaude.managementLabel(R.string.screen_manage_019, R.string.screen_agent_manage_034)))
            if (isClaude && server.connector) {
                Hint(appString(R.string.screen_manage_020))
            } else {
                OutlinedButton(onClick = ::askRemove, modifier = Modifier.fillMaxWidth()) {
                    ButtonIconLabel(Icons.Rounded.Delete, stringResource(R.string.screen_manage_016))
                }
            }
        }
    }
}

@Composable
private fun CreateManagedDialog(
    @StringRes title: Int, @StringRes action: Int, enabled: Boolean,
    onDismiss: () -> Unit, onConfirm: () -> Unit, content: @Composable ColumnScope.() -> Unit,
) = ConfirmationDialog(stringResource(title), stringResource(action), stringResource(R.string.screen_manage_009), onDismiss, onConfirm, enabled) {
    ManagedForm(content)
}

@Composable
internal fun ManagedForm(content: @Composable ColumnScope.() -> Unit) =
    Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(10.dp), content = content)

@Composable
internal fun ManagedFormField(value: String, onValueChange: (String) -> Unit, label: String? = null, minLines: Int = 1) {
    val labelContent: (@Composable () -> Unit)? = if (label == null) null else ({ Text(label) })
    OutlinedTextField(value, onValueChange, label = labelContent, modifier = Modifier.fillMaxWidth(), singleLine = minLines == 1, minLines = minLines)
}

private data class McpEndpointDraft(val address: String = "", val properties: String = "")

@Composable
private fun McpAddDialog(onDismiss: () -> Unit, scopeHint: String, sse: Boolean, onAdd: (JsonObject) -> Unit) {
    var name by remember { mutableStateOf("") }
    var transport by remember { mutableStateOf("stdio") }
    var args by remember { mutableStateOf("") }
    val process = remember { mutableStateOf(McpEndpointDraft()) }
    val network = remember { mutableStateOf(McpEndpointDraft()) }
    val stdio = transport == "stdio"
    var endpoint by if (stdio) process else network
    fun pairs(text: String, separator: Char) = JsonObject(buildMap {
        for (line in text.lineSequence()) {
            val index = line.indexOf(separator)
            if (index < 0) continue
            val key = line.take(index).trim()
            if (key.isNotEmpty()) put(key, JsonPrimitive(line.substring(index + 1).trim()))
        }
    })
    CreateManagedDialog(
        R.string.screen_manage_013, R.string.screen_manage_028,
        onDismiss = onDismiss,
        enabled = name.isNotBlank() && endpoint.address.isNotBlank(),
        onConfirm = {
            onAdd(buildJsonObject {
                put("name", name)
                put("transport", transport)
                put("scope", "user")
                if (stdio) {
                    put("command", endpoint.address.trim())
                    put("args", JsonArray(args.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }.map { JsonPrimitive(it) }))
                } else put("url", endpoint.address)
                put(if (stdio) "env" else "headers", pairs(endpoint.properties, if (stdio) '=' else ':'))
            })
        },
    ) {
        ManagedFormField(name, { name = it.trim() }, stringResource(R.string.screen_manage_022))
        ChoiceChips(listOfNotNull("stdio" to appString(R.string.screen_manage_023), "http" to "HTTP", if (sse) "sse" to "SSE" else null),
            { transport == it.first }, { it.second }, wrap = false) { transport = it.first }
        androidx.compose.runtime.key(stdio) {
            ManagedFormField(endpoint.address, { endpoint = endpoint.copy(address = if (stdio) it else it.trim()) },
                if (stdio) stringResource(R.string.screen_manage_024) else "URL")
            if (stdio) ManagedFormField(args, { args = it }, stringResource(R.string.screen_manage_025))
            ManagedFormField(endpoint.properties, { endpoint = endpoint.copy(properties = it) },
                stringResource(if (stdio) R.string.screen_manage_026 else R.string.screen_manage_027), minLines = 2)
        }
        Hint(scopeHint)
    }
}


@Composable
internal fun PluginCard(
    title: String,
    subtitle: String,
    description: String,
    descriptionLines: Int = 3,
    control: @Composable () -> Unit,
    actions: @Composable () -> Unit = {},
) {
    ItemCard {
        Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text(title, style = MaterialTheme.typography.titleSmall)
                    Text(subtitle, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                control()
            }
            if (description.isNotBlank()) Text(description, style = MaterialTheme.typography.bodySmall, maxLines = descriptionLines, overflow = TextOverflow.Ellipsis)
            actions()
        }
    }
}

@Composable
internal fun <T> ChoiceChips(
    choices: Iterable<T>, selected: (T) -> Boolean, label: @Composable (T) -> String,
    enabled: (T) -> Boolean = { true }, icon: (T) -> ImageVector? = { null },
    iconSize: Dp = 18.dp, modifier: Modifier = Modifier, wrap: Boolean = true,
    verticalArrangement: Arrangement.Vertical = Arrangement.Top, onSelect: (T) -> Unit,
) {
    val chips: @Composable () -> Unit = {
        for (choice in choices) {
            val leading = icon(choice)
            FilterChip(
                selected = selected(choice), enabled = enabled(choice), onClick = { onSelect(choice) },
                label = { Text(label(choice)) },
                leadingIcon = if (leading == null) null else ({ Icon(leading, null, Modifier.size(iconSize)) }),
            )
        }
    }
    val spacing = Arrangement.spacedBy(8.dp)
    if (wrap) FlowRow(modifier, horizontalArrangement = spacing, verticalArrangement = verticalArrangement) { chips() }
    else Row(modifier, horizontalArrangement = spacing) { chips() }
}

@Composable
internal fun ManagedSwitch(checked: Boolean, onToggle: (Boolean) -> Unit) {
    val haptics = rememberHaptics()
    Switch(checked = checked, onCheckedChange = { on -> haptics.toggle(on); onToggle(on) })
}

@Composable
internal fun PluginActionButton(icon: ImageVector, @androidx.annotation.StringRes label: Int, onClick: () -> Unit) {
    TextButton(onClick = onClick) {
        ButtonIconLabel(icon, stringResource(label), spacing = 6.dp)
    }
}

internal fun LazyListScope.pluginSourceForm(title: Int, placeholder: Int, button: Int, input: MutableState<String>, submit: (String) -> Unit) {
    item {
        var value by input
        ItemCard {
            Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(stringResource(title), style = MaterialTheme.typography.titleSmall)
                OutlinedTextField(value, { value = it.trim() }, placeholder = { Text(stringResource(placeholder)) }, singleLine = true, modifier = Modifier.fillMaxWidth())
                Button(enabled = value.isNotBlank(), onClick = {
                    val submitted = value
                    value = ""
                    submit(submitted)
                }, modifier = Modifier.fillMaxWidth()) { Text(stringResource(button)) }
            }
        }
    }
}

@Composable
private fun PluginsTab(reload: Int, actions: ManagementActions) {
    val api = RemoteCodeApp.instance.repository.api
    var query by rememberSaveable { mutableStateOf("") }
    var searched by remember { mutableStateOf<String?>(null) }
    var needConfirm by remember { mutableStateOf<Pair<PluginHit, ConfirmCommand>?>(null) }

    fun install(hit: PluginHit, accept: String? = null) = actions.submit {
        val r = api.pluginInstall(hit.id, accept)
        val c = r.needsConfirm
        if (c != null) {
            needConfirm = hit to c
            r.message
        } else appString(R.string.screen_manage_029, hit.name.ifBlank { hit.id })
    }

    Column(Modifier.fillMaxSize()) {
        OutlinedTextField(
            value = query,
            onValueChange = { query = it },
            leadingIcon = { Icon(Icons.Rounded.Search, null) },
            placeholder = { Text(stringResource(R.string.screen_manage_030)) },
            singleLine = true,
            shape = MaterialTheme.shapes.extraLarge,
            keyboardActions = androidx.compose.foundation.text.KeyboardActions(onSearch = { searched = query.trim() }),
            keyboardOptions = androidx.compose.foundation.text.KeyboardOptions(imeAction = androidx.compose.ui.text.input.ImeAction.Search),
            trailingIcon = { if (query.isNotBlank()) TextButton(onClick = { searched = query.trim() }) { Text(stringResource(R.string.screen_manage_031)) } },
            modifier = Modifier.fillMaxWidth().padding(16.dp, 12.dp, 16.dp, 4.dp),
        )
        val s = searched
        if (!s.isNullOrBlank()) {
            Row(Modifier.padding(horizontal = 16.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(stringResource(R.string.screen_manage_032, s), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, modifier = Modifier.weight(1f))
                TextButton(onClick = { searched = null; query = "" }) { Text(stringResource(R.string.screen_manage_033)) }
            }
            ManagedRows(reload, key = s, load = { api.pluginSearch(s) }, top = 4.dp) { hits ->
                if (hits.isEmpty()) item { Hint(appString(R.string.screen_manage_034)) }
                items(hits, key = { it.id }) { h ->
                    PluginCard(h.name.ifBlank { h.id }, h.marketplace, h.description, descriptionLines = 4, control = {
                        if (h.installed) Text(stringResource(R.string.screen_manage_035), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.primary)
                        else Button(onClick = { install(h) }) { Text(stringResource(R.string.screen_manage_036)) }
                    })
                }
            }
        } else {
            ManagedRows(reload, load = { api.plugins() }, top = 8.dp) { o: PluginsOverview ->
                item { SettingsHeading(stringResource(R.string.screen_manage_037, o.installed.size), Modifier) }
                items(o.installed, key = { it.id }) { p ->
                    val subtitle = "${p.id.substringAfter('@', "")} · ${p.version.take(12)} · ${p.scope}"
                    PluginCard(p.id.substringBefore('@'), subtitle, p.description, control = {
                        ManagedSwitch(p.enabled) { on ->
                            actions.update(if (on) R.string.screen_manage_038 else R.string.screen_manage_039) {
                                api.pluginAction(p.id, if (on) "enable" else "disable", p.scope)
                            }
                        }
                    }) {
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            PluginActionButton(Icons.Rounded.SystemUpdateAlt, R.string.screen_manage_041) {
                                actions.update(R.string.screen_manage_040) { api.pluginAction(p.id, "update") }
                            }
                            PluginActionButton(Icons.Rounded.Delete, R.string.screen_manage_044) {
                                actions.confirm(appString(R.string.screen_manage_042, p.id), appString(R.string.screen_manage_043), R.string.screen_manage_044, R.string.screen_manage_045) {
                                    api.pluginAction(p.id, "uninstall", p.scope)
                                }
                            }
                        }
                    }
                }
            }
        }
    }
    needConfirm?.let { (hit, c) ->
        Confirm(stringResource(R.string.screen_manage_046), stringResource(R.string.screen_manage_048), { install(hit, c.sha256) }) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(stringResource(R.string.screen_manage_047, hit.name.ifBlank { hit.id }))
                Surface(color = MaterialTheme.colorScheme.surfaceContainerHighest, shape = RoundedCornerShape(10.dp)) {
                    ManagedCodePreview(c.command, 200.dp, Modifier.padding(10.dp))
                }
            }
        }.Show(R.string.screen_manage_009) { needConfirm = null }
    }
}


@Composable
private fun MarketTab(reload: Int, actions: ManagementActions) {
    val api = RemoteCodeApp.instance.repository.api
    val source = rememberSaveable { mutableStateOf("") }
    ManagedRows(reload, load = { api.plugins() }) { o ->
        pluginSourceForm(R.string.screen_manage_049, R.string.screen_manage_050, R.string.screen_manage_028, source) { submitted ->
            actions.submit { api.marketplaceAdd(submitted) }
        }
        item { SettingsHeading(stringResource(R.string.screen_manage_051, o.marketplaces.size), Modifier.padding(top = 8.dp)) }
        items(o.marketplaces, key = { it.name }) { m ->
            ManagedItemRow(padding = PaddingValues(start = 14.dp, end = 4.dp, top = 8.dp, bottom = 8.dp)) {
                Column(Modifier.weight(1f)) {
                    Text(m.name, style = MaterialTheme.typography.titleSmall)
                    Text(m.source, style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono), color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                IconButton(onClick = { actions.submit { api.marketplaceAction(m.name, "update") } }) { Icon(Icons.Rounded.Refresh, stringResource(R.string.screen_manage_041)) }
                IconButton(onClick = {
                    actions.confirm(appString(R.string.screen_manage_014, m.name), appString(R.string.screen_manage_052), R.string.screen_manage_016) { api.marketplaceAction(m.name, "remove") }
                }) { Icon(Icons.Rounded.Delete, stringResource(R.string.screen_manage_053)) }
            }
        }
    }
}


@Composable
private fun SkillsTab(provider: String, reload: Int, actions: ManagementActions) {
    val api = RemoteCodeApp.instance.repository.api
    val isClaude = provider == Providers.CLAUDE
    val where = appString(when (provider) {
        Providers.CLAUDE -> R.string.screen_manage_062
        Providers.CODEX -> R.string.screen_agent_manage_035
        else -> R.string.screen_agent_manage_036
    })
    ManagedList(
        reload, provider, load = { api.skills(provider) }, key = AgentSkill::path,
        addLabel = R.string.screen_manage_054,
        details = { skill, dismiss ->
            FileEditorSheet(
                key = provider to skill.path,
                name = skill.name,
                subtitle = { Text(skill.source, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant) },
                load = { api.skillRead(provider, skill.path).let { FileEditorText(it.text, it.editable) } },
                onDismiss = dismiss,
                onSave = { text -> actions.update(R.string.screen_manage_055) { api.skillWrite(provider, skill.path, text) } },
                onDelete = {
                    val title = appString(isClaude.managementLabel(R.string.screen_manage_014, R.string.screen_agent_manage_027), skill.name)
                    val message = if (isClaude) appString(R.string.screen_manage_056, skill.name) else appString(R.string.screen_agent_manage_039)
                    actions.confirm(title, message, R.string.screen_manage_016, R.string.screen_manage_057) { api.skillDelete(provider, skill.path) }
                },
                kind = if (isClaude) ManagedFileKind.ClaudeSkill else ManagedFileKind.AgentSkill,
            )
        },
        add = { dismiss ->
            SkillCreateDialog(dismiss, where) { name, description, body ->
                dismiss()
                val success = isClaude.managementLabel(R.string.screen_manage_058, R.string.screen_agent_manage_041)
                actions.update(success, name) {
                    api.skillCreate(provider, name, description, body)
                }
            }
        },
    ) { skill, open ->
        val padding = if (isClaude) PaddingValues(14.dp) else PaddingValues(14.dp, 12.dp, 8.dp, 12.dp)
        ManagedItemRow(onClick = open, padding = padding) {
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Text(skill.name, style = MaterialTheme.typography.titleSmall, modifier = Modifier.weight(1f, fill = isClaude))
                    if (!isClaude) Spacer(Modifier.size(8.dp))
                    Text(skill.source, style = MaterialTheme.typography.labelSmall,
                        color = if (skill.editable) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = if (isClaude) Int.MAX_VALUE else 1)
                }
                if (skill.description.isNotBlank()) {
                    Text(skill.description, style = MaterialTheme.typography.bodySmall, maxLines = 3, overflow = TextOverflow.Ellipsis)
                }
            }
            skill.enabled?.takeUnless { isClaude }?.let { enabled ->
                ManageProviderToggle(enabled, skill.name, actions) { api.agentSkillEnable(provider, skill.path, it) }
            }
        }
    }
}

internal data class FileEditorText(val text: String, val editable: Boolean)

internal enum class ManagedFileKind(
    @StringRes val saveLabel: Int, @StringRes val cancelLabel: Int, @StringRes val editLabel: Int, @StringRes val readOnlyHint: Int,
) {
    Setting(R.string.screen_agent_manage_017, R.string.screen_agent_manage_008, R.string.screen_agent_manage_022, R.string.screen_agent_manage_020),
    ClaudeSkill(R.string.screen_manage_059, R.string.screen_manage_009, R.string.screen_manage_060, R.string.screen_manage_061),
    AgentSkill(R.string.screen_manage_059, R.string.screen_agent_manage_008, R.string.screen_agent_manage_022, R.string.screen_agent_manage_043),
}

@Composable
internal fun ManagedCodePreview(
    text: String, maxHeight: Dp? = null, modifier: Modifier = Modifier, contentModifier: Modifier = Modifier,
    style: TextStyle = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono),
) = SelectionContainer {
    val scroll = if (maxHeight != null) modifier.heightIn(max = maxHeight).verticalScroll(rememberScrollState()) else modifier
    Text(text, style = style, modifier = scroll.then(contentModifier))
}

@Composable
internal fun FileEditorSheet(
    key: Any,
    name: String,
    subtitle: @Composable () -> Unit,
    load: suspend () -> FileEditorText,
    onDismiss: () -> Unit,
    onSave: (String) -> Unit,
    kind: ManagedFileKind,
    onDelete: (() -> Unit)? = null,
) {
    val result by loadManagedContent(key, load = load)
    var draft by remember(key, result) { mutableStateOf<String?>(null) }
    val setting = kind == ManagedFileKind.Setting
    AppModalBottomSheet(onDismiss) {
        Column(Modifier.padding(horizontal = 20.dp).padding(bottom = 24.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(name, style = MaterialTheme.typography.titleLarge, fontWeight = FontWeight.SemiBold)
            subtitle()
            ManagedContent(result) { file ->
                val text = draft
                if (text != null) {
                    val style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono)
                    OutlinedTextField(text, { draft = it }, textStyle = style, modifier = Modifier.fillMaxWidth().heightIn(min = 240.dp, max = 460.dp))
                } else {
                    Surface(color = MaterialTheme.colorScheme.surfaceContainerHigh, shape = RoundedCornerShape(12.dp)) {
                        val previewWidth = if (setting) Modifier.fillMaxWidth() else Modifier
                        ManagedCodePreview(
                            file.text.ifEmpty { if (setting) appString(R.string.screen_agent_manage_019) else "" }, 460.dp,
                            Modifier.padding(12.dp).then(previewWidth),
                        )
                    }
                }
                if (file.editable) {
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        val primaryLabel = when {
                            text != null -> kind.saveLabel
                            setting && file.text.isEmpty() -> R.string.screen_agent_manage_021
                            else -> kind.editLabel
                        }
                        androidx.compose.runtime.key(text != null) {
                            val commit = if (text == null) ({ draft = file.text }) else ({ onDismiss(); onSave(text) })
                            Button(onClick = commit, modifier = Modifier.weight(1f)) { Text(stringResource(primaryLabel)) }
                        }
                        if (text != null) {
                            OutlinedButton(onClick = { draft = null }) { Text(stringResource(kind.cancelLabel)) }
                        } else if (onDelete != null) OutlinedButton(onClick = { onDismiss(); onDelete() }) {
                            ButtonIconLabel(Icons.Rounded.Delete, stringResource(R.string.screen_manage_053), spacing = 6.dp)
                        }
                    }
                } else {
                    Hint(appString(kind.readOnlyHint))
                }
            }
        }
    }
}

@Composable
private fun SkillCreateDialog(onDismiss: () -> Unit, where: String, onCreate: (String, String, String) -> Unit) {
    var name by remember { mutableStateOf("") }
    var desc by remember { mutableStateOf("") }
    var body by remember { mutableStateOf("") }
    CreateManagedDialog(
        R.string.screen_manage_054, R.string.screen_manage_067,
        onDismiss = onDismiss,
        enabled = name.isNotBlank() && desc.isNotBlank(),
        onConfirm = { onCreate(name, desc.trim(), body) },
    ) {
        ManagedFormField(name, { name = it.trim().lowercase() }, stringResource(R.string.screen_manage_063))
        ManagedFormField(desc, { desc = it }, stringResource(R.string.screen_manage_064), minLines = 2)
        ManagedFormField(body, { body = it }, stringResource(R.string.screen_manage_065), minLines = 5)
        Hint(appString(R.string.screen_manage_066, where))
    }
}
