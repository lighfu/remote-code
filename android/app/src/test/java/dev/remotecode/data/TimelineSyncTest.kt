package dev.remotecode.data

import java.net.SocketTimeoutException
import java.net.ProtocolException
import javax.net.ssl.SSLHandshakeException
import kotlinx.coroutines.runBlocking
import org.junit.Assert.*
import org.junit.Test

class TimelineSyncTest {
    @Test fun transientReadsBackOffAndStopAfterTwoRetries() = runBlocking {
        val delays = mutableListOf<Long>()
        val requests = mutableListOf<Boolean>()
        retryTransientTimelineRead(wait = { delays.add(it) }) { first ->
            requests.add(first)
            true
        }
        assertEquals(listOf(true, false, false), requests)
        assertEquals(listOf(1_000L, 3_000L), delays)
    }

    @Test fun aSuccessfulRetryDoesNotScheduleAnotherRead() = runBlocking {
        val delays = mutableListOf<Long>()
        retryTransientTimelineRead(wait = { delays.add(it) }) { first -> first }
        assertEquals(listOf(1_000L), delays)
    }

    @Test fun recognizesTemporaryServerAndTransportFailures() {
        assertTrue(ApiException("Service unavailable", 503).isTransientTimelineError())
        assertTrue(ApiException("Connection timed out").apply { initCause(SocketTimeoutException()) }.isTransientTimelineError())
        assertTrue(ProtocolException("Incomplete response body").isTransientTimelineError())
        assertFalse(ApiException("Forbidden", 403).isTransientTimelineError())
        assertFalse(ApiException("Session not found", 404).isTransientTimelineError())
        assertFalse(SSLHandshakeException("Untrusted certificate").isTransientTimelineError())
        assertFalse(IllegalArgumentException("Invalid response").isTransientTimelineError())
    }

    @Test fun finishingAnInvalidatedReadLeavesTheNewReadLoading() {
        val sync = TimelineSync()
        val view = sync.timeline("chat")
        val previous = sync.begin("chat")
        view.value = Timeline(loading = true)
        sync.reset()
        assertFalse(view.value.loading)

        val current = sync.begin("chat")
        view.value = Timeline(loading = true)
        sync.end(previous)
        assertTrue(view.value.loading)
        sync.end(current)
        assertFalse(view.value.loading)
    }

    @Test fun reconnectRetainsTheDisplayedTimelineWhilePairSwitchDropsIt() {
        val sync = TimelineSync()
        val view = sync.timeline("chat")
        val original = Entry("original", kind = "assistant")
        sync.install(sync.begin("chat"), listOf(original), 50)
        val staleRead = sync.begin("chat")

        sync.reset()
        assertSame(view, sync.timeline("chat"))
        assertEquals(listOf(original), view.value.entries)
        assertNull(sync.install(staleRead, emptyList(), 51))
        assertFalse(sync.isCurrent("chat"))

        val oldPair = sync.begin("chat")
        sync.reset(dropValues = true)
        val newPair = sync.timeline("chat")
        assertNotSame(view, newPair)
        assertNull(sync.install(oldPair, listOf(original), 52))
        assertEquals(Timeline(), newPair.value)
    }

    @Test fun onlyAcceptedTimelineEventsCanEditTheDisplayedRows() {
        val sync = TimelineSync()
        val view = sync.timeline("chat")
        val first = Entry("first", kind = "assistant", text = "response")
        val later = Entry("later", kind = "assistant")
        sync.install(sync.begin("chat"), listOf(first, later), 50)

        assertFalse(sync.invalidate("chat", 49, "first"))
        assertFalse(sync.receive("chat", 50, TimelineChange.Append("first", "text", " stale")))
        assertEquals(listOf(first, later), view.value.entries)

        assertTrue(sync.receive("chat", 51, TimelineChange.Append("first", "text", "!")))
        assertTrue(sync.invalidate("chat", 52, "later"))
        assertEquals(listOf(first.copy(text = "response!")), view.value.entries)
        assertFalse(sync.isCurrent("chat"))
    }

