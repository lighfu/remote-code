package dev.remotecode.ui.chat

import dev.remotecode.R
import dev.remotecode.i18n.appString
import dev.remotecode.i18n.localizedApprovalLabel
import dev.remotecode.i18n.localizedServerMessage
import androidx.compose.ui.res.stringResource

import androidx.compose.animation.animateContentSize
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Block
import androidx.compose.material.icons.rounded.Bolt
import androidx.compose.material.icons.rounded.Build
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.Checklist
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.EditNote
import androidx.compose.material.icons.rounded.Error
import androidx.compose.material.icons.rounded.ErrorOutline
import androidx.compose.material.icons.rounded.Extension
import androidx.compose.material.icons.rounded.HelpOutline
import androidx.compose.material.icons.rounded.History
import androidx.compose.material.icons.rounded.Image
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.Language
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Shield
import androidx.compose.material.icons.rounded.SmartToy
import androidx.compose.material.icons.rounded.TaskAlt
import androidx.compose.material.icons.rounded.Terminal
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CardColors
import androidx.compose.material3.Checkbox
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.MutableState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import com.mikepenz.markdown.m3.Markdown
import com.mikepenz.markdown.m3.markdownTypography
import com.mikepenz.markdown.model.rememberMarkdownState
import dev.remotecode.data.ApprovalOption
import dev.remotecode.data.Entry
import dev.remotecode.data.ToolWrapPreferences
import dev.remotecode.data.crossSessionMessage
import dev.remotecode.data.attachedFileText
import dev.remotecode.data.isAgentTool
import dev.remotecode.data.projectFileSize
import dev.remotecode.ui.common.EntryMedia
import dev.remotecode.ui.common.rememberHaptics
import dev.remotecode.data.Question
import dev.remotecode.ui.theme.Extra
import dev.remotecode.ui.theme.ChatFont
import dev.remotecode.ui.theme.Mono

/** choice と answers はどちらか一方を渡す。 */
typealias Responder = (requestId: String, choice: String?, answers: Map<String, List<String>>?) -> Unit

data class Display(
    val thinking: String = "full",
    val toolDetail: Boolean = true,
    val toolWrap: ToolWrapPreferences = ToolWrapPreferences(),
)

/** null なら巻き戻し不可。 */
val LocalRewind = androidx.compose.runtime.staticCompositionLocalOf<((Entry) -> Unit)?> { null }

val LocalDeliverNow = androidx.compose.runtime.staticCompositionLocalOf<(() -> Unit)?> { null }

/** 最後の未回答の箱だけ返信できる。 */
class NextStep(val activeId: String?, val reply: (String) -> Unit)

val LocalNextStep = androidx.compose.runtime.compositionLocalOf<NextStep?> { null }

internal class ChatEntryRenderer(val display: Display, val children: Map<String, List<Entry>>, val respond: Responder)

@Composable
internal fun ChatEntryRenderer.EntryView(e: Entry, modifier: Modifier = Modifier) {
    Box(modifier.fillMaxWidth().padding(horizontal = 14.dp, vertical = 4.dp)) {
        when (e.kind) {
            "user" -> {
                val cross = e.crossSessionMessage()
                if (cross != null) CrossSessionCard(cross) else UserBubble(e)
            }
            "assistant" -> AssistantText(e)
            "skill" -> SkillContentCard(e)
            "thinking" -> ThinkingView(e, display.thinking)
            "tool" -> when {
                e.tool == "wrap_up" -> NextStepCard(e)
                e.tool == "Widget" && !e.html.isNullOrBlank() -> WidgetCard(e)
                e.tool == "Artifact" -> ArtifactCard(e)
                e.isAgentTool -> AgentCard(e)
                else -> ToolCard(e, display.toolWrap, detailed = display.toolDetail)
            }
            "approval" -> ApprovalCard(e, respond, wrapInput = display.toolWrap.input)
            "question" -> QuestionCard(e, respond)
            "result" -> ResultChip(e)
            else -> SystemLine(e)
        }
    }
}

@Composable
private fun SkillContentCard(e: Entry) {
    Card(
        modifier = Modifier.fillMaxWidth(),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerHigh),
    ) {
        Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Icon(Icons.Rounded.Extension, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
                Column {
                    Text(stringResource(R.string.chat_skill_loaded), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary)
                    e.title?.takeIf { it.isNotBlank() }?.let { title ->
                        Text(title, style = MaterialTheme.typography.titleSmall)
                    }
                }
            }
            MarkdownText(e.text.orEmpty())
            EntryMedia(e.media, e.videos)
        }
    }
}

