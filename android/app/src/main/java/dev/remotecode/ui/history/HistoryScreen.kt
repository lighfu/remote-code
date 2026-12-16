package dev.remotecode.ui.history

import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.ui.common.ButtonIconLabel
import dev.remotecode.ui.common.ConfirmationDialog
import dev.remotecode.ui.common.UiSubmission
import dev.remotecode.ui.common.runUiRequest
import dev.remotecode.ui.common.UiRead
import dev.remotecode.ui.common.pollWhileStarted
import dev.remotecode.R
import dev.remotecode.ui.common.ConnectedToggleGroup

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.AutoAwesome
import androidx.compose.material.icons.rounded.Computer
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.History
import androidx.compose.material.icons.rounded.SwapVert
import androidx.compose.material.icons.rounded.UnfoldLess
import androidx.compose.material.icons.rounded.UnfoldMore
import androidx.compose.material3.FilterChip
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.rememberScrollState
import androidx.compose.ui.draw.clip
import androidx.compose.material.icons.rounded.Terminal
import androidx.compose.material3.Icon
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.LocalLifecycleOwner
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.HistoryItem
import dev.remotecode.data.Providers
import dev.remotecode.data.connectionIdentity
import dev.remotecode.ui.common.ProviderBadge
import dev.remotecode.ui.common.SegmentedRow
import dev.remotecode.ui.sessions.SessionSearchField
import dev.remotecode.ui.common.relativeTime
import dev.remotecode.ui.common.shortPath
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch

private enum class HistorySort(val label: String, val comparator: Comparator<HistoryItem>) {
    NEWEST(appString(R.string.screen_history_001), compareByDescending(HistoryItem::updatedAt)),
    OLDEST(appString(R.string.screen_history_002), compareBy(HistoryItem::updatedAt)),
    NAME(appString(R.string.screen_history_003), compareBy { it.title.lowercase() }),
}

private const val AllHistory = "all"
private val historyFilters = listOf(AllHistory) + Providers.all
internal val LocalOpenServerPicker = staticCompositionLocalOf<(() -> Unit)?> { null }

internal fun Set<String>.withProjectExpansion(projects: Set<String>, expanded: Boolean): Set<String> =
    if (expanded) this - projects else this + projects

/** Deliver each source as it finishes so a slow or unavailable CLI cannot hide the others. */
internal suspend fun loadHistorySources(
    providers: List<String>,
    fetch: suspend (String) -> List<HistoryItem>,
    onItems: (String, List<HistoryItem>) -> Unit,
    onError: (String, Exception) -> Unit,
) = coroutineScope {
    for (source in providers) launch {
        val rows = runUiRequest(onError = { error ->
            onError(source, error)
            return@launch
        }) { fetch(source) }
        onItems(source, rows.distinctBy { it.externalId }.map { it.copy(provider = source) })
    }
}

private val HistoryItem.folder get() = cwd.replace('\\', '/').trimEnd('/')

/** Claude のワークツリーは元プロジェクトにまとめる。 */
internal val HistoryItem.project get() = folder.let { path -> path.substringBefore("/.claude/worktrees/").ifEmpty { path } }

@Composable
fun HistoryScreen(onBack: () -> Unit, onOpen: (String) -> Unit, onOpenTerminal: (String) -> Unit) {
    BackScaffold(R.string.screen_history_004, onBack, R.string.screen_history_005) { pad -> HistoryContent(onOpen, onOpenTerminal, Modifier.padding(pad)) }
}

