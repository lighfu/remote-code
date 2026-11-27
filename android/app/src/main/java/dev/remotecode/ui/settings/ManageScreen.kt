package dev.remotecode.ui.settings

import dev.remotecode.R

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.SystemUpdateAlt
import androidx.compose.material3.AlertDialog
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
import androidx.compose.material3.ModalBottomSheet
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
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.State
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.foundation.background
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ConfirmCommand
import dev.remotecode.data.McpDetail
import dev.remotecode.data.McpServerInfo
import dev.remotecode.data.PluginHit
import dev.remotecode.data.PluginsOverview
import dev.remotecode.data.AgentSkill
import dev.remotecode.data.Providers
import dev.remotecode.ui.common.hapticArea
import dev.remotecode.ui.common.rememberHaptics
import dev.remotecode.ui.theme.Mono
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put

internal data class Confirm(val title: String, val text: String, val action: String, val run: suspend () -> String)

@Composable
fun ManageScreen(onBack: () -> Unit) {
    ManageScaffold(
        title = stringResource(R.string.screen_manage_006),
        tabs = listOf(appString(R.string.screen_manage_002), "MCP", appString(R.string.screen_manage_003), appString(R.string.screen_manage_004), appString(R.string.screen_manage_005)),
        scrollableTabs = true,
        errorLabel = R.string.screen_manage_001,
        dismissLabel = R.string.screen_manage_009,
        introLabel = R.string.screen_manage_010,
        onBack = onBack,
    ) { tab, reload, act, ask ->
        when (tab) {
            0 -> SettingsTab("claude", reload, act)
            1 -> McpTab(Providers.CLAUDE, reload, act, ask)
            2 -> PluginsTab(reload, act, ask)
            3 -> MarketTab(reload, act, ask)
            else -> SkillsTab(Providers.CLAUDE, reload, act, ask)
        }
    }
}

@Composable
internal fun ManageScaffold(
    title: String,
    tabs: List<String>,
    scrollableTabs: Boolean = false,
    errorLabel: Int,
    dismissLabel: Int,
    introLabel: Int,
    onBack: () -> Unit,
    content: @Composable (Int, Int, (suspend () -> String) -> Unit, (Confirm) -> Unit) -> Unit,
) {
    val scope = rememberCoroutineScope()
    val snackbar = remember { SnackbarHostState() }
    val haptics = rememberHaptics()
    var tab by rememberSaveable { mutableStateOf(0) }
    var busy by remember { mutableStateOf(false) }
    var confirm by remember { mutableStateOf<Confirm?>(null) }
    var reload by remember { mutableStateOf(0) }

    fun act(block: suspend () -> String) {
        busy = true
        scope.launch {
            try {
                val m = block()
                haptics.confirm()
                snackbar.showSnackbar(m)
            } catch (e: Exception) {
                haptics.reject()
                snackbar.showSnackbar(e.message ?: appString(errorLabel))
            }
            busy = false
            reload++
        }
    }

    Scaffold(
        topBar = {
            Column {
                TopAppBar(
                    title = { Text(title) },
                    navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(R.string.screen_manage_007)) } },
                    actions = { IconButton(onClick = { reload++ }) { Icon(Icons.Rounded.Refresh, stringResource(R.string.screen_manage_008)) } },
                )
                val tabItems: @Composable () -> Unit = {
                    tabs.forEachIndexed { i, t -> Tab(selected = tab == i, onClick = { haptics.tick(); tab = i }, text = { Text(t) }) }
                }
                if (scrollableTabs) PrimaryScrollableTabRow(selectedTabIndex = tab, edgePadding = 8.dp, tabs = tabItems)
                else PrimaryTabRow(selectedTabIndex = tab, tabs = tabItems)
                if (busy) LinearProgressIndicator(Modifier.fillMaxWidth())
            }
        },
        snackbarHost = { SnackbarHost(snackbar) },
    ) { pad ->
        Box(Modifier.padding(pad).fillMaxSize()) {
            content(tab, reload, ::act) { confirm = it }
        }
    }

    confirm?.let { c ->
        AlertDialog(
            modifier = hapticArea(),
            onDismissRequest = { confirm = null },
            title = { Text(c.title) },
            text = { Text(c.text) },
            confirmButton = { Button(onClick = { confirm = null; act(c.run) }) { Text(c.action) } },
            dismissButton = { TextButton(onClick = { confirm = null }) { Text(stringResource(dismissLabel)) } },
        )
    }
    LaunchedEffect(Unit) { snackbar.showSnackbar(appString(introLabel)) }
}