@Composable
private fun UserBubble(e: Entry) {
    val content = remember(e.text) { attachedFileText(e.text.orEmpty()) }
    val uriHandler = LocalUriHandler.current
    val queued = e.status == "queued"
    val rewind = if (queued) null else LocalRewind.current
    val deliverNow = if (queued) LocalDeliverNow.current else null
    var actions by remember { mutableStateOf(false) }
    val haptics = rememberHaptics()
    Column(Modifier.fillMaxWidth(), horizontalAlignment = Alignment.End) {
        Surface(
            color = MaterialTheme.colorScheme.primaryContainer,
            contentColor = MaterialTheme.colorScheme.onPrimaryContainer,
            shape = RoundedCornerShape(topStart = 24.dp, topEnd = 24.dp, bottomStart = 24.dp, bottomEnd = 8.dp),
            modifier = Modifier.widthIn(max = 330.dp)
                .then(if (queued) Modifier.alpha(0.6f) else Modifier)
                .then(if (rewind != null || deliverNow != null) Modifier.clickable { haptics.context(); actions = !actions } else Modifier),
        ) {
            Column(Modifier.padding(horizontal = 16.dp, vertical = 11.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                if (!e.title.isNullOrBlank()) {
                    Text(localizedServerMessage(e.title), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onPrimaryContainer.copy(alpha = 0.7f))
                }
                if (e.hasAttachedMedia) {
                    EntryMedia(e.media, e.videos)
                } else if ((e.images ?: 0) > 0) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Icon(Icons.Rounded.Image, null, Modifier.size(16.dp))
                        Spacer(Modifier.size(4.dp))
                        Text(stringResource(R.string.chat_entry_views_032, e.images ?: 0), style = MaterialTheme.typography.labelMedium)
                    }
                }
                if (content.text.isNotBlank()) {
                    ChatSelectionContainer { Text(content.text, style = MaterialTheme.typography.bodyLarge.copy(fontFamily = ChatFont)) }
                }
                content.files.forEach { file ->
                    Surface(
                        onClick = { uriHandler.openUri("file://" + (if (file.path.startsWith('/')) "" else "/") + android.net.Uri.encode(file.path, "/:")) },
                        shape = RoundedCornerShape(12.dp),
                        color = MaterialTheme.colorScheme.onPrimaryContainer.copy(alpha = 0.08f),
                        contentColor = MaterialTheme.colorScheme.onPrimaryContainer,
                    ) {
                        Row(Modifier.padding(10.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            Icon(Icons.Rounded.Description, null, Modifier.size(22.dp))
                            Column(Modifier.weight(1f)) {
                                Text(file.name, style = MaterialTheme.typography.bodyMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
                                Text(
                                    projectFileSize(file.size),
                                    style = MaterialTheme.typography.labelSmall,
                                )
                            }
                        }
                    }
                }
            }
        }
        if (actions && (rewind != null || deliverNow != null)) {
            AssistChip(
                onClick = {
                    actions = false
                    if (rewind != null) rewind(e) else {
                        haptics.reject()
                        deliverNow?.invoke()
                    }
                },
                label = { Text(stringResource(if (queued) R.string.chat_entry_views_030 else R.string.chat_entry_views_031)) },
                leadingIcon = { Icon(if (queued) Icons.Rounded.Bolt else Icons.Rounded.History, null, Modifier.size(18.dp)) },
                modifier = Modifier.padding(top = 4.dp),
            )
        }
    }
}

@Composable
private fun AssistantText(e: Entry) {
    val text = e.text.orEmpty()
    val md = remember(text, e.streaming, e.media) {
        // 画像を別表示するため、本文から重複する画像記法を除く。
        val body = if (e.media.isNullOrEmpty()) text.replace(Regex("""!\[[^\]]*]\((?!\s*<?https?://)[^)]*\)"""), "")
            else text.replace(Regex("""!\[[^\]]*]\([^)]*\)"""), "")
        if (e.streaming) "$body ▍" else body
    }
    MarkdownText(md, e.media, e.videos)
}

@Composable
fun MarkdownText(text: String, media: List<String>? = null, videos: List<String>? = null) {
    val state = rememberMarkdownState(content = text, retainState = true, flavour = ChatMathFlavour)
    if (media.isNullOrEmpty() && videos.isNullOrEmpty()) return MarkdownBody(state)
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        MarkdownBody(state)
        EntryMedia(media, videos, Modifier.padding(horizontal = 4.dp))
    }
}

