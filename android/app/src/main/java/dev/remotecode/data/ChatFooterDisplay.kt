package dev.remotecode.data

import kotlinx.serialization.Serializable

enum class ChatFooterItem(
    val id: String,
    internal val visible: (ChatFooterDisplay) -> Boolean,
    internal val withVisibility: ChatFooterDisplay.(Boolean) -> ChatFooterDisplay,
) {
    CONTEXT("context", ChatFooterDisplay::context, { copy(context = it) }),
    CACHE("cache", ChatFooterDisplay::cache, { copy(cache = it) }),
    USAGE("usage", ChatFooterDisplay::usage, { copy(usage = it) }),
    GIT("git", ChatFooterDisplay::git, { copy(git = it) }),
    STATS("stats", ChatFooterDisplay::stats, { copy(stats = it) }),
}

/** 未設定の項目は表示する。 */
@Serializable
data class ChatFooterDisplay(
    val context: Boolean = true,
    val cache: Boolean = true,
    val usage: Boolean = true,
    val stats: Boolean = true,
    val git: Boolean = true,
    val order: List<String> = ChatFooterItem.entries.map { it.id },
    val inputTokens: Boolean = true,
    val outputTokens: Boolean = true,
    val cachedTokens: Boolean = true,
    val cacheRate: Boolean = true,
    val costUsd: Boolean = true,
    val costLocal: Boolean = true,
) {
    val visibleCount: Int get() = ChatFooterItem.entries.count(::isVisible)

    /** 既知の全項目を重複なく返す。 */
    val orderedItems: List<ChatFooterItem>
        get() {
            val known = ChatFooterItem.entries.associateBy { it.id }
            return (order.mapNotNull { known[it.trim()] } + ChatFooterItem.entries).distinct()
        }

    fun isVisible(item: ChatFooterItem): Boolean = item.visible(this)

    fun withVisibility(item: ChatFooterItem, visible: Boolean): ChatFooterDisplay = item.withVisibility(this, visible)

    /** toIndex は移動後の位置。 */
    fun move(item: ChatFooterItem, toIndex: Int): ChatFooterDisplay {
        val items = orderedItems.toMutableList()
        items.remove(item)
        items.add(toIndex.coerceIn(0, items.size), item)
        return copy(order = items.map { it.id })
    }
}
