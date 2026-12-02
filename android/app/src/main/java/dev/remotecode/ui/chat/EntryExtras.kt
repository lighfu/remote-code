package dev.remotecode.ui.chat

import dev.remotecode.ui.common.AppModalBottomSheet
import dev.remotecode.R
import dev.remotecode.i18n.appString
import dev.remotecode.i18n.localizedServerMessage
import androidx.compose.ui.res.stringResource

import androidx.compose.animation.animateContentSize
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.Chat
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Lightbulb
import androidx.compose.material.icons.rounded.SmartToy
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialShapes
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.toShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.dp
import dev.remotecode.data.AgentWorkflowState
import dev.remotecode.data.Entry
import dev.remotecode.data.ToolWrapPreferences
import dev.remotecode.data.agentSections
import dev.remotecode.data.agentState
import dev.remotecode.ui.common.EntryMedia
import dev.remotecode.ui.theme.Extra
import dev.remotecode.ui.theme.ChatFont
import dev.remotecode.ui.theme.Mono

val EDIT_TOOLS = setOf("Edit", "MultiEdit", "Write", "NotebookEdit", "fileChange")
internal val COMMAND_TOOLS = setOf("Bash", "PowerShell", "command")

internal data class ToolCardInput(val heading: String?, val description: String?, val detail: String?)

internal fun toolCardInput(entry: Entry, showDetail: Boolean): ToolCardInput {
    val title = entry.title?.takeIf { it.isNotBlank() } ?: entry.tool
    val detail = if (showDetail && entry.tool !in EDIT_TOOLS) {
        entry.detail?.takeIf { it.isNotBlank() } ?: entry.title?.takeIf { entry.tool in COMMAND_TOOLS && it.isNotBlank() }
    } else null
    val heading = if (title != null && detail != null && title.previewsInput(detail)) {
        entry.tool?.takeUnless { it == detail }
    } else title
    val description = entry.text?.takeUnless { it.isBlank() || it == title || it == heading || it == detail }
    return ToolCardInput(heading, description, detail)
}

private fun String.previewsInput(input: String): Boolean {
    if (this == input) return true
    val prefix = when {
        endsWith('…') -> dropLast(1)
        endsWith("...") -> dropLast(3)
        else -> return false
    }
    return prefix.isNotBlank() && input.startsWith(prefix)
}

private fun editStats(entry: Entry): Pair<Int, Int> {
    val diff = entry.detail?.takeUnless { entry.tool == "fileChange" && isLegacyFileSnapshot(entry.title, entry.files, it) }
    if (diff.isNullOrEmpty()) return 0 to 0
    var added = 0
    var removed = 0
    visitDiff(diff) { row, _ ->
        if (row.kind == '+') added++ else if (row.kind == '-') removed++
    }
    return added to removed
}

/** 最後の太字見出し、なければ最終段落の先頭文を使う。 */
fun thinkingHeadline(text: String): String {
    val bold = Regex("""\*\*(.+?)\*\*""").findAll(text).lastOrNull()?.groupValues?.get(1)
    if (!bold.isNullOrBlank()) return bold.trim()
    val para = text.trim().split(Regex("""\n\s*\n""")).lastOrNull { it.isNotBlank() }?.trim().orEmpty()
    val sentence = para.split(Regex("""(?<=[。．.!?！？])\s*""")).firstOrNull { it.isNotBlank() }.orEmpty()
    return sentence.replace(Regex("""\s+"""), " ").take(90)
}

