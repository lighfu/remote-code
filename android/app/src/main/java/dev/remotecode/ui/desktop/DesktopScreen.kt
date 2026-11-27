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
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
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
import kotlin.time.Duration.Companion.seconds

private data class VisibleFrame(val image: DesktopFrame, val capturedAt: Long) {
    fun fresh() = SystemClock.elapsedRealtime() - capturedAt < FrameLifetimeMs
}

private data class DesktopInputNotice(val message: String, val rejected: RejectedDesktopFrame? = null)

private const val FrameLifetimeMs = 5_000L
private const val RecoveryBitrateKbps = 6_000
private const val RecoveryFps = 12
private const val AllDisplays = "all"
private const val DesktopNoticeClearDelayMs = 3_000L
private const val DesktopNoticeChangeDelayMs = 750L
private const val DesktopNoticeShowDelayMs = 200L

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
    var seenLayout by remember(identity, display) { mutableStateOf<String?>(null) }
    var awaitingLayout by remember(identity, display) { mutableStateOf<String?>(null) }
    val supportsNative = capabilities?.nativeResolution == true
    val resolution = if (!supportsNative && prefs.resolution == DesktopResolution.Native) DesktopResolution.High else prefs.resolution
    var pausedAt by remember(identity, display, active) { mutableStateOf<Long?>(null) }
    var inputReset by remember(identity, display, active) { mutableIntStateOf(0) }
    val control = prefs.control && capabilities != null && awaitingLayout == null &&
        (capabilities?.layout == null || capabilities?.layout == seenLayout)
    val inputEnabled = control && pausedAt == null
    val displays = capabilities?.displays.orEmpty()
    val captures = remember(capabilities) { capabilities?.captureMethods.orEmpty().filter { it in setOf("auto", "gdi", "dxgi") }.ifEmpty { listOf("gdi") } }
    val codecs = remember(capabilities) { capabilities?.codecs.orEmpty().filter { it in setOf("jpeg", "png") }.ifEmpty { listOf("jpeg") } }
    val capture = prefs.capture.takeIf { it in captures } ?: captures.first()
    val codec = prefs.codec.takeIf { it in codecs } ?: codecs.first()
    val compression = prefs.compressionFor(codec, capabilities?.compressionControls == true)
    val touchpad = prefs.touchpad && capabilities?.touchpad == true
    val liveDrag = touchpad && capabilities?.liveDrag == true
    var displayError by remember(identity) { mutableStateOf<String?>(null) }
    var frame by remember(identity, display, resolution, active, refresh, capture, codec) { mutableStateOf<VisibleFrame?>(null) }
    var frameError by remember(identity, display, resolution, active, refresh, capture, codec) { mutableStateOf<String?>(null) }
    val frameRate = remember(identity, display, resolution, capture, codec, active, refresh) { ReceivedFrameRate(SystemClock.elapsedRealtime()) }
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
    val inputLayout = seenLayout
    var motionDisabled by remember(identity, display, active, refresh) { mutableStateOf(false) }
    val supportsMotion = capabilities?.motionStream == true && !motionDisabled
    val mergeRelativeMotion = display != AllDisplays || displays.size <= 1
    val commands = remember(identity, display, resolution, capture, codec, touchpad, liveDrag, active, inputEnabled, refresh, inputReset,
        inputLayout, supportsMotion, mergeRelativeMotion) { DesktopInputQueue(mergeRelativeMotion) }
    val currentCommands by rememberUpdatedState(commands)
    var sendingText by remember(commands) { mutableStateOf(false) }
    DisposableEffect(commands) {
        onDispose {
            commands.close()
            surface?.cancelGestures()
            surface?.resetCursorPrediction()
        }
    }

    fun pauseDesktop(at: Long = SystemClock.elapsedRealtime()) {
        if (pausedAt != null) return
        pausedAt = at
        frameError = null
        inputNotice = null
        lastPoint = null
        inputReset++
        currentCommands.close()
        surface?.cancelGestures()
        surface?.resetCursorPrediction()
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
                val shown = frame?.image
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
        var retryMs = 1000L
        while (true) {
            log.add(appString(R.string.desktop_log_displays))
            try {
                val info = desktop.displayInfo(target)
                if (ticket != displayRefresh) break
                capabilities = info
                displayError = null
                if (awaitingLayout == null || info.layout == null || info.layout == awaitingLayout) {
                    awaitingLayout = null
                    break
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                log.add(desktopFailureLog(e))
                if (desktopFailureStatus(e) == DesktopPausedStatus) {
                    pauseDesktop()
                    retryMs = 1000L
                    delay(retryMs)
                    continue
                } else {
                    displayError = e.localizedMessage ?: appString(R.string.desktop_invalid_frame)
                }
                if (!temporaryDesktopFailure(e)) break
            }
            delay(retryMs)
            retryMs = (retryMs * 2).coerceAtMost(30_000L)
        }
    }

    val streaming = capabilities?.frameStream == true
    val conditional = capabilities?.conditionalFrames == true
    val separateCursor = capabilities?.cursorMetadata == true
    val regions = capabilities?.regionFrames == true
    val ready = capabilities != null || displayError != null
    LaunchedEffect(target, active, display, resolution, refresh, capture, codec, streaming, conditional, separateCursor, regions, ready,
        prefs.fps, bitrateKbps, adaptiveVideo, autoBitrate, prefs.decodeColor, prefs.decodeLatest, compression) {
        if (target == null || !active || !ready) return@LaunchedEffect
        val decodeColor = prefs.decodeColor
        fun receive(image: DesktopFrame, validatedAt: Long): Boolean {
            pausedAt?.let {
                if (validatedAt < it) return false
                pausedAt = null
                autoBitrate.newStream()
            }
            if (seenLayout != image.layout) {
                if (layoutNeedsMonitorRefresh(seenLayout, image.layout, capabilities?.layout)) {
                    awaitingLayout = image.layout
                    displayRefresh++
                } else {
                    awaitingLayout = null
                }
                seenLayout = image.layout
                lastPoint = null
                surface?.resetCursorPrediction()
            }
            if (image.image !== frame?.image?.image) {
                frameRate.record(SystemClock.elapsedRealtime())
                telemetry.record(image.headers.captureMs, image.decodeMs)
            }
            val updated = VisibleFrame(image, validatedAt)
            frame = updated
            if (awaitingLayout == null && updated.fresh() &&
                inputNotice?.rejected?.supersededBy(image.layout, validatedAt, image.headers.frameAt) == true) {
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
        try {
            val retry = DesktopStreamRetry(streaming)
            var pollReady = false
            var previousPoll: DesktopFrame? = null
            while (true) {
                if (retry.due(SystemClock.elapsedRealtime())) {
                    var streamReady = false
                    previousPoll = null
                    log.add(appString(R.string.desktop_log_connect, codec.uppercase()))
                    try {
                        autoBitrate.newStream()
                        val streamResolution = if (reducedVideo) DesktopResolution.Standard else resolution
                        val streamFps = if (reducedVideo) prefs.fps.coerceAtMost(RecoveryFps) else prefs.fps
                        val frames = desktop.stream(target, display, streamResolution, capture, codec, separateCursor, streamFps, regions,
                            bitrateKbps, decodeColor = decodeColor, decodeLatest = prefs.decodeLatest, compression = compression,
                            onPayloadBytes = { telemetry.addBytes(it.toLong()) })
                        // A trickling packet can avoid the read-idle timeout without ever producing a usable image.
                        (if (autoEnabled) frames.timeout(20.seconds) else frames).collect { (at, image) ->
                            if (image.headers.paused) {
                                pauseDesktop(at)
                                if (frame == null) frame = VisibleFrame(image, at)
                                return@collect
                            }
                            if (!receive(image, at)) return@collect
                            if (!streamReady) {
                                log.add(appString(R.string.desktop_log_ready, image.image.width, image.image.height))
                                streamReady = true
                                pollReady = false
                            }
                            val now = SystemClock.elapsedRealtime()
                            if (autoEnabled) autoBitrate.received(now, image.headers.frameAt)
                            retry.received(now)
                        }
                        if (!streamReady) reduceVideo()
                        log.add(appString(R.string.desktop_log_ended))
                        val now = SystemClock.elapsedRealtime()
                        retry.interrupted(now)
                        log.add(appString(R.string.desktop_log_retry, retry.waitSeconds(now)))
                    } catch (_: DesktopStreamUnsupported) {
                        retry.unsupported()
                        log.add(appString(R.string.desktop_log_fallback))
                    } catch (e: Exception) {
                        val frameTimeout = e is TimeoutCancellationException
                        if (e is CancellationException) {
                            if (!frameTimeout) throw e
                            currentCoroutineContext().ensureActive()
                        } else if (!temporaryDesktopFailure(e)) throw e
                        val status = desktopFailureStatus(e)
                        if (status == DesktopPausedStatus) {
                            pauseDesktop()
                        } else if ((!streamReady || frameTimeout || e is InterruptedIOException) && status != 429) {
                            reduceVideo()
                        }
                        log.add(desktopFailureLog(e))
                        val now = SystemClock.elapsedRealtime()
                        retry.interrupted(now)
                        log.add(appString(R.string.desktop_log_retry, retry.waitSeconds(now)))
                    }
                }
                val started = SystemClock.elapsedRealtime()
                try {
                    val wasReduced = reducedVideo
                    val pollResolution = if (wasReduced) DesktopResolution.Standard else resolution
                    suspend fun pull() = desktop.frame(target, display, pollResolution, capture, codec, separateCursor,
                        previousPoll.takeIf { conditional }, decodeColor = decodeColor, compression = compression)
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
                    receive(image, started)
                    if (!pollReady) {
                        log.add(appString(R.string.desktop_log_poll_ready))
                        pollReady = true
                    }
                } catch (e: CancellationException) {
                    throw e
                } catch (e: Exception) {
                    if (!temporaryDesktopFailure(e)) throw e
                    pollReady = false
                    previousPoll = null
                    val status = desktopFailureStatus(e)
                    if (status == DesktopPausedStatus) {
                        pauseDesktop()
                    } else {
                        if (status != 429) reduceVideo()
                        log.add(desktopFailureLog(e))
                        log.add(appString(R.string.desktop_log_poll_wait))
                        if (pausedAt == null) {
                            if (frame?.fresh() != true) frame = null
                            frameError = if (status == 429) appString(R.string.desktop_log_busy) else e.localizedMessage
                        }
                    }
                    delay(1_000L)
                    continue
                }
                val pollFps = if (reducedVideo) prefs.fps.coerceAtMost(RecoveryFps) else prefs.fps
                delay(nextFrameDelay(started, SystemClock.elapsedRealtime(), pollFps))
            }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            log.add(desktopFailureLog(e))
            frame = null
            frameError = e.localizedMessage ?: appString(R.string.desktop_invalid_frame)
            if ((e as? ApiException)?.code == 409) displayRefresh++
        }
    }

    LaunchedEffect(commands, target) {
        if (target == null || !active || !inputEnabled) return@LaunchedEffect
        val targetDisplay = display
        val motion = if (supportsMotion) runCatching { desktop.openMotionStream(target) }.getOrNull() else null
        var heldDrag: DesktopCommand? = null
        var stop = false
        suspend fun releaseDrag() {
            val start = heldDrag ?: return
            heldDrag = null
            // A start whose reply was lost may still have pressed the PC mouse button.
            withContext(NonCancellable) {
                withTimeoutOrNull(1_250L) {
                    try {
                        val end = DesktopInput("cursorDragEnd", dragId = start.input.dragId)
                        desktop.input(target, targetDisplay, start.layout, end)
                    } catch (e: CancellationException) {
                        throw e
                    } catch (_: Exception) {
                        // The server releases the button when the drag lease expires.
                    }
                }
            }
        }
        suspend fun deliver(cmd: DesktopCommand, stream: DesktopMotionStream?) {
            val start = cmd.input.type == "cursorDragStart"
            val end = cmd.input.type == "cursorDragEnd"
            val dragId = cmd.input.dragId
            var sentOnStream = false
            try {
                if (dragId != null && !start && heldDrag?.input?.dragId != dragId) return
                if (pausedAt != null) return
                val shown = frame
                if (!end && (shown == null || !shown.fresh() || shown.image.layout != cmd.layout || awaitingLayout != null ||
                    SystemClock.elapsedRealtime() - cmd.capturedAt >= FrameLifetimeMs ||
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
                if (pausedAt != null || currentCommands !== commands) {
                    cmd.accepted()
                    return
                }
                surface?.settleCursor(revision, commands.hasLaterInput)
                inputNotice = null
                if (cmd.input.type in setOf("click", "doubleClick", "rightClick", "drag", "scroll")) {
                    (cmd.input.end ?: cmd.input.point)?.let { lastPoint = cmd.layout to it }
                }
                cmd.accepted()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                if (pausedAt != null || currentCommands !== commands) return
                if (desktopFailureStatus(e) == DesktopPausedStatus) {
                    pauseDesktop()
                    stop = true
                    return
                }
                if (sentOnStream && stream != null) {
                    if (stop) return
                    // Some commands may already have moved the PC. Do not replay the old queue over HTTP.
                    stop = true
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
                    stop = true
                    commands.close()
                    frame = null
                    refresh++
                    displayRefresh++
                }
            } finally {
                commands.finishDelivery()
                if (cmd.input.type == "text") sendingText = false
            }
        }
        try {
            coroutineScope {
                val pending = ArrayDeque<Job>()
                while (!stop) {
                    while (pending.firstOrNull()?.isCompleted == true) pending.removeFirst()
                    if (pending.size >= DesktopMotionStream.MaxPending) pending.removeFirst().join()
                    val cmd = commands.next() ?: break
                    val continuous = cmd.input.type == "moveBy" || cmd.input.type == "cursorDragMove" || cmd.input.type == "cursorScroll"
                    if (continuous && cmd.frameAt != null && motion?.ready == true) {
                        commands.beginDelivery()
                        // Put this command on the socket in queue order before awaiting its acknowledgement.
                        pending.addLast(launch(start = CoroutineStart.UNDISPATCHED) { deliver(cmd, motion) })
                    } else {
                        // A click, key or drag boundary must see all earlier cursor moves.
                        for (job in pending) job.join()
                        pending.clear()
                        if (stop) break
                        commands.beginDelivery()
                        deliver(cmd, null)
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
        if (shown == null || !shown.fresh() || awaitingLayout != null || shown.image.layout != inputLayout) {
            inputNotice = DesktopInputNotice(appString(R.string.desktop_input_wait_frame),
                RejectedDesktopFrame(shown?.image?.layout, shown?.capturedAt ?: 0, shown?.image?.headers?.frameAt))
            return false
        }
        if (!commands.offer(DesktopCommand(input, shown.image.layout, shown.capturedAt, shown.image.headers.frameAt,
                glide, glideOrigin, accepted))) {
            inputNotice = DesktopInputNotice(appString(R.string.desktop_input_failed))
            return false
        }
        return true
    }

    fun scroll(delta: Int) {
        surface?.stopCursorGlide()
        if (touchpad) {
            send(DesktopInput("cursorScroll", delta = delta))
            return
        }
        val point = lastPoint?.takeIf { it.first == frame?.image?.layout }?.second ?: defaultScrollPoint(display, displays)
        send(DesktopInput("scroll", point, delta = delta))
    }

    DesktopSystemBars(full && active)
    val audioEnabled = prefs.audio && capabilities?.audio == true && active
    val audioError = rememberDesktopNotice(desktopAudioPlayback(desktop, target, audioEnabled), audioEnabled, target)
    DesktopClipboardSync(api = desktop, target = target, enabled = prefs.clipboard && capabilities?.clipboard == true,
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
            if (!full) TopAppBar(
                navigationIcon = { IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(R.string.screen_terminals_007)) } },
                title = {
                    Column {
                        Text(stringResource(R.string.desktop_title), maxLines = 1, overflow = TextOverflow.Ellipsis)
                        Text(label, style = MaterialTheme.typography.labelMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                },
                actions = { IconButton(onClick = showOptions) { Icon(Icons.Rounded.Tune, stringResource(R.string.desktop_options)) } },
            )
        },
    ) { padding ->
        Column(Modifier.fillMaxSize().padding(padding)) {
            Box(Modifier.fillMaxWidth().weight(1f).background(Color.Black), contentAlignment = Alignment.Center) {
                val shown = frame
                val error = if (target == null) stringResource(R.string.core_server_changed) else frameError
                when {
                    shown != null -> key(identity, display, shown.image.layout) {
                        val description = stringResource(R.string.desktop_view)
                        val latestSend by rememberUpdatedState<(DesktopInput, Boolean, DesktopPoint?) -> Boolean> {
                            input, glide, origin -> send(input, glide, origin)
                        }
                        AndroidView(factory = { context -> DesktopSurface(context).also { surface = it } }, modifier = Modifier.fillMaxSize(), update = {
                            it.contentDescription = description
                            it.pixelated = prefs.pixelated
                            it.touchpad = touchpad
                            it.liveDrag = liveDrag
                            it.pointerSpeed = prefs.pointerSpeed
                            it.onZoomChanged = { factor -> zoom = factor }
                            it.onFrameDrawn = { drawnRate.record(SystemClock.elapsedRealtime()) }
                            it.send = { input, glide, origin -> latestSend(input, glide, origin) }
                            it.discardPendingGlide = commands::cancelPendingGlide
                            it.setDisplays(display, displays)
                            it.update(shown.image.image, shown.image.headers.cursor)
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
                IconButton(enabled = canControl, onClick = { scroll(3) }) {
                    Icon(Icons.Rounded.KeyboardArrowUp, stringResource(R.string.desktop_scroll_up))
                }
                IconButton(enabled = canControl, onClick = { scroll(-3) }) {
                    Icon(Icons.Rounded.KeyboardArrowDown, stringResource(R.string.desktop_scroll_down))
                }
                IconButton(enabled = canControl, onClick = showKeyboard) {
                    Icon(Icons.Rounded.Keyboard, stringResource(R.string.desktop_keyboard))
                }
                IconButton(enabled = frame != null && canZoomOut, onClick = { surface?.zoomBy(0.5f) }) {
                    Icon(Icons.Rounded.ZoomOut, stringResource(R.string.desktop_zoom_out))
                }
                IconButton(enabled = frame != null && canZoomIn, onClick = { surface?.zoomBy(2f) }) {
                    Icon(Icons.Rounded.ZoomIn, stringResource(R.string.desktop_zoom_in))
                }
                IconButton(onClick = { surface?.stopCursorGlide(); full = true }) { Icon(Icons.Rounded.Fullscreen, stringResource(R.string.desktop_fullscreen)) }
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
        DesktopDisplayOptions(display, displays, displayError,
            onSelect = { display = it; refresh++; inputNotice = null; options = false },
            onRefresh = { displayRefresh++ }, zoom = zoom, onZoomBy = { surface?.zoomBy(it) }, onFit = { surface?.fit(); options = false })
        DesktopInputOptions(prefs, supportsTouchpad = capabilities?.touchpad == true, touchpad = touchpad,
            supportsClipboard = capabilities?.clipboard == true, knownCapabilities = capabilities != null, clipboardError = clipboardError,
            change = ::updatePreferences, keyboardEnabled = canControl,
            onKeyboard = { showKeyboard(); options = false }, onHelp = { help = true; options = false })
        if (full) FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            OptionAction(R.string.desktop_scroll_up, Icons.Rounded.KeyboardArrowUp, canControl) { scroll(3); options = false }
            OptionAction(R.string.desktop_scroll_down, Icons.Rounded.KeyboardArrowDown, canControl) { scroll(-3); options = false }
        }
        DesktopAudioOptions(prefs.audio, capabilities?.audio == true, audioError) { updatePreferences(prefs.copy(audio = it)) }
        DesktopVideoOptions(prefs, ::updatePreferences, frame?.image?.image?.width, frame?.image?.image?.height, measuredFps,
            captures, capture, frame?.image?.captureMethod, codecs, codec, resolution, supportsNative, supportsBitrate, autoKbps,
            capabilities?.compressionControls)
    }
    if (help) AlertDialog(onDismissRequest = { help = false }, title = { Text(stringResource(R.string.desktop_help)) },
        text = { Text(stringResource(if (touchpad) R.string.desktop_gestures else R.string.desktop_direct_gestures)) },
        confirmButton = { TextButton(onClick = { help = false }) { Text(stringResource(R.string.core_close)) } })
    if (keyboard && control) {
        DesktopKeyboard(draft, { draft = it }, canControl, sendingText, inputError,
            onSend = {
                val submitted = draft
                sendingText = send(DesktopInput("text", text = submitted)) { if (draft == submitted) draft = "" }
            },
            onKey = { send(DesktopInput("key", key = it)) },
            onDismiss = { keyboard = false },
        )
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
private fun DesktopKeyboard(value: String, edit: (String) -> Unit, enabled: Boolean, sending: Boolean, error: String?,
                            onSend: () -> Unit, onKey: (String) -> Unit, onDismiss: () -> Unit) {
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)) {
        Column(Modifier.fillMaxWidth().imePadding().verticalScroll(rememberScrollState()).padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(stringResource(R.string.desktop_keyboard), style = MaterialTheme.typography.titleLarge)
            val tooLong = value.codePointCount(0, value.length) > 2048
            OutlinedTextField(value, edit, modifier = Modifier.fillMaxWidth(), label = { Text(stringResource(R.string.desktop_text_hint)) },
                maxLines = 3, isError = tooLong)
            if (tooLong) Text(stringResource(R.string.desktop_text_limit), color = MaterialTheme.colorScheme.error)
            error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
            Button(onClick = onSend, enabled = enabled && value.isNotEmpty() && !sending && !tooLong) { Text(stringResource(R.string.desktop_send_text)) }
            Row(Modifier.horizontalScroll(rememberScrollState()), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                listOf("enter" to "Enter", "backspace" to "⌫", "tab" to "Tab", "escape" to "Esc", "delete" to "Del", "left" to "←", "up" to "↑",
                    "down" to "↓", "right" to "→", "altTab" to "Alt+Tab", "printScreen" to "PrtSc").forEach { (key, label) ->
                    OutlinedButton(onClick = { onKey(key) }, enabled = enabled) { Text(label) }
                }
            }
        }
    }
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
