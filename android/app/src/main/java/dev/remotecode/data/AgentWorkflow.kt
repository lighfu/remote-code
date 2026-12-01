package dev.remotecode.data

internal data class AgentWorkflowCounts(
    val total: Int,
    val active: Int,
    val completed: Int,
    val failed: Int,
    val cancelled: Int,
    val unknown: Int,
)

internal data class AgentWorkflowRow(
    val entry: Entry,
    val rootId: String,
    val depth: Int,
    val childCount: Int,
    val state: AgentWorkflowState,
    val hasNextSibling: Boolean,
    private val ancestorBranches: AgentWorkflowBranch?,
) {
    /** Node depths of ancestor branches that continue past this row, nearest first. */
    fun continuingAncestorDepths(): Sequence<Int> =
        generateSequence(ancestorBranches, AgentWorkflowBranch::previous).map(AgentWorkflowBranch::depth)
}

// Descendants share the guides they inherit. An uninterrupted chain adds no guides.
internal class AgentWorkflowBranch(val depth: Int, val previous: AgentWorkflowBranch?)

internal data class AgentWorkflowGroup(
    val id: String,
    val prompt: Entry?,
    val counts: AgentWorkflowCounts,
    private val allRows: List<AgentWorkflowRow>,
) {
    fun rows(collapsed: Set<String>): List<AgentWorkflowRow> {
        if (collapsed.isEmpty()) return allRows
        return buildList {
            var collapsedDepth: Int? = null
            for (row in allRows) {
                if (collapsedDepth != null && row.depth > collapsedDepth) continue
                add(row)
                collapsedDepth = row.depth.takeIf { row.entry.id in collapsed }
            }
        }
    }
}

internal data class AgentWorkflow(val groups: List<AgentWorkflowGroup>, val counts: AgentWorkflowCounts)

internal fun workflowEntries(stored: List<Entry>?, timeline: List<Entry>): List<Entry> {
    if (stored == null) return timeline
    val liveById = timeline.associateBy(Entry::id)
    val storedIds = hashSetOf<String>()
    val entries = stored.mapTo(ArrayList(stored.size)) { entry ->
        storedIds.add(entry.id)
        val live = liveById[entry.id] ?: return@mapTo entry
        val newerActivity = !live.progress.isNullOrBlank() && (live.activityAt ?: 0) > (entry.activityAt ?: 0)
        entry.copy(
            detail = entry.detail?.takeIf(String::isNotBlank) ?: live.detail,
            progress = entry.progress?.takeUnless { it.isBlank() || newerActivity } ?: live.progress,
            output = entry.output?.takeIf(String::isNotBlank) ?: live.output,
            activityAt = if (newerActivity) live.activityAt else entry.activityAt,
        )
    }
    timeline.filterTo(entries) { it.id !in storedIds }
    // Retain snapshot order until a timeline-only entry needs to be positioned.
    if (entries.size > stored.size) entries.sortBy(Entry::ts)
    return entries
}

internal fun agentWorkflow(entries: List<Entry>): AgentWorkflow {
    // Keep the timeline position of each entry, using the last copy for its latest status.
    val byId = entries.asSequence().filter { it.id.isNotBlank() }.associateBy(Entry::id)
    val nodes = byId.filterValues { it.isAgentTool || it.kind == "tool" && it.tool in WorkflowContainers }
    val parents = workflowParents(byId, nodes)
    val children = mutableMapOf<String, MutableList<Entry>>()
    val rootsByPrompt = linkedMapOf<String?, MutableList<Entry>>()
    var promptId: String? = null
    for (entry in byId.values) {
        if (entry.isWorkflowPrompt()) promptId = entry.id
        if (entry.id !in nodes) continue
        val parent = parents[entry.id]
        val branch = if (parent == null) rootsByPrompt.getOrPut(promptId) { mutableListOf() }
            else children.getOrPut(parent) { mutableListOf() }
        branch.add(entry)
    }

    val total = IntArray(AgentWorkflowState.entries.size)
    val groups = rootsByPrompt.map { (prompt, roots) ->
        val counts = IntArray(total.size)
        val rows = flattenWorkflow(roots, children, counts)
        for (index in total.indices) total[index] += counts[index]
        val id = if (prompt != null) "prompt:$prompt" else "before-prompt"
        AgentWorkflowGroup(id, prompt?.let(byId::get), counts.workflowCounts(), rows)
    }.asReversed()
    return AgentWorkflow(groups, total.workflowCounts())
}