@Composable
private fun MarkdownBody(state: com.mikepenz.markdown.model.MarkdownState) {
    val t = MaterialTheme.typography
    val math = rememberChatMath(state, t.bodyLarge.fontSize)
    ChatSelectionContainer {
        Markdown(
            markdownState = state,
            annotator = math.annotator,
            inlineContent = math.content,
            modifier = Modifier.fillMaxWidth().padding(horizontal = 4.dp).animateContentSize(),
            typography = documentMarkdownTypography(chat = true),
            components = com.mikepenz.markdown.compose.components.markdownComponents(
                paragraph = { model -> ChatMathParagraph(model, math) },
                table = { model -> WrappingMarkdownTable(model.content, model.node, t.bodyMedium.copy(fontFamily = ChatFont)) },
            ),
        )
    }
}

@Composable
internal fun documentMarkdownTypography(chat: Boolean) = with(MaterialTheme.typography) {
    val font = if (chat) ChatFont else null
    fun TextStyle.documentFont() = if (font == null) this else copy(fontFamily = font)
    val regular = (if (chat) bodyLarge else bodyMedium).documentFont()
    val smallTitle = titleSmall.documentFont()
    markdownTypography(
        h1 = (if (chat) titleLarge else headlineSmall).documentFont(),
        h2 = (if (chat) titleMedium else titleLarge).documentFont(),
        h3 = (if (chat) titleSmall else titleMedium).documentFont(),
        h4 = smallTitle, h5 = smallTitle, h6 = smallTitle,
        text = regular, paragraph = regular, code = bodySmall.copy(fontFamily = Mono),
    )
}

fun toolIcon(tool: String?): ImageVector = when (tool) {
    in COMMAND_TOOLS -> Icons.Rounded.Terminal
    "Read" -> Icons.Rounded.Description
    in EDIT_TOOLS -> Icons.Rounded.EditNote
    "Glob", "Grep" -> Icons.Rounded.Search
    "WebFetch", "WebSearch" -> Icons.Rounded.Language
    "Agent", "AgentControl" -> Icons.Rounded.SmartToy
    "TodoWrite" -> Icons.Rounded.Checklist
    "mcp" -> Icons.Rounded.Extension
    "Skill" -> Icons.Rounded.Bolt
    "permissions" -> Icons.Rounded.Shield
    else -> Icons.Rounded.Build
}

@Composable
internal fun StatusIcon(status: String?) {
    val x = Extra.colors
    when (status) {
        "running" -> LoadingIndicator(Modifier.size(26.dp))
        "error" -> Icon(Icons.Rounded.Error, stringResource(R.string.chat_failed), Modifier.size(20.dp), tint = MaterialTheme.colorScheme.error)
        "declined" -> Icon(Icons.Rounded.Block, stringResource(R.string.chat_entry_views_029), Modifier.size(20.dp), tint = MaterialTheme.colorScheme.error)
        else -> Icon(Icons.Rounded.CheckCircle, stringResource(R.string.chat_completed), Modifier.size(20.dp), tint = x.success)
    }
}

@Composable
fun CodeBlock(text: String, maxHeight: Int = 360, maxLines: Int = Int.MAX_VALUE, tail: Boolean = false, language: CodeLanguage? = null, wrapLines: Boolean = false) {
    val colored = highlightedCode(text, language)
    val shownText = remember(colored, maxLines, tail) {
        if (maxLines == Int.MAX_VALUE) return@remember colored
        val lines = colored.text.lines()
        if (lines.size <= maxLines) return@remember colored
        val cutoff = lines.take(if (tail) lines.size - maxLines else maxLines).sumOf { it.length + 1 }
        if (tail) AnnotatedString("…\n") + colored.subSequence(cutoff, colored.length)
        else colored.subSequence(0, (cutoff - 1).coerceAtLeast(0)) + AnnotatedString("\n…")
    }
    ScrollableEntryCode(shownText, codeTextStyle(compact = true, lineHeight = 17), wrapLines, maxHeight, selection = true)
}