    @Test fun loadedConversationsRemainCurrentUntilTheConnectionChanges() {
        val sync = TimelineSync()
        sync.reset()
        assertFalse(sync.isCurrent("chat"))
        sync.install(sync.begin("chat"), emptyList(), 50)
        assertTrue(sync.isCurrent("chat"))
        sync.reset()
        assertFalse(sync.isCurrent("chat"))
    }

    @Test fun finishingAnOldRequestAfterReconnectDoesNotValidateTheCache() {
        val sync = TimelineSync()
        val old = sync.begin("chat")
        sync.reset()
        assertNull(sync.install(old, emptyList(), 50))
        assertFalse(sync.isCurrent("chat"))

        val current = sync.begin("chat")
        assertTrue(sync.receive("chat", 1, TimelineChange.Put(Entry("reply", kind = "assistant"))))
        assertEquals(listOf("reply"), sync.install(current, emptyList(), 0)?.map { it.id })
    }

    @Test fun rewindingInvalidatesOnlyThatConversationAndRejectsAnOlderSnapshot() {
        val sync = TimelineSync()
        val one = sync.begin("one")
        val two = sync.begin("two")
        sync.invalidate("one", 50)

        assertNull(sync.install(one, emptyList(), 49))
        assertNotNull(sync.install(two, emptyList(), 49))
        assertFalse(sync.isCurrent("one"))
        assertTrue(sync.isCurrent("two"))
    }

    @Test fun firstSnapshotCanCoverAResetThatArrivedWhileItWasLoading() {
        for (snapshotRevision in listOf(50L, 51L)) {
            val sync = TimelineSync()
            val read = sync.begin("child")
            val reply = Entry("reply", kind = "assistant", text = "Recorded reply")
            sync.receive("child", 49, TimelineChange.Put(Entry("old", kind = "assistant", text = "Replaced")))
            assertTrue(sync.invalidate("child", 50))
            assertTrue(sync.receive("child", 52, TimelineChange.Append("reply", "text", "!")))

            assertEquals(listOf(reply.copy(text = "Recorded reply!")), sync.install(read, listOf(reply), snapshotRevision))
            assertTrue("a snapshot covering the reset must finish the first load", sync.isCurrent("child"))
        }
    }

    @Test fun repeatedCoveredResetsDoNotDiscardBothInitialReadAttempts() {
        val sync = TimelineSync()
        val reply = Entry("reply", kind = "assistant", text = "Conversation")
        for (revision in listOf(10L, 20L)) {
            val read = sync.begin("child")
            assertTrue(sync.invalidate("child", revision))

            assertEquals(listOf(reply), sync.install(read, listOf(reply), revision))
            assertTrue(sync.isCurrent("child"))
            sync.end(read)
        }
    }

    @Test fun snapshotMustCoverTheLatestResetEvenWhenReadStartsAfterIt() {
        val sync = TimelineSync()
        assertTrue(sync.invalidate("child", 50))
        val read = sync.begin("child")
        assertNull(sync.install(read, emptyList(), 49))
        assertFalse(sync.isCurrent("child"))
        assertTrue(sync.invalidate("child", 60))

        assertNull(sync.install(read, emptyList(), null))
        assertNull(sync.install(read, emptyList(), 50))
        assertFalse(sync.isCurrent("child"))
        val reply = Entry("reply", kind = "assistant", text = "Current reply")
        assertEquals(listOf(reply), sync.install(read, listOf(reply), 60))
        assertTrue(sync.isCurrent("child"))
    }

