package dev.remotecode.ui.chat

private val changeSectionHeader = Regex("""(?m)^── ([^\r\n]+)""")

/** Keep an older combined patch intact unless its named sections account for every listed file. */
internal fun fileChangeSections(files: List<String>, detail: String): Map<String, String> {
    if (files.size < 2 || !detail.startsWith("── ")) return emptyMap()
    val headings = changeSectionHeader.findAll(detail).toList()
    val parts = mutableMapOf<String, StringBuilder>()
    val paths = files.toSet()
    for ((index, heading) in headings.withIndex()) {
        val name = heading.groupValues[1].trim()
        val parsed = fileChangePath(name)
        val file = parsed.takeIf { it in paths } ?: name.takeIf { it in paths } ?: return emptyMap()
        val next = headings.getOrNull(index + 1)?.range?.first ?: detail.length
        parts.getOrPut(file, ::StringBuilder).append(detail, heading.range.first, next)
    }
    return if (parts.keys == paths) parts.mapValues { it.value.toString() } else emptyMap()
}
