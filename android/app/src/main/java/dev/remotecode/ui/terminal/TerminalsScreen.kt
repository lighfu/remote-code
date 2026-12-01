package dev.remotecode.ui.terminal

import dev.remotecode.R

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.Terminal
import dev.remotecode.ui.common.ConfirmationDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.TerminalInfo
import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.ui.common.runUiRequest
import dev.remotecode.ui.common.launchSnackbarRequest
import dev.remotecode.ui.common.rememberHaptics
import dev.remotecode.ui.common.pollWhileActive
import kotlinx.coroutines.launch



private fun ago(ms: Long): String {
    if (ms <= 0) return ""
    val s = (System.currentTimeMillis() - ms) / 1000
    return when {
        s < 60 -> appString(R.string.screen_terminals_001)
        s < 3600 -> appString(R.string.screen_terminals_002, s / 60)
        s < 86400 -> appString(R.string.screen_terminals_003, s / 3600)
        else -> appString(R.string.screen_terminals_004, s / 86400)
    }
}

/** cwd が空ならホームに新規作成する。 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun TerminalsScreen(cwd: String, onBack: () -> Unit, onOpen: (String) -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val api = repo.api
    val identity by repo.activeServerIdentity.collectAsState()
    val target = repo.serverAt(identity)
    val scope = rememberCoroutineScope()
    val haptics = rememberHaptics()
    val snackbar = remember { SnackbarHostState() }
    var list by remember(identity) { mutableStateOf<List<TerminalInfo>?>(null) }
    var error by remember(identity) { mutableStateOf<String?>(null) }
    var closing by remember(identity) { mutableStateOf<TerminalInfo?>(null) }
    var stopping by remember(identity) { mutableStateOf(emptySet<String>()) }
    var creating by remember { mutableStateOf(false) }
    var tick by remember { mutableIntStateOf(0) }

    LaunchedEffect(identity, tick) {
        if (target == null) return@LaunchedEffect
        pollWhileActive({ 3_000 }) {
            runUiRequest(onError = { error = it.message }) {
                val rows = api.terminals()
                stopping = stopping.intersect(rows.map { it.id }.toSet())
                list = rows
                error = null
            }
        }
    }

    fun create() {
        if (creating) return
        creating = true
        scope.launchSnackbarRequest(
            snackbar, R.string.screen_terminals_005, onReject = haptics::reject,
            onHandled = { creating = false }, onSuccess = {
                haptics.confirm()
                onOpen(it.id)
            },
        ) { api.terminalCreate(cwd.ifBlank { "~" }) }
    }

    BackScaffold(
        onBack, R.string.screen_terminals_007, snackbar = snackbar,
        title = { TerminalTitle(stringResource(R.string.screen_terminals_006), cwd.takeIf(String::isNotBlank)) },
        floatingActionButton = {
            ExtendedFloatingActionButton(onClick = ::create, icon = { Icon(Icons.Rounded.Add, null) }, text = { Text(if (creating) appString(R.string.screen_terminals_008) else appString(R.string.screen_terminals_009)) })
        },
    ) { pad ->
        LazyColumn(
            Modifier.padding(pad).fillMaxSize(),
            contentPadding = PaddingValues(start = 16.dp, end = 16.dp, top = 4.dp, bottom = 96.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            error?.let { e -> item { Text(e, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium) } }
            val l = list
            if (l != null && l.isEmpty()) {
                item {
                    Column(Modifier.fillMaxWidth().padding(top = 48.dp), horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp)) {
                        Icon(Icons.Rounded.Terminal, null, Modifier.size(48.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                        Text(stringResource(R.string.screen_terminals_012), color = MaterialTheme.colorScheme.onSurfaceVariant)
                        Button(onClick = ::create) { Text(stringResource(R.string.screen_terminals_013)) }
                    }
                }
            }
            val (external, own) = l.orEmpty().partition { it.isExternal }
            for ((title, terminals) in listOf(R.string.screen_terminals_014 to external, R.string.screen_terminals_015 to own)) {
                if (terminals.isEmpty()) continue
                item {
                    Text(appString(title), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.padding(start = 4.dp, top = 8.dp))
                }
                items(terminals, key = { it.id }) { terminal ->
                    val closeEnabled = terminal.id !in stopping && (!terminal.isExternal || !terminal.self)
                    TermCard(terminal, onOpen = { haptics.tick(); onOpen(terminal.id) }, closeEnabled = closeEnabled,
                        onClose = { closing = terminal })
                }
            }
        }
    }

    closing?.let { t ->
        ConfirmationDialog(
            stringResource(R.string.screen_terminals_016, t.title),
            stringResource(R.string.screen_terminals_020), stringResource(R.string.screen_terminals_021),
            onDismiss = { closing = null }, titleContent = { Text(it, maxLines = 3, overflow = TextOverflow.Ellipsis) },
            onConfirm = confirm@{
                closing = null
                if (target == null || t.id in stopping) return@confirm
                stopping = stopping + t.id
                scope.launch {
                    runUiRequest<Unit>(onError = {
                        stopping -= t.id
                        snackbar.showSnackbar(it.message ?: appString(R.string.screen_terminals_019))
                    }) {
                        if (t.isExternal) api.terminalKill(t.id, expectedServer = target)
                        else api.terminalRemove(t.id, expectedServer = target)
                        tick++
                    }
                }
            },
        ) { Text(if (t.isExternal) appString(R.string.screen_terminal_031) else if (t.alive) appString(R.string.screen_terminals_017) else appString(R.string.screen_terminals_018)) }
    }
}

@Composable
private fun TermCard(t: TerminalInfo, onOpen: () -> Unit, closeEnabled: Boolean, onClose: () -> Unit) {
    val external = t.isExternal
    val title = t.running.ifBlank { t.title }
    var expanded by rememberSaveable(t.id) { mutableStateOf(false) }
    var truncated by remember(title) { mutableStateOf(false) }
    Card(
        onClick = onOpen,
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(Modifier.padding(start = 16.dp, top = 12.dp, bottom = 12.dp, end = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            if (external) {
                dev.remotecode.ui.common.BrandIcon(t.source.lowercase(), 28.dp)
                Spacer(Modifier.width(12.dp))
            }
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    if (!external) Box(Modifier.size(8.dp).background(if (t.alive) Color(0xFF3FB950) else MaterialTheme.colorScheme.outline, CircleShape))
                    Text(title, style = MaterialTheme.typography.titleSmall, maxLines = if (expanded) Int.MAX_VALUE else 3,
                        overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f, fill = false),
                        onTextLayout = { if (!expanded) truncated = it.hasVisualOverflow })
                    val time = if (!t.alive) appString(R.string.screen_terminals_022, t.exitCode ?: "?") else ago(t.lastOutputAt)
                    if (time.isNotEmpty()) Text(time, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                if (expanded || truncated) {
                    TextButton(onClick = { expanded = !expanded }) {
                        Text(stringResource(if (expanded) R.string.cross_session_collapse else R.string.cross_session_expand))
                    }
                }
                val sub = if (external) "${t.source} · ${t.shell.removeSuffix(".exe")}" else t.cwd
                Text(sub, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.StartEllipsis)
                if (t.self) Text(stringResource(R.string.screen_terminals_023), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.tertiary)
                if (t.lastLine.isNotBlank()) {
                    Text(t.lastLine, fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall)
                }
            }
            IconButton(onClick = onClose, enabled = closeEnabled) { Icon(Icons.Rounded.Close, stringResource(R.string.screen_terminal_030)) }
        }
    }
}
