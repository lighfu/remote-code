package dev.remotecode.ui.common

import dev.remotecode.R

import androidx.compose.ui.res.stringResource

import android.net.Uri
import android.os.Environment
import android.provider.MediaStore
import android.widget.MediaController
import android.widget.VideoView
import androidx.compose.foundation.layout.*
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.MoreVert
import androidx.compose.material.icons.rounded.PlayCircle
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ApiException
import dev.remotecode.data.ConnectionIdentity
import dev.remotecode.data.MediaPlaybackSource
import dev.remotecode.data.videoFileName
import dev.remotecode.data.videoMime
import java.io.File
import java.io.IOException
import java.io.OutputStream
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext

private const val StreamPrepareTimeoutMs = 12_000L
private data class VideoPlayback(val view: VideoView, val controls: MediaController)

@Composable
internal fun FileViewerMenu(
    onViewHex: () -> Unit, menuKey: String? = null, onDownload: (() -> Unit)? = null,
) {
    val menu = remember(menuKey) { mutableStateOf(false) }
    Box {
        IconButton(onClick = { menu.value = true }) { Icon(Icons.Rounded.MoreVert, stringResource(R.string.chat_more)) }
        menu.ActionMenu {
            if (onDownload != null) {
                menu.ActionMenuItem(stringResource(R.string.chat_code_viewer_013), Icons.Rounded.Download, onClick = onDownload)
            }
            menu.ActionMenuItem(stringResource(R.string.file_view_as_hex), onClick = onViewHex)
        }
    }
}

/** 本文やツールの折りたたみに関係なく表示する。 */
@Composable
fun EntryMedia(images: List<String>?, videos: List<String>?, modifier: Modifier = Modifier) {
    if (images.isNullOrEmpty() && videos.isNullOrEmpty()) return
    var opened by remember { mutableStateOf<String?>(null) }
    Column(modifier, verticalArrangement = Arrangement.spacedBy(8.dp)) {
        if (!images.isNullOrEmpty()) MediaStrip(images)
        videos.orEmpty().distinct().forEach { id ->
            Card(onClick = { opened = id }, modifier = Modifier.fillMaxWidth(), colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.secondaryContainer)) {
                Row(Modifier.padding(14.dp), verticalAlignment = Alignment.CenterVertically) {
                    Icon(Icons.Rounded.PlayCircle, stringResource(R.string.screen_video_media_001), Modifier.size(36.dp))
                    Spacer(Modifier.width(12.dp))
                    Column(Modifier.weight(1f)) {
                        Text(remember(id) { videoFileName(id) }, style = MaterialTheme.typography.bodyMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
                        Text(stringResource(R.string.screen_video_media_002), style = MaterialTheme.typography.labelMedium)
                    }
                }
            }
        }
    }
    opened?.let { VideoViewer(it) { opened = null } }
}

@Composable
fun VideoViewer(id: String, onClose: () -> Unit) {
    FullWidthDialog(onClose, decorFitsSystemWindows = false) {
        VideoPlayerContent(id, onClose = onClose)
    }
}

/** 認証は MediaPlayer のヘッダーで渡す。 */
@Composable
fun VideoPlayerContent(id: String, name: String = videoFileName(id), writeOriginal: (suspend (java.io.OutputStream) -> Unit)? = null,
                       onViewHex: (() -> Unit)? = null, onClose: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val identity by repo.activeServerIdentity.collectAsState()
    val source = remember(id, identity) { runCatching { repo.api.mediaPlayback(id) }.getOrNull() }
    VideoPlaybackContent(
        source, id, name, identity, writeOriginal, onViewHex, onClose,
        copyForPlayback = repo.api::copyMediaTo,
    )
}

@Composable
internal fun LocalVideoPreview(uri: Uri) {
    val source = remember(uri) { MediaPlaybackSource(uri.toString(), emptyMap()) }
    VideoPlaybackContent(source, source.url)
}