@Composable
internal fun ToolInputHeading(text: AnnotatedString, maxLines: Int, wrap: Boolean) {
    Text(
        text, style = MaterialTheme.typography.bodyMedium.copy(fontFamily = Mono),
        maxLines = maxLines, overflow = TextOverflow.Ellipsis, softWrap = wrap,
        modifier = if (wrap) Modifier else Modifier.horizontalScroll(rememberScrollState()),
    )
}

@Composable
private fun ResponseStatus(label: String) {
    Text(label, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

@Composable
internal fun AnimatedEntryCard(colors: CardColors, spacing: Dp = 10.dp, corner: Dp = 24.dp, content: @Composable ColumnScope.() -> Unit) {
    Card(colors = colors, shape = RoundedCornerShape(corner), modifier = Modifier.fillMaxWidth().animateContentSize()) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(spacing), content = content)
    }
}

@Composable
private fun PromptHeading(icon: ImageVector, title: String, style: TextStyle, expandTitle: Boolean = false) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Icon(icon, null, Modifier.size(22.dp))
        Spacer(Modifier.size(10.dp))
        Text(title, if (expandTitle) Modifier.weight(1f) else Modifier, style = style)
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun PromptOptions(options: List<ApprovalOption>, sent: MutableState<Boolean>, approval: Boolean = false, onChoose: (String) -> Unit) {
    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        options.forEachIndexed { index, option ->
            val app = if (approval) null else appActions[option.id]
            val fallback = option.label.ifBlank { option.id }
            val label = if (approval) localizedApprovalLabel(option) else app?.first?.let { appString(it) } ?: fallback
            val reply = if (approval) option.id else app?.second?.let { appString(it) } ?: fallback
            PromptButton(label, sent, approvalKind = if (approval) option.kind else "allow", alternate = !approval && index != 0) {
                onChoose(reply)
            }
        }
    }
}

@Composable
private fun ApprovalCard(e: Entry, respond: Responder, wrapInput: Boolean) {
    val pending = e.status == "pending"
    val input = remember(e, pending) { toolCardInput(e, showDetail = pending) }
    val sent = remember(e.id) { mutableStateOf(false) }
    val container = if (pending) MaterialTheme.colorScheme.tertiaryContainer else MaterialTheme.colorScheme.surfaceContainer
    val onContainer = if (pending) MaterialTheme.colorScheme.onTertiaryContainer else MaterialTheme.colorScheme.onSurface
    AnimatedEntryCard(CardDefaults.cardColors(containerColor = container, contentColor = onContainer)) {
        PromptHeading(
            if (pending) Icons.Rounded.Shield else toolIcon(e.tool),
            e.text?.lineSequence()?.firstOrNull() ?: stringResource(R.string.chat_entry_views_027),
            if (pending) MaterialTheme.typography.titleMedium else MaterialTheme.typography.bodyMedium,
            expandTitle = true,
        )
        e.text?.lineSequence()?.drop(1)?.joinToString("\n")?.takeIf { it.isNotBlank() && pending }?.let {
            Text(it, style = MaterialTheme.typography.bodySmall)
        }
        if (!e.title.isNullOrBlank() && input.heading != null) {
            ToolInputHeading(AnnotatedString(input.heading), maxLines = if (pending) 8 else 1, wrap = wrapInput)
        }
        if (pending) {
            if (e.tool in EDIT_TOOLS) EditPreview(e, wrapLines = wrapInput)
            else if (input.detail != null) CodeBlock(input.detail, maxHeight = 280, wrapLines = wrapInput)
            PromptOptions(e.options.orEmpty(), sent, approval = true) { id ->
                respond(e.requestId ?: "", id, null)
            }
        } else {
            val label = if (e.status == "cancelled") stringResource(R.string.chat_entry_views_003)
            else stringResource(R.string.chat_entry_views_026, e.choice ?: appString(R.string.chat_entry_views_025))
            ResponseStatus(label)
        }
    }
}

