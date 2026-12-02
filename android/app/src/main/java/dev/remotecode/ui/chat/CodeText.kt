package dev.remotecode.ui.chat

data class CodeLanguage(val label: String, val family: String, val keywords: Set<String>) {
    val displayLabel: String get() = when (label) {
        "設定" -> dev.remotecode.i18n.appString(dev.remotecode.R.string.chat_language_config)
        "テキスト" -> dev.remotecode.i18n.appString(dev.remotecode.R.string.chat_language_text)
        else -> label
    }
}

private fun words(s: String) = s.split(' ').toSet()
private val cWords = words("abstract as async await base break case catch class const continue default delegate do else enum export extends false final finally for from function get if implements import in interface internal is let namespace native new null of operator override package private protected public readonly record return sealed set static struct super switch synchronized this throw throws true try type typeof using val var virtual void volatile when while yield")
private val pyWords = words("and as assert async await break class continue def del elif else except False finally for from global if import in is lambda None nonlocal not or pass raise return True try while with yield")
private val sqlWords = words("select from where join left right inner outer on as and or not null true false insert into values update set delete create alter drop table index primary key references distinct group by order asc desc having limit offset union all case when then else end begin commit rollback with")

private val plainCode = CodeLanguage("テキスト", "plain", cWords)
private val namedCodeLanguages = mapOf(
    "dockerfile" to CodeLanguage("Dockerfile", "hash", cWords),
    "makefile" to CodeLanguage("Makefile", "hash", cWords),
)
private val extensionCodeLanguages = buildMap<String, CodeLanguage> {
    fun add(extensions: String, label: String, family: String = "c", keywords: Set<String> = cWords) {
        val language = CodeLanguage(label, family, keywords)
        extensions.split(' ').forEach { put(it, language) }
    }

    add("ts mts cts", "TypeScript")
    add("tsx", "TSX")
    add("js mjs cjs", "JavaScript")
    add("jsx", "JSX")
    add("kt kts", "Kotlin", keywords = cWords + words("fun object companion suspend data inline reified constructor init out"))
    add("java", "Java")
    add("py pyw", "Python", "hash", pyWords)
    add("rb", "Ruby", "hash", pyWords + words("end module require unless until elsif nil true false"))
    add("rs", "Rust", keywords = cWords + words("fn mut pub impl trait match use mod crate self Self Some None"))
    add("go", "Go", keywords = cWords + words("func defer chan range select go map nil"))
    add("c h", "C")
    add("cpp cc cxx hpp", "C++")
    add("cs", "C#")
    add("swift", "Swift")
    add("dart", "Dart")
    add("php", "PHP")
    add("json jsonl ipynb", "JSON", "json", words("true false null"))
    add("yaml yml", "YAML", "hash")
    add("toml", "TOML", "hash")
    add("html htm vue svelte", "HTML", "markup")
    add("xml svg xaml", "XML", "markup")
    add("css scss sass less", "CSS")
    add("sh bash zsh", "Shell", "shell", words("if then else elif fi for in do done case esac function export local return echo"))
    add("ps1 psm1", "PowerShell", "shell", words("function param if else elseif foreach in while return switch try catch finally true false null"))
    add("bat cmd", "Batch")
    add("sql", "SQL", "dash", sqlWords)
    add("md markdown", "Markdown", "markdown")
    add("lua", "Lua", "dash", words("and break do else elseif end false for function if in local nil not or repeat return then true until while"))
    add("r", "R", "hash")
    add("ini cfg conf properties env", "設定", "hash")
}

fun codeLanguage(path: String): CodeLanguage {
    val name = path.replace('\\', '/').substringAfterLast('/').lowercase()
    return extensionCodeLanguages[name.substringAfterLast('.', "")] ?: namedCodeLanguages[name] ?: plainCode
}

internal fun codeColumns(text: String, tabWidth: Int, limit: Int = Int.MAX_VALUE): Int =
    (0 until minOf(text.length, limit)).sumOf { index ->
        val character = text[index]
        when {
            character == '\t' -> tabWidth
            character >= '\u2e80' -> 2
            else -> 1
        }
    }

enum class CodeInk { Keyword, String, Comment, Number, Type, Property, Command, Variable, Flag, Operator }
data class CodeToken(val start: Int, val end: Int, val ink: CodeInk)
data class CodeLine(val text: String, val tokens: List<CodeToken>)

