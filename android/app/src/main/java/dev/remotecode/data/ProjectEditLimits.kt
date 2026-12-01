package dev.remotecode.data

internal data class ProjectEditCheck(val allowed: Boolean, val lineCount: Int)

internal class ProjectLineLimits(private val maxLines: Int, var lineCount: Int = 1) {
    private var columns = 0L

    inline fun read(text: CharSequence, indices: IntProgression, adjacent: Boolean = false, tooWide: (Long) -> Boolean): Boolean {
        for (index in indices) {
            val char = text[index]
            if (char == '\n') {
                if (adjacent) return true
                if (++lineCount > maxLines) return false
                columns = 0
            } else {
                columns += projectColumnWidth(char)
                if (tooWide(columns)) return false
            }
        }
        return true
    }
}

/** 検証済み文書に対し、変更範囲と隣接行だけを検証する。 */
internal fun checkProjectEdit(
    destination: CharSequence,
    start: Int,
    end: Int,
    replacement: CharSequence,
    replacementStart: Int,
    replacementEnd: Int,
    currentLineCount: Int,
    maxColumns: Int,
    maxCharacters: Int = 2 * 1024 * 1024,
    maxLines: Int = 50_000,
): ProjectEditCheck {
    fun rejected() = ProjectEditCheck(false, currentLineCount)
    if (!validTextRange(start, end, destination.length) || !validTextRange(replacementStart, replacementEnd, replacement.length) ||
        currentLineCount < 1 || maxColumns < 0 || maxCharacters < 0 || maxLines < 1
    ) return rejected()

    val insertedLength = replacementEnd - replacementStart
    val newLength = destination.length.toLong() - (end - start) + insertedLength
    if (newLength > maxCharacters) return rejected()

    val removedBreaks = if (start == 0 && end == destination.length) currentLineCount - 1 else destination.newlineCount(start, end)
    val lines = currentLineCount - removedBreaks
    if (lines < 1 || lines > maxLines) return rejected()
    val scan = ProjectLineLimits(maxLines, lines)
    if (!scan.read(destination, start - 1 downTo 0, adjacent = true) { it > maxColumns }) return rejected()
    if (!scan.read(replacement, replacementStart until replacementEnd) { it > maxColumns }) return rejected()
    if (!scan.read(destination, end until destination.length, adjacent = true) { it > maxColumns }) return rejected()
    return ProjectEditCheck(true, scan.lineCount)
}