@Composable
internal fun <T> Loaded(reload: Int, key: Any? = null, load: suspend () -> T, content: @Composable (T) -> Unit) {
    var data by remember(key) { mutableStateOf<T?>(null) }
    var error by remember(key) { mutableStateOf<String?>(null) }
    LaunchedEffect(reload, key) {
        error = null
        try {
            data = load()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            error = e.message ?: appString(R.string.screen_manage_011)
        }
    }
    val d = data
    when {
        d != null -> content(d)
        error != null -> Text(error!!, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(24.dp))
        else -> Box(Modifier.fillMaxWidth().padding(48.dp), contentAlignment = Alignment.Center) { LoadingIndicator() }
    }
}

@Composable
private fun <T> loadManagedContent(key: Any, load: suspend () -> T): State<Result<T>?> {
    val state = remember(key) { mutableStateOf<Result<T>?>(null) }
    LaunchedEffect(key) {
        state.value = try {
            Result.success(load())
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            Result.failure(e)
        }
    }
    return state
}

@Composable
private fun <T> ManagedContent(result: Result<T>?, content: @Composable (T) -> Unit) {
    if (result == null) {
        LoadingIndicator()
    } else {
        result.fold(
            onSuccess = { content(it) },
            onFailure = { Text(it.message ?: appString(R.string.screen_manage_011), color = MaterialTheme.colorScheme.error) },
        )
    }
}

@Composable
internal fun ItemCard(onClick: (() -> Unit)? = null, content: @Composable () -> Unit) {
    val colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer)
    val shape = RoundedCornerShape(20.dp)
    if (onClick != null) Card(onClick = onClick, colors = colors, shape = shape, modifier = Modifier.fillMaxWidth()) { content() }
    else Card(colors = colors, shape = shape, modifier = Modifier.fillMaxWidth()) { content() }
}

@Composable
internal fun Hint(text: String) {
    Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.padding(horizontal = 4.dp))
}


