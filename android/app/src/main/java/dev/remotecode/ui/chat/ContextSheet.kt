package dev.remotecode.ui.chat

import androidx.annotation.StringRes
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material3.IconButton
import androidx.compose.material3.LoadingIndicator
import dev.remotecode.ui.common.AppModalBottomSheet
import dev.remotecode.ui.common.runUiRequest
import dev.remotecode.ui.common.UiSubmission
import dev.remotecode.R
import dev.remotecode.i18n.appString
import dev.remotecode.i18n.localizedServerMessage
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Compress
import androidx.compose.runtime.collectAsState
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ContextCategory
import dev.remotecode.data.MemoryFileTokens
import dev.remotecode.data.NamedTokens
import dev.remotecode.ui.common.ConfirmationDialog
import dev.remotecode.data.SessionDetailField
import kotlinx.coroutines.launch

fun tokensText(n: Long): String = when {
    n >= 1_000_000 -> "%.2fM".format(n / 1_000_000.0)
    n >= 1_000 -> "%.1fk".format(n / 1_000.0)
    else -> n.toString()
}

private fun categoryLabel(c: ContextCategory): String = when (c.id) {
    "system_prompt" -> appString(R.string.chat_context_sheet_041)
    "system_tools" -> appString(R.string.chat_context_sheet_040)
    "system_tools_deferred" -> appString(R.string.chat_context_sheet_039)
    "mcp_tools" -> appString(R.string.chat_context_sheet_038)
    "mcp_tools_deferred" -> appString(R.string.chat_context_sheet_037)
    "mcp_instructions" -> appString(R.string.chat_context_sheet_036)
    "custom_agents" -> appString(R.string.chat_context_sheet_001)
    "memory_files" -> appString(R.string.chat_context_sheet_035)
    "skills" -> appString(R.string.chat_chat_screen_003)
    "messages" -> appString(R.string.chat_context_sheet_034)
    "autocompact_buffer" -> appString(R.string.chat_context_sheet_033)
    "compact_buffer" -> appString(R.string.chat_context_sheet_032)
    "free_space" -> appString(R.string.chat_context_sheet_031)
    else -> localizedServerMessage(c.name)
}

private val Palette = listOf(
    Color(0xFF5B8DEF), Color(0xFFF0883E), Color(0xFF2EB67D), Color(0xFFB37FEB), Color(0xFFE5B83B),
    Color(0xFF3FB8C9), Color(0xFFE5677B), Color(0xFF8BC34A), Color(0xFF9E8CFF), Color(0xFFFF9E80),
)

