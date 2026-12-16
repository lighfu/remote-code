package dev.remotecode.ui.chat

import dev.remotecode.R
import dev.remotecode.ui.common.copyPlainText
import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.ui.common.ConfirmationDialog
import dev.remotecode.ui.common.ImmersiveSystemBars
import dev.remotecode.ui.common.TextButtonDialog
import dev.remotecode.ui.common.UiSubmission
import dev.remotecode.ui.common.hapticArea
import dev.remotecode.ui.common.launchSnackbarRequest
import dev.remotecode.ui.common.runUiRequest
import dev.remotecode.data.ConnectionIdentity
import dev.remotecode.data.ServerConfig
import dev.remotecode.i18n.appString
import dev.remotecode.i18n.localizedModeLabel
import dev.remotecode.i18n.localizedModeDescription
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import dev.remotecode.ui.theme.ChatFont
import androidx.compose.ui.res.stringResource

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.net.Uri
import android.util.Base64
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.Send
import androidx.compose.material.icons.automirrored.rounded.WrapText
import androidx.compose.material.icons.rounded.AccountTree
import androidx.compose.material.icons.rounded.AddPhotoAlternate
import androidx.compose.material.icons.rounded.Mic
import androidx.compose.material.icons.rounded.Terminal
import androidx.compose.material.icons.rounded.QuestionAnswer
import androidx.compose.material.icons.rounded.Bolt
import androidx.compose.material.icons.rounded.ArrowUpward
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Fullscreen
import androidx.compose.material.icons.rounded.FullscreenExit
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.material.icons.rounded.MoreVert
import androidx.compose.material.icons.rounded.Stop
import androidx.compose.material.icons.rounded.Tune
import dev.remotecode.ui.common.ActionMenu
import dev.remotecode.ui.common.ActionMenuItem
import dev.remotecode.ui.common.closeMenuThen
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.FilledIconButton
import androidx.compose.material3.FilledTonalIconButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.IconButtonColors
import androidx.compose.material3.IconButtonDefaults
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TextField
import androidx.compose.material3.TextFieldDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.luminance
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.toggleableState
import androidx.compose.ui.state.ToggleableState
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.foundation.layout.width
import androidx.compose.ui.input.key.Key
import androidx.compose.ui.input.key.KeyEvent
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.isAltPressed
import androidx.compose.ui.input.key.isCtrlPressed
import androidx.compose.ui.input.key.isMetaPressed
import androidx.compose.ui.input.key.isShiftPressed
import androidx.compose.ui.input.key.key
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.TextFieldValue
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ConnState
import dev.remotecode.data.ChatFooterDisplay
import dev.remotecode.data.ChatScrollStyle
import dev.remotecode.data.ToolWrapPreferences
import dev.remotecode.data.ChatFooterItem
import dev.remotecode.data.SessionInfo
import dev.remotecode.data.AppSwitchSetting
import dev.remotecode.data.CodeQuote
import dev.remotecode.data.CodeQuoteDrafts
import dev.remotecode.data.appendConversationQuote
import dev.remotecode.data.codeQuotePrompt
import dev.remotecode.data.CommandInfo
import dev.remotecode.data.Entry
import dev.remotecode.data.ImagePayload
import dev.remotecode.data.ThinkingModes
import dev.remotecode.data.Providers
import dev.remotecode.ui.common.ModelPicker
import dev.remotecode.ui.common.concreteModel
import dev.remotecode.ui.common.modelLabel
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.widthIn
import androidx.compose.material.icons.rounded.Build
import androidx.compose.material.icons.rounded.EditNote
import androidx.compose.material.icons.rounded.Lightbulb
import androidx.compose.material.icons.rounded.Memory
import androidx.compose.material.icons.rounded.SmartToy
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.AttachFile
import androidx.compose.material.icons.rounded.Image
import androidx.compose.material.icons.rounded.PlayCircle
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.FolderOpen
import dev.remotecode.data.ApiException
import dev.remotecode.data.SelectedFile
import dev.remotecode.data.MAX_FILE_ATTACHMENTS
import dev.remotecode.data.connectionIdentity
import dev.remotecode.data.isAgentTool
import dev.remotecode.data.readSelectedFile
import dev.remotecode.ui.common.ProviderBadge
import dev.remotecode.ui.common.shortPath
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.onStart
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.flow.MutableStateFlow
import java.io.ByteArrayOutputStream
import java.security.MessageDigest

private enum class ChatPanel { Model, Context, Cache, Usage, Git, Footer, Btw, Agents, Files, Rename, Takeover }

private val commandPrefix = Regex("""^[/$]([^\s]*)$""")
private val commandLine = Regex("""^[/$]([^\s]+)\s*([\s\S]*)$""")

private sealed interface DraftAttachment
private val ChatContentMaxWidth = 960.dp

private fun chatPaneWidth(width: Dp) =
    if (width >= 1040.dp) (width * 0.20f).coerceIn(224.dp, 320.dp) else 0.dp

private class ImageAttachment(val uri: Uri, val payload: ImagePayload, val preview: Bitmap) : DraftAttachment
private class FileAttachment(val file: SelectedFile, val media: DraftMedia? = file.previewMedia()) : DraftAttachment

private class ChatSubmission(
    val draft: ComposerSubmission<DraftAttachment>,
    val owner: dev.remotecode.data.ConnectionIdentity?,
    val quoteSource: dev.remotecode.data.ConnectionIdentity?,
    val quotes: List<CodeQuote>,
    val composerBroker: Boolean,
    queued: Boolean,
) {
    var queued by mutableStateOf(queued)
}

/** 添付の下書きはプロセス内だけ保持する。 */
private val attachmentDrafts = java.util.concurrent.ConcurrentHashMap<String, List<DraftAttachment>>()

