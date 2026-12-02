package dev.remotecode.ui.terminal

import dev.remotecode.R

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import android.content.Context
import android.os.Handler
import android.os.Looper
import android.widget.Toast
import androidx.annotation.StringRes
import androidx.compose.foundation.background
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.Send
import androidx.compose.material.icons.rounded.MoreVert
import androidx.compose.material.icons.rounded.PowerSettingsNew
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import dev.remotecode.ui.common.ActionMenu
import dev.remotecode.ui.common.ActionMenuItem
import androidx.compose.material3.FilledIconButton
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.IconButtonDefaults
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.AppJson
import dev.remotecode.data.TerminalInfo
import dev.remotecode.data.str
import dev.remotecode.ui.chat.extendedTerminalColor
import dev.remotecode.ui.chat.ConversationRenameDialog
import dev.remotecode.ui.chat.JumpToNewestButton
import dev.remotecode.ui.common.ConfirmationDialog
import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.ui.common.TextButtonDialog
import dev.remotecode.ui.common.copyPlainText
import dev.remotecode.ui.common.hapticArea
import dev.remotecode.ui.common.rememberHaptics
import dev.remotecode.ui.common.launchSnackbarRequest
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonObjectBuilder
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener

/** 色: -1 は既定、0〜255 は色番号、0x1000000 以上は RGB。 */
private data class Run(val text: String, val fg: Int = -1, val bg: Int = -1, val flags: Int = 0)

private typealias Line = List<Run>

private fun parseLine(a: JsonArray): Line = a.map { r ->
    val x = r.jsonArray
    if (x.size == 1) Run(x[0].jsonPrimitive.content) else Run(x[0].jsonPrimitive.content, x[1].jsonPrimitive.int, x[2].jsonPrimitive.int, x[3].jsonPrimitive.int)
}

private val DarkAnsi = longArrayOf(
    0xFF3B3B3B, 0xFFF2777A, 0xFF8CCF7E, 0xFFE5C76B, 0xFF6CB6FF, 0xFFD69CF0, 0xFF6CD4CF, 0xFFCFCFCF,
    0xFF7A7A7A, 0xFFFF9C9F, 0xFFA8E890, 0xFFFFE08A, 0xFF96CCFF, 0xFFE8B8FF, 0xFF8EEAE5, 0xFFFFFFFF,
)
private val LightAnsi = longArrayOf(
    0xFF2E2E2E, 0xFFC4262B, 0xFF2F7D32, 0xFF8A6A00, 0xFF1F5FBF, 0xFF8A3FB0, 0xFF0F7B7B, 0xFF6E6E6E,
    0xFF5A5A5A, 0xFFE0383E, 0xFF3C9A40, 0xFFA88200, 0xFF2F76E0, 0xFFA552CC, 0xFF149494, 0xFF1A1A1A,
)

private fun xtermColor(n: Int, dark: Boolean): Color = Color(when {
    n >= 0x1000000 -> 0xFF000000 or (n and 0xFFFFFF).toLong()
    n < 16 -> (if (dark) DarkAnsi else LightAnsi)[n]
    else -> 0xFF000000 or extendedTerminalColor(n).toLong()
})

private class Palette(val dark: Boolean, val fg: Color, val bg: Color, val cursorFg: Color, val cursorBg: Color)

private fun annotate(line: Line, cursorX: Int?, p: Palette): AnnotatedString = buildAnnotatedString {
    fun styleOf(r: Run): SpanStyle {
        val text = if (r.fg == -1) p.fg else xtermColor(r.fg, p.dark)
        val background = if (r.bg == -1) Color.Unspecified else xtermColor(r.bg, p.dark)
        val inverse = r.flags and 8 != 0
        val fg = if (inverse) background.takeUnless { it == Color.Unspecified } ?: p.bg else text
        return SpanStyle(
            color = if (r.flags and 16 != 0) fg.copy(alpha = 0.6f) else fg,
            background = if (inverse) text else background,
            fontWeight = if (r.flags and 1 != 0) FontWeight.Bold else null,
            fontStyle = if (r.flags and 2 != 0) FontStyle.Italic else null,
            textDecoration = if (r.flags and 4 != 0) TextDecoration.Underline else null,
        )
    }
    for (run in line) withStyle(styleOf(run)) { append(run.text) }
    if (cursorX != null && cursorX >= 0) {
        if (cursorX >= length) {
            append(" ".repeat(cursorX - length))
            append(' ')
        }
        addStyle(SpanStyle(color = p.cursorFg, background = p.cursorBg), cursorX, cursorX + 1)
    }
}

