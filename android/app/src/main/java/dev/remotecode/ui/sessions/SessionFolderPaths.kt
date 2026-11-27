package dev.remotecode.ui.sessions

private val windowsVolume = Regex(
    """^(?:[A-Za-z]:|[\\/]{2}(?:\?[\\/](?:[A-Za-z]:|UNC[\\/][^\\/]+[\\/][^\\/]+)|[^\\/]+[\\/][^\\/]+))(?=[\\/]|$)""",
    RegexOption.IGNORE_CASE,
)
private val folderComponent = Regex("""[^\\/]+""")

internal fun sessionFolderName(path: String, name: String = ""): String {
    val trimmed = path.trimEnd('/', '\\')
    if (windowsVolume.find(path)?.value == trimmed) return trimmed
    return name.ifBlank { trimmed.replace('\\', '/').substringAfterLast('/').ifBlank { path } }
}

internal fun sessionFolderParent(path: String): String {
    val trimmed = path.trimEnd('/', '\\')
    if (windowsVolume.find(path)?.value == trimmed) return ""
    return trimmed.replace('\\', '/').substringBeforeLast('/', missingDelimiterValue = "")
}

internal fun sessionFolderBreadcrumbs(path: String): List<Pair<String, String>> {
    val volumeLength = windowsVolume.find(path)?.value?.length ?: 0
    val separator = path.getOrNull(volumeLength)
    val rootLength = if (separator == '/' || separator == '\\') volumeLength + 1 else volumeLength
    val root = path.take(rootLength)
    return buildList {
        if (root.isNotEmpty()) add(sessionFolderName(root) to root)
        for (part in folderComponent.findAll(path, startIndex = rootLength)) {
            add(part.value to path.take(part.range.last + 1))
        }
    }
}
