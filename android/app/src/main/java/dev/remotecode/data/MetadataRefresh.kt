package dev.remotecode.data

/** 完了前の読み取りと導入後の読み取りを分け、古い応答の後書きを防ぐ。 */
internal class MetadataRefresh {
    private var generation = 0L

    @Synchronized
    fun ticket(fresh: Boolean = false): Long = if (fresh) ++generation else generation

    @Synchronized
    fun <T> publish(ticket: Long, apply: () -> T): T? = if (ticket == generation) apply() else null
}