/** デスクトップ専用操作は同じ依頼文に変換する。 */
private val appActions = mapOf(
    "commit" to (R.string.chat_entry_views_024 to R.string.chat_entry_views_023),
    "create_pr" to (R.string.chat_entry_views_022 to R.string.chat_entry_views_021),
    "merge" to (R.string.chat_entry_views_020 to R.string.chat_entry_views_019),
    "fix_ci" to (R.string.chat_entry_views_018 to R.string.chat_entry_views_017),
    "address_comments" to (R.string.chat_entry_views_016 to R.string.chat_entry_views_015),
    "resolve_conflicts" to (R.string.chat_entry_views_014 to R.string.chat_entry_views_013),
    "verify" to (R.string.chat_entry_views_012 to R.string.chat_entry_views_011),
    "archive" to (R.string.chat_entry_views_010 to R.string.chat_entry_views_009),
    "new_session" to (R.string.chat_entry_views_008 to R.string.chat_entry_views_007),
)

@Composable
private fun NextStepCard(e: Entry) {
    val next = LocalNextStep.current
    val ask = e.title?.takeIf { it.isNotBlank() }
    val recap = e.text?.takeIf { it.isNotBlank() }
    if (ask == null && recap == null) return
    val active = next != null && next.activeId == e.id && ask != null
    val sent = remember(e.id) { mutableStateOf(false) }
    AnimatedEntryCard(CardDefaults.cardColors(containerColor = if (active) MaterialTheme.colorScheme.secondaryContainer else MaterialTheme.colorScheme.surfaceContainer)) {
        recap?.let {
            Row(verticalAlignment = Alignment.Top) {
                Icon(Icons.Rounded.TaskAlt, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
                Spacer(Modifier.size(10.dp))
                Text(it, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        if (ask != null) {
            Text(ask, style = if (active) MaterialTheme.typography.titleMedium else MaterialTheme.typography.bodyMedium)
        }
        val options = e.options.orEmpty()
        if (active && options.isNotEmpty()) PromptOptions(options, sent) { next?.reply?.invoke(it) }
    }
}

@Composable
internal fun PromptButton(
    label: String, sent: MutableState<Boolean>, modifier: Modifier = Modifier, approvalKind: String = "allow",
    alternate: Boolean = false, ready: Boolean = true, feedback: Boolean = true, action: () -> Unit,
) {
    val haptics = if (feedback) rememberHaptics() else null
    val shapes = ButtonDefaults.shapes()
    val text: @Composable RowScope.() -> Unit = { Text(label) }
    val enabled = ready && !sent.value
    val submit = { sent.value = true; action() }
    when {
        alternate || approvalKind == "deny" -> {
            val reject = approvalKind == "deny"
            val colors = if (reject) ButtonDefaults.outlinedButtonColors(contentColor = MaterialTheme.colorScheme.error)
            else ButtonDefaults.outlinedButtonColors()
            OutlinedButton(
                onClick = (if (reject) haptics?.reject(submit) else haptics?.tick(submit)) ?: submit,
                modifier = modifier, enabled = enabled, shapes = shapes,
                colors = colors, content = text,
            )
        }
        approvalKind == "allow" -> Button(haptics?.confirm(submit) ?: submit, shapes = shapes, modifier = modifier, enabled = enabled, content = text)
        approvalKind == "allowAlways" -> FilledTonalButton(haptics?.confirm(submit) ?: submit, shapes = shapes, modifier = modifier, enabled = enabled, content = text)
        else -> TextButton(haptics?.tick(submit) ?: submit, shapes = shapes, modifier = modifier, enabled = enabled, content = text)
    }
}

@Composable
private fun QuestionCard(e: Entry, respond: Responder) {
    val pending = e.status == "pending"
    val questions = e.questions.orEmpty()
    val draft = remember(e.id) { mutableStateMapOf<String, QuestionDraft>() }
    val sent = remember(e.id) { mutableStateOf(false) }
    AnimatedEntryCard(CardDefaults.cardColors(containerColor = if (pending) MaterialTheme.colorScheme.secondaryContainer else MaterialTheme.colorScheme.surfaceContainer), spacing = 12.dp) {
        PromptHeading(Icons.Rounded.HelpOutline, stringResource(if (pending) R.string.chat_entry_views_006 else R.string.chat_entry_views_005),
            MaterialTheme.typography.titleMedium)
        questions.forEach { q -> QuestionBlock(q, pending, draft, e.answers?.get(q.id)) }
        if (pending) {
            PromptButton(
                stringResource(R.string.chat_entry_views_004), sent,
                ready = questions.all { draft[it.id]?.hasAnswer == true },
                modifier = Modifier.fillMaxWidth(),
            ) {
                respond(e.requestId ?: "", null, questions.associate { it.id to draft[it.id]?.answers().orEmpty() })
            }
        } else if (e.status == "cancelled") {
            ResponseStatus(stringResource(R.string.chat_entry_views_003))
        }
    }
}

private data class QuestionDraft(val picked: List<String> = emptyList(), val other: String = "") {
    val hasAnswer get() = picked.isNotEmpty() || other.isNotBlank()
    fun answers() = picked + listOfNotNull(other.trim().ifEmpty { null })
}

@Composable
private fun QuestionBlock(
    q: Question,
    pending: Boolean,
    drafts: MutableMap<String, QuestionDraft>,
    answered: List<String>?,
) {
    val haptics = rememberHaptics()
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        if (q.header.isNotBlank()) Text(q.header, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary)
        Text(q.question, style = MaterialTheme.typography.bodyLarge)
        if (!pending) {
            Text("→ ${answered?.joinToString(", ") ?: appString(R.string.chat_entry_views_002)}", style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            return
        }
        val sel = drafts[q.id]?.picked.orEmpty()
        q.options.forEach { o ->
            val checked = o.label in sel
            Row(
                Modifier
                    .fillMaxWidth()
                    .clickable {
                        haptics.tick()
                        val picked = if (!q.multiSelect) listOf(o.label) else if (checked) sel - o.label else sel + o.label
                        drafts[q.id] = (drafts[q.id] ?: QuestionDraft()).copy(picked = picked)
                    }
                    .padding(vertical = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (q.multiSelect) Checkbox(checked = checked, onCheckedChange = null) else RadioButton(selected = checked, onClick = null)
                Spacer(Modifier.size(10.dp))
                Column {
                    Text(o.label, style = MaterialTheme.typography.bodyLarge)
                    if (o.description.isNotBlank()) {
                        Text(o.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
        }
        if (q.allowOther) {
            OutlinedTextField(
                value = drafts[q.id]?.other.orEmpty(),
                onValueChange = { drafts[q.id] = (drafts[q.id] ?: QuestionDraft()).copy(other = it) },
                label = { Text(stringResource(R.string.chat_entry_views_001)) },
                modifier = Modifier.fillMaxWidth(),
            )
        }
    }
}

@Composable
private fun ResultChip(e: Entry) {
    var open by remember(e.id) { mutableStateOf(false) }
    val ok = e.ok == true
    Column(Modifier.fillMaxWidth(), horizontalAlignment = Alignment.CenterHorizontally) {
        Surface(
            onClick = { if (!e.detail.isNullOrBlank()) open = !open },
            shape = RoundedCornerShape(50),
            color = if (ok) MaterialTheme.colorScheme.surfaceContainerHigh else MaterialTheme.colorScheme.errorContainer,
            contentColor = if (ok) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.onErrorContainer,
        ) {
            Row(Modifier.padding(horizontal = 14.dp, vertical = 6.dp), verticalAlignment = Alignment.CenterVertically) {
                Icon(if (ok) Icons.Rounded.CheckCircle else Icons.Rounded.ErrorOutline, null, Modifier.size(16.dp))
                Spacer(Modifier.size(6.dp))
                Text(e.text.orEmpty(), style = MaterialTheme.typography.labelMedium)
            }
        }
        if (open && !e.detail.isNullOrBlank()) {
            Spacer(Modifier.size(6.dp))
            CodeBlock(e.detail, maxHeight = 240)
        }
    }
}

@Composable
private fun SystemLine(e: Entry) {
    val err = e.level == "error"
    Row(
        Modifier
            .fillMaxWidth()
            .background(if (err) MaterialTheme.colorScheme.errorContainer.copy(alpha = 0.6f) else Color.Transparent, RoundedCornerShape(12.dp))
            .padding(horizontal = 10.dp, vertical = 6.dp),
        horizontalArrangement = Arrangement.Center,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(
            if (err) Icons.Rounded.ErrorOutline else Icons.Rounded.Info,
            null,
            Modifier.size(16.dp),
            tint = if (err) MaterialTheme.colorScheme.onErrorContainer else MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(Modifier.size(6.dp))
        Text(
            e.text.orEmpty(),
            style = MaterialTheme.typography.bodySmall,
            color = if (err) MaterialTheme.colorScheme.onErrorContainer else MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
    }
}
