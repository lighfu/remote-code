package dev.remotecode.data

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow

internal data class SnapshotChange<T>(val revision: Long, val value: T)

/** 取得中に受け取った会話の状態を、古い HTTP スナップショットで戻さない。 */
internal class SessionSnapshots(private val forgetGit: (String) -> Unit = {}) {
    private val _values = MutableStateFlow<List<SessionInfo>>(emptyList())
    val values = _values.asStateFlow()
    private var revision = 0L
    private var rosterRevision = 0L
    private val changes = mutableMapOf<String, SnapshotChange<SessionInfo?>>()

    @Synchronized fun beginRead(): Long = ++revision

    @Synchronized fun reset(dropValues: Boolean = false) {
        rosterRevision = ++revision
        changes.clear()
        if (dropValues) _values.value = emptyList()
    }

    @Synchronized fun replaceFromSocket(sessions: List<SessionInfo>) {
        reset()
        publish(sessions.associateBy { it.id })
    }

    @Synchronized fun receive(session: SessionInfo) = publishChange(session.id, ++revision, session)

    @Synchronized fun remove(id: String) = publishChange(id, ++revision, null)

    @Synchronized fun applyRead(started: Long, session: SessionInfo) {
        if (started <= rosterRevision || (changes[session.id]?.revision ?: 0) > started) return
        publishChange(session.id, started, session)
    }

    @Synchronized fun applyRead(started: Long, sessions: List<SessionInfo>) {
        if (started <= rosterRevision) return
        val merged = sessions.associateByTo(linkedMapOf()) { it.id }
        changes.values.removeAll { it.revision <= started }
        for ((id, change) in changes) merged.applySession(id, change.value)
        rosterRevision = started
        publish(merged)
    }

    private fun publishChange(id: String, started: Long, session: SessionInfo?) {
        val current = _values.value.associateByTo(linkedMapOf(), SessionInfo::id)
        changes[id] = SnapshotChange(started, session)
        publish(current.apply { applySession(id, session) })
    }

    private fun MutableMap<String, SessionInfo>.applySession(id: String, session: SessionInfo?) {
        if (session == null) remove(id) else put(id, session)
    }

    private fun publish(sessions: Map<String, SessionInfo>) {
        for (previous in _values.value) {
            if (sessions[previous.id]?.cwd != previous.cwd) forgetGit(previous.id)
        }
        _values.value = sessions.values.sortedByDescending { it.updatedAt }
    }
}
