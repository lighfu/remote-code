package dev.remotecode.data

import kotlinx.serialization.Serializable

@Serializable
data class ProjectDirectory(
    val root: String = "",
    val path: String = "",
    val parent: String? = null,
    val entries: List<ProjectFileEntry> = emptyList(),
    val truncated: Boolean = false,
    val fileCount: Int = -1,
    val folderCount: Int = -1,
    val matchingCount: Int = -1,
)

@Serializable
data class ProjectFileEntry(
    val path: String = "",
    val name: String = "",
    val kind: String = "file",
    val size: Long = 0,
    val mtime: Long = 0,
)

@Serializable
data class ProjectDocument(
    val root: String = "",
    val path: String = "",
    val absolutePath: String = "",
    val name: String = "",
    val text: String? = null,
    val editable: Boolean = false,
    val reason: String? = null,
    val revision: String = "",
    val size: Long = 0,
    val mtime: Long = 0,
    val encoding: String = "unknown",
    val lineEnding: String = "unknown",
)

@Serializable
data class ProjectCreateResult(val path: String = "")

@Serializable
data class ProjectEntryInfo(
    val root: String = "",
    val path: String = "",
    val name: String = "",
    val kind: String = "file",
    val version: String = "",
    val size: Long = 0,
    val fileCount: Int? = null,
    val folderCount: Int? = null,
    val symlink: Boolean = false,
)

@Serializable
data class ProjectActionResult(val path: String = "", val action: String = "")

internal data class ProjectDraftKey(val server: ConnectionIdentity, val session: String, val root: String, val path: String)

/** サーバーの正規化パスで同じファイルの別名を統合する。 */
internal fun ProjectDocument.projectDraftKey(server: ConnectionIdentity, session: String): ProjectDraftKey =
    ProjectDraftKey(server, session, root, path)

internal fun projectFileSize(size: Long): String = when {
    size >= 1_048_576 -> "%.1f MB".format(size / 1_048_576.0)
    size >= 1024 -> "%.1f KB".format(size / 1024.0)
    else -> "$size B"
}

internal fun projectChildPath(parent: String, name: String): String =
    listOf(parent.trim('/'), name.trim()).filter { it.isNotEmpty() }.joinToString("/")

internal fun validProjectEntryName(name: String): Boolean = name.trim().let {
    it.isNotEmpty() && it != "." && it != ".." && it.none { c -> c == '/' || c == '\\' || c.code < 32 }
}

internal fun validTextRange(start: Int, end: Int, length: Int): Boolean = start in 0..end && end <= length

internal fun CharSequence.newlineCount(start: Int = 0, end: Int = length): Int {
    var count = 0
    for (index in start until end) if (this[index] == '\n') count++
    return count
}

/** 末尾改行の後も空行として数える。 */
internal fun projectLineStarts(text: CharSequence): IntArray {
    val result = IntArray(text.newlineCount() + 1)
    var line = 1
    text.forEachIndexed { index, c -> if (c == '\n') result[line++] = index + 1 }
    return result
}

/** ネイティブレイアウトの上限を超える文書はビューアーへ回す。 */
internal fun projectEditorFits(text: String, glyphWidthPx: Float, maxLineWidthPx: Float = 100_000f, maxLines: Int = 50_000): Boolean {
    val width = glyphWidthPx.coerceAtLeast(1f)
    return ProjectLineLimits(maxLines).read(text, text.indices) { it.toInt() * width > maxLineWidthPx }
}

internal fun projectColumnWidth(char: Char): Int = when {
    char == '\t' -> 4
    char >= '\u2e80' -> 2
    else -> 1
}
