package dev.remotecode.data

import dev.remotecode.R
import dev.remotecode.i18n.appString
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/** 変更後の状態を古い読み取りで上書きしない。 */
internal class GitSnapshots(
    scope: CoroutineScope,
    private val failureMessage: () -> String = { appString(R.string.core_git_status_error) },
    private val now: () -> Long = { System.nanoTime() / 1_000_000 },
) {
    private data class Key(val server: ConnectionIdentity, val id: String, val cwd: String, val owner: Any)
    private data class Loaded(val key: Key, val at: Long)
    private class Slot(var owner: Any = Any(), var loaded: Loaded? = null)
    private val requests = SharedRequests<Key>(scope)
    private val _values = MutableStateFlow<Map<String, GitStatus>>(emptyMap())
    val values: StateFlow<Map<String, GitStatus>> = _values.asStateFlow()
    private val slots = mutableMapOf<String, Slot>()

    @Synchronized private fun key(id: String, server: ConnectionIdentity, cwd: String) = Key(server, id, cwd, slots.getOrPut(id, ::Slot).owner)
    @Synchronized private fun current(key: Key) = slots[key.id]?.owner === key.owner
    @Synchronized private fun fresh(key: Key): Boolean {
        val stamp = slots[key.id]?.loaded ?: return false
        val status = _values.value[key.id] ?: return false
        val ttl = if (status.error != null) 30_000 else if (status.isRepo) 8_000 else 60_000
        return stamp.key == key && now() - stamp.at < ttl
    }

    suspend fun load(id: String, server: ConnectionIdentity, cwd: String, force: Boolean, valid: () -> Boolean, fetch: suspend () -> GitStatus) {
        val key = key(id, server, cwd)
        if (!force && fresh(key)) return
        requests.run(key) {
            if (!current(key) || !valid() || (!force && fresh(key))) return@run
            val status = readOrElse(onError = { error ->
                val previous = synchronized(this) {
                    slots[id]?.loaded?.takeIf { it.key.server == server && it.key.cwd == cwd }?.let { _values.value[id] }
                }
                (previous ?: GitStatus()).copy(error = error.message ?: failureMessage())
            }) { fetch() }
            synchronized(this) {
                if (current(key) && valid()) {
                    _values.value += id to status
                    slots.getOrPut(id, ::Slot).loaded = Loaded(key, now())
                }
            }
        }
    }

    @Synchronized fun invalidate(id: String) { slots[id]?.owner = Any() }
    @Synchronized fun forget(id: String) { slots.remove(id); _values.value -= id }
    @Synchronized fun reset(dropValues: Boolean = false) {
        slots.clear()
        if (dropValues) _values.value = emptyMap()
    }
}
