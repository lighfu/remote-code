package dev.remotecode.ui.chat

data class TerminalSpan(val start: Int, val end: Int, val foreground: Int?, val background: Int?, val bold: Boolean)
data class TerminalText(val text: String, val spans: List<TerminalSpan>)

private val ansiColors = intArrayOf(0x242424, 0xD74B4B, 0x62AA55, 0xC69C3B, 0x5A8FDE, 0xB36ED5, 0x42A8AD, 0xC8C8C8, 0x808080, 0xFF7777, 0x9DD78C, 0xF2D27A, 0x91B7F2, 0xD5A0F0, 0x88D6D9, 0xFFFFFF)
private fun terminalColor(index: Int): Int? =
    ansiColors.getOrNull(index) ?: if (index in 16..255) extendedTerminalColor(index) else null

private val terminalColorLevels = intArrayOf(0, 95, 135, 175, 215, 255)

internal fun extendedTerminalColor(index: Int): Int {
    if (index >= 232) return ((8 + (index - 232) * 10) and 255) * 0x010101
    val n = index - 16
    return (terminalColorLevels[n / 36] shl 16) or (terminalColorLevels[n / 6 % 6] shl 8) or terminalColorLevels[n % 6]
}

/** SGR の色だけ残し、カーソル操作・OSC は除く。 */
fun terminalText(value: String): TerminalText {
    if ('\u001b' !in value) return TerminalText(value.replace("\r\n", "\n").replace('\r', '\n'), emptyList())
    val out = StringBuilder()
    val spans = mutableListOf<TerminalSpan>()
    var foreground: Int? = null; var background: Int? = null; var bold = false
    var from = 0
    fun flush() {
        if (out.length > from && (foreground != null || background != null || bold)) spans += TerminalSpan(from, out.length, foreground, background, bold)
        from = out.length
    }
    var i = 0
    while (i < value.length) {
        val char = value[i++]
        if (char != '\u001b') {
            if (char != '\r') out.append(char)
            else if (value.getOrNull(i) != '\n') out.append('\n')
            continue
        }
        when (value.getOrNull(i++)) {
            '[' -> {
                val start = i
                while (i < value.length && value[i] !in '@'..'~') i++
                if (value.getOrNull(i++) != 'm') continue
                flush()
                val params = value.substring(start, i - 1).split(';').map { it.toIntOrNull() ?: 0 }
                var p = 0
                while (p < params.size) when (val code = params[p++]) {
                    0 -> { foreground = null; background = null; bold = false }
                    1 -> bold = true
                    22 -> bold = false
                    39 -> foreground = null
                    49 -> background = null
                    in 30..37, in 90..97 -> foreground = ansiColors[code % 10 + if (code >= 90) 8 else 0]
                    in 40..47, in 100..107 -> background = ansiColors[code % 10 + if (code >= 100) 8 else 0]
                    38, 48 -> {
                        val mode = params.getOrNull(p++)
                        val color = when {
                            mode == 5 -> params.getOrNull(p++)?.let(::terminalColor)
                            mode == 2 && p + 2 < params.size -> {
                                val r = params[p++].coerceIn(0, 255); val g = params[p++].coerceIn(0, 255); val b = params[p++].coerceIn(0, 255)
                                (r shl 16) or (g shl 8) or b
                            }
                            else -> null
                        }
                        if (code == 38) foreground = color else background = color
                    }
                }
            }
            ']' -> {
                while (i < value.length && value[i] != '\u0007' && !(value[i] == '\u001b' && value.getOrNull(i + 1) == '\\')) i++
                if (i < value.length) i += if (value[i] == '\u0007') 1 else 2
            }
        }
    }
    flush()
    return TerminalText(out.toString(), spans)
}