@Composable
fun ContextSheet(sessionId: String, onDismiss: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val state = rememberLiveSessionDetail(sessionId, SessionDetailField.Context, 30_000, cached = { target ->
        if (repo.session(sessionId)?.provider == "codex") null
        else repo.api.contextDetail(sessionId, cached = true, expectedServer = target)
    }) { target -> repo.api.contextDetail(sessionId, expectedServer = target) }

    @OptIn(androidx.compose.foundation.layout.ExperimentalLayoutApi::class)
    @Composable
    fun ContextControls() {
        val sessions by repo.sessions.collectAsState()
        val session = sessions.firstOrNull { it.id == sessionId } ?: return
        val scope = rememberCoroutineScope()
        val haptics = dev.remotecode.ui.common.rememberHaptics()
        val changeWindow = remember { UiSubmission(scope) }
        var message by remember { mutableStateOf<String?>(null) }
        var confirmCompact by remember { mutableStateOf(false) }
        var instructions by remember { mutableStateOf("") }

        Column(verticalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.padding(bottom = 16.dp)) {
            if (session.provider == "claude") {
                Text(stringResource(R.string.chat_context_sheet_025), style = MaterialTheme.typography.titleSmall)
                androidx.compose.foundation.layout.FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    WINDOWS.forEach { w ->
                        androidx.compose.material3.FilterChip(
                            selected = session.compactWindow == w,
                            enabled = !changeWindow.running,
                            onClick = {
                                if (session.compactWindow == w) return@FilterChip
                                haptics.tick()
                                changeWindow.launch(
                                    onStart = { message = null }, catchCancellation = true,
                                    onError = { message = it.message ?: appString(R.string.chat_context_sheet_022) },
                                ) {
                                    repo.api.setCompactWindow(sessionId, w)
                                    message = if (session.watching == true) appString(R.string.chat_context_sheet_024) else appString(R.string.chat_context_sheet_023)
                                    state.refresh()
                                }
                            },
                            label = { Text(windowLabel(w)) },
                        )
                    }
                }
            }
            message?.let { DetailCaption(localizedServerMessage(it)) }
            androidx.compose.material3.FilledTonalButton(
                onClick = { haptics.tick(); confirmCompact = true },
                enabled = !changeWindow.running,
                shapes = androidx.compose.material3.ButtonDefaults.shapes(),
                modifier = Modifier.fillMaxWidth(),
            ) {
                Icon(Icons.Rounded.Compress, null, Modifier.size(18.dp))
                Spacer(Modifier.width(8.dp))
                Text(stringResource(R.string.chat_context_sheet_021))
            }
        }

        if (confirmCompact) {
            ConfirmationDialog(
                stringResource(R.string.chat_context_sheet_020),
                stringResource(R.string.chat_context_sheet_016),
                stringResource(R.string.chat_cancel_short),
                onDismiss = { confirmCompact = false },
                onConfirm = {
                    confirmCompact = false
                    haptics.confirm()
                    scope.launch {
                        runUiRequest(R.string.chat_context_sheet_017, { message = it }, catchCancellation = true) {
                            repo.api.compact(sessionId, instructions.trim())
                            instructions = ""
                            onDismiss()
                        }
                    }
                },
            ) {
                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    Text(stringResource(R.string.chat_context_sheet_019))
                    androidx.compose.material3.OutlinedTextField(
                        value = instructions,
                        onValueChange = { instructions = it },
                        label = { Text(stringResource(R.string.chat_context_sheet_018)) },
                        maxLines = 4,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            }
        }
    }

    LiveDetailSheet(state, R.string.chat_context, onDismiss, R.string.chat_context_sheet_029) { d ->
        val (inWindow, deferred) = d.categories.filter { it.tokens > 0 }.partition { it.kind != "deferred" }
        val colors = inWindow.mapIndexed { i, c ->
            c to when (c.kind) {
                "free" -> MaterialTheme.colorScheme.surfaceContainerHighest
                "buffer" -> MaterialTheme.colorScheme.outlineVariant
                else -> Palette[i % Palette.size]
            }
        }
        val window = d.maxTokens.takeIf { it > 0 }
        LazyColumn(Modifier.fillMaxWidth(), contentPadding = androidx.compose.foundation.layout.PaddingValues(start = 24.dp, end = 24.dp, bottom = 32.dp)) {
            item {
                if (window != null) {
                    Row(verticalAlignment = Alignment.Bottom) {
                        Text("${d.percentage.toInt()}%", style = MaterialTheme.typography.displaySmall, fontWeight = FontWeight.SemiBold)
                        Spacer(Modifier.width(10.dp))
                        Text(
                            stringResource(R.string.chat_context_sheet_015, tokensText(d.totalTokens), tokensText(window)),
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            modifier = Modifier.padding(bottom = 6.dp),
                        )
                    }
                } else {
                    Text(
                        stringResource(R.string.chat_context_used_tokens, tokensText(d.totalTokens)),
                        style = MaterialTheme.typography.headlineSmall,
                        fontWeight = FontWeight.SemiBold,
                    )
                }
                Text(
                    d.model + if (d.isAutoCompactEnabled && d.autoCompactThreshold != null) stringResource(R.string.chat_context_sheet_014, tokensText(d.autoCompactThreshold)) else "",
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                if (window != null) {
                    Spacer(Modifier.height(12.dp))
                    TokenBar(colors.map { (category, color) -> category.tokens to color }, window,
                        Modifier.fillMaxWidth().height(14.dp).clip(RoundedCornerShape(7.dp)))
                }
                Spacer(Modifier.height(16.dp))
                ContextControls()
            }
            items(colors.size) { i ->
                val (c, color) = colors[i]
                TokenRow(categoryLabel(c), c.tokens, window, color)
            }
            if (deferred.isNotEmpty()) {
                item {
                    Text(
                        appString(R.string.chat_context_sheet_012),
                        style = MaterialTheme.typography.labelLarge,
                        color = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.padding(top = 16.dp, bottom = 4.dp),
                    )
                }
                items(deferred.size) { i -> TokenRow(categoryLabel(deferred[i]), deferred[i].tokens) }
            }
            d.messages?.let { m ->
                item {
                    Expandable(appString(R.string.chat_context_sheet_011), tokensText(m.toolCalls + m.toolResults + m.attachments + m.assistant + m.user)) {
                        TokenRow(appString(R.string.chat_context_sheet_010), m.user, window)
                        TokenRow(appString(R.string.chat_context_sheet_009), m.assistant, window)
                        TokenRow(appString(R.string.chat_context_sheet_008), m.toolCalls, window)
                        TokenRow(appString(R.string.chat_context_sheet_007), m.toolResults, window)
                        TokenRow(appString(R.string.chat_context_sheet_006), m.attachments, window)
                        if (m.byTool.isNotEmpty()) {
                            Text(stringResource(R.string.chat_context_sheet_005), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.primary, modifier = Modifier.padding(top = 8.dp))
                            m.byTool.forEach { TokenRow(it.name, it.tokens, window) }
                        }
                    }
                }
            }
            listSection(appString(R.string.chat_context_sheet_004), d.mcpServers, NamedTokens::tokens) {
                appString(R.string.chat_context_sheet_003, it.name, it.tools)
            }
            listSection(appString(R.string.chat_context_sheet_002), d.memoryFiles, MemoryFileTokens::tokens, window) {
                "${it.path.substringAfterLast('\\').substringAfterLast('/')}（${it.type}）"
            }
            listSection(appString(R.string.chat_chat_screen_003), d.skills, NamedTokens::tokens, label = NamedTokens::name)
            listSection(appString(R.string.chat_context_sheet_001), d.agents, NamedTokens::tokens, label = NamedTokens::name)
        }
    }
}

/** null はモデル既定の長さ。 */
private val WINDOWS: List<Long?> = listOf(null, 200_000L, 400_000L, 600_000L, 800_000L, 1_000_000L)

private fun windowLabel(w: Long?): String = when (w) {
    null -> appString(R.string.chat_context_sheet_028)
    1_000_000L -> appString(R.string.chat_context_sheet_027)
    else -> appString(R.string.chat_context_sheet_026, w / 10_000)
}

private fun <T> androidx.compose.foundation.lazy.LazyListScope.listSection(
    title: String, list: List<T>, tokens: (T) -> Long, window: Long? = null, label: (T) -> String,
) {
    if (list.isEmpty()) return
    item {
        Expandable(title, tokensText(list.sumOf(tokens))) {
            list.forEach { TokenRow(label(it), tokens(it), window) }
        }
    }
}

@Composable
private fun Expandable(title: String, total: String, content: @Composable () -> Unit) {
    var open by remember { mutableStateOf(false) }
    Column(Modifier.padding(top = 12.dp)) {
        Row(
            Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp)).clickable { open = !open }.padding(vertical = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(title, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, modifier = Modifier.weight(1f))
            Text(total, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            Icon(if (open) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore, null, Modifier.padding(start = 4.dp))
        }
        if (open) content()
    }
}

@Composable
private fun TokenRow(label: String, tokens: Long, window: Long? = null, color: Color? = null) {
    Row(Modifier.fillMaxWidth().padding(vertical = 5.dp), verticalAlignment = Alignment.CenterVertically) {
        if (color != null) {
            Box(Modifier.size(10.dp).clip(CircleShape).background(color))
            Spacer(Modifier.width(10.dp))
        }
        Text(label, style = MaterialTheme.typography.bodyMedium, maxLines = 2, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f))
        Text(tokensText(tokens), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
        if (window != null) {
            Text(
                "%.1f%%".format(tokens * 100.0 / window),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.width(52.dp).padding(start = 8.dp),
            )
        }
    }
}

@Composable
internal fun DetailCaption(text: String, modifier: Modifier = Modifier) =
    Text(text, modifier = modifier, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)

@Composable
internal fun DetailRefreshButton(onClick: () -> Unit, enabled: Boolean = true) = IconButton(onClick = onClick, enabled = enabled) {
    Icon(Icons.Rounded.Refresh, stringResource(R.string.chat_refresh))
}

@Composable
internal fun <T> LiveDetailSheet(
    state: LiveSessionDetail<T>,
    @StringRes title: Int,
    onDismiss: () -> Unit,
    @StringRes refreshingLabel: Int? = null,
    content: @Composable (T) -> Unit,
) {
    val detail = state.detail
    val error = state.reader.error
    val loading = state.reader.loading
    AppModalBottomSheet(onDismiss) {
        Row(Modifier.padding(start = 24.dp, end = 12.dp), verticalAlignment = Alignment.CenterVertically) {
            Text(stringResource(title), style = MaterialTheme.typography.titleLarge, modifier = Modifier.weight(1f))
            DetailRefreshButton(state::refresh, enabled = refreshingLabel == null || !loading)
        }
        if (detail != null) {
            if (loading && refreshingLabel != null) Text(
                stringResource(refreshingLabel),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(start = 24.dp, bottom = 4.dp),
            )
            content(detail)
        } else if (if (refreshingLabel == null) error == null else loading) {
            Box(Modifier.fillMaxWidth().padding(48.dp), contentAlignment = Alignment.Center) { LoadingIndicator() }
        } else if (error != null) {
            Text(localizedServerMessage(error), color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(24.dp))
        }
    }
}