@Composable
fun ChatScreen(
    sessionId: String,
    onBack: () -> Unit,
    onTerminals: (String) -> Unit = {},
    onOpenTerminal: (String) -> Unit = {},
    onProjectFiles: () -> Unit = {},
    isForeground: Boolean = true,
    onOpenAgentChat: (String) -> Unit = {},
    onOpenSession: (String) -> Unit = {},
) {
    val app = RemoteCodeApp.instance
    val repo = app.repository
    val sessions by repo.sessions.collectAsState()
    val session = sessions.firstOrNull { it.id == sessionId }
    val timeline by repo.timeline(sessionId).collectAsState()
    val meta by repo.meta.collectAsState()
    val modelOptions by repo.models.collectAsState()
    val conn by repo.connection.collectAsState()
    val settings by repo.settings.collectAsState()
    val chatServerToken = remember(sessionId) { settings?.server?.token }
    fun chatTarget() = repo.api.server?.takeIf { it.token == chatServerToken }
    val quoteIdentity by repo.activeServerIdentity.collectAsState()
    val quoteDrafts = remember(quoteIdentity, sessionId) { quoteIdentity?.let { CodeQuoteDrafts.quotes(it, sessionId) } ?: MutableStateFlow(emptyList<CodeQuote>()) }
    val codeQuotes by quoteDrafts.collectAsState()
    val scope = rememberCoroutineScope()
    val context = LocalContext.current
    val speechLanguage = LocalConfiguration.current.locales[0].toLanguageTag()
    val composerFocus = remember(sessionId) { FocusRequester() }
    val keyboard = LocalSoftwareKeyboardController.current
    fun focusComposer() {
        scope.launch {
            androidx.compose.runtime.withFrameNanos { }
            composerFocus.requestFocus()
            keyboard?.show()
        }
    }
    val snackbar = remember { SnackbarHostState() }
    fun showNotice(@androidx.annotation.StringRes label: Int, vararg args: Any?) =
        scope.launch { snackbar.showSnackbar(appString(label, *args)) }

    val list = rememberLazyListState()
    var input by dev.remotecode.ui.common.rememberDraft("chat:$sessionId")
    var inputRevision by remember(sessionId) { mutableStateOf(0L) }
    fun updateInput(text: String) {
        if (input != text) {
            inputRevision++
            input = text
        }
    }
    fun appendInput(text: String, separator: String) {
        updateInput(if (input.isBlank()) text else "$input$separator$text")
    }
    val attachments = remember(sessionId) { mutableStateListOf<DraftAttachment>().apply { addAll(attachmentDrafts[sessionId].orEmpty()) } }
    val attachedFiles by remember(sessionId) { derivedStateOf { attachments.mapNotNull { (it as? FileAttachment)?.file } } }
    DisposableEffect(sessionId) {
        onDispose {
            if (attachments.isEmpty()) attachmentDrafts.remove(sessionId) else attachmentDrafts[sessionId] = attachments.toList()
        }
    }
    val sender = remember(sessionId) { UiSubmission(scope) }
    var submission by remember(sessionId) { mutableStateOf<ChatSubmission?>(null) }
    var pendingComposer by rememberSaveable(sessionId, chatServerToken) { mutableStateOf<String?>(null) }
    var readingFiles by remember(sessionId) { mutableStateOf(false) }
    fun composerBusy() = sender.running || readingFiles
    fun hasInput() = hasComposerInput(input, attachments.isNotEmpty(), codeQuotes.isNotEmpty())
    val fileTransfer = remember(sessionId) { MutableStateFlow<String?>(null) }
    val uploadStatus by fileTransfer.collectAsState()
    var follow by remember { mutableStateOf(true) }
    val modeMenu = remember { mutableStateOf(false) }
    val moreMenu = remember { mutableStateOf(false) }
    var fullscreen by rememberSaveable(sessionId) { mutableStateOf(false) }
    ImmersiveSystemBars(fullscreen && isForeground)
    val headerMenu = remember(sessionId) { mutableStateOf(false) }
    var panels by remember { mutableStateOf(emptySet<ChatPanel>()) }
    var showGit by remember(sessionId) { mutableStateOf(false) }
    fun openPanel(panel: ChatPanel) {
        if (panel == ChatPanel.Git) showGit = true else panels += panel
    }
    var btwAsk by remember { mutableStateOf<String?>(null) }
    /** 未読判定用。空文字は未取得。 */
    var btwSeenId by rememberSaveable { mutableStateOf("") }
    var rewindTarget by remember { mutableStateOf<dev.remotecode.data.Entry?>(null) }
    var linkTarget by remember { mutableStateOf<String?>(null) }
    // Claude の #terminal タブを PC の端末に解決する。
    fun openTerminalTab(tab: String) {
        val notice = showNotice(R.string.chat_chat_screen_085)
        scope.launch {
            val r = runCatching { repo.api.terminalResolve(tab, sessionId) }
            notice.cancel()
            r.onSuccess { onOpenTerminal(it) }
                .onFailure {
                    snackbar.showSnackbar(it.message ?: appString(R.string.chat_chat_screen_084))
                    onTerminals(session?.cwd.orEmpty())
                }
        }
    }
    val linkHandler = remember {
        object : androidx.compose.ui.platform.UriHandler {
            override fun openUri(uri: String) {
                if (uri.startsWith("#terminal/")) openTerminalTab(uri.removePrefix("#terminal/")) else linkTarget = uri
            }
        }
    }
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    var openingAgentId by remember(sessionId) { mutableStateOf<String?>(null) }
    var agentOpenError by remember(sessionId) { mutableStateOf<String?>(null) }
    fun openAgent(agent: Entry, provider: String) {
        val target = chatTarget() ?: return
        if (openingAgentId != null) return
        openingAgentId = agent.id
        scope.launch {
            runUiRequest(onError = { e ->
                agentOpenError = e.message?.takeUnless { e is ApiException && e.code == 404 }
                    ?: appString(R.string.chat_workflow_conversation_unavailable)
            }, onComplete = { openingAgentId = null }) {
                val child = repo.openAgentChat(sessionId, provider, agent, target)
                onOpenAgentChat(child.id)
            }
        }
    }
    val openAgentAction = when (val provider = session?.provider) {
        Providers.CLAUDE, Providers.CODEX -> OpenAgentAction(openingAgentId, conn is ConnState.Connected) { openAgent(it, provider) }
        else -> null
    }
    val workflowServer = remember(settings?.server) { settings?.server?.connectionIdentity() }
    var showWorkflow by key(sessionId, workflowServer) { rememberSaveable { mutableStateOf(false) } }
    val workflowSheetState = key(sessionId, workflowServer) { rememberSaveableStateHolder() }
    fun dismissWorkflow() {
        showWorkflow = false
        workflowSheetState.removeState(sessionId)
    }
    var commands by remember { mutableStateOf<List<CommandInfo>?>(null) }
    var paletteOpen by remember { mutableStateOf(false) }
    val footerDisplay = settings?.footerDisplay ?: ChatFooterDisplay()
    val display = Display(
        thinking = settings?.thinking ?: "full",
        toolDetail = settings?.toolDetail ?: true,
        toolWrap = settings?.toolWrap ?: ToolWrapPreferences(),
    )

    val timelineReloads = remember(sessionId, chatServerToken) { Channel<Unit>(Channel.CONFLATED) }
    fun reloadTimeline() { timelineReloads.trySend(Unit) }
    LaunchedEffect(sessionId, quoteIdentity, isForeground, conn is ConnState.Connected) {
        if (!isForeground) return@LaunchedEffect
        val target = repo.serverAt(quoteIdentity)?.takeIf { it.token == chatServerToken } ?: return@LaunchedEffect
        timelineReloads.receiveAsFlow().map { true }.onStart { emit(false) }.collectLatest { force ->
            repo.loadTimeline(sessionId, force = force, retryTransientErrors = true, expectedServer = target)
        }
    }
    LaunchedEffect(session?.provider) { session?.provider?.let { p -> runCatching { repo.refreshModels(p) } } }

    val codexRootThread = session?.takeIf { it.provider == Providers.CODEX }?.externalId
    val allEntries = remember(timeline.entries, codexRootThread) {
        withoutCodexRootAgentCard(timeline.entries, codexRootThread)
    }
    val agents = remember(allEntries) { allEntries.filter(Entry::isAgentTool) }
    val (entries, children) = remember(allEntries, display.thinking) { chatTimeline(allEntries, display.thinking, agents) }
    val edits = remember(allEntries) { allEntries.filter { it.kind == "tool" && it.tool in EDIT_TOOLS } }
    val running = session?.isRunning == true || session?.isWaiting == true
    val backgroundCommandOnly = settings?.showBackgroundCommands == true && conn is ConnState.Connected && session?.isBackgroundCommandOnly == true
    val workingStatus = when {
        session?.isWaiting == true -> R.string.chat_chat_screen_028
        session?.showsRunning == true -> R.string.chat_chat_screen_027
        backgroundCommandOnly -> R.string.session_background_command_running
        else -> null
    }
    val listOffset = if (workingStatus != null) 1 else 0
    val navigation = remember(list, entries, listOffset) { ConversationIndex(list, entries, listOffset) }
    val minimapEnabled = settings?.chatScrollStyle != ChatScrollStyle.Classic
    val showMinimap by remember(navigation, minimapEnabled) {
        derivedStateOf { minimapEnabled && navigation.size > 1 && (list.canScrollForward || list.canScrollBackward) }
    }

    LaunchedEffect(session?.thinking, settings?.thinking) {
        val want = settings?.thinking ?: return@LaunchedEffect
        if (session != null && session.thinking != want) runCatching { repo.api.setThinking(sessionId, want) }
    }
    val needsCommands = paletteOpen || input.startsWith('/') || input.startsWith('$')
    LaunchedEffect(needsCommands, session?.provider) {
        if (needsCommands && commands == null && session != null) {
            runCatching { repo.api.commands(session.provider, sessionId) }
                .onSuccess { commands = it }
                .onFailure { snackbar.showSnackbar(appString(R.string.chat_chat_screen_083, it.message)) }
        }
    }

    LaunchedEffect(list) {
        snapshotFlow { list.firstVisibleItemIndex == 0 && list.firstVisibleItemScrollOffset < 120 }
            .collect { atBottom -> if (list.isScrollInProgress || atBottom) follow = atBottom }
    }
    LaunchedEffect(allEntries.size, entries.lastOrNull()?.id, workingStatus != null) {
        if (follow && entries.isNotEmpty()) list.scrollToItem(0)
    }

    fun act(block: suspend () -> Unit) {
        scope.launchSnackbarRequest(snackbar, R.string.chat_chat_screen_082, request = block)
    }

    val entryRenderer = remember(display, children, repo, sessionId, scope, snackbar) {
        ChatEntryRenderer(display, children) { requestId, choice, answers ->
            act { repo.api.respond(sessionId, requestId, choice = choice, answers = answers) }
        }
    }
    val voice = rememberLauncherForActivityResult(ActivityResultContracts.StartActivityForResult()) { r ->
        val text = r.data?.getStringArrayListExtra(android.speech.RecognizerIntent.EXTRA_RESULTS)?.firstOrNull()
        if (!text.isNullOrBlank()) appendInput(text, " ")
    }

    fun importAttachments(uris: List<Uri>, visualPicker: Boolean) {
        scope.launch {
            readingFiles = true
            var failure: String? = null
            fun report(error: String) { if (failure == null) failure = error }
            try {
                for (uri in uris.distinct()) {
                    runUiRequest(R.string.chat_chat_screen_080, ::report) {
                        if (visualPicker) {
                            val mime = withContext(Dispatchers.IO) { context.contentResolver.getType(uri) }
                            if (mime?.startsWith("video/") != true) loadAttachment(context, uri)?.let {
                                attachments.add(it)
                                return@runUiRequest
                            }
                        }
                        if (attachedFiles.any { it.uri == uri }) return@runUiRequest
                        if (attachedFiles.size >= MAX_FILE_ATTACHMENTS) report(appString(R.string.chat_chat_screen_081, MAX_FILE_ATTACHMENTS))
                        else attachments.add(FileAttachment(readSelectedFile(context, uri)))
                    }
                }
            } finally {
                readingFiles = false
            }
            failure?.let { snackbar.showSnackbar(it) }
        }
    }
    val pickMedia = rememberLauncherForActivityResult(ActivityResultContracts.PickMultipleVisualMedia(4)) { importAttachments(it, true) }
    val pickFiles = rememberLauncherForActivityResult(ActivityResultContracts.OpenMultipleDocuments()) { importAttachments(it, false) }

    fun clearSubmission(forgetRetry: Boolean) {
        if (forgetRetry) pendingComposer = null
        submission = null
    }

    fun acknowledge(sent: ChatSubmission) {
        if (submission !== sent || sent.owner != settings?.server?.connectionIdentity()) return
        sent.draft.acknowledge(input, inputRevision, attachments) { updateInput("") }
        sent.quoteSource?.let { source -> sent.quotes.forEach { CodeQuoteDrafts.remove(source, sessionId, it.id) } }
        clearSubmission(forgetRetry = sent.composerBroker)
        follow = true
    }

    LaunchedEffect(timeline.entries, submission) {
        val sent = submission ?: return@LaunchedEffect
        if (sent.draft.hasReceipt(timeline.entries)) acknowledge(sent)
    }
    fun submissionFor(sourceSession: String, token: String): ChatSubmission? =
        submission?.takeIf { sourceSession == sessionId && it.owner?.token == token }

    LaunchedEffect(sessionId) {
        repo.events.collect { event ->
            val sent = submissionFor(event.sessionId, event.server.token) ?: return@collect
            if (sent.draft.matchesReceipt(event.entry)) acknowledge(sent)
        }
    }
    LaunchedEffect(sessionId) {
        repo.composerDeliveries.collect { delivery ->
            val sent = submissionFor(delivery.sessionId, delivery.server.token) ?: return@collect
            if (!sent.composerBroker || delivery.clientMessageId != sent.draft.clientMessageId) return@collect
            if (delivery.accepted) {
                acknowledge(sent)
            } else {
                clearSubmission(forgetRetry = true)
                showNotice(R.string.chat_claude_composer_rejected)
            }
        }
    }

    val manualClaudeComposer = session?.provider == Providers.CLAUDE && session.watching
    fun requireSendTarget(target: ServerConfig?) = target ?: throw ApiException(appString(R.string.core_send_server_changed_retry))
    fun sendError(error: Exception) = error.message ?: appString(R.string.chat_chat_screen_073)
    /** now は実行中の処理を止めて即時送信する。 */
    fun send(now: Boolean = false) {
        if (composerBusy() || !hasInput()) return
        val selectedQuotes = codeQuotes.toList()
        val quoteSource = quoteIdentity
        val text = codeQuotePrompt(input, selectedQuotes)
        val target = chatTarget()
        val pairedClaude = manualClaudeComposer && target != null
        val composerBroker = pairedClaude && target.composerCredential != null
        val blocked = when {
            pairedClaude && (meta == null || composerBroker && meta?.claudeComposer != true) -> R.string.chat_claude_composer_unavailable
            pairedClaude && meta?.claudeComposer == true && !composerBroker -> R.string.chat_claude_composer_pair_again
            composerBroker && now -> R.string.chat_claude_composer_send_now
            composerBroker && attachments.isNotEmpty() -> R.string.chat_claude_composer_attachments
            else -> null
        }
        if (blocked != null) {
            showNotice(blocked)
            return
        }
        if (now) haptics.reject() else haptics.confirm()
        val owner = settings?.server?.connectionIdentity()
        val digest = if (composerBroker) MessageDigest.getInstance("SHA-256").digest(text.encodeToByteArray()).toHexString() else null
        val retryId = pendingComposer?.takeIf { digest != null && it.substringAfter(':') == digest }?.substringBefore(':')
        val draft = ComposerSubmission(input, inputRevision, attachments.toList(), retryId)
        val wasQueued = submission?.takeIf { it.draft.clientMessageId == draft.clientMessageId }?.queued == true
        val sent = ChatSubmission(draft, owner, quoteSource, selectedQuotes, composerBroker, wasQueued)
        if (digest != null) pendingComposer = "${draft.clientMessageId}:$digest"
        val imgs = draft.attachments.filterIsInstance<ImageAttachment>().map { it.payload }
        val selectedFiles = attachedFiles
        submission = sent
        sender.launch(
            onError = { e ->
                if (draft.hasReceipt(repo.timeline(sessionId).value.entries)) acknowledge(sent)
                if (composerBroker && e is ApiException && e.code == 422 && submission === sent) {
                    clearSubmission(forgetRetry = true)
                }
                if (draft.acknowledged) null else sendError(e)
            },
            beforeFinish = { fileTransfer.value = null },
            onResult = { failure: String? -> if (failure != null && !draft.acknowledged) snackbar.showSnackbar(failure) },
        ) {
            val server = requireSendTarget(target)
            val identity = server.connectionIdentity()
            if (selectedQuotes.isNotEmpty() && identity != quoteSource) throw ApiException(appString(R.string.chat_chat_screen_078))
            fun verifyUploadTarget() {
                if (repo.api.server?.connectionIdentity() != identity) throw ApiException(appString(R.string.chat_chat_screen_075))
            }
            val fileIds = selectedFiles.mapIndexed { index, file ->
                verifyUploadTarget()
                file.uploaded?.takeIf { file.uploadedFor == identity }?.let { return@mapIndexed it.id }
                fileTransfer.value = appString(R.string.chat_chat_screen_077, index + 1, selectedFiles.size)
                repo.api.uploadFile(context, file, server) { bytes ->
                    val progress = file.size?.takeIf { it > 0 }?.let { " ${((bytes * 100 / it).coerceIn(0, 100))}%" }
                        ?: " ${byteSizeText(bytes)}"
                    fileTransfer.value = appString(R.string.chat_chat_screen_076, index + 1, selectedFiles.size, progress)
                }.also {
                    verifyUploadTarget()
                    file.uploadedFor = identity
                    file.uploaded = it
                }.id
            }
            if (fileIds.isNotEmpty()) fileTransfer.value = appString(R.string.chat_chat_screen_074)
            // Codex のコマンドは専用 API、Claude は本文で送る。
            val cmd = commandLine.find(text)
            val known = cmd?.let { m -> commands?.firstOrNull { it.name == m.groupValues[1] } }
            val queued = if (session?.provider == "codex" && known != null && draft.attachments.isEmpty() && selectedQuotes.isEmpty()) {
                repo.api.runCommand(sessionId, known.name, cmd.groupValues[2].trim(), expectedServer = server)
                false
            } else {
                repo.api.send(
                    sessionId, text, imgs, now, files = fileIds, expectedServer = server,
                    quotedCode = selectedQuotes.isNotEmpty(), clientMessageId = draft.clientMessageId,
                    manualClaudeComposer = manualClaudeComposer,
                )
            }
            if (!queued) acknowledge(sent)
            else if (submission === sent) sent.queued = true
            null
        }
    }

    val btwAll by repo.btw.collectAsState()
    val btwItems = btwAll[sessionId].orEmpty()
    val btwLastDone = btwItems.lastOrNull { it.status != "pending" }?.id
    fun dismissBtw() {
        panels -= ChatPanel.Btw
        btwAsk = null
        btwSeenId = btwLastDone ?: "-"
    }

    LaunchedEffect(sessionId) {
        repo.loadBtw(sessionId)
        // 既存の回答は未読にしない。
        if (btwSeenId.isEmpty()) btwSeenId = repo.btw.value[sessionId].orEmpty().lastOrNull { it.status != "pending" }?.id ?: "-"
    }

    fun reply(text: String) {
        if (sender.running) return
        val target = chatTarget()
        sender.launch<Unit>(catchCancellation = true, onError = { snackbar.showSnackbar(sendError(it)) }) {
            repo.api.send(sessionId, text, emptyList(), expectedServer = requireSendTarget(target))
            follow = true
        }
    }

    val nextStepId = remember(entries) { entries.activeNextStepId() }

    val modes = meta?.providers?.get(session?.provider ?: "")?.modes.orEmpty()
    val defaults = dev.remotecode.ui.common.pcDefaults(session?.provider)
    val currentModelOptions = session?.provider?.let { modelOptions[it] }.orEmpty()
    val currentModelOption = dev.remotecode.ui.common.resolveModelOption(session?.model.concreteModel() ?: defaults?.model, currentModelOptions)
    val fastSupported = currentModelOption?.supportsFastMode != false
    val pcMode = defaults?.mode
    val effectiveMode = session?.mode?.ifBlank { null } ?: pcMode
    // 空のモードは PC の既定値として表示する。
    val visibleModes = modes.filter { it.id.isNotBlank() }
    val modeLabel = visibleModes.firstOrNull { it.id == effectiveMode }?.let(::localizedModeLabel)
        ?: effectiveMode
        ?: appString(R.string.core_mode_pc_default)

    @Composable
    fun CopyMenuItem(@androidx.annotation.StringRes title: Int, @androidx.annotation.StringRes clipboardLabel: Int, value: String, enabled: Boolean = true) {
        headerMenu.ActionMenuItem(stringResource(title), Icons.Rounded.ContentCopy, enabled, closeOnClick = false) {
            val label = appString(clipboardLabel)
            context.copyPlainText(label, value)
            headerMenu.value = false
            showNotice(R.string.chat_chat_screen_072, label)
        }
    }

    @Composable
    fun Composer(desktop: Boolean) {
        val attachmentStatus = if (readingFiles) appString(R.string.chat_chat_screen_044) else uploadStatus
        val btwPending = btwItems.any { it.status == "pending" }
        val btwUnread = ChatPanel.Btw !in panels && btwSeenId.isNotEmpty() && btwLastDone != null && btwLastDone != btwSeenId
        var editor by remember(sessionId) { mutableStateOf(TextFieldValue(input, TextRange(input.length))) }
        val fieldValue = if (editor.text == input) editor else TextFieldValue(input, TextRange(input.length))
        val typedCommand = commandPrefix.matchEntire(input)?.groupValues?.get(1)
        val showCommandSuggestions = paletteOpen || typedCommand != null
        var commandFilter by remember(sessionId, showCommandSuggestions) { mutableStateOf(TextFieldValue()) }
        val shownCommands = if (showCommandSuggestions) {
            val query = typedCommand.orEmpty().ifBlank { commandFilter.text }.lowercase()
            commands?.filter { query.isBlank() || it.name.lowercase().contains(query) || it.description.lowercase().contains(query) }
                ?.sortedBy { if (it.name.lowercase().startsWith(query)) 0 else 1 }
        } else null
        val firstCommand = shownCommands?.firstOrNull()
        var tabCompletionInProgress by remember(sessionId) { mutableStateOf(false) }

        fun setEditor(value: TextFieldValue) {
            editor = value
            updateInput(value.text)
        }

        fun startVoice() {
            runCatching {
                voice.launch(
                    android.content.Intent(android.speech.RecognizerIntent.ACTION_RECOGNIZE_SPEECH)
                        .putExtra(android.speech.RecognizerIntent.EXTRA_LANGUAGE_MODEL, android.speech.RecognizerIntent.LANGUAGE_MODEL_FREE_FORM)
                        .putExtra(android.speech.RecognizerIntent.EXTRA_LANGUAGE, speechLanguage)
                        .putExtra(android.speech.RecognizerIntent.EXTRA_PROMPT, appString(R.string.chat_chat_screen_046)),
                )
            }.onFailure { showNotice(R.string.chat_chat_screen_045) }
        }
        fun pickCommand(command: CommandInfo) {
            paletteOpen = false
            val text = (if (command.kind == "skill" && session?.provider == "codex") "$" else "/") + command.name + " "
            setEditor(TextFieldValue(text, TextRange(text.length)))
        }
        fun completeCommandOnTab(event: KeyEvent, command: CommandInfo?, composing: Boolean): Boolean {
            if (event.key != Key.Tab) return false
            if (event.type == KeyEventType.KeyUp) {
                val completed = tabCompletionInProgress
                tabCompletionInProgress = false
                return completed
            }
            if (event.type != KeyEventType.KeyDown) return false
            // Consume repeats from the same press even after the suggestions have closed.
            if (event.nativeKeyEvent.repeatCount != 0) return tabCompletionInProgress
            tabCompletionInProgress = false
            if (command == null || composing || event.isShiftPressed || event.isAltPressed ||
                event.isCtrlPressed || event.isMetaPressed
            ) return false
            tabCompletionInProgress = true
            pickCommand(command)
            composerFocus.requestFocus()
            return true
        }
        fun pickImages() {
            pickMedia.launch(PickVisualMediaRequest.Builder()
                .setMediaType(ActivityResultContracts.PickVisualMedia.ImageAndVideo)
                .setOrderedSelection(true)
                .build())
        }
        fun openBtw() {
            haptics.tick()
            // 本文だけを /btw に渡し、画像は本題用に残す。
            val typed = input.trim()
            if (typed.isNotEmpty() && !typed.startsWith("/")) {
                btwAsk = typed
                updateInput("")
            }
            openPanel(ChatPanel.Btw)
        }
        fun interrupt() {
            haptics.reject()
            act { repo.api.interrupt(sessionId) }
        }

        val plusMenu = remember { mutableStateOf(false) }
        var gallery by remember { mutableStateOf<DraftMediaGallery<DraftMedia>?>(null) }
        fun openPreview(item: DraftAttachment) {
            val imageName = appString(R.string.screen_remote_image_003)
            val previews = attachments.map { attachment ->
                when (attachment) {
                    is ImageAttachment -> DraftMedia(attachment.uri, imageName, video = false, imagePayload = attachment.payload)
                    is FileAttachment -> attachment.media
                }
            }
            gallery = DraftMediaGallery.open(previews, attachments.indexOf(item))
        }
        gallery?.let { DraftMediaViewer(it) { gallery = null } }
        val light = MaterialTheme.colorScheme.surface.luminance() > 0.5f
        val fieldColor = if (light) MaterialTheme.colorScheme.surfaceContainerLowest else MaterialTheme.colorScheme.surfaceContainerHigh
        val pillColor = if (light) MaterialTheme.colorScheme.surfaceContainer else MaterialTheme.colorScheme.surfaceContainerHighest
        Surface(
            color = MaterialTheme.colorScheme.surface,
            modifier = Modifier.fillMaxWidth(),
        ) {
            Column(Modifier.navigationBarsPadding().imePadding().padding(start = 12.dp, end = 12.dp, top = 4.dp)) {
                if (submission?.queued == true) ComposerNotice(R.string.chat_claude_composer_queued, MaterialTheme.colorScheme.onSurfaceVariant)
                PlanPanel(session?.plan, running, sessionId)
                if (conn !is ConnState.Connected) ComposerNotice(R.string.chat_chat_screen_025, MaterialTheme.colorScheme.error)
                if (showCommandSuggestions) {
                    CommandSuggestions(
                        commands = shownCommands,
                        filter = commandFilter.takeIf { typedCommand.isNullOrBlank() },
                        onFilterChange = { commandFilter = it },
                        onFilterKeyEvent = { event -> completeCommandOnTab(event, firstCommand, commandFilter.composition != null) },
                        onPick = ::pickCommand,
                        onClose = { paletteOpen = false },
                    )
                }
                Surface(
                    shape = RoundedCornerShape(28.dp),
                    color = fieldColor,
                    border = androidx.compose.foundation.BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant.copy(alpha = 0.6f)),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(Modifier.padding(start = 6.dp, end = 8.dp, top = 6.dp, bottom = 8.dp)) {
                        CodeQuotePreviews(codeQuotes, enabled = !readingFiles) { quote ->
                            quoteIdentity?.let { CodeQuoteDrafts.remove(it, sessionId, quote.id) }
                        }
                        if (attachments.isNotEmpty()) {
                            LazyRow(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.padding(start = 10.dp, top = 6.dp, bottom = 4.dp)) {
                                items(attachments.toList()) { a ->
                                    if (a is ImageAttachment) Box {
                                        Image(
                                            a.preview.asImageBitmap(),
                                            contentDescription = appString(R.string.chat_chat_screen_024),
                                            contentScale = ContentScale.Crop,
                                            modifier = Modifier.size(64.dp).clip(RoundedCornerShape(14.dp)).clickable { openPreview(a) },
                                        )
                                        FilledIconButton(
                                            onClick = { attachments.remove(a) },
                                            modifier = Modifier.size(22.dp).align(Alignment.TopEnd),
                                        ) { Icon(Icons.Rounded.Close, stringResource(R.string.chat_remove), Modifier.size(14.dp)) }
                                    } else if (a is FileAttachment) {
                                        val file = a.file
                                        val open = if (a.media == null) Modifier else Modifier.clickable { openPreview(a) }
                                        Surface(shape = RoundedCornerShape(14.dp), color = MaterialTheme.colorScheme.surfaceContainer, modifier = Modifier.widthIn(min = 180.dp, max = 230.dp).then(open)) {
                                            Row(Modifier.padding(start = 10.dp, end = 2.dp, top = 6.dp, bottom = 6.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                                Icon(when (a.media?.video) {
                                                    true -> Icons.Rounded.PlayCircle
                                                    false -> Icons.Rounded.Image
                                                    null -> Icons.Rounded.Description
                                                }, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
                                                Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(3.dp)) {
                                                    Text(file.name, maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.labelLarge)
                                                    Text(file.size?.let(::byteSizeText) ?: stringResource(R.string.chat_chat_screen_023), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                                }
                                                IconButton(onClick = { attachments.remove(a) }, enabled = !readingFiles, modifier = Modifier.size(32.dp)) { Icon(Icons.Rounded.Close, stringResource(R.string.chat_chat_screen_022, file.name), Modifier.size(18.dp)) }
                                            }
                                        }
                                    }
                                }
                            }
                        }
                        attachmentStatus?.let { status ->
                            Row(Modifier.padding(start = 12.dp, top = 4.dp, bottom = 4.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                LoadingIndicator(Modifier.size(18.dp))
                                Text(status, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                            }
                        }
                        TextField(
                            value = fieldValue,
                            onValueChange = ::setEditor,
                            textStyle = MaterialTheme.typography.bodyLarge.copy(fontFamily = ChatFont),
                            placeholder = { Text(if (codeQuotes.isNotEmpty()) stringResource(R.string.chat_chat_screen_021) else if (running) stringResource(R.string.chat_chat_screen_020) else stringResource(R.string.chat_chat_screen_019), style = MaterialTheme.typography.bodyLarge) },
                            minLines = 1,
                            maxLines = 8,
                            colors = TextFieldDefaults.colors(
                                focusedIndicatorColor = Color.Transparent,
                                unfocusedIndicatorColor = Color.Transparent,
                                disabledIndicatorColor = Color.Transparent,
                                focusedContainerColor = Color.Transparent,
                                unfocusedContainerColor = Color.Transparent,
                                disabledContainerColor = Color.Transparent,
                            ),
                            modifier = Modifier.fillMaxWidth().focusRequester(composerFocus).onPreviewKeyEvent { event ->
                                val completion = firstCommand.takeIf { typedCommand != null }
                                if (completeCommandOnTab(event, completion, fieldValue.composition != null)) {
                                    return@onPreviewKeyEvent true
                                }
                                if (!desktop || event.key != Key.Enter && event.key != Key.NumPadEnter ||
                                    event.isAltPressed || event.isCtrlPressed || event.isMetaPressed ||
                                    fieldValue.composition != null
                                ) return@onPreviewKeyEvent false
                                if (event.type == KeyEventType.KeyDown) {
                                    if (event.isShiftPressed) {
                                        val selection = fieldValue.selection
                                        setEditor(TextFieldValue(
                                            fieldValue.text.replaceRange(selection.min, selection.max, "\n"),
                                            TextRange(selection.min + 1),
                                        ))
                                    } else if (event.nativeKeyEvent.repeatCount == 0) {
                                        send()
                                    }
                                }
                                true
                            },
                        )
                        Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.padding(start = 4.dp)) {
                            Box {
                                ComposerTonalAction({ plusMenu.value = true }, !readingFiles) { Icon(Icons.Rounded.Add, stringResource(R.string.chat_chat_screen_018)) }
                                plusMenu.ActionMenu(hapticArea()) {
                                    plusMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_017), Icons.Rounded.AddPhotoAlternate, onClick = ::pickImages)
                                    plusMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_016), Icons.Rounded.AttachFile, attachedFiles.size < MAX_FILE_ATTACHMENTS) {
                                        pickFiles.launch(arrayOf("*/*"))
                                    }
                                    DropdownMenuItem(
                                        text = { Text(stringResource(R.string.chat_chat_screen_015)) },
                                        leadingIcon = { Text("/", style = MaterialTheme.typography.titleMedium) },
                                        onClick = plusMenu.closeMenuThen { paletteOpen = true },
                                    )
                                }
                            }
                            Spacer(Modifier.size(6.dp))
                            FlowRow(
                                Modifier.weight(1f),
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                                verticalArrangement = Arrangement.spacedBy(4.dp),
                                itemVerticalAlignment = Alignment.CenterVertically,
                            ) {
                                Surface(
                                    onClick = { openPanel(ChatPanel.Model) },
                                    enabled = !sender.running,
                                    shape = RoundedCornerShape(50),
                                    color = pillColor,
                                ) {
                                    val m = session?.model.concreteModel()?.let { prettyModel(it) } ?: defaults?.model ?: prettyModel(null)
                                    val e = session?.effort ?: defaults?.effort
                                    Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.padding(horizontal = 14.dp, vertical = 9.dp)) {
                                        if (session?.fastModeActive == true) {
                                            Icon(
                                                Icons.Rounded.Bolt,
                                                if (session.fastModeState == "cooldown") stringResource(R.string.chat_chat_screen_014) else stringResource(R.string.chat_fast_mode_on),
                                                Modifier.size(17.dp),
                                                tint = MaterialTheme.colorScheme.tertiary,
                                            )
                                            Spacer(Modifier.size(4.dp))
                                        }
                                        Text(
                                            m,
                                            style = MaterialTheme.typography.labelLarge,
                                            maxLines = 1,
                                            overflow = TextOverflow.Ellipsis,
                                            modifier = Modifier.weight(1f, fill = false),
                                        )
                                        val effortUltra = e.equals("ultra", ignoreCase = true)
                                        if (e != null && !effortUltra) {
                                            Spacer(Modifier.size(8.dp))
                                            dev.remotecode.ui.common.EffortBars(e, height = 12.dp)
                                            Spacer(Modifier.size(4.dp))
                                            Text(
                                                dev.remotecode.ui.common.effortLabel(e),
                                                style = MaterialTheme.typography.labelLarge,
                                                fontWeight = FontWeight.SemiBold,
                                                color = dev.remotecode.ui.common.effortColor(e),
                                                maxLines = 1,
                                            )
                                        }
                                        if (session?.ultra == true || effortUltra) {
                                            Spacer(Modifier.size(6.dp))
                                            dev.remotecode.ui.common.UltraText("ultra", MaterialTheme.typography.labelLarge)
                                        }
                                    }
                                }
                                if (desktop && session != null) {
                                    footerDisplay.orderedItems.filter { session.showsUsagePill(it, footerDisplay) }.forEach { item ->
                                        key(item.id) { ChatUsagePill(item, session, ::openPanel) }
                                    }
                                }
                            }
                            if (session?.provider == "claude" || session?.provider == "codex") {
                                Spacer(Modifier.size(6.dp))
                                Box(contentAlignment = Alignment.Center) {
                                    ComposerTonalAction(
                                        ::openBtw, !sender.running,
                                        colors = IconButtonDefaults.filledTonalIconButtonColors(
                                            containerColor = MaterialTheme.colorScheme.secondaryContainer,
                                            contentColor = MaterialTheme.colorScheme.onSecondaryContainer,
                                        ),
                                    ) {
                                        if (btwPending) {
                                            LoadingIndicator(Modifier.size(24.dp), color = MaterialTheme.colorScheme.onSecondaryContainer)
                                        } else {
                                            Icon(
                                                Icons.Rounded.QuestionAnswer,
                                                if (input.isNotBlank()) stringResource(R.string.chat_chat_screen_013) else stringResource(R.string.chat_chat_screen_012),
                                                Modifier.size(20.dp),
                                            )
                                        }
                                    }
                                    if (btwUnread && !btwPending) {
                                        androidx.compose.material3.Badge(Modifier.align(Alignment.TopEnd).padding(top = 2.dp, end = 2.dp))
                                    }
                                }
                            }
                            val canSend = hasInput()
                            val controlsEnabled = !composerBusy()
                            if (running && canSend && !(manualClaudeComposer && meta?.claudeComposer == true)) {
                                ComposerTonalAction(
                                    { send(now = true) }, controlsEnabled, Modifier.size(44.dp),
                                    colors = IconButtonDefaults.filledTonalIconButtonColors(
                                        containerColor = MaterialTheme.colorScheme.tertiaryContainer,
                                        contentColor = MaterialTheme.colorScheme.onTertiaryContainer,
                                    ),
                                ) { Icon(Icons.Rounded.Bolt, stringResource(R.string.chat_chat_screen_011)) }
                                Spacer(Modifier.size(6.dp))
                            } else {
                                IconButton(onClick = ::startVoice, enabled = controlsEnabled) { Icon(Icons.Rounded.Mic, stringResource(R.string.chat_chat_screen_010)) }
                            }
                            val stop = running && !canSend
                            key(stop) {
                                FilledIconButton(
                                    onClick = { if (stop) interrupt() else send() },
                                    enabled = stop || canSend && controlsEnabled,
                                    shapes = IconButtonDefaults.shapes(),
                                    colors = if (stop) IconButtonDefaults.filledIconButtonColors(
                                        containerColor = MaterialTheme.colorScheme.errorContainer,
                                        contentColor = MaterialTheme.colorScheme.onErrorContainer,
                                    ) else IconButtonDefaults.filledIconButtonColors(),
                                    modifier = Modifier.size(44.dp),
                                ) {
                                    when {
                                        stop -> Icon(Icons.Rounded.Stop, stringResource(R.string.chat_chat_screen_009))
                                        sender.running -> LoadingIndicator(Modifier.size(24.dp))
                                        else -> Icon(Icons.Rounded.ArrowUpward, stringResource(R.string.chat_send))
                                    }
                                }
                            }
                        }
                    }
                }
                ChatFooter(session, footerDisplay, settings?.server?.connectionIdentity(), conn is ConnState.Connected, desktop, ::openPanel)
            }
        }
    }

    androidx.compose.runtime.CompositionLocalProvider(
        LocalOpenAgent provides openAgentAction,
        LocalConversationQuote provides if (session != null && !composerBusy()) { selected ->
            updateInput(appendConversationQuote(input, selected))
            panels = panels - setOf(ChatPanel.Agents, ChatPanel.Files, ChatPanel.Btw)
            focusComposer()
        } else null,
    ) {
    BackScaffold(
        onBack, R.string.chat_back, snackbar = snackbar,
        title = {
            Box {
            Row(
                modifier = Modifier.clip(RoundedCornerShape(8.dp)).clickable(
                    enabled = session != null,
                    onClickLabel = appString(R.string.chat_chat_screen_071), onClick = { headerMenu.value = true },
                ),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (session != null) {
                    ProviderBadge(session.provider, running = session.showsRunning || backgroundCommandOnly, waiting = session.isWaiting, size = 34.dp)
                }
                Spacer(Modifier.size(10.dp))
                Column {
                    Text(session?.title ?: "", maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.titleMedium)
                    session?.cwd?.takeIf { it.isNotBlank() }?.let { path ->
                        Text(
                            shortPath(path),
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
            }
            headerMenu.ActionMenu(hapticArea()) {
                headerMenu.ActionMenuItem(stringResource(R.string.chat_rename_short), Icons.Rounded.EditNote) { openPanel(ChatPanel.Rename) }
                val cwd = session?.cwd.orEmpty()
                CopyMenuItem(R.string.chat_chat_screen_070, R.string.chat_chat_screen_069, cwd, enabled = cwd.isNotBlank())
                CopyMenuItem(R.string.chat_chat_screen_068, R.string.chat_chat_screen_067, sessionId)
                session?.externalId?.takeIf { it.isNotBlank() && it != sessionId }?.let { pcId ->
                    CopyMenuItem(R.string.chat_chat_screen_066, R.string.chat_chat_screen_065, pcId)
                }
            }
            }
        },
        actions = {
            Box {
                val cur = dev.remotecode.ui.common.modeVisual(effectiveMode)
                IconButton(onClick = { modeMenu.value = true }, enabled = modes.isNotEmpty()) { Icon(cur.icon, stringResource(R.string.chat_chat_screen_064, modeLabel), tint = cur.color) }
                modeMenu.ActionMenu(hapticArea()) {
                    Text(stringResource(R.string.chat_chat_screen_063), style = MaterialTheme.typography.labelLarge, modifier = Modifier.padding(horizontal = 16.dp, vertical = 8.dp))
                    visibleModes.forEach { m ->
                        val v = dev.remotecode.ui.common.modeVisual(m.id)
                        val selected = m.id == effectiveMode
                        DropdownMenuItem(
                            leadingIcon = {
                                Surface(shape = CircleShape, color = v.color.copy(alpha = if (selected) 1f else 0.18f), modifier = Modifier.size(34.dp)) {
                                    Box(contentAlignment = Alignment.Center) {
                                        Icon(v.icon, null, tint = if (selected) Color.White else v.color, modifier = Modifier.size(20.dp))
                                    }
                                }
                            },
                            text = {
                                Column {
                                    Text(localizedModeLabel(m), color = if (selected) v.color else Color.Unspecified, fontWeight = if (selected) FontWeight.SemiBold else null)
                                    Text(localizedModeDescription(m), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                }
                            },
                            onClick = modeMenu.closeMenuThen {
                                haptics.tick()
                                act { repo.api.patch(sessionId, mode = m.id) }
                            },
                        )
                    }
                }
            }
            Box {
                IconButton(onClick = { moreMenu.value = true }) { Icon(Icons.Rounded.MoreVert, stringResource(R.string.chat_more)) }
                moreMenu.ActionMenu(hapticArea()) {
                    val fastOn = session?.fastModeActive == true
                    moreMenu.ActionMenuItem(
                        stringResource(R.string.chat_chat_screen_062, modelLabel(session?.model, session?.effort, defaults)),
                        if (fastOn) Icons.Rounded.Bolt else Icons.Rounded.Memory,
                        iconLabel = if (fastOn) stringResource(R.string.chat_fast_mode_on) else null,
                    ) { openPanel(ChatPanel.Model) }
                    if (session != null && (session.provider == "claude" || session.provider == "codex")) {
                        val fastEnabled = fastSupported || fastOn
                        val state = when {
                            fastOn -> R.string.chat_on
                            session.fastMode == null -> R.string.chat_chat_screen_061
                            else -> R.string.chat_off
                        }
                        val subtitle = when {
                            !fastSupported -> R.string.chat_chat_screen_060
                            fastOn && session.fastModeState == "cooldown" -> R.string.chat_chat_screen_059
                            else -> R.string.chat_chat_screen_058
                        }
                        moreMenu.ActionMenuItem(
                            stringResource(R.string.chat_fast_mode_state, stringResource(state)), Icons.Rounded.Bolt,
                            enabled = fastEnabled, summary = stringResource(subtitle),
                            iconTint = if (fastOn) MaterialTheme.colorScheme.tertiary else MaterialTheme.colorScheme.onSurfaceVariant,
                            trailing = { Switch(checked = fastOn, onCheckedChange = null, enabled = fastEnabled) },
                        ) { act { repo.api.patch(sessionId, fastMode = !fastOn) } }
                    }
                    HorizontalDivider(Modifier.padding(vertical = 4.dp))
                    moreMenu.ActionMenuItem(
                        stringResource(if (fullscreen) R.string.chat_exit_fullscreen else R.string.chat_fullscreen),
                        if (fullscreen) Icons.Rounded.FullscreenExit else Icons.Rounded.Fullscreen,
                    ) { fullscreen = !fullscreen }
                    moreMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_057, ThinkingModes.label(display.thinking)), Icons.Rounded.Lightbulb, closeOnClick = false) {
                        val next = when (display.thinking) { "full" -> "summary"; "summary" -> "off"; else -> "full" }
                        scope.launch { repo.settingsStore.setThinking(next) }
                    }
                    moreMenu.ActionMenuItem(if (display.toolDetail) stringResource(R.string.chat_chat_screen_056) else stringResource(R.string.chat_chat_screen_055), Icons.Rounded.Build, closeOnClick = false) {
                        scope.launch { repo.settingsStore.setSwitch(AppSwitchSetting.ToolDetail, !display.toolDetail) }
                    }
                    AppSwitchSetting.wraps.forEach { wrap ->
                        val checked = wrap.checked(settings)
                        moreMenu.ActionMenuItem(
                            stringResource(wrap.label), Icons.AutoMirrored.Rounded.WrapText, closeOnClick = false,
                            trailing = { Switch(checked = checked, onCheckedChange = null) },
                            modifier = Modifier.semantics {
                                role = Role.Switch
                                toggleableState = ToggleableState(checked)
                            },
                        ) { scope.launch { repo.settingsStore.setSwitch(wrap, !checked) } }
                    }
                    moreMenu.ActionMenuItem(
                        stringResource(R.string.chat_chat_screen_054), Icons.Rounded.Visibility,
                        summary = if (footerDisplay.visibleCount == 0) stringResource(R.string.chat_chat_screen_053)
                        else stringResource(R.string.chat_chat_screen_052, footerDisplay.visibleCount),
                    ) { openPanel(ChatPanel.Footer) }
                    HorizontalDivider(Modifier.padding(vertical = 4.dp))
                    moreMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_051, agents.size), Icons.Rounded.SmartToy) {
                        openPanel(ChatPanel.Agents)
                    }
                    if (session?.provider == "claude") {
                        moreMenu.ActionMenuItem(stringResource(R.string.chat_workflow_title), Icons.Rounded.AccountTree) {
                            showWorkflow = true
                        }
                    }
                    moreMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_050, remember(edits) { changedFileCount(edits) }), Icons.Rounded.EditNote) {
                        openPanel(ChatPanel.Files)
                    }
                    moreMenu.ActionMenuItem(stringResource(R.string.chat_terminal), Icons.Rounded.Terminal) {
                        onTerminals(session?.cwd.orEmpty())
                    }
                    val hasProject = !session?.cwd.isNullOrBlank()
                    moreMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_049), Icons.Rounded.FolderOpen, hasProject, onClick = onProjectFiles)
                    HorizontalDivider(Modifier.padding(vertical = 4.dp))
                    moreMenu.ActionMenuItem(stringResource(R.string.chat_rename)) { openPanel(ChatPanel.Rename) }
                    if (session?.watching == true) {
                        moreMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_048)) { openPanel(ChatPanel.Takeover) }
                    }
                    if (session?.live == true) {
                        moreMenu.ActionMenuItem(stringResource(R.string.chat_chat_screen_047)) { act { repo.api.detach(sessionId) } }
                    }
                    moreMenu.ActionMenuItem(stringResource(R.string.chat_reload), onClick = ::reloadTimeline)
                }
            }
        },
    ) { pad ->
        val canRewind = session?.provider == "claude" && session.watching != true
        BoxWithConstraints(
            Modifier.padding(pad).consumeWindowInsets(pad).fillMaxSize(),
            contentAlignment = Alignment.TopCenter,
        ) {
            val sidePane = chatPaneWidth(maxWidth)
            val desktop = sidePane > 0.dp
            androidx.compose.runtime.CompositionLocalProvider(
                LocalRewind provides if (canRewind) { e -> rewindTarget = e } else null,
                LocalDeliverNow provides { act { repo.api.interrupt(sessionId) } },
                LocalNextStep provides NextStep(if (conn is ConnState.Connected) nextStepId else null, ::reply),
                LocalCrossSessionReply provides if (session != null && conn is ConnState.Connected && !composerBusy()) { prompt ->
                    if (prompt.isNotBlank()) {
                        appendInput(prompt, "\n\n")
                        focusComposer()
                    }
                } else null,
                androidx.compose.ui.platform.LocalUriHandler provides linkHandler,
            ) {
                Row(Modifier.widthIn(max = ChatContentMaxWidth + sidePane * 2f).fillMaxSize()) {
                    if (desktop) {
                        ChatSessionPane(
                            sessions, sessionId, onOpenSession, Modifier.width(sidePane).fillMaxHeight(),
                        )
                    }
                    Column(Modifier.weight(1f).fillMaxHeight()) {
                        Box(Modifier.weight(1f).fillMaxWidth()) {
                            LazyColumn(
                                state = list,
                                reverseLayout = true,
                                contentPadding = PaddingValues(top = 8.dp, bottom = 8.dp),
                                modifier = Modifier.fillMaxSize().padding(end = if (showMinimap) ChatMinimapWidth else 0.dp),
                            ) {
                                if (workingStatus != null) {
                                    item(key = "__status") {
                                        WorkingRow(workingStatus, modifier = Modifier.animateItem())
                                    }
                                }
                                items(entries.asReversed(), key = { it.id }, contentType = { it.kind }) { e ->
                                    entryRenderer.EntryView(e, modifier = Modifier.animateItem())
                                }
                                if (timeline.loading && entries.isEmpty()) {
                                    item(key = "__loading") {
                                        Box(Modifier.fillMaxWidth().padding(48.dp), contentAlignment = Alignment.Center) { LoadingIndicator() }
                                    }
                                }
                                timeline.error?.takeUnless { timeline.loading }?.let { err ->
                                    item(key = "__error") {
                                        Column(Modifier.fillMaxWidth().padding(horizontal = 24.dp, vertical = 8.dp)) {
                                            Text(err, color = MaterialTheme.colorScheme.error)
                                            TextButton(onClick = ::reloadTimeline) { Text(stringResource(R.string.chat_reload)) }
                                        }
                                    }
                                }
                            }
                            if (showMinimap) {
                                ConversationMinimap(navigation, Modifier.align(Alignment.CenterEnd).fillMaxHeight()) { toNewest ->
                                    follow = toNewest
                                }
                            } else if (!minimapEnabled) {
                                ConversationRail(navigation, Modifier.align(Alignment.CenterEnd).fillMaxHeight()) { toNewest ->
                                    follow = toNewest
                                }
                            }
                            ScrollHaptics(navigation)
                            androidx.compose.animation.AnimatedVisibility(
                                visible = !follow && entries.isNotEmpty(),
                                enter = scaleIn() + fadeIn(),
                                exit = scaleOut() + fadeOut(),
                                modifier = Modifier.align(Alignment.BottomCenter).padding(bottom = 12.dp),
                            ) {
                                JumpToNewestButton(R.string.chat_chat_screen_043) {
                                    follow = true
                                    scope.launch { list.scrollToItem(0) }
                                }
                            }
                        }
                        Composer(desktop)
                    }
                    if (desktop) {
                        entryRenderer.ChatActivityPane(
                            agents, allEntries, Modifier.width(sidePane).fillMaxHeight(),
                        )
                    }
                }
            }
        }
    }

    if (ChatPanel.Model in panels && session != null) {
        ModelPicker(
            session.provider, session.model.concreteModel(), session.effort,
            onDismiss = { panels -= ChatPanel.Model },
            ultra = if (session.provider == "claude") session.ultra else null,
            fastMode = session.fastMode,
            fastModeState = session.fastModeState,
        ) { m, e, u, f ->
            haptics.confirm()
            panels -= ChatPanel.Model
            act {
                repo.api.setModel(sessionId, m, e, fastMode = f)
                // 強さの変更で Ultra が外れるため、最後に適用する。
                if (u != null && u != session.ultra) repo.api.setUltra(sessionId, u)
            }
        }
    }
    if (ChatPanel.Takeover in panels) {
        ConfirmationDialog(
            title = stringResource(R.string.chat_chat_screen_042),
            confirm = stringResource(R.string.chat_chat_screen_040),
            cancel = stringResource(R.string.chat_chat_screen_039),
            onDismiss = { panels -= ChatPanel.Takeover },
            onConfirm = {
                haptics.confirm()
                panels -= ChatPanel.Takeover
                act { repo.api.takeover(sessionId) }
            },
        ) { Text(stringResource(R.string.chat_chat_screen_041)) }
    }
    androidx.compose.runtime.CompositionLocalProvider(androidx.compose.ui.platform.LocalUriHandler provides linkHandler) {
        if (ChatPanel.Agents in panels && isForeground) entryRenderer.AgentsSheet(agents) { panels -= ChatPanel.Agents }
        if (ChatPanel.Files in panels) entryRenderer.ChangedFilesSheet(edits) { panels -= ChatPanel.Files }
        if (showWorkflow && isForeground && session?.provider == Providers.CLAUDE && openAgentAction != null) {
            workflowSheetState.SaveableStateProvider(sessionId) {
                SessionClaudeWorkflowSheet(
                    repo = repo,
                    sessionId = sessionId,
                    serverIdentity = quoteIdentity,
                    connected = conn is ConnState.Connected,
                    running = running,
                    timeline = allEntries,
                    onDismiss = ::dismissWorkflow,
                    canJumpToEntry = { navigation.listIndex(it) != null },
                    openAgent = openAgentAction,
                    onJumpToEntry = { id ->
                        navigation.listIndex(id)?.let { index ->
                            dismissWorkflow()
                            follow = false
                            scope.launch { list.scrollToItem(index) }
                        }
                    },
                )
            }
        }
    }
    agentOpenError?.let { message ->
        TextButtonDialog(onDismiss = { agentOpenError = null }) { Text(message) }
    }
    if (ChatPanel.Context in panels) ContextSheet(sessionId) { panels -= ChatPanel.Context }
    if (ChatPanel.Cache in panels) CacheSheet(sessionId) { panels -= ChatPanel.Cache }
    if (ChatPanel.Usage in panels && session != null) UsageSheet(session.provider) { panels -= ChatPanel.Usage }
    if (showGit && session != null) GitSheet(sessionId) { showGit = false }
    if (ChatPanel.Footer in panels) {
        FooterDisplayDialog(
            initial = footerDisplay,
            onSave = repo.settingsStore::setFooterDisplay,
            onDismiss = { panels -= ChatPanel.Footer },
            onSaveError = { snackbar.showSnackbar(appString(R.string.chat_chat_screen_038)) },
        )
    }
    if (ChatPanel.Btw in panels) {
        BtwSheet(
            sessionId = sessionId,
            initial = btwAsk,
            onDismiss = ::dismissBtw,
            onUseInChat = { q ->
                appendInput(q, "\n")
                dismissBtw()
            },
        )
    }
    linkTarget?.let { l -> LinkSheet(l, sessionId) { linkTarget = null } }
    rewindTarget?.let { target ->
        var files by remember(target.id) { mutableStateOf(false) }
        ConfirmationDialog(
            title = stringResource(R.string.chat_chat_screen_037),
            confirm = stringResource(R.string.chat_chat_screen_030),
            cancel = stringResource(R.string.chat_cancel_short),
            onDismiss = { rewindTarget = null },
            onConfirm = {
                haptics.confirm()
                rewindTarget = null
                act {
                    val r = repo.api.rewind(sessionId, target.id, files)
                    repo.loadTimeline(sessionId, force = true)
                    if (input.isBlank()) updateInput(r.text)
                    when {
                        r.filesError != null -> snackbar.showSnackbar(appString(R.string.chat_chat_screen_033, r.filesError))
                        r.filesChanged != null -> snackbar.showSnackbar(appString(R.string.chat_chat_screen_032, r.filesChanged.size))
                        else -> snackbar.showSnackbar(appString(R.string.chat_chat_screen_031))
                    }
                }
            },
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(stringResource(R.string.chat_chat_screen_036))
                Text(
                    "「${target.text?.lineSequence()?.firstOrNull().orEmpty().take(60)}」",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Row(
                    Modifier.fillMaxWidth().clip(RoundedCornerShape(12.dp)).clickable { files = !files },
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    androidx.compose.material3.Checkbox(checked = files, onCheckedChange = { files = it })
                    Column {
                        Text(stringResource(R.string.chat_chat_screen_035))
                        Text(stringResource(R.string.chat_chat_screen_034), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
        }
    }

    if (ChatPanel.Rename in panels && session != null) ConversationRenameDialog(
        session.title, R.string.chat_rename, R.string.chat_save, R.string.chat_cancel_short,
        onDismiss = { panels -= ChatPanel.Rename },
    ) { title ->
        act { repo.api.patch(sessionId, title = title) }
    }
    }
}

@Composable
internal fun ConversationRenameDialog(
    name: String, @androidx.annotation.StringRes title: Int, @androidx.annotation.StringRes save: Int, @androidx.annotation.StringRes cancel: Int,
    onDismiss: () -> Unit, requireNonBlank: Boolean = false, onRename: (String) -> Unit,
) {
    var draft by remember { mutableStateOf(name) }
    ConfirmationDialog(
        stringResource(title), stringResource(save), stringResource(cancel), onDismiss,
        onConfirm = { onDismiss(); onRename(draft) }, enabled = !requireNonBlank || draft.isNotBlank(),
    ) { OutlinedTextField(value = draft, onValueChange = { draft = it }, singleLine = true) }
}

@Composable
private fun WorkingRow(@androidx.annotation.StringRes label: Int, modifier: Modifier = Modifier) {
    Row(
        modifier.fillMaxWidth().padding(horizontal = 18.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        LoadingIndicator(Modifier.size(36.dp))
        Spacer(Modifier.size(10.dp))
        Text(
            stringResource(label),
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

private fun prettyModel(model: String?): String {
    if (model.isNullOrBlank()) return appString(R.string.chat_chat_screen_026)
    val m = model.removePrefix("claude-")
    val parts = m.split("-")
    if (parts.size >= 2 && parts[0].all { it.isLetter() } && parts.drop(1).all { p -> p.all { it.isDigit() } }) {
        return parts[0].replaceFirstChar { it.uppercase() } + " " + parts.drop(1).joinToString(".")
    }
    if (m.startsWith("gpt", ignoreCase = true)) return "GPT" + m.drop(3)
    return m.replaceFirstChar { it.uppercase() }
}

@Composable
private fun ComposerNotice(@androidx.annotation.StringRes label: Int, color: Color) {
    Text(stringResource(label), Modifier.padding(start = 8.dp, bottom = 6.dp), style = MaterialTheme.typography.labelMedium, color = color)
}

@Composable
private fun ComposerTonalAction(
    onClick: () -> Unit, enabled: Boolean, modifier: Modifier = Modifier.size(40.dp),
    colors: IconButtonColors = IconButtonDefaults.filledTonalIconButtonColors(),
    content: @Composable () -> Unit,
) = FilledTonalIconButton(
    onClick = onClick, enabled = enabled, modifier = modifier, colors = colors,
    shapes = IconButtonDefaults.shapes(), content = content,
)

private val compactFooterItems = setOf(ChatFooterItem.CONTEXT, ChatFooterItem.CACHE, ChatFooterItem.USAGE)

private fun SessionInfo.canOpenContext() = provider in Providers.all

private fun SessionInfo.showsUsagePill(item: ChatFooterItem, display: ChatFooterDisplay): Boolean =
    display.isVisible(item) && when (item) {
        ChatFooterItem.CONTEXT -> canOpenContext() || context?.let { it.max > 0 || it.used > 0 } == true
        ChatFooterItem.CACHE -> provider == Providers.CLAUDE || stats?.cache != null
        ChatFooterItem.USAGE -> true
        else -> false
    }

@Composable
private fun ChatUsagePill(item: ChatFooterItem, session: SessionInfo, onOpenPanel: (ChatPanel) -> Unit) {
    androidx.compose.runtime.CompositionLocalProvider(androidx.compose.material3.LocalMinimumInteractiveComponentSize provides 0.dp) {
        when (item) {
            ChatFooterItem.CONTEXT -> ContextRing(session.context) { if (session.canOpenContext()) onOpenPanel(ChatPanel.Context) }
            ChatFooterItem.CACHE -> CachePill(session.stats?.cache) { onOpenPanel(ChatPanel.Cache) }
            ChatFooterItem.USAGE -> UsagePill(session.provider) { onOpenPanel(ChatPanel.Usage) }
            else -> Unit
        }
    }
}

@Composable
private fun ChatFooter(
    session: SessionInfo?, display: ChatFooterDisplay,
    server: ConnectionIdentity?, connected: Boolean, desktop: Boolean, onOpenPanel: (ChatPanel) -> Unit,
) {
    if (session == null || display.visibleCount == 0) return
    val repo = RemoteCodeApp.instance.repository
    val meta by repo.meta.collectAsState()
    val gitStatuses by repo.git.collectAsState()
    val money = rememberUsageMoney(meta)
    val parts = buildList {
        if (!display.stats) return@buildList
        usageMetrics(session.stats, display, money).forEach { add("${appString(it.label)} ${it.value}") }
        session.stats?.takeIf { it.bytes > 0 }?.let { add(appString(R.string.chat_chat_screen_006, byteSizeText(it.bytes))) }
    }
    val gitStatus = gitStatuses[session.id]
    val visible = display.orderedItems.filter { item ->
        display.isVisible(item) && when (item) {
            ChatFooterItem.STATS -> parts.isNotEmpty()
            ChatFooterItem.GIT -> gitStatus?.isRepo == true || gitStatus?.error != null
            else -> !desktop && session.showsUsagePill(item, display)
        }
    }
    if (visible.isEmpty()) return
    // コンパクト項目は折り返し、統計と Git は一行ずつ表示する。
    val groups = mutableListOf<MutableList<ChatFooterItem>>()
    visible.forEach { item ->
        if (item in compactFooterItems && groups.lastOrNull()?.lastOrNull() in compactFooterItems) groups.last().add(item)
        else groups.add(mutableListOf(item))
    }
    androidx.compose.runtime.CompositionLocalProvider(androidx.compose.material3.LocalMinimumInteractiveComponentSize provides 0.dp) {
        Column(Modifier.padding(vertical = 4.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            groups.forEach { group ->
                val first = group.first()
                key(first.id) {
                    if (first == ChatFooterItem.GIT) {
                        gitStatus?.let { GitStatusBar(session.id, session.cwd, it, server, connected) { onOpenPanel(ChatPanel.Git) } }
                    } else {
                        val stats = first == ChatFooterItem.STATS
                        FlowRow(
                            Modifier.fillMaxWidth().padding(horizontal = 4.dp),
                            horizontalArrangement = Arrangement.spacedBy(if (stats) 10.dp else 4.dp),
                            verticalArrangement = if (stats) Arrangement.Top else Arrangement.spacedBy(4.dp),
                            itemVerticalAlignment = if (stats) Alignment.Top else Alignment.CenterVertically,
                        ) {
                            if (stats) parts.forEach { part ->
                                Text(part, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            } else group.forEach { item ->
                                key(item.id) { ChatUsagePill(item, session, onOpenPanel) }
                            }
                        }
                    }
                }
            }
        }
    }
}

internal fun shortTokens(n: Long): String = when {
    n >= 1_000_000 -> "%.1f".format(n / 1_000_000.0).removeSuffix(".0") + "M"
    n >= 1_000 -> "${n / 1000}k"
    else -> n.toString()
}

internal fun byteSizeText(n: Long): String = when {
    n >= 1_048_576 -> "%.1f MB".format(n / 1_048_576.0)
    n >= 1024 -> "%.0f KB".format(n / 1024.0)
    else -> "$n B"
}

@Composable
private fun ContextRing(ctx: dev.remotecode.data.ContextUsage?, onClick: () -> Unit) {
    val window = ctx?.takeIf { it.max > 0 }
    val used = ctx?.used?.takeIf { it > 0 }
    val color = when {
        window == null -> MaterialTheme.colorScheme.onSurfaceVariant
        window.percent >= 85 -> MaterialTheme.colorScheme.error
        window.percent >= 65 -> MaterialTheme.colorScheme.tertiary
        else -> MaterialTheme.colorScheme.primary
    }
    UsagePillFrame(onClick) {
        UsagePillValue(
            label = when {
                window != null -> "${window.percent}%  ${shortTokens(window.used)}/${shortTokens(window.max)}"
                used != null -> stringResource(R.string.chat_context_used_tokens, shortTokens(used))
                else -> "–"
            },
            color = color,
            progress = window?.let { { it.percent / 100f } },
        ) { Icon(Icons.Rounded.Memory, stringResource(R.string.chat_context), Modifier.size(13.dp), tint = color) }
    }
}

@Composable
private fun CommandSuggestions(
    commands: List<CommandInfo>?,
    filter: TextFieldValue?,
    onFilterChange: (TextFieldValue) -> Unit,
    onFilterKeyEvent: (KeyEvent) -> Boolean,
    onPick: (CommandInfo) -> Unit,
    onClose: () -> Unit,
) {
    Surface(
        color = MaterialTheme.colorScheme.surfaceContainerHigh,
        shape = RoundedCornerShape(20.dp),
        modifier = Modifier.fillMaxWidth().padding(bottom = 8.dp),
    ) {
        Column(Modifier.padding(vertical = 6.dp)) {
            Row(Modifier.padding(horizontal = 14.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(stringResource(R.string.chat_chat_screen_005), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, modifier = Modifier.weight(1f))
                IconButton(onClick = onClose) { Icon(Icons.Rounded.Close, stringResource(R.string.chat_close), Modifier.size(18.dp)) }
            }
            if (filter != null) {
                OutlinedTextField(
                    value = filter,
                    onValueChange = onFilterChange,
                    placeholder = { Text(stringResource(R.string.chat_chat_screen_004)) },
                    singleLine = true,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth().padding(horizontal = 12.dp).onPreviewKeyEvent(onFilterKeyEvent),
                )
            }
            when {
                commands == null -> Box(Modifier.fillMaxWidth().padding(16.dp), contentAlignment = Alignment.Center) { LoadingIndicator(Modifier.size(32.dp)) }
                else -> {
                    LazyColumn(Modifier.heightIn(max = 260.dp)) {
                        items(commands, key = { it.kind + it.name }) { c ->
                            Row(
                                Modifier.fillMaxWidth().clickable { onPick(c) }.padding(horizontal = 16.dp, vertical = 8.dp),
                                verticalAlignment = Alignment.CenterVertically,
                            ) {
                                Column(Modifier.weight(1f)) {
                                    Text(
                                        (if (c.kind == "skill") "$" else "/") + c.name + if (c.argumentHint.isNotBlank()) " " + c.argumentHint else "",
                                        style = MaterialTheme.typography.bodyMedium.copy(fontFamily = dev.remotecode.ui.theme.Mono),
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    if (c.description.isNotBlank()) {
                                        Text(c.description, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
                                    }
                                }
                                Text(
                                    when (c.kind) { "skill" -> stringResource(R.string.chat_chat_screen_003); "action" -> stringResource(R.string.chat_chat_screen_002); else -> "" },
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.tertiary,
                                )
                            }
                        }
                        if (commands.isEmpty()) item { Text(stringResource(R.string.chat_chat_screen_001), modifier = Modifier.padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant) }
                    }
                }
            }
        }
    }
}

private suspend fun loadAttachment(context: Context, uri: Uri): ImageAttachment? = withContext(Dispatchers.IO) {
    runCatching {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        context.contentResolver.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, bounds) }
        var sample = 1
        while (maxOf(bounds.outWidth, bounds.outHeight) / sample > 3200) sample *= 2
        val opts = BitmapFactory.Options().apply { inSampleSize = sample }
        val raw = context.contentResolver.openInputStream(uri)?.use { BitmapFactory.decodeStream(it, null, opts) } ?: return@runCatching null
        val scale = 1600f / maxOf(raw.width, raw.height)
        val bmp = if (scale < 1f) Bitmap.createScaledBitmap(raw, (raw.width * scale).toInt().coerceAtLeast(1), (raw.height * scale).toInt().coerceAtLeast(1), true) else raw
        val out = ByteArrayOutputStream()
        bmp.compress(Bitmap.CompressFormat.JPEG, 85, out)
        val previewScale = (160f / maxOf(bmp.width, bmp.height)).coerceAtMost(1f)
        val preview = Bitmap.createScaledBitmap(bmp, (bmp.width * previewScale).toInt().coerceAtLeast(1), (bmp.height * previewScale).toInt().coerceAtLeast(1), true)
        ImageAttachment(uri, ImagePayload("image/jpeg", Base64.encodeToString(out.toByteArray(), Base64.NO_WRAP)), preview)
    }.getOrNull()
}