/** appSeq はアプリケーションカーソルモード用。 */
private data class Key(val label: String, val seq: String, val appSeq: String = seq, val interruptsHost: Boolean = false)

private val Keys = listOf(
    Key("Esc", "\u001b"),
    Key("Tab", "\t"),
    Key("Ctrl+C", "\u0003", interruptsHost = true),
    Key("↑", "\u001b[A", "\u001bOA"),
    Key("↓", "\u001b[B", "\u001bOB"),
    Key("←", "\u001b[D", "\u001bOD"),
    Key("→", "\u001b[C", "\u001bOC"),
    Key("Enter", "\r"),
    Key("Ctrl+D", "\u0004", interruptsHost = true),
    Key("Ctrl+Z", "\u001a", interruptsHost = true),
    Key("Ctrl+L", "\u000c"),
    Key("Home", "\u001b[H", "\u001bOH"),
    Key("End", "\u001b[F", "\u001bOF"),
    Key("PgUp", "\u001b[5~"),
    Key("PgDn", "\u001b[6~"),
    Key("y", "y"),
    Key("n", "n"),
)

private data class TerminalDisplay(val cursor: Pair<Int, Int>, val appCursor: Boolean, val columns: Int)

private class TerminalConnection(private val main: Handler) {
    var socket: WebSocket? = null
    var size: Pair<Int, Int>? = null
        set(value) { field = value; sendSize() }

    fun send(type: String, fields: JsonObjectBuilder.() -> Unit = {}): Boolean = socket?.send(
        buildJsonObject { put("type", type); fields() }.toString(),
    ) == true

    fun sendSize() {
        val (cols, rows) = size ?: return
        send("resize") { put("cols", cols); put("rows", rows) }
    }

    fun post(owner: WebSocket, delay: Long = 0L, update: () -> Unit) {
        main.postDelayed({ if (socket === owner) update() }, delay)
    }
}

internal val TerminalInfo.isExternal: Boolean get() = kind == "external"

@Composable
internal fun TerminalTitle(title: String, subtitle: String?, truncateTitle: Boolean = false) {
    Column {
        Text(title, maxLines = if (truncateTitle) 1 else Int.MAX_VALUE, overflow = if (truncateTitle) TextOverflow.Ellipsis else TextOverflow.Clip)
        if (subtitle != null) Text(subtitle, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.StartEllipsis)
    }
}

@Composable
private fun TerminalNote(@StringRes label: Int, color: Color, modifier: Modifier = Modifier) {
    Text(stringResource(label), modifier, color = color, style = MaterialTheme.typography.bodySmall)
}