@Composable
private fun <T> ManagedList(
    reload: Int,
    provider: String,
    load: suspend () -> List<T>,
    key: (T) -> Any,
    addLabel: Int,
    onAdd: () -> Unit,
    header: Int? = null,
    emptyHint: Int? = null,
    row: @Composable (T) -> Unit,
) {
    Box(Modifier.fillMaxSize()) {
        Loaded(reload, key = provider, load = load) { entries ->
            LazyColumn(contentPadding = PaddingValues(16.dp, 12.dp, 16.dp, 96.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                if (header != null) item { Hint(appString(header)) }
                if (entries.isEmpty() && emptyHint != null) item { Hint(appString(emptyHint)) }
                items(entries, key = key) { row(it) }
            }
        }
        ExtendedFloatingActionButton(
            onClick = onAdd,
            icon = { Icon(Icons.Rounded.Add, null) },
            text = { Text(stringResource(addLabel)) },
            modifier = Modifier.align(Alignment.BottomEnd).padding(16.dp),
        )
    }
}

@Composable
internal fun McpTab(provider: String, reload: Int, act: (suspend () -> String) -> Unit, ask: (Confirm) -> Unit) {
    val api = RemoteCodeApp.instance.repository.api
    val haptics = rememberHaptics()
    val isClaude = provider == Providers.CLAUDE
    fun label(claude: Int, agent: Int) = if (isClaude) claude else agent
    var detailOf by remember(provider) { mutableStateOf<McpServerInfo?>(null) }
    var adding by remember(provider) { mutableStateOf(false) }
    ManagedList(
        reload, provider, load = { api.mcpList(provider) }, key = McpServerInfo::name,
        addLabel = R.string.screen_manage_013, onAdd = { adding = true },
        header = R.string.screen_manage_012.takeIf { isClaude },
        emptyHint = R.string.screen_agent_manage_023.takeUnless { isClaude },
    ) { server ->
        ItemCard(onClick = { detailOf = server }) {
            val padding = if (isClaude) PaddingValues(14.dp) else PaddingValues(14.dp, 10.dp, 8.dp, 10.dp)
            Row(Modifier.padding(padding), verticalAlignment = Alignment.CenterVertically) {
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
                    Switch(
                        checked = server.ok,
                        onCheckedChange = { on ->
                            haptics.toggle(on)
                            act {
                                api.agentMcpEnable(provider, server.name, on)
                                providerToggleMessage(server.name, on)
                            }
                        },
                    )
                }
            }
        }
    }
    detailOf?.let { server ->
        McpDetailSheet(
            name = server.name,
            load = { api.mcpGet(provider, server.name) },
            hint = label(R.string.screen_manage_019, R.string.screen_agent_manage_034),
            readOnlyHint = R.string.screen_manage_020.takeIf { isClaude && server.connector },
            onDismiss = { detailOf = null },
        ) { scopeName ->
            detailOf = null
            val title = appString(label(R.string.screen_manage_014, R.string.screen_agent_manage_027), server.name)
            val message = appString(label(R.string.screen_manage_015, R.string.screen_agent_manage_028))
            ask(Confirm(title, message, appString(R.string.screen_manage_016)) {
                api.mcpRemove(provider, server.name, scopeName)
                appString(label(R.string.screen_manage_017, R.string.screen_agent_manage_030), server.name)
            })
        }
    }
    if (adding) McpAddDialog(
        onDismiss = { adding = false },
        scopeHint = appString(when (provider) {
            Providers.CLAUDE -> R.string.screen_manage_021
            Providers.CODEX -> R.string.screen_agent_manage_031
            else -> R.string.screen_agent_manage_032
        }),
        sse = isClaude,
    ) { body ->
        adding = false
        act {
            api.mcpAdd(provider, body)
            appString(R.string.screen_manage_018)
        }
    }
}

private fun providerToggleMessage(name: String, enabled: Boolean): String =
    appString(if (enabled) R.string.screen_agent_manage_024 else R.string.screen_agent_manage_025, name)

@Composable
internal fun McpDetailSheet(
    name: String,
    load: suspend () -> McpDetail,
    hint: Int,
    onDismiss: () -> Unit,
    readOnlyHint: Int? = null,
    onRemove: (String?) -> Unit,
) {
    val result by loadManagedContent(name, load)
    ModalBottomSheet(modifier = hapticArea(), onDismissRequest = onDismiss, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)) {
        Column(Modifier.padding(horizontal = 24.dp).padding(bottom = 32.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Text(name, style = MaterialTheme.typography.titleLarge)
            ManagedContent(result) { detail ->
                SelectionContainer {
                    Text(detail.text, style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono), modifier = Modifier.heightIn(max = 360.dp).verticalScroll(rememberScrollState()))
                }
            }
            Hint(appString(hint))
            if (readOnlyHint != null) {
                Hint(appString(readOnlyHint))
            } else {
                OutlinedButton(onClick = { onRemove(result?.getOrNull()?.scope) }, modifier = Modifier.fillMaxWidth()) {
                    Icon(Icons.Rounded.Delete, null, Modifier.size(18.dp))
                    Spacer(Modifier.size(8.dp))
                    Text(stringResource(R.string.screen_manage_016))
                }
            }
        }
    }
}