@Composable
fun ThinkingView(e: Entry, mode: String) {
    val text = e.text.orEmpty().trim()
    var expanded by rememberSaveable(e.id) { mutableStateOf<Boolean?>(null) }
    val bodyStyle = MaterialTheme.typography.bodyMedium.copy(fontFamily = ChatFont, fontStyle = FontStyle.Italic)
    val horizontalPadding = 6.dp
    val bodyIndent = 22.dp
    BoxWithConstraints(Modifier.fillMaxWidth()) {
        val summaryByDefault = mode == "summary" || run {
            if (e.streaming || text.isEmpty() || '\n' in text || '\r' in text || !constraints.hasBoundedWidth) return@run false
            val bodyWidth = with(LocalDensity.current) {
                constraints.maxWidth - 2 * horizontalPadding.roundToPx() - bodyIndent.roundToPx()
            }
            val measurer = rememberTextMeasurer()
            bodyWidth > 0 && !measurer.measure(
                text, style = bodyStyle, maxLines = 1, constraints = Constraints(maxWidth = bodyWidth),
            ).hasVisualOverflow
        }
        val open = expanded ?: !summaryByDefault
        val summary = summaryByDefault && !open
        Column(
            Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(14.dp))
                .clickable { expanded = !open }
                .animateContentSize()
                .padding(horizontal = horizontalPadding, vertical = 4.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(Icons.Rounded.Lightbulb, null, Modifier.size(16.dp), tint = MaterialTheme.colorScheme.tertiary)
                Spacer(Modifier.size(6.dp))
                val label = if (e.streaming) stringResource(R.string.chat_thinking) else stringResource(R.string.chat_thoughts)
                val headline = if (summary) thinkingHeadline(text).ifBlank { label } else label
                Text(
                    headline + if (summary && e.streaming) " …" else "",
                    style = if (summary) MaterialTheme.typography.labelLarge.copy(fontFamily = ChatFont) else MaterialTheme.typography.labelLarge,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = if (summary) 1 else Int.MAX_VALUE,
                    overflow = if (summary) TextOverflow.Ellipsis else TextOverflow.Clip,
                    modifier = Modifier.weight(1f),
                )
                Icon(if (open) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            if (!summary && text.isNotEmpty()) {
                ChatSelectionContainer {
                    Text(
                        text,
                        style = bodyStyle,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = if (open) Int.MAX_VALUE else 2,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.padding(start = bodyIndent, top = 4.dp),
                    )
                }
            }
        }
    }
}

internal fun fileParts(path: String): Pair<String, String> {
    val norm = path.replace('\\', '/')
    return norm.substringAfterLast('/') to norm.substringBeforeLast('/', "")
}

@Composable
internal fun ToolCard(e: Entry, wrap: ToolWrapPreferences, detailed: Boolean) {
    var open by rememberSaveable(e.id, detailed) { mutableStateOf(false) }
    val isEdit = e.tool in EDIT_TOOLS
    val isCommand = e.tool in COMMAND_TOOLS
    val isTodo = detailed && e.tool == "TodoWrite"
    val input = remember(e, open, isTodo) { toolCardInput(e, showDetail = open || isTodo) }
    val files = rememberToolFiles(e)
    val multipleEdits = isEdit && files.size > 1
    val editPath = files.singleOrNull().takeIf { detailed && isEdit }
    val heading = when {
        multipleEdits -> stringResource(R.string.chat_chat_screen_050, editFileCount(e, files))
        detailed && e.tool == "fileChange" -> changedFileSummaryCount(e.title)?.let {
            stringResource(R.string.chat_chat_screen_050, it)
        } ?: localizedServerMessage(e.title.orEmpty())
        else -> input.heading
    }
    val preview = multipleEdits || isEdit && e.hasToolDetail
    val previewLines = if (open) Int.MAX_VALUE else 12
    val detail = input.detail
    val inlinePreview = detailed && (preview || isCommand)
    val showDetails: @Composable () -> Unit = {
        if (preview) EditPreview(e, maxLines = previewLines, wrapLines = wrap.input, files = files)
        else if (detail != null) CodeBlock(detail, language = if (isCommand) commandCodeLanguage(e.tool, detail) else null, wrapLines = wrap.input)
        val output = e.output?.takeIf { it.isNotBlank() && (if (inlinePreview) isCommand else open) }
        if (output != null) {
            if (!detailed) Text(stringResource(R.string.chat_entry_views_028), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            CodeBlock(output, maxLines = if (inlinePreview && !open) 6 else Int.MAX_VALUE, tail = inlinePreview, wrapLines = wrap.output)
        }
        val missingDetail = if (detailed) e.detail.isNullOrBlank() else detail == null && !e.hasToolDetail
        if (!inlinePreview && open && missingDetail && output == null) EmptyToolDetails()
    }
    val headerPadding = Modifier.padding(horizontal = 14.dp, vertical = 10.dp)
    val compactBodyPadding = Modifier.padding(start = 14.dp, end = 14.dp, bottom = 12.dp)
    val x = Extra.colors
    Card(
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        shape = RoundedCornerShape(18.dp),
        modifier = Modifier.fillMaxWidth().then(toolFileGesture(files) { open = !open }).animateContentSize(),
    ) {
        Column(
            modifier = if (detailed) headerPadding else Modifier,
            verticalArrangement = if (detailed) Arrangement.spacedBy(8.dp) else Arrangement.Top,
        ) {
            Row(if (detailed) Modifier else headerPadding, verticalAlignment = Alignment.CenterVertically) {
                Icon(toolIcon(e.tool), null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
                Spacer(Modifier.size(10.dp))
                Column(Modifier.weight(1f)) {
                    if (editPath != null) {
                        val (name, dir) = fileParts(editPath)
                        Text(name, style = MaterialTheme.typography.bodyMedium, fontWeight = FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        if (dir.isNotBlank()) Text(dir, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.StartEllipsis)
                    } else {
                        if (heading != null) {
                            val language = if (isCommand) commandCodeLanguage(e.tool, heading) else codeLanguage("plain.txt")
                            val lines = when {
                                open -> if (detailed) 8 else 6
                                detailed && isCommand -> 3
                                else -> 1
                            }
                            ToolInputHeading(highlightedCode(heading, language), lines, wrap.input)
                        }
                        if (multipleEdits && !e.title.isNullOrBlank() && !isFileChangeSummary(e.title)) {
                            Text(e.title, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        }
                        if (input.description != null) {
                            Text(input.description, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                    }
                }
                if (detailed && isEdit) {
                    val (add, del) = remember(e.detail, e.tool, e.title, e.files) { editStats(e) }
                    if (add + del > 0) {
                        Text("+$add", style = MaterialTheme.typography.labelMedium, color = x.diffAdd, fontFamily = Mono)
                        Spacer(Modifier.size(4.dp))
                        Text("−$del", style = MaterialTheme.typography.labelMedium, color = x.diffRemove, fontFamily = Mono)
                        Spacer(Modifier.size(8.dp))
                    }
                } else if (!detailed) Spacer(Modifier.size(8.dp))
                StatusIcon(e.status)
            }
            if (!detailed) EntryMedia(e.media, e.videos, compactBodyPadding)
            when {
                inlinePreview -> showDetails()
                isTodo && detail != null -> Text(detail, style = MaterialTheme.typography.bodyMedium)
                open || multipleEdits -> Column(if (detailed) Modifier else compactBodyPadding, verticalArrangement = Arrangement.spacedBy(8.dp)) { showDetails() }
            }
            if (detailed) EntryMedia(e.media, e.videos)
        }
    }
}

private val agentWaitingStatuses = setOf("waiting", "awaiting_input", "awaiting_approval")
private val workflowWaitingStatuses = setOf("pending", "queued", "paused")

internal fun agentStateLabel(entry: Entry, state: AgentWorkflowState, workflow: Boolean = false): Int = when (state) {
    AgentWorkflowState.ACTIVE ->
        if (entry.status in agentWaitingStatuses || workflow && entry.status in workflowWaitingStatuses) R.string.chat_waiting
        else R.string.chat_working
    AgentWorkflowState.FAILED -> R.string.chat_failed
    AgentWorkflowState.CANCELLED -> R.string.chat_entry_extras_012
    AgentWorkflowState.COMPLETED -> R.string.chat_completed
    AgentWorkflowState.UNKNOWN -> R.string.chat_workflow_status_unknown
}

internal data class OpenAgentAction(val openingId: String?, val connected: Boolean, val open: (Entry) -> Unit)

internal val LocalOpenAgent = staticCompositionLocalOf<OpenAgentAction?> { null }

@Composable
internal fun AgentChatButton(entry: Entry, action: OpenAgentAction) {
    val title = entry.title?.takeIf { it.isNotBlank() } ?: stringResource(R.string.chat_subagent)
    val label = stringResource(R.string.chat_workflow_open_conversation, title)
    IconButton(onClick = { action.open(entry) }, enabled = action.connected && action.openingId == null) {
        if (action.openingId == entry.id) {
            LoadingIndicator(Modifier.size(22.dp))
        } else {
            Icon(Icons.AutoMirrored.Rounded.Chat, label)
        }
    }
}

@Composable
internal fun ChatEntryRenderer.AgentCard(e: Entry) {
    val nested = children[e.id].orEmpty()
    var open by rememberSaveable(e.id) { mutableStateOf(false) }
    var shownChildren by rememberSaveable(e.id) { mutableIntStateOf(40) }
    val state = e.agentState
    val running = state == AgentWorkflowState.ACTIVE
    val tools = nested.filter { it.kind == "tool" }
    Card(
        onClick = { open = !open },
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.secondaryContainer.copy(alpha = 0.55f)),
        shape = RoundedCornerShape(22.dp),
        modifier = Modifier.fillMaxWidth().animateContentSize(),
    ) {
        Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Box(
                    Modifier.size(36.dp).clip(MaterialShapes.Pentagon.toShape()).background(MaterialTheme.colorScheme.secondary),
                    contentAlignment = Alignment.Center,
                ) { Icon(Icons.Rounded.SmartToy, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.onSecondary) }
                Spacer(Modifier.size(12.dp))
                Column(Modifier.weight(1f)) {
                    Text(stringResource(R.string.chat_entry_extras_011, appString(agentStateLabel(e, state))), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSecondaryContainer)
                    Text(e.title ?: stringResource(R.string.chat_subagent), style = MaterialTheme.typography.titleSmall, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    e.text?.takeIf { it.isNotBlank() }?.let {
                        Text(it, style = MaterialTheme.typography.labelSmall, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    }
                }
                when (state) {
                    AgentWorkflowState.ACTIVE -> StatusIcon("running")
                    AgentWorkflowState.FAILED -> StatusIcon("error")
                    AgentWorkflowState.CANCELLED -> StatusIcon("declined")
                    AgentWorkflowState.COMPLETED -> StatusIcon("done")
                    AgentWorkflowState.UNKNOWN -> Unit
                }
                LocalOpenAgent.current?.let { AgentChatButton(e, it) }
            }
            e.progress?.takeIf { it.isNotBlank() }?.let {
                Text(it, style = MaterialTheme.typography.bodySmall.copy(fontFamily = ChatFont, fontStyle = FontStyle.Italic), color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = if (open) 12 else 2, overflow = TextOverflow.Ellipsis)
            }
            if (!open && tools.isNotEmpty()) {
                Text(
                    stringResource(R.string.chat_entry_extras_010, tools.size) + tools.takeLast(3).joinToString(" › ") { (it.tool ?: "") + " " + (it.title ?: "").take(30) },
                    style = MaterialTheme.typography.labelSmall.copy(fontFamily = Mono),
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (open) {
                LabeledToolCode(R.string.chat_entry_extras_009, e.detail, maxHeight = 200, wrapLines = display.toolWrap.input)
                if (nested.isEmpty()) {
                    Text(if (running) stringResource(R.string.chat_entry_extras_008) else stringResource(R.string.chat_entry_extras_007), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Column(Modifier.padding(start = 4.dp)) {
                    if (nested.size > shownChildren) {
                        TextButton(onClick = { shownChildren += 40 }) {
                            Text(stringResource(R.string.chat_entry_extras_006, nested.size - shownChildren))
                        }
                    }
                    nested.takeLast(shownChildren).forEach { c ->
                        key(c.id) { EntryView(c) }
                    }
                }
                LabeledToolCode(R.string.chat_entry_extras_005, e.output, maxHeight = 260, wrapLines = display.toolWrap.output)
            }
        }
    }
}

@Composable
internal fun EmptyToolDetails() {
    Text(stringResource(R.string.chat_entry_extras_013), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
internal fun LabeledToolCode(label: Int, text: String?, maxHeight: Int, wrapLines: Boolean) {
    if (text.isNullOrBlank()) return
    Text(stringResource(label), style = MaterialTheme.typography.labelMedium)
    CodeBlock(text, maxHeight = maxHeight, wrapLines = wrapLines)
}

@Composable
internal fun ChatEntrySheet(onDismiss: () -> Unit, content: @Composable ColumnScope.() -> Unit) {
    val chatLinks = LocalUriHandler.current
    AppModalBottomSheet(onDismiss) {
        // The sheet has its own Android window. Resolve file paths with the chat's handler.
        CompositionLocalProvider(LocalUriHandler provides chatLinks) { content() }
    }
}

@Composable
private fun EntrySheetList(emptyLabel: Int?, content: LazyListScope.() -> Unit) {
    if (emptyLabel != null) Text(stringResource(emptyLabel), Modifier.padding(20.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
    LazyColumn(Modifier.heightIn(max = 640.dp), content = content)
}

@Composable
internal fun ChatEntryRenderer.AgentsSheet(agents: List<Entry>, onDismiss: () -> Unit) {
    val (activeAgents, completedAgents) = remember(agents) { agentSections(agents) }
    ChatEntrySheet(onDismiss) {
        Text(stringResource(R.string.chat_chat_screen_051, agents.size), style = MaterialTheme.typography.headlineSmall, modifier = Modifier.padding(horizontal = 20.dp, vertical = 4.dp))
        EntrySheetList(R.string.chat_entry_extras_004.takeIf { agents.isEmpty() }) {
            for (active in listOf(true, false)) {
                val group = if (active) activeAgents else completedAgents
                val label = if (active) R.string.chat_entry_extras_003 else R.string.chat_entry_extras_002
                item(key = if (active) "__agents_active" else "__agents_completed") {
                    Text(stringResource(label, group.size), style = MaterialTheme.typography.labelLarge,
                        color = if (active) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(horizontal = 20.dp, vertical = 8.dp).semantics { heading() })
                }
                items(group, key = { it.id }) { entry -> EntryView(entry) }
            }
        }
    }
}

@Composable
internal fun ChatEntryRenderer.ChangedFilesSheet(edits: List<Entry>, onDismiss: () -> Unit) {
    val x = Extra.colors
    ChatEntrySheet(onDismiss) {
        val total = remember(edits) { edits.fold(0 to 0) { acc, e -> editStats(e).let { (a, d) -> acc.first + a to acc.second + d } } }
        Row(Modifier.padding(horizontal = 20.dp, vertical = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            Text(stringResource(R.string.chat_chat_screen_050, remember(edits) { changedFileCount(edits) }), style = MaterialTheme.typography.headlineSmall, modifier = Modifier.weight(1f))
            Text("+${total.first}", color = x.diffAdd, fontFamily = Mono)
            Spacer(Modifier.size(6.dp))
            Text("−${total.second}", color = x.diffRemove, fontFamily = Mono)
        }
        EntrySheetList(R.string.chat_entry_extras_001.takeIf { edits.isEmpty() }) {
            items(edits.asReversed(), key = { it.id }) { e ->
                Box(Modifier.padding(horizontal = 14.dp, vertical = 4.dp)) { ToolCard(e, display.toolWrap, detailed = true) }
            }
        }
        Surface(Modifier.padding(8.dp)) { TextButton(onClick = onDismiss) { Text(stringResource(R.string.chat_close)) } }
    }
}
