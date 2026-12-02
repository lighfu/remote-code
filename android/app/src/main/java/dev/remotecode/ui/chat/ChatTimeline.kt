package dev.remotecode.ui.chat

import dev.remotecode.data.Entry
import dev.remotecode.data.isAgentTool
import dev.remotecode.data.isClaudeTaskNotification

internal data class ChatTimeline(val entries: List<Entry>, val children: Map<String, List<Entry>>)

internal fun withoutCodexRootAgentCard(entries: List<Entry>, rootThread: String?): List<Entry> {
    if (rootThread.isNullOrBlank()) return entries
    val cardId = "agent:$rootThread"
    val index = entries.indexOfFirst { it.id == cardId && it.isAgentTool }
    if (index < 0) return entries
    return entries.toMutableList().apply { removeAt(index) }
}

internal val Entry.hasAttachedMedia: Boolean get() = !media.isNullOrEmpty() || !videos.isNullOrEmpty()

internal fun List<Entry>.activeNextStepId(): String? =
    lastOrNull { it.kind == "user" || it.kind == "tool" && it.tool == "wrap_up" }?.takeUnless { it.kind == "user" }?.id

internal fun Entry.isVisibleInChat(thinking: String): Boolean = when (kind) {
    "thinking" -> thinking != "off" && (streaming || !text.isNullOrBlank())
    "assistant" -> streaming || !text.isNullOrBlank() || hasAttachedMedia
    "user" -> !isClaudeTaskNotification()
    else -> true
}

internal fun chatTimeline(entries: List<Entry>, thinking: String, agents: List<Entry> = entries.filter(Entry::isAgentTool)): ChatTimeline {
    // Agent tools are always visible, including parents referenced by earlier entries.
    val agentIds = agents.mapTo(hashSetOf(), Entry::id)
    val roots = mutableListOf<Entry>()
    val children = mutableMapOf<String, MutableList<Entry>>()
    for (entry in entries) {
        if (!entry.isVisibleInChat(thinking)) continue
        val parent = entry.parent
        if (parent != null && parent != entry.id && parent in agentIds) {
            children.getOrPut(parent) { mutableListOf() }.add(entry)
        } else {
            roots.add(entry)
        }
    }
    return ChatTimeline(roots, children)
}