fun sourceLines(text: String): List<String> = text.replace("\r\n", "\n").replace('\r', '\n').let {
    if (it.isEmpty()) emptyList() else it.removeSuffix("\n").split('\n')
}

/** 行をまたぐコメント・文字列の状態を引き継ぐ。 */
fun highlightCode(text: String, language: CodeLanguage): List<CodeLine> = highlightCode(sourceLines(text), language)

private fun highlightCode(lines: List<String>, language: CodeLanguage): List<CodeLine> {
    if (language.family == "shell") return highlightShell(lines, language)
    var blockEnd: String? = null
    var blockInk = CodeInk.Comment
    return lines.map { line ->
        val tokens = mutableListOf<CodeToken>()
        var i = 0
        fun token(end: Int, ink: CodeInk) { tokens += CodeToken(i, end, ink); i = end }
        while (i < line.length) {
            if (language.family == "plain") break
            val continuing = blockEnd != null
            val close = blockEnd ?: when {
                language.family == "markup" && line.startsWith("<!--", i) -> "-->"
                language.family == "c" && line.startsWith("/*", i) -> "*/"
                language.label == "PowerShell" && line.startsWith("<#", i) -> "#>"
                language.label == "Lua" && line.startsWith("--[[", i) -> "]]"
                else -> null
            }
            if (close != null) {
                val end = line.indexOf(close, if (continuing) i else i + 2)
                if (!continuing) blockInk = CodeInk.Comment
                blockEnd = close.takeIf { end < 0 }
                token(if (end < 0) line.length else end + close.length, blockInk)
                continue
            }
            val c = line[i]
            if ((language.family == "hash" && c == '#') ||
                (language.family == "c" && line.startsWith("//", i)) ||
                (language.family == "dash" && line.startsWith("--", i))) {
                token(line.length, CodeInk.Comment)
            } else if (language.family == "markdown" && (c == '#' || line.startsWith("```", i))) {
                token(line.length, CodeInk.Keyword)
            } else if (c == '"' || c == '\'' || (c == '`' && language.family != "markup")) {
                val triple = (language.label == "Python" || language.label == "Kotlin") && line.startsWith("$c$c$c", i)
                val delimiter = if (triple) "$c$c$c" else c.toString()
                var end = i + delimiter.length
                var found = false
                while (end < line.length) {
                    if (line[end] == '\\') { end += 2; continue }
                    if (line.startsWith(delimiter, end)) { end += delimiter.length; found = true; break }
                    end++
                }
                if (!found && (triple || c == '`')) { blockEnd = delimiter; blockInk = CodeInk.String }
                token(end.coerceAtMost(line.length), CodeInk.String)
            } else if (c.isDigit() && (i == 0 || !line[i - 1].isLetterOrDigit())) {
                var end = i + 1
                while (end < line.length && (line[end].isLetterOrDigit() || line[end] in "._")) end++
                token(end, CodeInk.Number)
            } else if (c.isLetter() || c == '_' || c == '$') {
                var end = i + 1
                while (end < line.length && (line[end].isLetterOrDigit() || line[end] in "_$")) end++
                val word = line.substring(i, end)
                val ink = when {
                    word in language.keywords || (language.label == "SQL" && word.lowercase() in language.keywords) -> CodeInk.Keyword
                    language.family == "markup" -> CodeInk.Property
                    line.getOrNull((end until line.length).firstOrNull { !line[it].isWhitespace() } ?: line.length) == ':' -> CodeInk.Property
                    c.isUpperCase() -> CodeInk.Type
                    else -> null
                }
                if (ink != null) token(end, ink) else i = end
            } else i++
        }
        CodeLine(line, tokens)
    }
}

data class DiffLine(val text: String, val kind: Char, val old: Int? = null, val new: Int? = null)

private val diffHunkHeader = Regex("^@@ -(\\d+)(?:,(\\d+))? \\+(\\d+)(?:,(\\d+))? @@.*")

internal data class DiffCodeRow(val line: DiffLine, val code: CodeLine)
internal data class DiffCodeDocument(val rows: List<DiffCodeRow>, val totalLines: Int)

