package dev.remotecode.data

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/** 全件の更新・削除が配信されるため、同じ接続では再取得しない。 */
internal class BtwSnapshots(scope: CoroutineScope) {
    private data class LoadKey(val server: ConnectionIdentity?, val sessionId: String, val generation: Long)
    private data class Stamp(val key: LoadKey, val revision: Long, val session: Session)
    private class Session {
        var loaded: LoadKey? = null
        var clearedAt = 0L
        val items = linkedMapOf<String, BtwItem>()
        val changes = linkedMapOf<String, SnapshotChange<BtwItem>>()
        val deleted = mutableSetOf<String>()
    }

    private val forgotten = Session()
    private val sessions = mutableMapOf<String, Session>()
    private val requests = SharedRequests<LoadKey>(scope)
    private val _values = MutableStateFlow<Map<String, List<BtwItem>>>(emptyMap())
    val values: StateFlow<Map<String, List<BtwItem>>> = _values.asStateFlow()
    private var generation = 0L
    private var revision = 0L

    private fun session(id: String) = sessions.getOrPut(id, ::Session)
    @Synchronized private fun stamp(id: String, server: ConnectionIdentity?) = Stamp(loadKey(id, server), revision, session(id))
    @Synchronized private fun current(id: String, server: ConnectionIdentity?) = sessions[id]?.loaded == loadKey(id, server)
    private fun loadKey(id: String, server: ConnectionIdentity?) = LoadKey(server, id, generation)

    suspend fun load(id: String, server: ConnectionIdentity?, connected: () -> Boolean, force: Boolean = false, fetch: suspend () -> List<BtwItem>) {
        fun canReuse() = !force && connected() && current(id, server)
        retrySnapshotRead {
            if (canReuse()) return
            val before = stamp(id, server)
            requests.run(before.key) {
                if (canReuse()) return@run
                apply(stamp(id, server), fetch(), connected())
            }
            // 再接続と競合した取得だけ補う。
            synchronized(this) { generation != before.key.generation && session(id) === before.session }
        }
    }

    @Synchronized private fun apply(stamp: Stamp, snapshot: List<BtwItem>, connected: Boolean) {
        val (key, started, session) = stamp
        if (session === forgotten || session !== sessions[key.sessionId] || key.generation != generation) return
        session.items.clear()
        if (session.clearedAt <= started) {
            for (item in snapshot) if (item.id !in session.deleted) session.items[item.id] = item
        }
        for ((_, change) in session.changes) if (change.revision > started) session.merge(change.value)
        publish(key.sessionId, session)
        session.loaded = if (connected) loadKey(key.sessionId, key.server) else null
        session.changes.clear()
        session.clearedAt = 0
    }

    @Synchronized fun receive(id: String, item: BtwItem) {
        val session = session(id)
        if (session === forgotten || item.id in session.deleted) return
        session.changes[item.id] = SnapshotChange(++revision, session.merge(item))
        publish(id, session)
    }

    @Synchronized fun remove(id: String, itemId: String?) {
        val session = session(id)
        if (session === forgotten) return
        if (itemId == null) {
            session.deleted.addAll(session.items.keys)
            session.items.clear()
            session.clearedAt = ++revision
            session.changes.clear()
        } else {
            session.deleted.add(itemId)
            session.changes.remove(itemId)
            session.items.remove(itemId)
        }
        publish(id, session)
    }

    @Synchronized fun forget(id: String) {
        sessions[id] = forgotten
        _values.value -= id
    }

    @Synchronized fun reset(dropValues: Boolean = false) {
        generation++
        if (!dropValues) return
        sessions.clear()
        _values.value = emptyMap()
    }

    private fun Session.merge(item: BtwItem): BtwItem = newerBtw(items[item.id], item).also { items[item.id] = it }

    private fun publish(id: String, session: Session) {
        _values.value += id to session.items.values.toList()
    }
}

/** 遅れた pending で回答済みの状態を戻さない。 */
internal fun newerBtw(previous: BtwItem?, incoming: BtwItem): BtwItem {
    if (previous == null) return incoming
    if (incoming.status == "pending" && (previous.status != "pending" || previous.responseRevision > incoming.responseRevision)) return previous
    return if ((previous.doneAt ?: previous.at) > (incoming.doneAt ?: incoming.at)) previous else incoming
}
