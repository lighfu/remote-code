package dev.remotecode.ui.chat

private val fileChangeOperations = mapOf(
    "新規" to '+', "New" to '+', "Created" to '+',
    "変更" to null, "Modify" to null, "Modified" to null,
    "削除" to '-', "Delete" to '-', "Deleted" to '-',
)
private val fileChangeSummary = Regex("""^(\d+)\s+(?:ファイルを変更|files? modified)$""")

internal fun legacyFileChangeSign(title: String): Char? = fileChangeOperations[title.substringBefore(' ')]

/** Earlier Go hosts stored whole file bodies for add/delete and unified patches for update.
 * Only the single-path shape retains a trustworthy boundary. The original change kind is unknown.
 */
internal fun isLegacyFileSnapshot(title: String?, files: List<String>?, detail: String): Boolean {
    if (title.isNullOrBlank() || files?.singleOrNull() != title) return false
    val first = detail.lineSequence().firstOrNull { it.isNotBlank() } ?: return detail.isNotEmpty()
    if (first.startsWith("@@") || first.startsWith("diff --git ") || first.startsWith("── ") ||
        first.startsWith("--- ") || first.startsWith("+++ ") || first.startsWith("*** Begin Patch") ||
        first.startsWith("...(beginning truncated)...") || first.startsWith("⋯")) return false
    // A hunk without coordinates is also a historical format. Do not assign it file line numbers.
    var hasChange = false
    for (line in detail.lineSequence()) {
        when (line.firstOrNull()) {
            '+', '-' -> hasChange = true
            ' ', '\\', null -> Unit
            else -> return true
        }
    }
    return !hasChange
}

/** A single-file legacy card could carry its operation in the title alone. */
internal fun fileChangePreviewDiff(title: String?, files: List<String>?, detail: String): String {
    if (title == null || !title.contains(' ') || files?.singleOrNull() == title) return detail
    val sign = legacyFileChangeSign(title) ?: return detail
    val rows = sourceLines(detail)
    return if (rows.isNotEmpty() && rows.all { it.startsWith(sign) }) "── $title\n$detail" else detail
}

internal fun fileChangePath(title: String): String =
    (if (title.substringBefore(' ') in fileChangeOperations) title.substringAfter(' ') else title).trim()

internal fun changedFileSummaryCount(title: String?): String? =
    title?.trim()?.let { fileChangeSummary.matchEntire(it)?.groupValues?.get(1) }

internal fun isFileChangeSummary(title: String): Boolean =
    changedFileSummaryCount(title) != null || title.trim() in setOf("ファイルの変更", "File changes")