@Composable
private fun VideoPlaybackContent(
    source: MediaPlaybackSource?, id: String, name: String = "", identity: ConnectionIdentity? = null,
    writeOriginal: (suspend (java.io.OutputStream) -> Unit)? = null, onViewHex: (() -> Unit)? = null,
    onClose: (() -> Unit)? = null,
    copyForPlayback: (suspend (MediaPlaybackSource, OutputStream) -> Long)? = null,
) {
    val owner = LocalLifecycleOwner.current
    val lifecycle by owner.lifecycle.currentStateFlow.collectAsState()
    var attempt by remember(id, identity) { mutableIntStateOf(0) }
    var loading by remember(id, identity, attempt) { mutableStateOf(true) }
    var error by remember(id, identity, attempt) { mutableStateOf<String?>(null) }
    var playFromFile by remember(source, attempt) { mutableStateOf(false) }
    var previewFile by remember(source, attempt) { mutableStateOf<File?>(null) }
    var position by rememberSaveable(id, identity) { mutableIntStateOf(0) }
    var resumePlaying by rememberSaveable(id, identity) { mutableStateOf(true) }
    var player by remember(id, identity, attempt, playFromFile) { mutableStateOf<VideoPlayback?>(null) }
    val context = LocalContext.current
    val (saving, download) = rememberDownloadToast(
        R.string.screen_video_media_004, R.string.screen_video_media_005, key = id, propagateCancellation = true,
    ) {
        // 原本をストリーム保存し、全体をメモリに載せない。
        writeDeviceMedia(MediaStore.Video.Media.EXTERNAL_CONTENT_URI, Environment.DIRECTORY_MOVIES, name, videoMime(name)) { output ->
            if (writeOriginal != null) writeOriginal(output) else RemoteCodeApp.instance.repository.api.copyMediaTo(id, output)
        }
    }

    val playbackError = stringResource(if (onClose == null) R.string.chat_attachment_video_error else R.string.screen_video_media_007)
    val missingError = stringResource(R.string.screen_video_source_missing)
    val active = lifecycle.isAtLeast(Lifecycle.State.STARTED)
    val preparingStream = active && loading && !playFromFile && error == null
    LaunchedEffect(source, attempt, preparingStream) {
        if (source != null && copyForPlayback != null && preparingStream) {
            delay(StreamPrepareTimeoutMs)
            playFromFile = true
        }
    }
    LaunchedEffect(source, attempt, playFromFile) {
        if (source == null || copyForPlayback == null || !playFromFile) return@LaunchedEffect
        var temporary: File? = null
        runUiRequest<Unit>(onError = { e ->
            loading = false
            error = if (e is ApiException && e.code == 404) missingError else playbackError
        }, onComplete = {
            withContext(Dispatchers.IO + NonCancellable) { temporary?.delete() }
        }) {
            previewFile = withContext(Dispatchers.IO) {
                val file = File.createTempFile("video-preview-", ".tmp", context.cacheDir)
                temporary = file
                val bytes = file.outputStream().buffered().use { copyForPlayback(source, it) }
                if (bytes <= 0) throw IOException("Empty video preview")
                file
            }
            awaitCancellation()
        }
    }
    val playbackUri = if (playFromFile) previewFile?.let(Uri::fromFile) else source?.url?.let(Uri::parse)

    Surface(Modifier.fillMaxSize()) {
        Column(if (onClose == null) Modifier.fillMaxSize() else Modifier.fillMaxSize().systemBarsPadding()) {
            if (onClose != null) Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                IconButton(onClick = onClose) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(R.string.screen_video_media_003)) }
                Text(name, Modifier.weight(1f), style = MaterialTheme.typography.titleMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
                IconButton(enabled = !saving, onClick = download) {
                    if (saving) CircularProgressIndicator(Modifier.size(20.dp), strokeWidth = 2.dp) else Icon(Icons.Rounded.Download, stringResource(R.string.screen_video_media_006))
                }
                if (onViewHex != null) FileViewerMenu(onViewHex = {
                    if (!loading) player?.view?.let { position = it.currentPosition; resumePlaying = it.isPlaying }
                    onViewHex()
                })
            }
            Box(Modifier.fillMaxWidth().weight(1f), contentAlignment = Alignment.Center) {
                if (playbackUri != null && error == null && active) {
                    key(id, identity, attempt, playbackUri) {
                        val usingFile = playFromFile
                        DisposableEffect(owner, player) {
                            val view = player?.view
                            val controls = player?.controls
                            val observer = LifecycleEventObserver { _, event ->
                                if (event == Lifecycle.Event.ON_PAUSE && view != null) {
                                    position = view.currentPosition
                                    resumePlaying = view.isPlaying
                                    view.pause()
                                } else if (event == Lifecycle.Event.ON_RESUME && resumePlaying) view?.start()
                            }
                            owner.lifecycle.addObserver(observer)
                            onDispose {
                                owner.lifecycle.removeObserver(observer)
                                if (view != null) {
                                    if (view.currentPosition > 0) position = view.currentPosition
                                    controls?.hide()
                                    view.setOnPreparedListener(null)
                                    view.setOnErrorListener(null)
                                    view.stopPlayback()
                                }
                            }
                        }
                        AndroidView(
                            factory = { ctx ->
                                VideoView(ctx).apply {
                                    val controls = MediaController(ctx)
                                    controls.setAnchorView(this)
                                    setMediaController(controls)
                                    player = VideoPlayback(this, controls)
                                    loading = true
                                    setOnPreparedListener {
                                        if (usingFile != playFromFile) return@setOnPreparedListener
                                        loading = false
                                        if (position > 0) seekTo(position)
                                        if (owner.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) {
                                            if (resumePlaying) start()
                                            controls.show(3_000)
                                        }
                                    }
                                    setOnErrorListener { _, _, _ ->
                                        if (usingFile != playFromFile) return@setOnErrorListener true
                                        if (!usingFile && copyForPlayback != null) {
                                            loading = true
                                            playFromFile = true
                                        } else {
                                            loading = false
                                            error = playbackError
                                        }
                                        true
                                    }
                                    if (usingFile) setVideoURI(playbackUri)
                                    else setVideoURI(playbackUri, source?.headers.orEmpty())
                                    requestFocus()
                                }
                            },
                            modifier = Modifier.fillMaxSize(),
                            onRelease = { it.stopPlayback() },
                        )
                    }
                }
                if (source == null || error != null) {
                    Column(Modifier.padding(24.dp), horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp)) {
                        val message = error ?: stringResource(R.string.screen_video_media_008)
                        Text(message, color = MaterialTheme.colorScheme.error)
                        if (source != null) Button(onClick = { attempt++ }) { Text(stringResource(R.string.screen_video_media_009)) }
                    }
                } else if (loading) {
                    Column(horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(10.dp)) {
                        LoadingIndicator()
                        if (playFromFile && previewFile == null) Text(stringResource(R.string.screen_video_prepare_local))
                    }
                }
            }
        }
    }
}