@Composable
fun TerminalScreen(id: String, onBack: () -> Unit) {
    val context = LocalContext.current
    val api = RemoteCodeApp.instance.repository.api
    val scope = rememberCoroutineScope()
    val haptics = rememberHaptics()
    val snackbar = remember { SnackbarHostState() }
    val prefs = remember { context.getSharedPreferences("terminal", Context.MODE_PRIVATE) }
    val scheme = MaterialTheme.colorScheme
    val dark = isSystemInDarkTheme()
    val palette = remember(scheme, dark) { Palette(dark, scheme.onSurface, scheme.surfaceContainerLowest, scheme.onPrimary, scheme.primary) }

    val lines = remember { mutableStateListOf<Line>() }
    var display by remember { mutableStateOf<TerminalDisplay?>(null) }
    val columns by remember { derivedStateOf { display?.columns } }
    var info by remember { mutableStateOf<TerminalInfo?>(null) }
    var connected by remember { mutableStateOf(false) }
    var exited by remember { mutableStateOf<Int?>(null) }
    var fontSize by remember { mutableIntStateOf(prefs.getInt("fontSize", 12)) }
    var input by remember { mutableStateOf("") }
    val menu = remember { mutableStateOf(false) }
    var renaming by remember { mutableStateOf(false) }
    var confirmKill by remember { mutableStateOf(false) }
    // ホスト端末の停止キーは確認する。
    var confirmKey by remember { mutableStateOf<Key?>(null) }
    val external = info?.isExternal == true || id.startsWith("ext-")
    val list = rememberLazyListState()
    val atBottom by remember { derivedStateOf { !list.canScrollForward } }
    var follow by remember { mutableStateOf(true) }
    LaunchedEffect(atBottom, list.isScrollInProgress) { if (list.isScrollInProgress) follow = atBottom }

    val connection = remember { TerminalConnection(Handler(Looper.getMainLooper())) }

    fun send(data: String) {
        if (!connection.send("input") { put("data", data) }) {
            scope.launchSnackbarRequest(snackbar, R.string.screen_terminal_001) { api.terminalWrite(id, data) }
        }
    }

    fun screenUpdate(m: JsonObject): () -> Unit {
        val reset = m["reset"]?.jsonPrimitive?.booleanOrNull == true
        val drop = m["drop"]?.jsonPrimitive?.intOrNull ?: 0
        val from = m["from"]?.jsonPrimitive?.intOrNull ?: 0
        val newLines = m["lines"]?.jsonArray?.map { parseLine(it.jsonArray) }.orEmpty()
        val cur = m["cursor"]?.jsonArray?.let { it[0].jsonPrimitive.int to it[1].jsonPrimitive.int }
        val app = m["appCursor"]?.jsonPrimitive?.booleanOrNull == true
        val cols = m["cols"]?.jsonPrimitive?.intOrNull ?: 0
        return apply@{
            if (reset) lines.clear()
            if (drop > 0) lines.removeRange(0, drop.coerceAtMost(lines.size))
            if (from !in 0..lines.size) {
                connection.send("resync")
                return@apply
            }
            lines.removeRange(from, lines.size)
            lines.addAll(newLines)
            display = TerminalDisplay(cur ?: display?.cursor ?: (0 to 0), app, cols)
        }
    }

    DisposableEffect(id) {
        val listener = object : WebSocketListener() {
            fun connect() { connection.socket = api.openSocket("/api/terminals/$id/ws", this) }

            override fun onOpen(webSocket: WebSocket, response: Response) {
                connection.post(webSocket) { connected = true; connection.sendSize() }
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                val m = runCatching { AppJson.parseToJsonElement(text).jsonObject }.getOrNull() ?: return
                val update: () -> Unit = when (m.str("type")) {
                    "screen" -> screenUpdate(m)
                    "info" -> m["info"]?.let { runCatching { AppJson.decodeFromJsonElement(TerminalInfo.serializer(), it) }.getOrNull() }.let { i ->
                        fun() {
                            info = i
                            if (i?.claudeSessionList == true && !i.alive) exited = i.exitCode ?: -1
                        }
                    }
                    "exit" -> fun() { exited = m["code"]?.jsonPrimitive?.intOrNull ?: -1 }
                    "error" -> fun() {
                        scope.launch { snackbar.showSnackbar(m.str("message") ?: appString(R.string.screen_terminal_002)) }
                    }
                    else -> return
                }
                connection.post(webSocket, update = update)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) = lost(webSocket)
            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) = lost(webSocket)

            private fun lost(socket: WebSocket) = connection.post(socket) {
                connected = false
                if (exited == null) connection.post(socket, delay = 2000) {
                    if (exited == null) connect()
                }
            }
        }
        listener.connect()
        onDispose {
            connection.socket?.close(1000, null)
            connection.socket = null
        }
    }

    LaunchedEffect(lines.size, display?.cursor ?: (0 to 0)) {
        if (follow && lines.isNotEmpty()) list.scrollToItem(lines.size - 1)
    }

    fun submit() {
        haptics.tick()
        send(input.replace("\r\n", "\n").replace("\n", "\r") + "\r")
        input = ""
        follow = true
    }

    val acceptsInput = exited == null
    BackScaffold(
        onBack, R.string.screen_terminal_006, snackbar = snackbar,
        title = {
            val status = when {
                exited != null -> appString(R.string.screen_terminal_004, exited)
                !connected -> appString(R.string.screen_terminal_005)
                else -> info?.cwd.orEmpty()
            }
            TerminalTitle(info?.title ?: appString(R.string.screen_terminal_003), status, truncateTitle = true)
        },
        actions = {
            IconButton(onClick = { confirmKill = true }, enabled = acceptsInput) { Icon(Icons.Rounded.PowerSettingsNew, stringResource(R.string.screen_terminal_007), tint = if (acceptsInput) scheme.error else scheme.onSurfaceVariant) }
            Box {
                IconButton(onClick = { menu.value = true }) { Icon(Icons.Rounded.MoreVert, stringResource(R.string.screen_terminal_008)) }
                menu.ActionMenu(hapticArea()) {
                    listOf(R.string.screen_terminal_009 to true, R.string.screen_terminal_010 to false).forEach { (label, larger) ->
                        menu.ActionMenuItem(stringResource(label), closeOnClick = false) {
                            fontSize = if (larger) (fontSize + 1).coerceAtMost(22) else (fontSize - 1).coerceAtLeast(7)
                            prefs.edit().putInt("fontSize", fontSize).apply()
                        }
                    }
                    menu.ActionMenuItem(stringResource(R.string.screen_terminal_011)) {
                        val text = lines.joinToString("\n") { l -> l.joinToString("") { it.text }.trimEnd() }.trimEnd()
                        context.copyPlainText("terminal", text)
                        Toast.makeText(context, appString(R.string.screen_terminal_012), Toast.LENGTH_SHORT).show()
                    }
                    if (!external) menu.ActionMenuItem(stringResource(R.string.screen_terminal_013)) { renaming = true }
                }
            }
        },
    ) { pad ->
        Column(Modifier.padding(pad).fillMaxSize().imePadding()) {
            if (info?.self == true) {
                TerminalNote(
                    R.string.screen_terminal_014, scheme.onTertiaryContainer,
                    modifier = Modifier.fillMaxWidth().padding(horizontal = 8.dp).padding(bottom = 6.dp)
                        .background(scheme.tertiaryContainer, RoundedCornerShape(12.dp)).padding(horizontal = 12.dp, vertical = 8.dp),
                )
            }
            Surface(
                color = palette.bg,
                shape = RoundedCornerShape(20.dp),
                modifier = Modifier.weight(1f).fillMaxWidth().padding(horizontal = 8.dp),
            ) {
                val measurer = rememberTextMeasurer()
                val density = LocalDensity.current
                val style = TextStyle(fontFamily = FontFamily.Monospace, fontSize = fontSize.sp, lineHeight = (fontSize * 1.25f).sp, color = palette.fg)
                BoxWithConstraints(Modifier.fillMaxSize().padding(horizontal = 10.dp, vertical = 8.dp)) {
                    val hScroll = rememberScrollState()
                    val cell = measurer.measure("MMMMMMMMMM", style).size.width / 10f
                    val lineH = with(density) { style.lineHeight.toPx() }
                    val cols = (constraints.maxWidth / cell).toInt().coerceAtLeast(20)
                    val rows = (constraints.maxHeight / lineH).toInt().coerceAtLeast(5)
                    LaunchedEffect(cols, rows) {
                        delay(150)
                        connection.size = cols to rows
                    }
                    val visibleColumns = columns
                    if (visibleColumns == null) {
                        LoadingIndicator(Modifier.align(Alignment.Center))
                    } else {
                        // 外部端末はリサイズできないため横スクロールする。
                        val contentW = with(density) { maxOf(constraints.maxWidth.toFloat(), visibleColumns * cell).toDp() }
                        SelectionContainer {
                            LazyColumn(state = list, modifier = Modifier.fillMaxHeight().horizontalScroll(hScroll).width(contentW)) {
                                items(lines.size) { i ->
                                    val (cx, cy) = display?.cursor ?: (0 to 0)
                                    Text(
                                        annotate(lines[i], if (i == cy && exited == null) cx else null, palette),
                                        style = style,
                                        softWrap = false,
                                        maxLines = 1,
                                    )
                                }
                            }
                        }
                    }
                    if (!atBottom && visibleColumns != null) {
                        JumpToNewestButton(R.string.screen_terminal_015, Modifier.align(Alignment.BottomEnd).padding(4.dp)) {
                            follow = true
                            scope.launch { if (lines.isNotEmpty()) list.animateScrollToItem(lines.size - 1) }
                        }
                    }
                }
            }
            Row(
                Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).padding(horizontal = 8.dp, vertical = 6.dp),
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Keys.forEach { k ->
                    FilledTonalButton(
                        onClick = {
                            haptics.tick(); follow = true
                            if (info?.self == true && k.interruptsHost) confirmKey = k else send(if (display?.appCursor == true) k.appSeq else k.seq)
                        },
                        enabled = acceptsInput,
                        shapes = ButtonDefaults.shapes(),
                        contentPadding = PaddingValues(horizontal = 14.dp),
                        modifier = Modifier.height(36.dp),
                    ) { Text(k.label, fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.labelLarge) }
                }
            }
            if (info?.claudeSessionList == true && info?.alive == true && acceptsInput) {
                Row(
                    Modifier.fillMaxWidth().padding(start = 12.dp, end = 8.dp),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    TerminalNote(R.string.claude_session_terminal_hint, scheme.onSurfaceVariant, Modifier.weight(1f))
                    TextButton(
                        enabled = connected && columns != null && input.isEmpty(),
                        onClick = { if (input.isEmpty()) input = "/list-agents" },
                    ) { Text(stringResource(R.string.claude_session_terminal_fill_command)) }
                }
            }
            Row(
                Modifier.fillMaxWidth().padding(start = 12.dp, end = 8.dp, bottom = 8.dp).navigationBarsPadding(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                OutlinedTextField(
                    value = input,
                    onValueChange = { input = it },
                    modifier = Modifier.weight(1f),
                    placeholder = { Text(stringResource(R.string.screen_terminal_016)) },
                    textStyle = MaterialTheme.typography.bodyMedium.copy(fontFamily = FontFamily.Monospace),
                    shape = RoundedCornerShape(24.dp),
                    maxLines = 4,
                    enabled = acceptsInput,
                    keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send, autoCorrectEnabled = false),
                    keyboardActions = KeyboardActions(onSend = { submit() }),
                )
                FilledIconButton(
                    onClick = ::submit,
                    enabled = acceptsInput,
                    shapes = IconButtonDefaults.shapes(),
                    modifier = Modifier.size(52.dp),
                ) { Icon(Icons.AutoMirrored.Rounded.Send, stringResource(R.string.screen_terminal_017)) }
            }
        }
    }

    if (renaming) ConversationRenameDialog(
        info?.title.orEmpty(), R.string.screen_terminal_013, R.string.screen_terminal_019, R.string.screen_terminal_020,
        onDismiss = { renaming = false }, requireNonBlank = true,
    ) { name ->
        val n = name.trim()
        scope.launchSnackbarRequest(snackbar, R.string.screen_terminal_018, onSuccess = { info = info?.copy(title = n) }) { api.terminalRename(id, n) }
    }
    confirmKey?.let { k ->
        ConfirmationDialog(
            stringResource(R.string.screen_terminal_021, k.label), stringResource(R.string.screen_terminal_017), stringResource(R.string.screen_terminal_020),
            onDismiss = { confirmKey = null }, onConfirm = { confirmKey = null; send(k.seq) },
        ) { Text(stringResource(R.string.screen_terminal_022)) }
    }
    if (confirmKill) {
        fun kill(scopeName: String) {
            confirmKill = false
            scope.launchSnackbarRequest(snackbar, R.string.screen_terminal_026, onReject = haptics::reject, onSuccess = { n ->
                haptics.confirm()
                snackbar.showSnackbar(appString(when {
                    scopeName == "terminal" -> R.string.screen_terminal_023
                    n == 0 -> R.string.screen_terminal_024
                    else -> R.string.screen_terminal_025
                }))
            }) { api.terminalKill(id, scopeName) }
        }
        TextButtonDialog(
            onDismiss = { confirmKill = false }, title = stringResource(R.string.screen_terminal_007),
            modifier = hapticArea(), confirmLabel = R.string.screen_terminal_020,
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                Text(stringResource(R.string.screen_terminal_027))
                if (info?.self == true) TerminalNote(R.string.screen_terminal_028, scheme.error)
                FilledTonalButton(onClick = { kill("command") }, shapes = ButtonDefaults.shapes(), modifier = Modifier.fillMaxWidth()) {
                    Text(stringResource(R.string.screen_terminal_029))
                }
                Button(
                    onClick = { kill("terminal") },
                    shapes = ButtonDefaults.shapes(),
                    colors = ButtonDefaults.buttonColors(containerColor = scheme.error, contentColor = scheme.onError),
                    modifier = Modifier.fillMaxWidth(),
                ) { Text(stringResource(R.string.screen_terminal_030)) }
                if (external) TerminalNote(R.string.screen_terminal_031, scheme.onSurfaceVariant)
            }
        }
    }
}
