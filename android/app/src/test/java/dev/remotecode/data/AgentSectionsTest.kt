package dev.remotecode.data

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class AgentSectionsTest {
    private fun isActive(status: String?, streaming: Boolean = false) =
        Entry(id = "agent", kind = "tool", tool = "Agent", status = status, streaming = streaming).isActiveAgent

    @Test fun runningAndWaitingStatesStayActive() {
        listOf("running", "waiting", "pending", "queued", "initializing", "awaiting_input", "IN-PROGRESS").forEach {
            assertTrue(it, isActive(it))
        }
        assertTrue(isActive(null, streaming = true))
    }

    @Test fun terminalStatusWinsOverStaleStreamingAndUnknownLegacyStatesStayFinished() {
        listOf("done", "completed", "error", "failed", "stopped", "declined", "cancelled", "interrupted").forEach {
            assertFalse(it, isActive(it, streaming = true))
        }
        assertFalse(isActive(null))
        assertFalse(isActive("unknown"))
    }

    @Test fun groupingKeepsTheExistingNewestFirstOrderWithinEachSection() {
        fun agent(id: String, status: String) = Entry(id = id, kind = "tool", tool = "Agent", status = status)
        val (active, completed) = agentSections(listOf(agent("done-old", "done"), agent("active-old", "running"), agent("done-new", "failed"), agent("active-new", "waiting")))
        assertEquals(listOf("active-new", "active-old"), active.map { it.id })
        assertEquals(listOf("done-new", "done-old"), completed.map { it.id })
    }
}
