package dev.remotecode.ui.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.R
import dev.remotecode.data.Entry
import dev.remotecode.data.Providers
import dev.remotecode.data.SessionInfo
import dev.remotecode.data.agentSections
import dev.remotecode.ui.common.ProviderBadge
import dev.remotecode.ui.common.SegmentedRow
import dev.remotecode.ui.common.shortPath

@Composable
internal fun ChatSessionPane(
    sessions: List<SessionInfo>, current: String, onOpen: (String) -> Unit, modifier: Modifier,
) {
    val groups = remember(sessions, current) {
        sessions.filter { !it.archived && it.id != current }
            .sortedWith(compareByDescending<SessionInfo> { it.isWaiting }.thenByDescending { it.showsRunning }
                .thenByDescending { it.updatedAt })
            .groupBy { it.provider }
    }
    ChatPane(modifier) {
        item(key = "sessions") { PaneHeading(stringResource(R.string.screen_sessions_023)) }
        for (provider in Providers.all) {
            val rows = groups[provider].orEmpty()
            if (rows.isEmpty()) continue
            item(key = "provider:$provider") { PaneHeading(Providers.label(provider)) }
            itemsIndexed(rows, key = { _, row -> "session:${row.id}" }) { index, row ->
                SegmentedRow(
                    row.title, index, rows.size, { onOpen(row.id) },
                    leadingContent = { ProviderBadge(row.provider, row.showsRunning, row.isWaiting, size = 28.dp) },
                    supportingContent = {
                        Text(shortPath(row.cwd), maxLines = 1, overflow = TextOverflow.Ellipsis)
                    },
                )
            }
        }
    }
}

@Composable
internal fun ChatEntryRenderer.ChatActivityPane(agents: List<Entry>, entries: List<Entry>, modifier: Modifier) {
    val (active, completed) = remember(agents) { agentSections(agents) }
    val commands = remember(entries) {
        val (running, recent) = entries.asReversed()
            .filter { it.kind == "tool" && it.tool in COMMAND_TOOLS }
            .partition { it.streaming || it.status == "running" }
        running + recent.take(6)
    }
    ChatPane(modifier) {
        item(key = "agents") { PaneHeading(stringResource(R.string.chat_chat_screen_051, agents.size)) }
        if (active.isNotEmpty()) {
            item(key = "active") { PaneHeading(stringResource(R.string.chat_entry_extras_003, active.size)) }
            items(active, key = { "agent:${it.id}" }) { EntryView(it) }
        }
        item(key = "commands") { PaneHeading(stringResource(R.string.chat_chat_screen_005)) }
        items(commands, key = { "command:${it.id}" }) { EntryView(it) }
        if (completed.isNotEmpty()) {
            item(key = "completed") { PaneHeading(stringResource(R.string.chat_entry_extras_002, completed.size)) }
            items(completed.take(6), key = { "agent:${it.id}" }) { EntryView(it) }
        }
    }
}

@Composable
private fun ChatPane(modifier: Modifier, content: LazyListScope.() -> Unit) {
    LazyColumn(
        modifier.padding(horizontal = 8.dp, vertical = 8.dp)
            .clip(RoundedCornerShape(18.dp)).background(MaterialTheme.colorScheme.surfaceContainerLow),
        contentPadding = PaddingValues(vertical = 8.dp),
        verticalArrangement = Arrangement.spacedBy(3.dp),
        content = content,
    )
}

@Composable
private fun PaneHeading(text: String) {
    Text(
        text, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary,
        modifier = Modifier.padding(horizontal = 12.dp, vertical = 8.dp).semantics { heading() },
    )
}
