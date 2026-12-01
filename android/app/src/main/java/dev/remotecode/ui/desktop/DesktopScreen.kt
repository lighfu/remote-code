package dev.remotecode.ui.desktop

import android.os.SystemClock
import androidx.activity.compose.LocalActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.VolumeUp
import androidx.compose.material.icons.rounded.*
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import dev.remotecode.R
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.*
import dev.remotecode.i18n.appString
import dev.remotecode.ui.settings.ChoiceChips
import dev.remotecode.ui.common.runUiRequest
import dev.remotecode.ui.common.BackTopBar
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.FlowPreview
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.timeout
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import java.io.InterruptedIOException
import java.text.NumberFormat
import kotlin.time.Duration.Companion.seconds

private fun DesktopFrame.fresh() = isFreshFrame(headers.validatedAtMs)
private fun DesktopFrame.readyForInput(expectedLayout: String?, awaitingDisplays: Boolean) = fresh() && !awaitingDisplays && layout == expectedLayout

private data class SeenDesktopLayout(val id: String? = null, val awaitingDisplays: Boolean = false)

private data class DesktopInputNotice(val message: String, val rejected: RejectedDesktopFrame? = null)

private const val FrameLifetimeMs = 5_000L
private const val RecoveryBitrateKbps = 6_000
private const val RecoveryFps = 12
internal const val AllDisplays = "all"
private const val DesktopNoticeClearDelayMs = 3_000L
private const val DesktopNoticeChangeDelayMs = 750L
private const val DesktopNoticeShowDelayMs = 200L
private val DesktopScrollActions = listOf(
    Triple(3, R.string.desktop_scroll_up, Icons.Rounded.KeyboardArrowUp),
    Triple(-3, R.string.desktop_scroll_down, Icons.Rounded.KeyboardArrowDown),
)

private fun isFreshFrame(capturedAt: Long) = SystemClock.elapsedRealtime() - capturedAt < FrameLifetimeMs

@Composable
private fun rememberDesktopNotice(message: String?, enabled: Boolean, vararg resetKeys: Any?): String? {
    var visible by remember(enabled, *resetKeys) { mutableStateOf<String?>(null) }
    LaunchedEffect(message, enabled, *resetKeys) {
        if (enabled && visible != message) {
            delay(when {
                message == null -> DesktopNoticeClearDelayMs
                visible == null -> DesktopNoticeShowDelayMs
                else -> DesktopNoticeChangeDelayMs
            })
            visible = message
        }
    }
    return visible
}

internal fun layoutNeedsMonitorRefresh(previous: String?, frame: String, monitorLayout: String?): Boolean =
    previous != frame && if (monitorLayout != null) monitorLayout != frame else previous != null

private fun desktopFailureLog(error: Exception): String {
    val status = desktopFailureStatus(error).takeIf { it != 0 }
    if (status == 429) return appString(R.string.desktop_log_busy)
    val detail = status?.let { "HTTP $it" } ?: (error.cause ?: error).javaClass.simpleName
    return appString(R.string.desktop_log_failure, detail)
}