@Composable
internal fun McpAddDialog(onDismiss: () -> Unit, scopeHint: String = appString(R.string.screen_manage_021), sse: Boolean = true, onAdd: (kotlinx.serialization.json.JsonObject) -> Unit) {
    var name by remember { mutableStateOf("") }
    var transport by remember { mutableStateOf("stdio") }
    var command by remember { mutableStateOf("") }
    var args by remember { mutableStateOf("") }
    var env by remember { mutableStateOf("") }
    var url by remember { mutableStateOf("") }
    var headers by remember { mutableStateOf("") }
    fun pairs(text: String, sep: Regex) = text.lines().mapNotNull { l ->
        val m = sep.find(l) ?: return@mapNotNull null
        l.substring(0, m.range.first).trim().takeIf { it.isNotEmpty() }?.let { it to l.substring(m.range.last + 1).trim() }
    }
    AlertDialog(
        modifier = hapticArea(),
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.screen_manage_013)) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                OutlinedTextField(name, { name = it.trim() }, label = { Text(stringResource(R.string.screen_manage_022)) }, singleLine = true, modifier = Modifier.fillMaxWidth())
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    listOfNotNull("stdio" to appString(R.string.screen_manage_023), "http" to "HTTP", if (sse) "sse" to "SSE" else null).forEach { (id, label) ->
                        FilterChip(selected = transport == id, onClick = { transport = id }, label = { Text(label) })
                    }
                }
                if (transport == "stdio") {
                    OutlinedTextField(command, { command = it }, label = { Text(stringResource(R.string.screen_manage_024)) }, singleLine = true, modifier = Modifier.fillMaxWidth())
                    OutlinedTextField(args, { args = it }, label = { Text(stringResource(R.string.screen_manage_025)) }, singleLine = true, modifier = Modifier.fillMaxWidth())
                    OutlinedTextField(env, { env = it }, label = { Text(stringResource(R.string.screen_manage_026)) }, minLines = 2, modifier = Modifier.fillMaxWidth())
                } else {
                    OutlinedTextField(url, { url = it.trim() }, label = { Text("URL") }, singleLine = true, modifier = Modifier.fillMaxWidth())
                    OutlinedTextField(headers, { headers = it }, label = { Text(stringResource(R.string.screen_manage_027)) }, minLines = 2, modifier = Modifier.fillMaxWidth())
                }
                Hint(scopeHint)
            }
        },
        confirmButton = {
            Button(
                enabled = name.isNotBlank() && (if (transport == "stdio") command.isNotBlank() else url.isNotBlank()),
                onClick = {
                    onAdd(buildJsonObject {
                        put("name", name)
                        put("transport", transport)
                        put("scope", "user")
                        if (transport == "stdio") {
                            put("command", command.trim())
                            put("args", JsonArray(args.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }.map { JsonPrimitive(it) }))
                            put("env", kotlinx.serialization.json.JsonObject(pairs(env, Regex("=")).associate { (k, v) -> k to JsonPrimitive(v) }))
                        } else {
                            put("url", url)
                            put("headers", kotlinx.serialization.json.JsonObject(pairs(headers, Regex(":")).associate { (k, v) -> k to JsonPrimitive(v) }))
                        }
                    })
                },
            ) { Text(stringResource(R.string.screen_manage_028)) }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text(stringResource(R.string.screen_manage_009)) } },
    )
}


