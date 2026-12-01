package dev.remotecode.data

import java.util.Locale

private val activeAgentStatuses = setOf(
    "running", "waiting", "pending", "queued", "starting", "initializing", "working",
    "in_progress", "inprogress", "awaiting_input", "awaiting_approval", "paused",
)
internal enum class AgentWorkflowState { ACTIVE, COMPLETED, FAILED, CANCELLED, UNKNOWN }

internal val Entry.agentState: AgentWorkflowState get() {
    val value = status?.trim()?.lowercase(Locale.ROOT)?.replace('-', '_')
    return when (value) {
        "done", "completed", "complete", "succeeded", "success" -> AgentWorkflowState.COMPLETED
        "error", "failed", "failure" -> AgentWorkflowState.FAILED
        "stopped", "declined", "cancelled", "canceled", "interrupted", "closed", "shutdown" -> AgentWorkflowState.CANCELLED
        else -> when {
            streaming || value in activeAgentStatuses -> AgentWorkflowState.ACTIVE
            ok == true -> AgentWorkflowState.COMPLETED
            ok == false -> AgentWorkflowState.FAILED
            else -> AgentWorkflowState.UNKNOWN
        }
    }
}

internal val Entry.isAgentTool: Boolean get() = kind == "tool" && (tool == "Agent" || tool == "Task")

internal val Entry.isActiveAgent: Boolean get() = agentState == AgentWorkflowState.ACTIVE

internal fun agentSections(agents: List<Entry>) = agents.asReversed().partition(Entry::isActiveAgent)