@Composable
fun HistoryContent(
    onOpen: (String) -> Unit,
    onOpenTerminal: (String) -> Unit,
    modifier: Modifier = Modifier,
    reloadKey: Any? = null,
    header: (androidx.compose.foundation.lazy.LazyListScope.() -> Unit)? = null,
) {
    val repo = RemoteCodeApp.instance.repository
    val settings by repo.settings.collectAsState()
    val server = settings?.server
    val identity by repo.activeServerIdentity.collectAsState()
    val expectedServer = repo.serverAt(identity)?.takeIf { it.token == server?.token }
    val openServerPicker = LocalOpenServerPicker.current
    val scope = rememberCoroutineScope()
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val context = androidx.compose.ui.platform.LocalContext.current
    val prefs = remember { context.getSharedPreferences("history_view", android.content.Context.MODE_PRIVATE) }
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    var provider by rememberSaveable { mutableStateOf(prefs.getString("provider", null)?.takeIf { it in historyFilters } ?: Providers.CLAUDE) }
    var items by remember(provider, reloadKey, identity) { mutableStateOf<List<HistoryItem>>(emptyList()) }
    val historyRead = remember(provider, reloadKey, identity) { UiRead(initiallyLoading = true) { throw it } }
    var actionError by remember(provider, reloadKey, identity) { mutableStateOf<String?>(null) }
    val openTerminal = remember(identity) { UiSubmission(scope) }
    var query by rememberSaveable { mutableStateOf("") }
    var confirm by remember { mutableStateOf<HistoryItem?>(null) }
    val importSession = remember { UiSubmission(scope) }
    var sort by remember { mutableStateOf(runCatching { HistorySort.valueOf(prefs.getString("sort", null) ?: "") }.getOrDefault(HistorySort.NEWEST)) }
    var grouped by remember { mutableStateOf(prefs.getBoolean("grouped", false)) }
    var liveOnly by remember { mutableStateOf(prefs.getBoolean("liveOnly", false)) }
    var collapsed by remember { mutableStateOf(prefs.getStringSet("collapsed", emptySet()).orEmpty().toSet()) }
    fun save() = prefs.edit().putString("sort", sort.name).putBoolean("grouped", grouped).putBoolean("liveOnly", liveOnly).apply()
    fun setExpanded(projects: Set<String>, expanded: Boolean) {
        haptics.toggle(expanded)
        collapsed = collapsed.withProjectExpansion(projects, expanded)
        prefs.edit().putStringSet("collapsed", collapsed).apply()
    }

    fun isActiveHost(): Boolean = server != null && repo.activeHost(server.token) != null
    fun busy() = importSession.running || openTerminal.running
    fun openClaudeSessions() {
        val target = expectedServer?.takeIf { !busy() && isActiveHost() } ?: return
        haptics.tick()
        openTerminal.launch(
            onStart = { actionError = null },
            onError = { actionError = it.localizedMessage ?: it.javaClass.simpleName },
        ) {
            val terminal = repo.api.openClaudeSessionList(target)
            if (isActiveHost() && repo.serverAt(target.connectionIdentity()) != null) {
                onOpenTerminal(terminal.id)
            }
        }
    }

    /** PC で開いている履歴は取り込み済みでも再取得する。 */
    fun openHistory(h: HistoryItem, confirmed: Boolean = false) {
        if (!isActiveHost() || busy()) return
        val existing = h.sessionId
        when {
            existing == null && !confirmed -> confirm = h
            existing != null && !h.live -> onOpen(existing)
            else -> {
                val target = expectedServer ?: return
                importSession.launch(
                    onStart = { actionError = null },
                    onError = { error ->
                        if (existing == null) actionError = error.message
                        existing
                    },
                    onResult = { id -> if (id != null && isActiveHost()) onOpen(id) },
                ) { repo.api.import(h.provider, h, expectedServer = target).id }
            }
        }
    }

    LaunchedEffect(provider, reloadKey, expectedServer, lifecycle) {
        val target = expectedServer ?: return@LaunchedEffect
        suspend fun refresh() {
            val errors = mutableListOf<String>()
            loadHistorySources(
                if (provider == AllHistory) Providers.all else listOf(provider),
                fetch = { source -> repo.api.history(source, expectedServer = target) },
                onItems = { source, rows -> items = items.filterNot { it.provider == source } + rows },
                onError = { source, e ->
                    val message = e.localizedMessage ?: e.javaClass.simpleName
                    errors += "${Providers.label(source)}: $message"
                },
            )
            historyRead.error = errors.joinToString("\n").ifEmpty { null }
        }
        lifecycle.pollWhileStarted(15_000) {
            if (historyRead.loading) historyRead.load(clearError = false) { refresh() }
            else refresh()
        }
    }

    val shown = remember(items, query, liveOnly, sort) {
        items.filter {
            (!liveOnly || it.live) && (query.isBlank() || it.title.contains(query, true) || it.cwd.contains(query, true) || it.preview.contains(query, true))
        }.sortedWith(sort.comparator)
    }
    val sections = remember(shown, grouped, sort) {
        // For date order, the first row in each group already has its earliest or latest time.
        val groups: Map<String?, List<HistoryItem>> = if (grouped) shown.groupBy(HistoryItem::project) else mapOf(null to shown)
        if (grouped && sort == HistorySort.NAME) groups.entries.sortedBy { it.key.orEmpty().substringAfterLast('/').lowercase() }
        else groups.entries.toList()
    }
    val visibleProjects = remember(sections) { sections.mapNotNullTo(mutableSetOf()) { it.key } }

    Column(modifier.fillMaxSize()) {
        ConnectedToggleGroup(
            historyFilters, selected = { provider == it },
            onSelect = { next ->
                if (next != provider) {
                    haptics.tick()
                    provider = next
                    prefs.edit().putString("provider", next).apply()
                }
            },
            modifier = Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).padding(horizontal = 16.dp),
            buttonModifier = { Modifier },
            padding = PaddingValues(horizontal = 8.dp),
        ) { p ->
            if (p == AllHistory) Icon(Icons.Rounded.History, null, Modifier.size(18.dp))
            else dev.remotecode.ui.common.BrandIcon(p, 18.dp)
            Spacer(Modifier.size(4.dp))
            Text(if (p == AllHistory) stringResource(R.string.screen_net_log_046) else Providers.label(p), maxLines = 1)
        }
        val canListClaude = provider == Providers.CLAUDE || provider == AllHistory
        if (server != null && (openServerPicker != null || canListClaude)) {
            FlowRow(Modifier.fillMaxWidth().padding(horizontal = 12.dp), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                if (openServerPicker != null) TextButton(onClick = openServerPicker, enabled = !busy()) {
                    Icon(Icons.Rounded.Computer, null, Modifier.size(18.dp))
                    Spacer(Modifier.size(6.dp))
                    val name = server.pickerName { stringResource(R.string.server_picker_default_pc) }
                    Text(stringResource(R.string.server_picker_current, name), maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                if (canListClaude) TextButton(onClick = ::openClaudeSessions, enabled = expectedServer != null && !busy()) {
                    if (openTerminal.running) LoadingIndicator(Modifier.size(18.dp))
                    else Icon(Icons.Rounded.Terminal, null, Modifier.size(18.dp))
                    Spacer(Modifier.size(6.dp))
                    Text(stringResource(R.string.claude_history_other_sessions))
                }
            }
        }
        SessionSearchField(query, { query = it }, R.string.screen_history_006,
            Modifier.padding(start = 16.dp, end = 16.dp, top = 10.dp, bottom = 4.dp))
        Row(
            Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).padding(horizontal = 16.dp, vertical = 4.dp),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            HistorySort.entries.forEach { s ->
                FilterChip(
                    selected = sort == s,
                    onClick = { haptics.tick(); sort = s; save() },
                    label = { Text(s.label) },
                    leadingIcon = if (sort == s) ({ Icon(Icons.Rounded.SwapVert, null, Modifier.size(16.dp)) }) else null,
                )
            }
            FilterChip(
                selected = grouped,
                onClick = { haptics.toggle(!grouped); grouped = !grouped; save() },
                label = { Text(stringResource(R.string.screen_history_007)) },
                leadingIcon = { Icon(Icons.Rounded.Folder, null, Modifier.size(16.dp)) },
            )
            FilterChip(
                selected = liveOnly,
                onClick = { haptics.toggle(!liveOnly); liveOnly = !liveOnly; save() },
                label = { Text(stringResource(R.string.screen_history_008)) },
            )
        }
        if (visibleProjects.isNotEmpty()) {
            FlowRow(
                Modifier.fillMaxWidth().padding(horizontal = 16.dp),
                horizontalArrangement = Arrangement.spacedBy(4.dp, Alignment.End),
            ) {
                for (expand in listOf(true, false)) {
                    TextButton(
                        onClick = { setExpanded(visibleProjects, expand) },
                        enabled = visibleProjects.any { (it in collapsed) == expand },
                    ) {
                        val icon = if (expand) Icons.Rounded.UnfoldMore else Icons.Rounded.UnfoldLess
                        ButtonIconLabel(icon, stringResource(if (expand) R.string.history_expand_all else R.string.history_collapse_all), spacing = 4.dp)
                    }
                }
            }
        }
        Box(Modifier.fillMaxSize()) {
            val listState = key(provider) { rememberLazyListState() }
            // On return, measuring just the headers would reset a restored scroll position.
            val hasSavedScroll = remember(listState, reloadKey) {
                listState.firstVisibleItemIndex > 0 || listState.firstVisibleItemScrollOffset > 0
            }
            val restoringScroll = historyRead.loading && hasSavedScroll
            if (!restoringScroll) LazyColumn(
                state = listState,
                contentPadding = PaddingValues(start = 12.dp, end = 12.dp, top = 6.dp, bottom = 24.dp),
                verticalArrangement = Arrangement.spacedBy(ListItemDefaults.SegmentedGap),
            ) {
                header?.invoke(this)
                listOfNotNull(actionError, historyRead.error).forEach { message ->
                    item { Text(message, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(16.dp)) }
                }
                sections.forEach { (project, list) ->
                    val expanded = project == null || project !in collapsed
                    if (project != null) item(key = "group:$project") {
                        ProjectHeader(project, list, expanded) { setExpanded(setOf(project), !expanded) }
                    }
                    if (expanded) itemsIndexed(list, key = { _, h -> h.listKey }) { i, h ->
                        HistoryRow(h, i, list.size, showFolder = project != h.folder, showProvider = provider == AllHistory) { openHistory(h) }
                    }
                }
                if (!historyRead.loading && shown.isEmpty() && historyRead.error == null) {
                    item { Text(stringResource(R.string.screen_history_009), modifier = Modifier.padding(24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant) }
                }
            }
            if (restoringScroll || (historyRead.loading && items.isEmpty()) || importSession.running) LoadingIndicator(Modifier.align(Alignment.Center))
        }
    }

    confirm?.let { h ->
        ConfirmationDialog(
            appString(if (h.live) R.string.screen_history_010 else R.string.screen_history_011),
            stringResource(R.string.screen_history_014),
            stringResource(R.string.screen_history_015),
            onDismiss = { confirm = null },
            onConfirm = {
                confirm = null
                openHistory(h, confirmed = true)
            },
        ) { Text(appString(if (h.live) R.string.screen_history_012 else R.string.screen_history_013, h.title)) }
    }
}

@Composable
private fun ProjectHeader(project: String, list: List<HistoryItem>, open: Boolean, onToggle: () -> Unit) {
    val live = list.count { it.live }
    Row(
        Modifier
            .fillMaxWidth()
            .padding(top = 10.dp)
            .clip(MaterialTheme.shapes.large)
            .clickable(onClick = onToggle)
            .padding(horizontal = 8.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(Icons.Rounded.Folder, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
        Spacer(Modifier.size(10.dp))
        Column(Modifier.weight(1f)) {
            Text(project.substringAfterLast('/').ifBlank { project }, style = MaterialTheme.typography.titleSmall, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(
                shortPath(project) + appString(R.string.screen_history_016, list.size) + (if (live > 0) appString(R.string.screen_history_017, live) else "") + " · ${relativeTime(list.maxOf { it.updatedAt })}",
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        Icon(if (open) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore, if (open) appString(R.string.screen_history_018) else appString(R.string.screen_history_019))
    }
}

@Composable
private fun HistoryRow(h: HistoryItem, index: Int, count: Int, showFolder: Boolean, showProvider: Boolean, onClick: () -> Unit) =
    SegmentedRow(
        h.title, index, count, onClick, titleLines = 2,
        leadingContent = { ProviderBadge(h.provider, running = h.running, waiting = false, size = 40.dp) },
        overlineContent = {
            Text(
                (if (showProvider) "${Providers.label(h.provider)} · " else "") +
                    (if (showFolder) "${shortPath(h.cwd)} · " else "") + relativeTime(h.updatedAt),
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        },
        supportingContent = {
            if (h.sessionId != null) Text(stringResource(R.string.screen_history_020), color = MaterialTheme.colorScheme.primary)
            else if (h.preview.isNotBlank() && h.preview != h.title) Text(h.preview, maxLines = 1, overflow = TextOverflow.Ellipsis)
        },
    )