/** Color each side separately so an opening comment on a deleted line cannot color an addition. */
internal fun highlightDiff(text: String, path: String, maxLines: Int = Int.MAX_VALUE): DiffCodeDocument {
    require(maxLines >= 0) { "Requested element count $maxLines is less than zero." }
    val rows = ArrayList<DiffCodeRow>()
    var oldPath = path
    var newPath = path
    var start = 0
    fun colorSide(path: String, change: Char) {
        val language = codeLanguage(path)
        if (language.family == "plain") return
        val indices = (start until rows.size).filter { rows[it].line.kind == ' ' || rows[it].line.kind == change }
        if (indices.isEmpty()) return
        val code = highlightCode(indices.map { rows[it].line.text }, language)
        for ((index, row) in indices.withIndex()) rows[row] = rows[row].copy(code = code[index])
    }
    fun flush() {
        if (start == rows.size) return
        colorSide(oldPath, '-')
        colorSide(newPath, '+')
    }
    val totalLines = visitDiff(text, maxLines) { line, _ ->
        val header = line.text
        // The marker describes the preceding line. Keep multiline syntax across it.
        if (line.kind == '@' && !header.startsWith("\\ ")) {
            flush()
            when {
                header.startsWith("── ") -> {
                    oldPath = fileChangePath(header.removePrefix("── "))
                    newPath = oldPath
                }
                header.startsWith("diff --git ") -> {
                    val paths = header.removePrefix("diff --git ")
                    val split = Regex("""\s+"?b/""").find(paths)
                    oldPath = split?.let { paths.take(it.range.first).trim('"') } ?: path
                    newPath = split?.let { paths.drop(it.range.last + 1).trim('"') } ?: oldPath
                }
                header.startsWith("--- ") -> oldPath = header.drop(4).substringBefore('\t').trim('"')
                header.startsWith("+++ ") -> newPath = header.drop(4).substringBefore('\t').trim('"')
            }
            start = rows.size + 1
        }
        rows.add(DiffCodeRow(line, CodeLine(line.text, emptyList())))
    }
    flush()
    return DiffCodeDocument(rows, totalLines)
}

// The gutter anchors an empty new range to the following line.
internal fun visitDiff(text: String, maxLines: Int = Int.MAX_VALUE, visit: (DiffLine, newHunkAnchor: Int) -> Unit): Int {
    var old: Int? = null
    var new: Int? = null
    var inHunk = false
    var untilOld = 0L
    var untilNew = 0L
    var totalLines = 0
    for (line in text.lineSequence()) {
        if (totalLines++ >= maxLines) continue
        val header = if (line.startsWith("@@ ")) diffHunkHeader.find(line) else null
        val match = header?.takeIf { it.range.last == line.lastIndex }
        val newStart = header?.groupValues?.get(3)?.toIntOrNull()
        val kind = line.firstOrNull()
        val fileHeader = (line.startsWith("+++ ") || line.startsWith("--- ")) &&
            (!inHunk || (old?.toLong() == untilOld && new?.toLong() == untilNew))
        val row = when {
            match != null -> {
                old = match.groupValues[1].toIntOrNull(); new = newStart; inHunk = true
                untilOld = (old ?: 0).toLong() + (match.groupValues[2].toIntOrNull() ?: 1)
                untilNew = (new ?: 0).toLong() + (match.groupValues[4].toIntOrNull() ?: 1)
                DiffLine(line, '@')
            }
            kind == '\\' -> DiffLine(line, '@')
            !fileHeader && kind != null && kind in "+- " -> {
                val diff = DiffLine(line.drop(if (!inHunk && line.getOrNull(1) == ' ') 2 else 1), kind,
                    old = old.takeUnless { kind == '+' }, new = new.takeUnless { kind == '-' })
                if (kind != '+') old = old?.plus(1)
                if (kind != '-') new = new?.plus(1)
                diff
            }
            else -> {
                val sign = if (line.startsWith("── ")) legacyFileChangeSign(line.removePrefix("── ")) else null
                old = if (sign == '-') 1 else null
                new = if (sign == '+') 1 else null
                inHunk = false
                DiffLine(line, '@')
            }
        }
        val anchor = (newStart ?: 0) + if (header?.groupValues?.get(4) == "0") 1 else 0
        visit(row, anchor)
    }
    return totalLines
}