@Composable
private fun PluginsTab(reload: Int, act: (suspend () -> String) -> Unit, ask: (Confirm) -> Unit) {
    val api = RemoteCodeApp.instance.repository.api
    val haptics = rememberHaptics()
    var query by rememberSaveable { mutableStateOf("") }
    var searched by remember { mutableStateOf<String?>(null) }
    var needConfirm by remember { mutableStateOf<Pair<PluginHit, ConfirmCommand>?>(null) }

    fun install(hit: PluginHit, accept: String? = null) = act {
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
            Loaded(reload, key = s, load = { api.pluginSearch(s) }) { hits ->
                LazyColumn(contentPadding = PaddingValues(16.dp, 4.dp, 16.dp, 32.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    if (hits.isEmpty()) item { Hint(appString(R.string.screen_manage_034)) }
                    items(hits, key = { it.id }) { h ->
                        ItemCard {
                            Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                                Row(verticalAlignment = Alignment.CenterVertically) {
                                    Column(Modifier.weight(1f)) {
                                        Text(h.name.ifBlank { h.id }, style = MaterialTheme.typography.titleSmall)
                                        Text(h.marketplace, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                    }
                                    if (h.installed) Text(stringResource(R.string.screen_manage_035), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.primary)
                                    else Button(onClick = { install(h) }) { Text(stringResource(R.string.screen_manage_036)) }
                                }
                                if (h.description.isNotBlank()) Text(h.description, style = MaterialTheme.typography.bodySmall, maxLines = 4, overflow = TextOverflow.Ellipsis)
                            }
                        }
                    }
                }
            }
        } else {
            Loaded(reload, load = { api.plugins() }) { o: PluginsOverview ->
                LazyColumn(contentPadding = PaddingValues(16.dp, 8.dp, 16.dp, 32.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    item { Text(stringResource(R.string.screen_manage_037, o.installed.size), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary) }
                    items(o.installed, key = { it.id }) { p ->
                        ItemCard {
                            Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                                Row(verticalAlignment = Alignment.CenterVertically) {
                                    Column(Modifier.weight(1f)) {
                                        Text(p.id.substringBefore('@'), style = MaterialTheme.typography.titleSmall)
                                        Text("${p.id.substringAfter('@', "")} · ${p.version.take(12)} · ${p.scope}", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                    }
                                    Switch(checked = p.enabled, onCheckedChange = { on ->
                                        haptics.toggle(on)
                                        act { api.pluginAction(p.id, if (on) "enable" else "disable", p.scope); if (on) appString(R.string.screen_manage_038) else appString(R.string.screen_manage_039) }
                                    })
                                }
                                if (p.description.isNotBlank()) Text(p.description, style = MaterialTheme.typography.bodySmall, maxLines = 3, overflow = TextOverflow.Ellipsis)
                                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                    TextButton(onClick = { act { api.pluginAction(p.id, "update"); appString(R.string.screen_manage_040) } }) {
                                        Icon(Icons.Rounded.SystemUpdateAlt, null, Modifier.size(18.dp)); Spacer(Modifier.size(6.dp)); Text(stringResource(R.string.screen_manage_041))
                                    }
                                    TextButton(onClick = {
                                        ask(Confirm(appString(R.string.screen_manage_042, p.id), appString(R.string.screen_manage_043), appString(R.string.screen_manage_044)) {
                                            api.pluginAction(p.id, "uninstall", p.scope); appString(R.string.screen_manage_045)
                                        })
                                    }) { Icon(Icons.Rounded.Delete, null, Modifier.size(18.dp)); Spacer(Modifier.size(6.dp)); Text(stringResource(R.string.screen_manage_044)) }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
    needConfirm?.let { (hit, c) ->
        AlertDialog(
            modifier = hapticArea(),
            onDismissRequest = { needConfirm = null },
            title = { Text(stringResource(R.string.screen_manage_046)) },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text(stringResource(R.string.screen_manage_047, hit.name.ifBlank { hit.id }))
                    Surface(color = MaterialTheme.colorScheme.surfaceContainerHighest, shape = RoundedCornerShape(10.dp)) {
                        SelectionContainer { Text(c.command, style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono), modifier = Modifier.padding(10.dp).heightIn(max = 200.dp).verticalScroll(rememberScrollState())) }
                    }
                }
            },
            confirmButton = { Button(onClick = { needConfirm = null; install(hit, c.sha256) }) { Text(stringResource(R.string.screen_manage_048)) } },
            dismissButton = { TextButton(onClick = { needConfirm = null }) { Text(stringResource(R.string.screen_manage_009)) } },
        )
    }
}


@Composable
private fun MarketTab(reload: Int, act: (suspend () -> String) -> Unit, ask: (Confirm) -> Unit) {
    val api = RemoteCodeApp.instance.repository.api
    var source by rememberSaveable { mutableStateOf("") }
    Loaded(reload, load = { api.plugins() }) { o ->
        LazyColumn(contentPadding = PaddingValues(16.dp, 12.dp, 16.dp, 32.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            item {
                ItemCard {
                    Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(stringResource(R.string.screen_manage_049), style = MaterialTheme.typography.titleSmall)
                        OutlinedTextField(source, { source = it.trim() }, placeholder = { Text(stringResource(R.string.screen_manage_050)) }, singleLine = true, modifier = Modifier.fillMaxWidth())
                        Button(enabled = source.isNotBlank(), onClick = { val s = source; source = ""; act { api.marketplaceAdd(s) } }, modifier = Modifier.fillMaxWidth()) { Text(stringResource(R.string.screen_manage_028)) }
                    }
                }
            }
            item { Text(stringResource(R.string.screen_manage_051, o.marketplaces.size), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, modifier = Modifier.padding(top = 8.dp)) }
            items(o.marketplaces, key = { it.name }) { m ->
                ItemCard {
                    Row(Modifier.padding(start = 14.dp, end = 4.dp, top = 8.dp, bottom = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text(m.name, style = MaterialTheme.typography.titleSmall)
                            Text(m.source, style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono), color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                        IconButton(onClick = { act { api.marketplaceAction(m.name, "update") } }) { Icon(Icons.Rounded.Refresh, stringResource(R.string.screen_manage_041)) }
                        IconButton(onClick = {
                            ask(Confirm(appString(R.string.screen_manage_014, m.name), appString(R.string.screen_manage_052), appString(R.string.screen_manage_016)) { api.marketplaceAction(m.name, "remove") })
                        }) { Icon(Icons.Rounded.Delete, stringResource(R.string.screen_manage_053)) }
                    }
                }
            }
        }
    }
}


@Composable
internal fun SkillsTab(provider: String, reload: Int, act: (suspend () -> String) -> Unit, ask: (Confirm) -> Unit) {
    val api = RemoteCodeApp.instance.repository.api
    val haptics = rememberHaptics()
    val isClaude = provider == Providers.CLAUDE
    fun label(claude: Int, agent: Int) = if (isClaude) claude else agent
    val where = appString(when (provider) {
        Providers.CLAUDE -> R.string.screen_manage_062
        Providers.CODEX -> R.string.screen_agent_manage_035
        else -> R.string.screen_agent_manage_036
    })
    var open by remember(provider) { mutableStateOf<AgentSkill?>(null) }
    var creating by remember(provider) { mutableStateOf(false) }
    ManagedList(
        reload, provider, load = { api.skills(provider) }, key = AgentSkill::path,
        addLabel = R.string.screen_manage_054, onAdd = { creating = true },
    ) { skill ->
        ItemCard(onClick = { open = skill }) {
            val padding = if (isClaude) PaddingValues(14.dp) else PaddingValues(14.dp, 12.dp, 8.dp, 12.dp)
            Row(Modifier.padding(padding), verticalAlignment = Alignment.CenterVertically) {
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
                    Switch(checked = enabled, onCheckedChange = { on ->
                        haptics.toggle(on)
                        act {
                            api.agentSkillEnable(provider, skill.path, on)
                            providerToggleMessage(skill.name, on)
                        }
                    })
                }
            }
        }
    }
    open?.let { skill ->
        FileEditorSheet(
            key = provider to skill.path,
            name = skill.name,
            subtitle = { Text(skill.source, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant) },
            load = { api.skillRead(provider, skill.path).let { FileEditorText(it.text, it.editable) } },
            onDismiss = { open = null },
            onSave = { text ->
                open = null
                act {
                    api.skillWrite(provider, skill.path, text)
                    appString(R.string.screen_manage_055)
                }
            },
            onDelete = {
                open = null
                val title = appString(label(R.string.screen_manage_014, R.string.screen_agent_manage_027), skill.name)
                val message = if (isClaude) appString(R.string.screen_manage_056, skill.name) else appString(R.string.screen_agent_manage_039)
                ask(Confirm(title, message, appString(R.string.screen_manage_016)) {
                    api.skillDelete(provider, skill.path)
                    appString(R.string.screen_manage_057)
                })
            },
            saveLabel = R.string.screen_manage_059,
            cancelLabel = label(R.string.screen_manage_009, R.string.screen_agent_manage_008),
            editLabel = label(R.string.screen_manage_060, R.string.screen_agent_manage_022),
            readOnlyHint = label(R.string.screen_manage_061, R.string.screen_agent_manage_043),
        )
    }
    if (creating) SkillCreateDialog(onDismiss = { creating = false }, where = where) { name, description, body ->
        creating = false
        act {
            api.skillCreate(provider, name, description, body)
            appString(label(R.string.screen_manage_058, R.string.screen_agent_manage_041), name)
        }
    }
}

internal data class FileEditorText(val text: String, val editable: Boolean)

@Composable
internal fun FileEditorSheet(
    key: Any,
    name: String,
    subtitle: @Composable () -> Unit,
    load: suspend () -> FileEditorText,
    onDismiss: () -> Unit,
    onSave: (String) -> Unit,
    saveLabel: Int,
    cancelLabel: Int,
    editLabel: Int,
    readOnlyHint: Int,
    emptyLabel: Int? = null,
    createLabel: Int? = null,
    expandPreview: Boolean = false,
    onDelete: (() -> Unit)? = null,
) {
    val result by loadManagedContent(key, load)
    var draft by remember(key, result) { mutableStateOf<String?>(null) }
    ModalBottomSheet(modifier = hapticArea(), onDismissRequest = onDismiss, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)) {
        Column(Modifier.padding(horizontal = 20.dp).padding(bottom = 24.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(name, style = MaterialTheme.typography.titleLarge, fontWeight = FontWeight.SemiBold)
            subtitle()
            ManagedContent(result) { file ->
                val text = draft
                val style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono)
                if (text != null) {
                    OutlinedTextField(text, { draft = it }, textStyle = style, modifier = Modifier.fillMaxWidth().heightIn(min = 240.dp, max = 460.dp))
                } else {
                    Surface(color = MaterialTheme.colorScheme.surfaceContainerHigh, shape = RoundedCornerShape(12.dp)) {
                        SelectionContainer {
                            val previewWidth = if (expandPreview) Modifier.fillMaxWidth() else Modifier
                            Text(file.text.ifEmpty { emptyLabel?.let { appString(it) }.orEmpty() }, style = style,
                                modifier = Modifier.padding(12.dp).then(previewWidth).heightIn(max = 460.dp).verticalScroll(rememberScrollState()))
                        }
                    }
                }
                if (file.editable) {
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (text != null) {
                            Button(onClick = { onSave(text) }, modifier = Modifier.weight(1f)) { Text(stringResource(saveLabel)) }
                            OutlinedButton(onClick = { draft = null }) { Text(stringResource(cancelLabel)) }
                        } else {
                            Button(onClick = { draft = file.text }, modifier = Modifier.weight(1f)) {
                                Text(stringResource(createLabel?.takeIf { file.text.isEmpty() } ?: editLabel))
                            }
                            if (onDelete != null) OutlinedButton(onClick = onDelete) {
                                Icon(Icons.Rounded.Delete, null, Modifier.size(18.dp))
                                Spacer(Modifier.size(6.dp))
                                Text(stringResource(R.string.screen_manage_053))
                            }
                        }
                    }
                } else {
                    Hint(appString(readOnlyHint))
                }
            }
        }
    }
}

@Composable
internal fun SkillCreateDialog(onDismiss: () -> Unit, where: String = appString(R.string.screen_manage_062), onCreate: (String, String, String) -> Unit) {
    var name by remember { mutableStateOf("") }
    var desc by remember { mutableStateOf("") }
    var body by remember { mutableStateOf("") }
    AlertDialog(
        modifier = hapticArea(),
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.screen_manage_054)) },
        text = {
            Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                OutlinedTextField(name, { name = it.trim().lowercase() }, label = { Text(stringResource(R.string.screen_manage_063)) }, singleLine = true, modifier = Modifier.fillMaxWidth())
                OutlinedTextField(desc, { desc = it }, label = { Text(stringResource(R.string.screen_manage_064)) }, minLines = 2, modifier = Modifier.fillMaxWidth())
                OutlinedTextField(body, { body = it }, label = { Text(stringResource(R.string.screen_manage_065)) }, minLines = 5, modifier = Modifier.fillMaxWidth())
                Hint(appString(R.string.screen_manage_066, where))
            }
        },
        confirmButton = { Button(enabled = name.isNotBlank() && desc.isNotBlank(), onClick = { onCreate(name, desc.trim(), body) }) { Text(stringResource(R.string.screen_manage_067)) } },
        dismissButton = { TextButton(onClick = onDismiss) { Text(stringResource(R.string.screen_manage_009)) } },
    )
}