@Composable
@OptIn(FlowPreview::class)
internal fun DesktopScreen(onBack: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val identity by repo.activeServerIdentity.collectAsState()
    val pairedToken = remember { repo.settings.value?.server?.token ?: repo.api.server?.token }
    val target = repo.api.server?.takeIf { it.connectionIdentity() == identity && it.token == pairedToken }
    val desktop = repo.api.desktop
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val state by lifecycle.currentStateFlow.collectAsState()
    val active = state == Lifecycle.State.RESUMED
    var display by rememberSaveable { mutableStateOf(AllDisplays) }
    val scope = rememberCoroutineScope()
    var prefs by remember { mutableStateOf(repo.settings.value?.desktop ?: DesktopPreferences()) }
    var full by rememberSaveable { mutableStateOf(false) }
    var options by remember { mutableStateOf(false) }
    var keyboard by remember { mutableStateOf(false) }
    var help by remember { mutableStateOf(false) }
    var surface by remember(identity, display) { mutableStateOf<DesktopSurface?>(null) }
    var zoom by remember(identity, display) { mutableFloatStateOf(1f) }
    val canZoomOut by remember(identity, display) { derivedStateOf { zoom > 1f } }
    val canZoomIn by remember(identity, display) { derivedStateOf { zoom < MaxDesktopZoom } }
    var refresh by remember { mutableIntStateOf(0) }
    val log = remember(identity, display) { DesktopEventLog() }
    var displayRefresh by remember { mutableIntStateOf(0) }
    var capabilities by remember(identity) { mutableStateOf<DesktopDisplays?>(null) }
    var layout by remember(identity, display) { mutableStateOf(SeenDesktopLayout()) }
    val supportsNative = capabilities?.nativeResolution == true
    val resolution = if (!supportsNative && prefs.resolution == DesktopResolution.Native) DesktopResolution.High else prefs.resolution
    var pausedAt by remember(identity, display, active) { mutableStateOf<Long?>(null) }
    var inputReset by remember(identity, display, active) { mutableIntStateOf(0) }
    val control = prefs.control && capabilities != null && !layout.awaitingDisplays &&
        (capabilities?.layout == null || capabilities?.layout == layout.id)
    val inputEnabled = control && pausedAt == null
    val displays = capabilities?.displays.orEmpty()
    val captures = remember(capabilities) { capabilities?.captureMethods.orEmpty().filter { it in setOf("auto", "gdi", "dxgi") }.ifEmpty { listOf("gdi") } }
    val codecs = remember(capabilities) { capabilities?.codecs.orEmpty().filter { it in setOf("jpeg", "png") }.ifEmpty { listOf("jpeg") } }
    val capture = prefs.capture.takeIf { it in captures } ?: captures.first()
    val codec = prefs.codec.takeIf { it in codecs } ?: codecs.first()
    val compression = prefs.compressionFor(codec, capabilities?.compressionControls == true)
    val supportsTouchpad = capabilities?.touchpad == true
    val supportsClipboard = capabilities?.clipboard == true
    val supportsAudio = capabilities?.audio == true
    val touchpad = prefs.touchpad && supportsTouchpad
    val liveDrag = touchpad && capabilities?.liveDrag == true
    var displayError by remember(identity) { mutableStateOf<String?>(null) }
    val frameRate = remember(identity, display, resolution, capture, codec, active, refresh) { ReceivedFrameRate(SystemClock.elapsedRealtime()) }
    var frame by remember(frameRate) { mutableStateOf<DesktopFrame?>(null) }
    var frameError by remember(frameRate) { mutableStateOf<String?>(null) }
    val drawnRate = remember(frameRate) { ReceivedFrameRate(SystemClock.elapsedRealtime()) }
    var measuredFps by remember(frameRate) { mutableStateOf<Float?>(null) }
    val telemetry = remember(frameRate) { DesktopStreamTelemetry(SystemClock.elapsedRealtime()) }
    val history = remember(frameRate) { mutableStateListOf<DesktopOverlaySample>() }
    val supportsBitrate = capabilities?.streamBitrate == true && capabilities?.frameStream == true
    val autoBitrate = remember(frameRate, prefs.bitrateMbps, target?.url, prefs.fps) {
        if (target != null && isPublicUrl(target.url)) DesktopAutoBitrate(32_000, 64_000)
        else DesktopAutoBitrate(64_000, 120_000)
    }
    var autoKbps by remember(autoBitrate) { mutableIntStateOf(autoBitrate.initialKbps) }
    val adaptiveVideo = prefs.bitrateMbps == 0
    var reducedVideo by remember(frameRate, adaptiveVideo, prefs.fps) { mutableStateOf(false) }
    val autoEnabled = supportsBitrate && adaptiveVideo
    val bitrateKbps = when {
        !supportsBitrate || prefs.bitrateMbps < 0 -> null
        autoEnabled -> autoKbps
        else -> prefs.bitrateMbps * 1000
    }
    var debugStats by remember(frameRate) { mutableStateOf<DesktopDebugStats?>(null) }
    var inputNotice by remember(identity, display, active) { mutableStateOf<DesktopInputNotice?>(null) }
    val inputError = rememberDesktopNotice(inputNotice?.message, active && prefs.control && pausedAt == null, identity, display)
    var clipboardFailure by remember(identity, prefs.clipboard, active) { mutableStateOf<String?>(null) }
    var lastPoint by remember(identity, display) { mutableStateOf<Pair<String, DesktopPoint>?>(null) }
    var draft by remember(identity) { mutableStateOf("") }
    val inputLayout = layout.id
    var motionDisabled by remember(identity, display, active, refresh) { mutableStateOf(false) }
    val supportsMotion = capabilities?.motionStream == true && !motionDisabled
    val mergeRelativeMotion = display != AllDisplays || displays.size <= 1
    val commands = remember(identity, display, resolution, capture, codec, touchpad, liveDrag, active, inputEnabled, refresh, inputReset,
        inputLayout, supportsMotion, mergeRelativeMotion) { DesktopInputQueue(mergeRelativeMotion) }
    val currentCommands by rememberUpdatedState(commands)
    var sendingText by remember(commands) { mutableStateOf(false) }

    fun closeInput(queue: DesktopInputQueue) {
        queue.close()
        surface?.resetCursorPrediction(cancelTouches = true)
    }

    DisposableEffect(commands) { onDispose { closeInput(commands) } }

    fun pauseDesktop(at: Long = SystemClock.elapsedRealtime()) {
        if (pausedAt != null) return
        pausedAt = at
        frameError = null
        inputNotice = null
        lastPoint = null
        inputReset++
        closeInput(currentCommands)
    }

    fun updatePreferences(next: DesktopPreferences) {
        prefs = next
        scope.launch { repo.settingsStore.setDesktop(next, pairedToken) }
    }

    LaunchedEffect(frameRate, active, autoBitrate, autoEnabled) {
        if (!active) return@LaunchedEffect
        while (true) {
            delay(1000L)
            val now = SystemClock.elapsedRealtime()
            val sample = telemetry.sample(now, drawnRate.fps(now))
            if (autoEnabled && pausedAt == null) {
                val next = autoBitrate.nextKbps(autoKbps, sample)
                if (next != autoKbps) {
                    if (reducedVideo && next > RecoveryBitrateKbps) reducedVideo = false
                    log.add(appString(R.string.desktop_log_auto_target, next / 1000f))
                    autoKbps = next
                }
            }
            if (options || prefs.debugOverlay) measuredFps = frameRate.fps(now)
            if (prefs.debugOverlay) {
                val shown = frame
                if (shown != null) {
                    debugStats = DesktopDebugStats(shown.image.width, shown.image.height, shown.captureMethod,
                        shown.codec, shown.headers.captureMs, shown.decodeMs, sample.fps)
                }
                while (history.isNotEmpty() && now - history.first().atMs > DesktopFpsWindowMs) history.removeAt(0)
                history.add(sample)
            } else if (history.isNotEmpty()) {
                history.clear()
                debugStats = null
            }
        }
    }

    LaunchedEffect(target, active, displayRefresh, display) {
        if (target == null || !active) return@LaunchedEffect
        val ticket = displayRefresh
        val retry = DesktopBackoff()
        while (true) {
            log.add(appString(R.string.desktop_log_displays))
            runUiRequest<Unit>(onError = { e ->
                log.add(desktopFailureLog(e))
                if (desktopFailureStatus(e) == DesktopPausedStatus) {
                    pauseDesktop()
                    retry.reset()
                    delay(InitialDesktopRetryMs)
                    continue
                }
                displayError = e.localizedMessage ?: appString(R.string.desktop_invalid_frame)
                if (!temporaryDesktopFailure(e)) break
            }) {
                val info = desktop.displayInfo(target)
                if (ticket != displayRefresh) break
                capabilities = info
                displayError = null
                if (!layout.awaitingDisplays || info.layout == null || info.layout == layout.id) {
                    layout = layout.copy(awaitingDisplays = false)
                    break
                }
            }
            delay(retry.nextDelay())
        }
    }

    val streaming = capabilities?.frameStream == true
    val conditional = capabilities?.conditionalFrames == true
    val separateCursor = capabilities?.cursorMetadata == true
    val regions = capabilities?.regionFrames == true
    val ready = capabilities != null || displayError != null
    val video = DesktopCapture(display, resolution, capture, codec, separateCursor, prefs.decodeColor, compression)
    LaunchedEffect(target, active, video, refresh, streaming, conditional, regions, ready,
        prefs.fps, bitrateKbps, adaptiveVideo, autoBitrate, prefs.decodeLatest) {
        if (target == null || !active || !ready) return@LaunchedEffect
        val reducedCapture = video.copy(resolution = DesktopResolution.Standard)
        fun captureOptions(reduced: Boolean) = if (reduced) reducedCapture else video
        fun captureFps() = if (reducedVideo) prefs.fps.coerceAtMost(RecoveryFps) else prefs.fps
        fun receive(image: DesktopFrame): Boolean {
            pausedAt?.let {
                if (image.headers.validatedAtMs < it) return false
                pausedAt = null
                autoBitrate.newStream()
            }
            if (layout.id != image.layout) {
                val refreshLayout = layoutNeedsMonitorRefresh(layout.id, image.layout, capabilities?.layout)
                layout = SeenDesktopLayout(image.layout, refreshLayout)
                if (refreshLayout) displayRefresh++
                lastPoint = null
                surface?.resetCursorPrediction()
            }
            if (image.image !== frame?.image) {
                frameRate.record(SystemClock.elapsedRealtime())
                telemetry.record(image.headers.captureMs, image.decodeMs)
            }
            frame = image
            if (!layout.awaitingDisplays && image.fresh() &&
                inputNotice?.rejected?.supersededBy(image.layout, image.headers.validatedAtMs, image.headers.frameAt) == true) {
                inputNotice = null
            }
            frameError = null
            return true
        }
        fun reduceVideo() {
            if (!autoEnabled || reducedVideo || pausedAt != null) return
            reducedVideo = true
            if (autoKbps > RecoveryBitrateKbps) {
                log.add(appString(R.string.desktop_log_auto_target, RecoveryBitrateKbps / 1000f))
                autoKbps = RecoveryBitrateKbps
            }
        }
        fun recoverCapture(status: Int, reduce: Boolean = true) {
            if (status == DesktopPausedStatus) pauseDesktop()
            else if (reduce && status != 429) reduceVideo()
        }
        runUiRequest<Unit>(onError = { e ->
            log.add(desktopFailureLog(e))
            frame = null
            frameError = e.localizedMessage ?: appString(R.string.desktop_invalid_frame)
            if ((e as? ApiException)?.code == 409) displayRefresh++
        }) {
            val retry = DesktopStreamRetry(streaming)
            fun retryStream() {
                val now = SystemClock.elapsedRealtime()
                retry.interrupted(now)
                log.add(appString(R.string.desktop_log_retry, retry.waitSeconds(now)))
            }
            var pollReady = false
            var previousPoll: DesktopFrame? = null
            while (true) {
                if (retry.due(SystemClock.elapsedRealtime())) {
                    previousPoll = null
                    log.add(appString(R.string.desktop_log_connect, codec.uppercase()))
                    try {
                        autoBitrate.newStream()
                        val frames = desktop.stream(target, captureOptions(reducedVideo), captureFps(), regions, bitrateKbps, prefs.decodeLatest,
                            onPayloadBytes = { telemetry.addBytes(it.toLong()) })
                        // A trickling packet can avoid the read-idle timeout without ever producing a usable image.
                        (if (autoEnabled) frames.timeout(20.seconds) else frames).collect { image ->
                            if (image.headers.paused) {
                                pauseDesktop(image.headers.validatedAtMs)
                                if (frame == null) frame = image
                                return@collect
                            }
                            if (!receive(image)) return@collect
                            if (!retry.streamReady) {
                                log.add(appString(R.string.desktop_log_ready, image.image.width, image.image.height))
                                pollReady = false
                            }
                            val now = SystemClock.elapsedRealtime()
                            if (autoEnabled) autoBitrate.received(now, image.headers.frameAt)
                            retry.received(now)
                        }
                        if (!retry.streamReady) reduceVideo()
                        log.add(appString(R.string.desktop_log_ended))
                        retryStream()
                    } catch (_: DesktopStreamUnsupported) {
                        retry.unsupported()
                        log.add(appString(R.string.desktop_log_fallback))
                    } catch (e: Exception) {
                        val frameTimeout = e is TimeoutCancellationException
                        if (e is CancellationException) {
                            if (!frameTimeout) throw e
                            currentCoroutineContext().ensureActive()
                        } else if (!temporaryDesktopFailure(e)) throw e
                        recoverCapture(desktopFailureStatus(e), !retry.streamReady || frameTimeout || e is InterruptedIOException)
                        log.add(desktopFailureLog(e))
                        retryStream()
                    }
                }
                val started = SystemClock.elapsedRealtime()
                runUiRequest<Unit>(onError = { e ->
                    if (!temporaryDesktopFailure(e)) throw e
                    pollReady = false
                    previousPoll = null
                    val status = desktopFailureStatus(e)
                    recoverCapture(status)
                    if (status != DesktopPausedStatus) {
                        log.add(desktopFailureLog(e))
                        log.add(appString(R.string.desktop_log_poll_wait))
                        if (pausedAt == null) {
                            if (frame?.fresh() != true) frame = null
                            frameError = if (status == 429) appString(R.string.desktop_log_busy) else e.localizedMessage
                        }
                    }
                    delay(1_000L)
                    continue
                }) {
                    val wasReduced = reducedVideo
                    suspend fun pull() = desktop.frame(target, captureOptions(wasReduced), started, previousPoll.takeIf { conditional })
                    val budget = retry.pollBudgetMs(started)
                    val image = if (budget == null) pull() else withTimeoutOrNull(budget) { pull() }
                    if (image == null) {
                        previousPoll = null
                        reduceVideo()
                        continue
                    }
                    if (image.receivedPayloadBytes > 0 && SystemClock.elapsedRealtime() - started >= 2_500L) reduceVideo()
                    previousPoll = image.takeIf { wasReduced == reducedVideo }
                    telemetry.addBytes(image.receivedPayloadBytes)
                    receive(image)
                    if (!pollReady) {
                        log.add(appString(R.string.desktop_log_poll_ready))
                        pollReady = true
                    }
                }
                val pollFps = captureFps()
                delay(nextFrameDelay(started, SystemClock.elapsedRealtime(), pollFps))
            }
        }
    }

    LaunchedEffect(commands, target) {
        if (target == null || !active || !inputEnabled) return@LaunchedEffect
        val targetDisplay = display
        val motion = if (supportsMotion) runCatching { desktop.openMotionStream(target) }.getOrNull() else null
        var heldDrag: DesktopCommand? = null
        suspend fun releaseDrag() {
            val start = heldDrag ?: return
            heldDrag = null
            // A start whose reply was lost may still have pressed the PC mouse button.
            withContext(NonCancellable) {
                withTimeoutOrNull(1_250L) {
                    // The server releases the button when the drag lease expires.
                    runUiRequest<Unit>(onError = {}) {
                        val end = DesktopInput("cursorDragEnd", dragId = start.input.dragId)
                        desktop.input(target, targetDisplay, start.layout, end)
                    }
                }
            }
        }
        suspend fun deliver(cmd: DesktopCommand, stream: DesktopMotionStream?) {
            val start = cmd.input.type == "cursorDragStart"
            val end = cmd.input.type == "cursorDragEnd"
            val dragId = cmd.input.dragId
            var sentOnStream = false
            runUiRequest<Unit>(onError = { e ->
                if (pausedAt != null || currentCommands !== commands) return
                if (desktopFailureStatus(e) == DesktopPausedStatus) {
                    pauseDesktop()
                    return
                }
                if (sentOnStream && stream != null) {
                    if (commands.closed) return
                    // Some commands may already have moved the PC. Do not replay the old queue over HTTP.
                    commands.close()
                    stream.close()
                    motionDisabled = true
                }
                surface?.stopCursorGlide() ?: commands.cancelPendingGlide()
                surface?.settleCursor(null, commands.hasLaterInput)
                val layoutChanged = (e as? ApiException)?.code == 409
                val rejected = if (e is DesktopFrameExpired || layoutChanged) {
                    RejectedDesktopFrame(cmd.layout, cmd.capturedAt, cmd.frameAt)
                } else null
                inputNotice = DesktopInputNotice(e.localizedMessage ?: appString(R.string.desktop_input_failed), rejected)
                if (dragId != null) releaseDrag()
                if (layoutChanged) {
                    commands.close()
                    frame = null
                    refresh++
                    displayRefresh++
                }
            }, onComplete = {
                commands.finishDelivery()
                if (cmd.input.type == "text") sendingText = false
            }) {
                if (dragId != null && !start && heldDrag?.input?.dragId != dragId) return
                if (pausedAt != null) return
                val shown = frame
                if (!end && (shown?.readyForInput(cmd.layout, layout.awaitingDisplays) != true || !isFreshFrame(cmd.capturedAt) ||
                    !lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED))) {
                    throw DesktopFrameExpired(appString(R.string.desktop_input_wait_frame))
                }
                if (start) {
                    releaseDrag()
                    heldDrag = cmd
                }
                val revision = if (stream == null) {
                    desktop.input(target, targetDisplay, cmd.layout, cmd.input, cmd.frameAt)
                } else {
                    sentOnStream = true
                    stream.send(targetDisplay, cmd.layout, cmd.input, cmd.frameAt)
                }
                if (end) heldDrag = null
                if (pausedAt == null && currentCommands === commands) {
                    surface?.settleCursor(revision, commands.hasLaterInput)
                    inputNotice = null
                    cmd.input.absolutePointerTarget(forScrollAnchor = true)?.let { lastPoint = cmd.layout to it }
                }
                cmd.accepted()
            }
        }
        try {
            coroutineScope {
                val pending = ArrayDeque<Job>()
                while (!commands.closed) {
                    while (pending.firstOrNull()?.isCompleted == true) pending.removeFirst()
                    if (pending.size >= DesktopMotionStream.MaxPending) pending.removeFirst().join()
                    val cmd = commands.next() ?: break
                    val stream = motion?.takeIf { cmd.input.isMotionCommand && cmd.frameAt != null && it.ready }
                    if (stream == null) {
                        // A click, key or drag boundary must see all earlier cursor moves.
                        for (job in pending) job.join()
                        pending.clear()
                        if (commands.closed) break
                    }
                    commands.beginDelivery()
                    if (stream == null) deliver(cmd, null) else {
                        // Put this command on the socket in queue order before awaiting its acknowledgement.
                        pending.addLast(launch(start = CoroutineStart.UNDISPATCHED) { deliver(cmd, stream) })
                    }
                }
            }
        } finally {
            motion?.close()
            releaseDrag()
        }
    }

    fun send(input: DesktopInput, glide: Boolean = false, glideOrigin: DesktopPoint? = null, accepted: () -> Unit = {}): Boolean {
        if (!control || pausedAt != null || !lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) return false
        if (input.type == "cursorDragEnd") {
            val layout = inputLayout ?: return false
            return commands.offer(DesktopCommand(input, layout, SystemClock.elapsedRealtime(), accepted = accepted))
        }
        val shown = frame
        if (shown == null || !shown.readyForInput(inputLayout, layout.awaitingDisplays)) {
            inputNotice = DesktopInputNotice(appString(R.string.desktop_input_wait_frame),
                RejectedDesktopFrame(shown?.layout, shown?.headers?.validatedAtMs ?: 0, shown?.headers?.frameAt))
            return false
        }
        val queued = commands.offer(DesktopCommand(input, shown.layout, shown.headers.validatedAtMs, shown.headers.frameAt,
            glide, glideOrigin, accepted))
        if (!queued) inputNotice = DesktopInputNotice(appString(R.string.desktop_input_failed))
        return queued
    }

    fun scroll(delta: Int) {
        surface?.stopCursorGlide()
        val input = if (touchpad) DesktopInput("cursorScroll", delta = delta) else {
            val point = lastPoint?.takeIf { it.first == frame?.layout }?.second ?: defaultScrollPoint(display, displays)
            DesktopInput("scroll", point, delta = delta)
        }
        send(input)
    }

    DesktopSystemBars(full && active)
    val audioEnabled = prefs.audio && supportsAudio && active
    val audioError = rememberDesktopNotice(desktopAudioPlayback(desktop, target, audioEnabled), audioEnabled, target)
    DesktopClipboardSync(api = desktop, target = target, enabled = prefs.clipboard && supportsClipboard,
        active = active && pausedAt == null, onError = { clipboardFailure = it })
    val clipboardError = rememberDesktopNotice(clipboardFailure, prefs.clipboard && active, target)
    val selected = displays.firstOrNull { it.id == display }
    val label = if (display == AllDisplays) stringResource(R.string.desktop_all_displays) else selected?.name ?: display
    val canControl = target != null && active && inputEnabled && frame != null
    val pauseNotice = if (pausedAt != null) stringResource(R.string.desktop_paused) else null
    val showOptions: () -> Unit = { surface?.stopCursorGlide(); options = true; displayRefresh++ }
    val showKeyboard: () -> Unit = { surface?.stopCursorGlide(); keyboard = true }
    Scaffold(
        contentWindowInsets = if (full) WindowInsets(0) else ScaffoldDefaults.contentWindowInsets,
        topBar = {
            if (!full) BackTopBar(onBack, R.string.screen_terminals_007,
                title = {
                    Column {
                        Text(stringResource(R.string.desktop_title), maxLines = 1, overflow = TextOverflow.Ellipsis)
                        Text(label, style = MaterialTheme.typography.labelMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                },
                actions = { DesktopIconAction(R.string.desktop_options, Icons.Rounded.Tune, action = showOptions) },
            )
        },
    ) { padding ->
        Column(Modifier.fillMaxSize().padding(padding)) {
            Box(Modifier.fillMaxWidth().weight(1f).background(Color.Black), contentAlignment = Alignment.Center) {
                val shown = frame
                val error = if (target == null) stringResource(R.string.core_server_changed) else frameError
                when {
                    shown != null -> key(identity, display, shown.layout) {
                        val description = stringResource(R.string.desktop_view)
                        val latestSend by rememberUpdatedState<(DesktopInput, Boolean, DesktopPoint?) -> Boolean> {
                            input, glide, origin -> send(input, glide, origin)
                        }
                        AndroidView(factory = { context -> DesktopSurface(context).also { surface = it } }, modifier = Modifier.fillMaxSize(), update = {
                            it.contentDescription = description
                            it.configure(prefs.pixelated, touchpad, liveDrag, prefs.pointerSpeed)
                            it.onZoomChanged = { factor -> zoom = factor }
                            it.onFrameDrawn = { drawnRate.record(SystemClock.elapsedRealtime()) }
                            it.send = { input, glide, origin -> latestSend(input, glide, origin) }
                            it.discardPendingGlide = commands::cancelPendingGlide
                            it.showFrame(shown, display, displays)
                        }, onReset = null, onRelease = {
                            it.stopCursorGlide()
                            if (surface === it) surface = null
                        })
                    }
                    error != null -> Column(Modifier.padding(20.dp), horizontalAlignment = Alignment.CenterHorizontally) {
                        Text(error, color = Color.White)
                        TextButton(onClick = {
                            log.add(appString(R.string.desktop_log_manual))
                            refresh++
                            displayRefresh++
                        }) { Text(stringResource(R.string.server_dependencies_retry)) }
                    }
                    pauseNotice == null -> CircularProgressIndicator()
                }
                val stats = debugStats
                Column(
                    Modifier.align(Alignment.BottomStart).then(if (full) Modifier.safeDrawingPadding() else Modifier).padding(6.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    if (pauseNotice != null) {
                        DesktopNotice(pauseNotice, isError = false)
                    } else {
                        if (reducedVideo) DesktopNotice(stringResource(R.string.desktop_connection_reduced), isError = false)
                        for (message in listOfNotNull(inputError, clipboardError, audioError)) DesktopNotice(message)
                    }
                    if (prefs.debugOverlay) DesktopConnectionLog(log, Modifier)
                }
                if (prefs.debugOverlay && shown != null && stats != null) {
                    DesktopDebugOverlay(stats, history, prefs.fps, prefs.graphMask,
                        Modifier.align(Alignment.TopStart).then(if (full) Modifier.safeDrawingPadding() else Modifier).padding(6.dp))
                }
                if (full) FilledTonalIconButton(onClick = showOptions, modifier = Modifier.align(Alignment.TopEnd).safeDrawingPadding().padding(4.dp)) {
                    Icon(Icons.Rounded.Tune, stringResource(R.string.desktop_options))
                }
            }
            if (!full) Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceEvenly) {
                for ((delta, label, icon) in DesktopScrollActions) {
                    DesktopIconAction(label, icon, canControl) { scroll(delta) }
                }
                DesktopIconAction(R.string.desktop_keyboard, Icons.Rounded.Keyboard, canControl, showKeyboard)
                DesktopZoomActions(frame != null && canZoomOut, frame != null && canZoomIn, { surface?.zoomBy(it) })
                DesktopIconAction(R.string.desktop_fullscreen, Icons.Rounded.Fullscreen) {
                    surface?.stopCursorGlide()
                    full = true
                }
            }
        }
    }

    if (options) DesktopOptionsSheet(onDismiss = { options = false }) {
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            OptionAction(R.string.desktop_fullscreen, if (full) Icons.Rounded.FullscreenExit else Icons.Rounded.Fullscreen) {
                full = !full
                options = false
            }
            OptionAction(R.string.desktop_disconnect, Icons.Rounded.LinkOff) { options = false; onBack() }
        }
        OptionGroup(R.string.desktop_display, Icons.Rounded.DesktopWindows) {
            var expanded by remember { mutableStateOf(false) }
            val selectedLabel = if (display == AllDisplays) displayName(null)
            else selected?.let { displayName(it) } ?: display
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Box(Modifier.weight(1f)) {
                    OutlinedButton(onClick = { expanded = true }, modifier = Modifier.fillMaxWidth()) {
                        Text(selectedLabel, Modifier.weight(1f))
                        Icon(Icons.Rounded.ArrowDropDown, null)
                    }
                    DropdownMenu(expanded, { expanded = false }) {
                        for (monitor in listOf(null) + displays) {
                            DropdownMenuItem(
                                text = { Text(displayName(monitor)) },
                                onClick = {
                                expanded = false
                                display = monitor?.id ?: AllDisplays
                                refresh++
                                inputNotice = null
                                options = false
                            },
                                leadingIcon = { Icon(if (monitor == null) Icons.Rounded.DesktopWindows else Icons.Rounded.Monitor, null) },
                            )
                        }
                    }
                }
                DesktopIconAction(R.string.desktop_refresh_displays, Icons.Rounded.Refresh) { displayRefresh++ }
            }
            displayError?.let { Text(it, color = MaterialTheme.colorScheme.error) }
            HorizontalDivider()
            Text(stringResource(R.string.desktop_zoom), style = MaterialTheme.typography.labelLarge)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), itemVerticalAlignment = Alignment.CenterVertically) {
                DesktopZoomActions(canZoomOut, canZoomIn, { surface?.zoomBy(it) }) {
                    Text("${NumberFormat.getNumberInstance().apply { maximumFractionDigits = 1 }.format(zoom)}×")
                }
                OptionAction(R.string.desktop_fit, Icons.Rounded.FitScreen) { surface?.fit(); options = false }
            }
        }
        val renderedPreferences = prefs
        OptionGroup(R.string.desktop_input_options, Icons.Rounded.Mouse) {
            OptionSwitch(R.string.desktop_control, Icons.Rounded.TouchApp, renderedPreferences.control) { updatePreferences(renderedPreferences.copy(control = it)) }
            Choices(R.string.desktop_pointer_mode, listOf(true, false), touchpad,
                { stringResource(if (it) R.string.desktop_touchpad else R.string.desktop_direct) },
                enabled = supportsTouchpad) { updatePreferences(renderedPreferences.copy(touchpad = it)) }
            if (touchpad) {
                Choices(R.string.desktop_pointer_speed, DesktopPreferences.pointerSpeeds, renderedPreferences.pointerSpeed,
                    { "${NumberFormat.getNumberInstance().format(it)}×" }) { updatePreferences(renderedPreferences.copy(pointerSpeed = it)) }
            }
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                OptionAction(R.string.desktop_keyboard, Icons.Rounded.Keyboard, canControl) { showKeyboard(); options = false }
                OptionAction(R.string.desktop_help, Icons.Rounded.HelpOutline) { help = true; options = false }
            }
            HorizontalDivider()
            OptionSwitch(R.string.desktop_clipboard, Icons.Rounded.ContentPaste, renderedPreferences.clipboard && supportsClipboard, supportsClipboard) {
                updatePreferences(renderedPreferences.copy(clipboard = it))
            }
            Detail(stringResource(R.string.desktop_clipboard_hint))
            clipboardError?.let { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error) }
            if (capabilities != null && !supportsTouchpad) Detail(stringResource(R.string.desktop_upgrade_options))
        }
        if (full) FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            for ((delta, label, icon) in DesktopScrollActions) {
                OptionAction(label, icon, canControl) { scroll(delta); options = false }
            }
        }
        OptionGroup(R.string.desktop_audio, Icons.AutoMirrored.Rounded.VolumeUp) {
            OptionSwitch(R.string.desktop_audio_play, Icons.Rounded.Speaker, renderedPreferences.audio && supportsAudio, supportsAudio) {
                updatePreferences(prefs.copy(audio = it))
            }
            Detail(stringResource(if (supportsAudio) R.string.desktop_audio_hint else R.string.desktop_upgrade_options))
            audioError?.let { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error) }
        }
        OptionGroup(R.string.desktop_video_options, Icons.Rounded.Videocam) {
            VideoSlider(R.string.desktop_refresh_rate, renderedPreferences.fps, DesktopPreferences.frameRates, "FPS") {
                updatePreferences(renderedPreferences.copy(fps = it))
            }
            val fps = measuredFps
            Detail(if (fps == null) stringResource(R.string.desktop_fps_warmup) else stringResource(R.string.desktop_received_fps, fps))
            val manualMbps = renderedPreferences.manualBitrateMbps
            Choices(R.string.desktop_bitrate_mode, listOf(0, manualMbps, -1), renderedPreferences.bitrateMbps, {
                when (it) {
                    0 -> if (supportsBitrate && renderedPreferences.bitrateMbps == 0) stringResource(R.string.desktop_auto_bitrate, autoKbps / 1000f)
                        else stringResource(R.string.desktop_automatic)
                    -1 -> stringResource(R.string.desktop_bitrate_unlimited)
                    else -> stringResource(R.string.desktop_bitrate_manual)
                }
            }, enabled = supportsBitrate) { updatePreferences(renderedPreferences.copy(bitrateMbps = it)) }
            if (supportsBitrate && renderedPreferences.bitrateMbps > 0) {
                VideoSlider(R.string.desktop_bitrate_target, renderedPreferences.bitrateMbps, DesktopPreferences.manualBitrates, "Mbps") {
                    updatePreferences(renderedPreferences.copy(bitrateMbps = it, manualBitrateMbps = it))
                }
            }
            Detail(stringResource(if (supportsBitrate) R.string.desktop_bitrate_hint else R.string.desktop_upgrade_options))
            OptionSwitch(R.string.desktop_debug_overlay, Icons.Rounded.Speed, renderedPreferences.debugOverlay) { updatePreferences(renderedPreferences.copy(debugOverlay = it)) }
            Detail(stringResource(R.string.desktop_debug_hint))
            Text(stringResource(R.string.desktop_graphs), style = MaterialTheme.typography.labelLarge)
            ChoiceChips(listOf(1 to R.string.desktop_graph_fps, 2 to R.string.desktop_graph_network, 4 to R.string.desktop_graph_timing),
                selected = { (renderedPreferences.graphMask and it.first) != 0 }, label = { stringResource(it.second) },
                enabled = { renderedPreferences.debugOverlay },
            ) { (bit) -> updatePreferences(renderedPreferences.copy(graphMask = renderedPreferences.graphMask xor bit)) }
            HorizontalDivider()
            Choices(R.string.desktop_quality, DesktopResolution.entries, resolution, { stringResource(it.title) },
                available = { it != DesktopResolution.Native || supportsNative }) { updatePreferences(renderedPreferences.copy(resolution = it)) }
            Detail(stringResource(resolution.detail))
            if (!supportsNative) Detail(stringResource(R.string.desktop_native_unavailable))
            frame?.image?.let { Detail(stringResource(R.string.desktop_frame_dimensions, it.width, it.height)) }
            HorizontalDivider()
            Choices(R.string.desktop_capture_method, captures, capture, { if (it == "auto") stringResource(R.string.desktop_automatic) else it.uppercase() }) {
                updatePreferences(renderedPreferences.copy(capture = it))
            }
            Detail(stringResource(when (capture) {
                "dxgi" -> R.string.desktop_capture_dxgi
                "gdi" -> R.string.desktop_capture_gdi
                else -> R.string.desktop_capture_auto
            }))
            if (capture == "auto") frame?.captureMethod?.let { Detail(stringResource(R.string.desktop_active_capture, it.uppercase())) }
            HorizontalDivider()
            Choices(R.string.desktop_codec, codecs, codec, { it.uppercase() }) { updatePreferences(renderedPreferences.copy(codec = it)) }
            Detail(stringResource(if (codec == "png") R.string.desktop_codec_png else R.string.desktop_codec_jpeg))
            val compressionControls = capabilities?.compressionControls
            val supportsCompression = compressionControls == true
            if (codec == "png") {
                Choices(R.string.desktop_png_compression, listOf(null) + DesktopCompression.Png.entries,
                    renderedPreferences.pngCompression.takeIf { supportsCompression },
                    { stringResource(it?.title ?: R.string.desktop_automatic) }, enabled = supportsCompression,
                ) { updatePreferences(renderedPreferences.copy(pngCompression = it)) }
            } else {
                val manual = supportsCompression && renderedPreferences.fixedJpegQuality
                Choices(R.string.desktop_jpeg_quality_mode, listOf(false, true), manual,
                    { stringResource(if (it) R.string.desktop_bitrate_manual else R.string.desktop_automatic) },
                    enabled = supportsCompression) { updatePreferences(renderedPreferences.copy(fixedJpegQuality = it)) }
                if (manual) {
                    VideoSlider(R.string.desktop_jpeg_quality, renderedPreferences.jpegQuality, DesktopPreferences.jpegQualities) {
                        updatePreferences(renderedPreferences.copy(jpegQuality = it))
                    }
                }
            }
            if (supportsCompression) Detail(stringResource(if (codec == "png") R.string.desktop_png_compression_hint else R.string.desktop_jpeg_quality_hint))
            if (compressionControls == false) Detail(stringResource(R.string.desktop_compression_upgrade))
            HorizontalDivider()
            Choices(R.string.desktop_decode_color, DesktopDecodeColor.entries, renderedPreferences.decodeColor, { stringResource(it.title) }) {
                updatePreferences(renderedPreferences.copy(decodeColor = it))
            }
            Detail(stringResource(R.string.desktop_decode_color_hint))
            OptionSwitch(R.string.desktop_decode_latest, Icons.Rounded.Speed, renderedPreferences.decodeLatest) { updatePreferences(renderedPreferences.copy(decodeLatest = it)) }
            Detail(stringResource(R.string.desktop_decode_latest_hint))
            OptionSwitch(R.string.desktop_pixelated, Icons.Rounded.ZoomIn, renderedPreferences.pixelated) { updatePreferences(renderedPreferences.copy(pixelated = it)) }
            Detail(stringResource(R.string.desktop_pixelated_hint))
        }
    }
    if (help) AlertDialog(onDismissRequest = { help = false }, title = { Text(stringResource(R.string.desktop_help)) },
        text = { Text(stringResource(if (touchpad) R.string.desktop_gestures else R.string.desktop_direct_gestures)) },
        confirmButton = { TextButton(onClick = { help = false }) { Text(stringResource(R.string.core_close)) } })
    if (keyboard && control) {
        ModalBottomSheet(onDismissRequest = { keyboard = false }, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)) {
            Column(Modifier.fillMaxWidth().imePadding().verticalScroll(rememberScrollState()).padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(stringResource(R.string.desktop_keyboard), style = MaterialTheme.typography.titleLarge)
                val value = draft
                val tooLong = value.codePointCount(0, value.length) > 2048
                OutlinedTextField(value, { draft = it }, modifier = Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.desktop_text_hint)) },
                    maxLines = 3, isError = tooLong)
                if (tooLong) Text(stringResource(R.string.desktop_text_limit), color = MaterialTheme.colorScheme.error)
                inputError?.let { Text(it, color = MaterialTheme.colorScheme.error) }
                Button(onClick = {
                    val submitted = draft
                    sendingText = send(DesktopInput("text", text = submitted)) { if (draft == submitted) draft = "" }
                }, enabled = canControl && value.isNotEmpty() && !sendingText && !tooLong) { Text(stringResource(R.string.desktop_send_text)) }
                Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    listOf("enter" to "Enter", "backspace" to "⌫", "tab" to "Tab", "escape" to "Esc", "delete" to "Del", "left" to "←", "up" to "↑",
                        "down" to "↓", "right" to "→", "altTab" to "Alt+Tab", "printScreen" to "PrtSc").forEach { (key, label) ->
                        OutlinedButton(onClick = { send(DesktopInput("key", key = key)) }, enabled = canControl) { Text(label) }
                    }
                }
            }
        }
    }
}

