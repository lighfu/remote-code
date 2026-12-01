package dev.remotecode.data

import java.io.IOException
import javax.net.ssl.SSLHandshakeException
import javax.net.ssl.SSLPeerUnverifiedException
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update

/** A read invalidated while it was running can catch up once with the current snapshot. */
internal inline fun retrySnapshotRead(read: (first: Boolean) -> Boolean) {
    if (read(true)) read(false)
}

internal fun Exception.isTransientTimelineError(): Boolean {
    if (this is ApiException && (code == 408 || code in 502..504 || code in 520..524)) return true
    return when (if (this is ApiException) cause else this) {
        is SSLHandshakeException, is SSLPeerUnverifiedException -> false
        is IOException -> true
        else -> false
    }
}

internal suspend fun retryTransientTimelineRead(
    wait: suspend (Long) -> Unit = { delay(it) },
    read: suspend (first: Boolean) -> Boolean,
) {
    if (!read(true)) return
    for (waitMs in listOf(1_000L, 3_000L)) {
        wait(waitMs)
        if (!read(false)) return
    }
}

internal sealed interface TimelineChange {
    val id: String

    data class Put(val entry: Entry) : TimelineChange {
        override val id get() = entry.id
    }

    data class Append(override val id: String, val field: String, val text: String) : TimelineChange

    fun applyTo(entries: MutableList<Entry>) {
        val index = entries.indexOfLast { it.id == id }
        when (this) {
            is Put -> if (index < 0) entries.add(entry) else entries[index] = entry
            is Append -> if (index >= 0) {
                val old = entries[index]
                entries[index] = if (field == "output") old.copy(output = old.output.orEmpty() + text)
                    else old.copy(text = old.text.orEmpty() + text)
            }
        }
    }
}

/** Repository のロック内で HTTP の履歴と WS イベントを順序付ける。 */
internal class TimelineSync {
    data class Update(val revision: Long?, val change: TimelineChange)
    class Read(val id: String, val updates: MutableList<Update> = mutableListOf())

    private class Session(var flow: MutableStateFlow<Timeline>? = null) {
        var current = false
        var revision: Long? = null
        var resetRevision: Long? = null
        var read: Read? = null
    }

    private val sessions = mutableMapOf<String, Session>()
    private fun session(id: String) = sessions.getOrPut(id, ::Session)

    fun timeline(id: String): MutableStateFlow<Timeline> =
        session(id).let { it.flow ?: MutableStateFlow(Timeline()).also { flow -> it.flow = flow } }

    operator fun get(id: String): MutableStateFlow<Timeline>? = sessions[id]?.flow

    fun reset(dropValues: Boolean = false) {
        if (dropValues) return sessions.clear()
        sessions.entries.removeAll { it.value.flow == null }
        sessions.replaceAll { _, previous ->
            previous.flow?.update { it.copy(loading = false) }
            Session(previous.flow)
        }
    }

    fun isCurrent(id: String): Boolean = sessions[id]?.current == true

    fun begin(id: String): Read = Read(id).also { session(id).read = it }

    fun isReading(read: Read): Boolean = sessions[read.id]?.read === read

    fun end(read: Read) {
        sessions[read.id]?.takeIf { it.read === read }?.let {
            it.read = null
            it.flow?.update { timeline -> timeline.copy(loading = false) }
        }
    }

    fun receive(id: String, revision: Long?, change: TimelineChange): Boolean = accept(id, revision) { session ->
        session.read?.updates?.add(Update(revision, change))
        session.flow?.update { timeline ->
            if (timeline.loaded) timeline.copy(entries = timeline.entries.toMutableList().also(change::applyTo)) else timeline
        }
    }

    fun install(read: Read, entries: List<Entry>, revision: Long?): List<Entry>? {
        val session = sessions[read.id]?.takeIf { it.read === read } ?: return null
        // The server may publish a replacement while preparing this same HTTP
        // response. Keep the read if its snapshot already includes that reset.
        val reset = session.resetRevision
        if (reset != null && (revision == null || revision < reset)) return null
        val merged = entries.toMutableList()
        // 旧サーバーでは、完全な行を受け取った後の差分だけ安全に再適用できる。
        val complete = if (revision == null) mutableMapOf<String, Boolean>() else null
        for ((eventRevision, change) in read.updates) {
            if (revision != null && eventRevision != null && eventRevision <= revision) continue
            if (complete?.merge(change.id, change is TimelineChange.Put, Boolean::or) == false) continue
            change.applyTo(merged)
        }
        if (revision != null) session.revision = maxOf(revision, session.revision ?: revision)
        session.current = complete?.values?.all { it } ?: true
        session.flow?.let { if (session.current || !it.value.loaded) it.value = Timeline(entries = merged, loaded = true) }
        return merged
    }

    fun invalidate(id: String, revision: Long?, fromId: String? = null): Boolean = accept(id, revision) { session ->
        session.current = false
        if (revision == null) session.read?.let(::end) else session.resetRevision = revision
        if (fromId != null) session.flow?.update { timeline ->
            val index = timeline.entries.indexOfFirst { it.id == fromId }
            if (index >= 0) timeline.copy(entries = timeline.entries.subList(0, index).toList()) else timeline
        }
    }

    fun forget(id: String) { sessions.remove(id) }

    private inline fun accept(id: String, incoming: Long?, apply: (Session) -> Unit): Boolean {
        val session = session(id)
        if (incoming != null) {
            if (incoming <= (session.revision ?: -1)) return false
            session.revision = incoming
        }
        apply(session)
        return true
    }
}