    @Test fun unversionedResetStillDiscardsItsPendingRead() {
        val sync = TimelineSync()
        val read = sync.begin("child")
        assertTrue(sync.invalidate("child", null))

        assertNull(sync.install(read, emptyList(), null))
        assertNull(sync.install(read, emptyList(), 60))
        assertFalse(sync.isCurrent("child"))
        val replacement = sync.begin("child")
        val reply = Entry("reply", kind = "assistant", text = "Legacy reply")
        assertEquals(listOf(reply), sync.install(replacement, listOf(reply), null))
        assertTrue(sync.isCurrent("child"))
    }

    @Test fun removingAConversationRejectsItsPendingRequest() {
        val sync = TimelineSync()
        val removedSession = sync.begin("chat")
        sync.forget("chat")
        assertNull(sync.install(removedSession, emptyList(), 47))
        assertFalse(sync.isCurrent("chat"))
    }

    @Test fun firstSnapshotKeepsNewRepliesAndApprovalsAndOnlyAppliesUncoveredText() {
        val sync = TimelineSync()
        val read = sync.begin("chat")
        val previous = Entry("prev", kind = "assistant", text = "partial")
        val reply = Entry("reply", kind = "assistant", text = "Final response")
        val approval = Entry("approval", kind = "approval", status = "pending")
        sync.receive("chat", 47, TimelineChange.Append("prev", "text", ""))
        sync.receive("chat", 48, TimelineChange.Append("prev", "text", " complete"))
        sync.receive("chat", 49, TimelineChange.Put(reply))
        sync.receive("chat", 50, TimelineChange.Put(approval))

        assertEquals(
            listOf(previous.copy(text = "partial complete"), reply, approval),
            sync.install(read, listOf(previous), 47),
        )
        assertTrue(sync.isCurrent("chat"))
        assertFalse(sync.receive("chat", 48, TimelineChange.Append("prev", "text", " complete")))
        assertFalse(sync.invalidate("chat", 48))
        assertTrue(sync.receive("chat", 51, TimelineChange.Append("reply", "text", "!")))
    }

    @Test fun snapshotRejectsDeltasAlreadyIncludedButDeliveredLater() {
        val sync = TimelineSync()
        val read = sync.begin("chat")
        val snapshot = listOf(Entry("prev", kind = "tool", output = "42"))
        assertEquals(snapshot, sync.install(read, snapshot, 40))
        sync.end(read)
        assertFalse(sync.receive("chat", 40, TimelineChange.Append("prev", "output", "42")))
        assertTrue(sync.receive("chat", 41, TimelineChange.Append("prev", "output", "43")))
    }

    @Test fun legacySnapshotPreservesFullRowsAndOnlyReplaysDeltasWithAnEventBaseline() {
        val sync = TimelineSync()
        val read = sync.begin("chat")
        val old = Entry("old", kind = "assistant", text = "previous")
        val streamed = Entry("new", kind = "assistant", streaming = true)
        sync.receive("chat", null, TimelineChange.Append("old", "text", "latest"))
        sync.receive("chat", null, TimelineChange.Put(streamed))
        sync.receive("chat", null, TimelineChange.Append("new", "text", "new reply"))

        assertEquals(listOf(old, streamed.copy(text = "new reply")), sync.install(read, listOf(old), null))
        assertFalse("an ambiguous legacy delta requires a fresh read", sync.isCurrent("chat"))
        sync.end(read)
        sync.install(sync.begin("chat"), listOf(old.copy(text = "previous latest")), null)
        assertTrue(sync.isCurrent("chat"))
    }

    @Test fun legacyFullRowOverridesEarlierDeltasForTheSameId() {
        val sync = TimelineSync()
        val read = sync.begin("chat")
        val full = Entry("reply", kind = "assistant", text = "Full response")
        sync.receive("chat", null, TimelineChange.Append("reply", "text", "not safe to replay"))
        sync.receive("chat", null, TimelineChange.Put(full))
        sync.receive("chat", null, TimelineChange.Append("reply", "text", "!"))

        assertEquals(listOf(full.copy(text = "Full response!")), sync.install(read, emptyList(), null))
        assertTrue(sync.isCurrent("chat"))
    }
}