@Composable
private fun DesktopNotice(message: String, isError: Boolean = true) {
    val colors = MaterialTheme.colorScheme
    Text(
        message,
        modifier = Modifier.background(colors.surfaceContainerHigh.copy(alpha = 0.94f), RoundedCornerShape(8.dp))
            .padding(horizontal = 10.dp, vertical = 5.dp),
        color = if (isError) colors.error else colors.onSurfaceVariant,
        style = MaterialTheme.typography.bodySmall,
        maxLines = 2,
        overflow = TextOverflow.Ellipsis,
    )
}


@Composable
private fun DesktopSystemBars(hidden: Boolean) {
    val window = LocalActivity.current?.window ?: return
    val view = LocalView.current
    DisposableEffect(window, view, hidden) {
        val bars = WindowInsetsCompat.Type.systemBars()
        val controller = WindowCompat.getInsetsController(window, view)
        val oldBehavior = controller.systemBarsBehavior
        val visible = ViewCompat.getRootWindowInsets(view)
        if (hidden) {
            controller.systemBarsBehavior = WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
            controller.hide(bars)
        }
        onDispose {
            if (hidden) {
                controller.systemBarsBehavior = oldBehavior
                for (type in listOf(WindowInsetsCompat.Type.statusBars(), WindowInsetsCompat.Type.navigationBars())) {
                    if (visible?.isVisible(type) != false) controller.show(type)
                }
            }
        }
    }
}
