package dev.remotecode.ui.chat

import dev.remotecode.data.Entry
import org.junit.Assert.assertEquals
import org.junit.Test

class ChatTimelineTest {
    @Test fun showsMainRepliesWhenAnOlderServerReportsTheMainThreadAsAnAgent() {
        val rows = listOf(
            Entry(id = "prompt", kind = "user", text = "Prompt"),
            Entry(id = "agent:child", kind = "tool", tool = "Agent", parent = "agent:main"),
            Entry(id = "agent:main", kind = "tool", tool = "Agent", parent = "agent:child"),
            Entry(id = "child-reply", kind = "assistant", text = "Child reply", parent = "agent:child"),
            Entry(id = "reply", kind = "assistant", text = "Main reply", parent = "agent:main"),
        )

        val timeline = chatTimeline(withoutCodexRootAgentCard(rows, "main"), "full")
        assertEquals(listOf("prompt", "agent:child", "reply"), timeline.entries.map { it.id })
        assertEquals(mapOf("agent:child" to listOf(rows[3])), timeline.children)
    }

    @Test fun filtersBlankRowsBeforeLayoutAndKeepsVisibleRepliesAndApprovals() {
        val rows = listOf(
            Entry(id = "user", kind = "user", text = "Prompt"),
            Entry(id = "review", kind = "tool", tool = "automaticApprovalReview", status = "done"),
            Entry(id = "empty-thinking", kind = "thinking", text = " "),
            Entry(id = "empty-assistant", kind = "assistant"),
            Entry(id = "stream", kind = "thinking", streaming = true),
            Entry(id = "thinking", kind = "thinking", text = "Thought"),
            Entry(id = "approval", kind = "approval", status = "pending"),
            Entry(id = "task-notification", kind = "user", title = "From PC", messageOrigin = "human",
                text = "<task-notification>\n<task-id>worker</task-id>\n<status>completed</status>\n</task-notification>"),
            Entry(id = "reply", kind = "assistant", text = "Reply"),
            Entry(id = "image", kind = "assistant", media = listOf("asset")),
            Entry(id = "video", kind = "assistant", videos = listOf("clip")),
        )

        assertEquals(listOf("user", "review", "stream", "thinking", "approval", "reply", "image", "video"), chatTimeline(rows, "full").entries.map { it.id })
        assertEquals(listOf("user", "review", "approval", "reply", "image", "video"), chatTimeline(rows, "off").entries.map { it.id })
    }

    @Test fun onlyGroupsChildrenThatHaveAnAgentCardInTheTimeline() {
        val rows = listOf(
            Entry(id = "missing-parent", kind = "assistant", text = "Reply", parent = "omitted-agent"),
            Entry(id = "agent", kind = "tool", tool = "Agent"),
            Entry(id = "parented", kind = "assistant", text = "Agent reply", parent = "agent"),
            Entry(id = "hidden-child", kind = "thinking", parent = "agent"),
            Entry(id = "task", kind = "tool", tool = "Task"),
            Entry(id = "task-reply", kind = "assistant", text = "Task reply", parent = "task"),
            Entry(id = "tool", kind = "tool", tool = "Read"),
            Entry(id = "not-an-agent", kind = "user", text = "Follow-up", parent = "tool"),
        )

        val timeline = chatTimeline(rows, "full")
        assertEquals(listOf("missing-parent", "agent", "task", "tool", "not-an-agent"), timeline.entries.map { it.id })
        assertEquals(mapOf("agent" to listOf(rows[2]), "task" to listOf(rows[5])), timeline.children)
    }
}