private val WorkflowContainers = setOf("Workflow", "WorkflowPhase")

private fun Entry.isWorkflowPrompt(): Boolean = kind == "user" && parent.isNullOrBlank() &&
    (messageOrigin.isNullOrBlank() || messageOrigin == "human") && crossSessionMessage() == null && !isClaudeTaskNotification()

internal fun Entry.isClaudeTaskNotification(): Boolean {
    if (kind != "user" || title != "From PC") return false
    val body = text?.trimStart() ?: return false
    return body.startsWith("<task-notification>") && "<task-id>" in body && "<status>" in body
}

private fun workflowParents(byId: Map<String, Entry>, nodes: Map<String, Entry>): Map<String, String?> {
    val nearest = mutableMapOf<String, String?>()
    val parents = nodes.mapValuesTo(mutableMapOf()) { (_, entry) ->
        val trail = linkedSetOf<String>()
        var parent = entry.parent
        // An intermediate tool or message can still carry the enclosing agent ID.
        while (parent != null && parent !in nodes && parent !in nearest && trail.add(parent)) {
            parent = byId[parent]?.parent
        }
        if (parent != null) parent = if (parent in trail) null else nearest.getOrDefault(parent, parent)
        for (id in trail) nearest[id] = parent
        parent
    }

    // Keep each row reachable even when a malformed record links back to itself.
    val visitedFrom = hashMapOf<String, String>()
    for (id in parents.keys) {
        var next: String? = id
        while (next != null && visitedFrom.putIfAbsent(next, id) == null) next = parents[next]
        if (next != null && visitedFrom[next] == id) parents[next] = null
    }
    return parents
}

private class WorkflowSiblings(
    val entries: Iterator<Entry>, val rootId: String? = null, val depth: Int = 0,
    val branches: AgentWorkflowBranch? = null,
)

private fun flattenWorkflow(
    roots: List<Entry>, children: Map<String, List<Entry>>, counts: IntArray,
): List<AgentWorkflowRow> = buildList {
    val stack = ArrayDeque(listOf(WorkflowSiblings(roots.iterator())))
    while (stack.isNotEmpty()) {
        val level = stack.last()
        val entry = level.entries.next()
        val hasNextSibling = level.entries.hasNext()
        if (!hasNextSibling) stack.removeLast()
        val root = level.rootId ?: entry.id
        val descendants = children[entry.id].orEmpty()
        val state = entry.agentState
        if (entry.isAgentTool) counts[state.ordinal]++
        add(AgentWorkflowRow(entry, root, level.depth, descendants.size, state, hasNextSibling, level.branches))
        if (descendants.isEmpty()) continue
        val branches = if (level.depth > 0 && hasNextSibling) AgentWorkflowBranch(level.depth, level.branches) else level.branches
        stack.addLast(WorkflowSiblings(descendants.iterator(), root, level.depth + 1, branches))
    }
}

private fun IntArray.workflowCounts() = AgentWorkflowCounts(
    total = sum(),
    active = this[AgentWorkflowState.ACTIVE.ordinal],
    completed = this[AgentWorkflowState.COMPLETED.ordinal],
    failed = this[AgentWorkflowState.FAILED.ordinal],
    cancelled = this[AgentWorkflowState.CANCELLED.ordinal],
    unknown = this[AgentWorkflowState.UNKNOWN.ordinal],
)
